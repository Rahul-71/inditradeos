// Package accounting implements the single transactional fill processor shared
// by PaperBroker fills and reconciled live fills.
//
// One call to ApplyFill atomically:
//   - inserts the immutable fills row (idempotent on account_id + broker_fill_id),
//   - updates positions (weighted average entry, signed net quantity, realized
//     P&L and unrealised mark),
//   - blocks / releases paper margin (product-aware) on paper_accounts and
//     positions,
//   - posts the double-entry paper ledger rows and moves the paper cash wallet,
//   - refreshes account_daily_stats (realized, unrealised, charges, open count).
//
// All monetary arithmetic uses shopspring/decimal; binary floats are never
// used for prices, P&L or charges.
package accounting

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/shopspring/decimal"
)

var (
	ErrInvalidFill       = errors.New("accounting: invalid fill")
	ErrInsufficientFunds = errors.New("accounting: insufficient paper wallet funds")
)

// Side is the canonical order side.
type Side string

const (
	SideBuy  Side = "BUY"
	SideSell Side = "SELL"
)

// ProductType is the canonical product.
type ProductType string

const (
	ProductMIS  ProductType = "MIS"
	ProductNRML ProductType = "NRML"
	ProductCNC  ProductType = "CNC"
)

// Margin rates applied to notional for paper position margin blocking.
// Intraday (MIS) uses 5x leverage (20% margin); delivery/normal uses the full
// notional. Keep these as data so they are easy to audit and adjust.
var (
	MarginRateMIS  = decimal.RequireFromString("0.20")
	MarginRateFull = decimal.RequireFromString("1.00")
)

// Charges is the statutory breakdown for one fill.
type Charges struct {
	Brokerage    decimal.Decimal
	STTCTT       decimal.Decimal
	ExchangeTxn  decimal.Decimal
	SEBIFee      decimal.Decimal
	GST          decimal.Decimal
	StampDuty    decimal.Decimal
	TotalCharges decimal.Decimal
}

// Normalize validates non-negativity and reconciles TotalCharges with the sum
// of the components.
func (c *Charges) Normalize() error {
	parts := []decimal.Decimal{c.Brokerage, c.STTCTT, c.ExchangeTxn, c.SEBIFee, c.GST, c.StampDuty}
	sum := decimal.Zero
	for _, p := range parts {
		if p.IsNegative() {
			return fmt.Errorf("%w: charge component is negative", ErrInvalidFill)
		}
		sum = sum.Add(p)
	}
	sum = sum.Round(4)
	if c.TotalCharges.IsZero() {
		c.TotalCharges = sum
	}
	if !c.TotalCharges.Equal(sum) {
		return fmt.Errorf("%w: total_charges %s != component sum %s",
			ErrInvalidFill, c.TotalCharges.String(), sum.String())
	}
	return nil
}

// FillRequest is one execution to post through the unified processor.
type FillRequest struct {
	OrderID        uuid.UUID
	AccountID      uuid.UUID
	InstrumentID   int64
	BrokerFillID   string
	Side           Side
	Quantity       int64
	Price          decimal.Decimal
	Charges        Charges
	FilledAt       time.Time
	DayStartEquity *decimal.Decimal
}

// Outcome reports the results of ApplyFill.
type Outcome struct {
	FillID           uuid.UUID
	Duplicate        bool
	GrossValue       decimal.Decimal
	NetCashFlow      decimal.Decimal
	RealizedPnL      decimal.Decimal // incremental realized P&L from this fill
	NetQuantity      int64
	AvgPrice         *decimal.Decimal
	MarginBlocked    decimal.Decimal
	UnrealizedPnL    decimal.Decimal
	TotalCharges     decimal.Decimal
	TradeDate        string
	PaperCashBalance *decimal.Decimal
	PaperBlocked     *decimal.Decimal
}

// PositionState is the mutable part of a positions row used by the pure math.
type PositionState struct {
	NetQty      int64
	AvgPrice    *decimal.Decimal
	RealizedPnL decimal.Decimal
}

// ApplyPositionMath computes the next position state and the realized P&L
// delta for one fill. Realized P&L is gross (before charges).
func ApplyPositionMath(pos PositionState, side Side, qty int64, price decimal.Decimal) (PositionState, decimal.Decimal) {
	signed := qty
	if side == SideSell {
		signed = -qty
	}
	oldQ := pos.NetQty
	oldAvg := decimal.Zero
	if pos.AvgPrice != nil {
		oldAvg = *pos.AvgPrice
	}
	newQ := oldQ + signed
	next := PositionState{NetQty: newQ, RealizedPnL: pos.RealizedPnL}
	realizedDelta := decimal.Zero

	switch {
	case oldQ == 0:
		if newQ != 0 {
			avg := price.Round(4)
			next.AvgPrice = &avg
		}
	case sameSign(oldQ, signed):
		total := oldAvg.Mul(decimal.NewFromInt(absInt64(oldQ))).
			Add(price.Mul(decimal.NewFromInt(absInt64(signed))))
		avg := total.Div(decimal.NewFromInt(absInt64(newQ))).Round(4)
		next.AvgPrice = &avg
	default:
		closeQty := minInt64(absInt64(oldQ), absInt64(signed))
		closeDec := decimal.NewFromInt(closeQty)
		if oldQ > 0 {
			realizedDelta = price.Sub(oldAvg).Mul(closeDec).Round(4)
		} else {
			realizedDelta = oldAvg.Sub(price).Mul(closeDec).Round(4)
		}
		switch {
		case newQ == 0:
			next.AvgPrice = nil
		case sameSign(newQ, oldQ):
			avg := oldAvg
			next.AvgPrice = &avg
		default:
			avg := price.Round(4)
			next.AvgPrice = &avg
		}
	}
	next.RealizedPnL = pos.RealizedPnL.Add(realizedDelta)
	return next, realizedDelta
}

// RequiredMargin returns the paper margin required for an open position.
func RequiredMargin(product ProductType, netQty int64, avg *decimal.Decimal) decimal.Decimal {
	if netQty == 0 || avg == nil {
		return decimal.Zero
	}
	rate := MarginRateFull
	if product == ProductMIS {
		rate = MarginRateMIS
	}
	notional := avg.Mul(decimal.NewFromInt(absInt64(netQty)))
	return notional.Mul(rate).Round(4)
}

// UnrealizedPnL marks a position against lastPrice.
func UnrealizedPnL(netQty int64, avg, last decimal.Decimal) decimal.Decimal {
	if netQty == 0 {
		return decimal.Zero
	}
	qty := decimal.NewFromInt(absInt64(netQty))
	if netQty > 0 {
		return last.Sub(avg).Mul(qty).Round(4)
	}
	return avg.Sub(last).Mul(qty).Round(4)
}

func sameSign(a, b int64) bool { return (a > 0 && b > 0) || (a < 0 && b < 0) }

func absInt64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

func minInt64(a, b int64) int64 {
	if a < b {
		return a
	}
	return b
}

// DBTX is the query surface shared by pool and tx.
type DBTX interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Processor runs fill accounting inside a caller transaction.
type Processor struct {
	pool *pgxpool.Pool
	now  func() time.Time
}

// Option customises Processor.
type Option func(*Processor)

func WithClock(clock func() time.Time) Option {
	return func(p *Processor) {
		if clock != nil {
			p.now = clock
		}
	}
}

func NewProcessor(pool *pgxpool.Pool, opts ...Option) *Processor {
	p := &Processor{pool: pool, now: time.Now}
	for _, opt := range opts {
		opt(p)
	}
	return p
}

// Pool exposes the configured pool (useful to callers wiring dependent services).
func (p *Processor) Pool() *pgxpool.Pool { return p.pool }

var istZone = time.FixedZone("IST", 5*60*60+30*60)

// ApplyFill posts one fill. The caller owns tx and must commit or roll back.
func (p *Processor) ApplyFill(ctx context.Context, tx pgx.Tx, req FillRequest) (Outcome, error) {
	if tx == nil {
		return Outcome{}, fmt.Errorf("%w: transaction is required", ErrInvalidFill)
	}
	if req.OrderID == uuid.Nil || req.AccountID == uuid.Nil || req.InstrumentID <= 0 {
		return Outcome{}, fmt.Errorf("%w: order, account and instrument are required", ErrInvalidFill)
	}
	if req.Quantity <= 0 {
		return Outcome{}, fmt.Errorf("%w: quantity must be positive", ErrInvalidFill)
	}
	if !req.Price.IsPositive() {
		return Outcome{}, fmt.Errorf("%w: price must be positive", ErrInvalidFill)
	}
	if req.BrokerFillID == "" {
		return Outcome{}, fmt.Errorf("%w: broker_fill_id is required", ErrInvalidFill)
	}
	if req.Side != SideBuy && req.Side != SideSell {
		return Outcome{}, fmt.Errorf("%w: invalid side %q", ErrInvalidFill, req.Side)
	}
	charges := req.Charges
	if err := charges.Normalize(); err != nil {
		return Outcome{}, err
	}
	if req.FilledAt.IsZero() {
		req.FilledAt = p.now()
	}
	req.FilledAt = req.FilledAt.UTC()
	price := req.Price.Round(4)
	qty := decimal.NewFromInt(req.Quantity)
	gross := price.Mul(qty).Round(4)
	netCashFlow := gross.Sub(charges.TotalCharges)
	if req.Side == SideBuy {
		netCashFlow = gross.Add(charges.TotalCharges).Neg()
	}

	// Idempotency: replaying the same broker fill id is a no-op.
	var existingID string
	err := tx.QueryRow(ctx, `
		SELECT id::text FROM fills
		WHERE account_id = $1::uuid AND broker_fill_id = $2
	`, req.AccountID.String(), req.BrokerFillID).Scan(&existingID)
	if err == nil {
		id, parseErr := uuid.Parse(existingID)
		if parseErr != nil {
			return Outcome{}, fmt.Errorf("accounting: parse existing fill id: %w", parseErr)
		}
		return Outcome{FillID: id, Duplicate: true, GrossValue: gross, NetCashFlow: netCashFlow, TotalCharges: charges.TotalCharges}, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return Outcome{}, fmt.Errorf("accounting: check duplicate fill: %w", err)
	}

	// Validate the order scope and read the product type.
	var (
		productText, sideText, orderUser string
		orderInstrument                  int64
	)
	err = tx.QueryRow(ctx, `
		SELECT product_type::text, side::text, instrument_id, user_id::text
		FROM orders WHERE id = $1::uuid AND account_id = $2::uuid
		FOR SHARE
	`, req.OrderID.String(), req.AccountID.String()).Scan(&productText, &sideText, &orderInstrument, &orderUser)
	if errors.Is(err, pgx.ErrNoRows) {
		return Outcome{}, fmt.Errorf("%w: order %s not found on account %s", ErrInvalidFill, req.OrderID, req.AccountID)
	}
	if err != nil {
		return Outcome{}, fmt.Errorf("accounting: load order: %w", err)
	}
	if orderInstrument != req.InstrumentID || Side(sideText) != req.Side {
		return Outcome{}, fmt.Errorf("%w: fill side/instrument does not match order", ErrInvalidFill)
	}

	var mode string
	err = tx.QueryRow(ctx, `SELECT mode::text FROM trading_accounts WHERE id = $1::uuid`, req.AccountID.String()).Scan(&mode)
	if err != nil {
		return Outcome{}, fmt.Errorf("accounting: load account mode: %w", err)
	}
	isPaper := mode == "PAPER"

	tradeDate := req.FilledAt.In(istZone).Format("2006-01-02")

	// Lock the position row (if it exists).
	var (
		pos            PositionState
		oldMargin      = decimal.Zero
		existingLast   sql.NullString
		existingOpenAt sql.NullTime
		positionExists = true
	)
	var realizedText, marginText, unrealizedText string
	var netQty int64
	var avgText sql.NullString
	err = tx.QueryRow(ctx, `
		SELECT net_quantity, avg_price::text, realized_pnl::text,
		       unrealized_pnl::text, last_price::text, margin_blocked::text,
		       opened_at
		FROM positions
		WHERE account_id = $1::uuid AND instrument_id = $2
		  AND product_type = $3::product_type AND trade_date = $4::date
		FOR UPDATE
	`, req.AccountID.String(), req.InstrumentID, productText, tradeDate).Scan(
		&netQty, &avgText, &realizedText, &unrealizedText, &existingLast,
		&marginText, &existingOpenAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		positionExists = false
	} else if err != nil {
		return Outcome{}, fmt.Errorf("accounting: lock position: %w", err)
	} else {
		pos.NetQty = netQty
		if avgText.Valid {
			v, parseErr := decimal.NewFromString(avgText.String)
			if parseErr != nil {
				return Outcome{}, fmt.Errorf("accounting: parse avg price: %w", parseErr)
			}
			pos.AvgPrice = &v
		}
		if pos.RealizedPnL, err = decimal.NewFromString(realizedText); err != nil {
			return Outcome{}, fmt.Errorf("accounting: parse realized pnl: %w", err)
		}
		if _, parseErr := decimal.NewFromString(unrealizedText); parseErr != nil {
			return Outcome{}, fmt.Errorf("accounting: parse unrealized pnl: %w", parseErr)
		}
		if oldMargin, err = decimal.NewFromString(marginText); err != nil {
			return Outcome{}, fmt.Errorf("accounting: parse margin blocked: %w", err)
		}
	}

	nextPos, realizedDelta := ApplyPositionMath(pos, req.Side, req.Quantity, price)
	newPosMargin := decimal.Zero
	if isPaper {
		newPosMargin = RequiredMargin(ProductType(productText), nextPos.NetQty, nextPos.AvgPrice)
	}
	marginDelta := newPosMargin.Sub(oldMargin)

	// Mark price: preserve an existing last price for MTM continuity; default
	// to fill price for a newly opened position.
	lastPrice := price
	if existingLast.Valid {
		v, parseErr := decimal.NewFromString(existingLast.String)
		if parseErr != nil {
			return Outcome{}, fmt.Errorf("accounting: parse last price: %w", parseErr)
		}
		lastPrice = v
	}
	newUnrealized := decimal.Zero
	if nextPos.NetQty != 0 && nextPos.AvgPrice != nil {
		newUnrealized = UnrealizedPnL(nextPos.NetQty, *nextPos.AvgPrice, lastPrice)
	}

	// Paper wallet math and funds check happen before any write so an
	// insufficient-funds fill leaves no partial state in the caller's tx.
	var (
		acctCash, acctBlocked, acctRealized, acctCharges, acctDayStart decimal.Decimal
		newBlocked, newCash, settlementBalance                         decimal.Decimal
	)
	if isPaper {
		var cashText, blockedText, realizedAcctText, chargesText, dayStartText string
		err = tx.QueryRow(ctx, `
			SELECT cash_balance::text, blocked_margin::text, realized_pnl::text,
			       total_charges_paid::text, day_start_equity::text
			FROM paper_accounts WHERE account_id = $1::uuid FOR UPDATE
		`, req.AccountID.String()).Scan(&cashText, &blockedText, &realizedAcctText, &chargesText, &dayStartText)
		if errors.Is(err, pgx.ErrNoRows) {
			return Outcome{}, fmt.Errorf("accounting: paper wallet missing for account %s", req.AccountID)
		}
		if err != nil {
			return Outcome{}, fmt.Errorf("accounting: lock paper wallet: %w", err)
		}
		for _, item := range []struct {
			name string
			text string
			dest *decimal.Decimal
		}{
			{"cash_balance", cashText, &acctCash},
			{"blocked_margin", blockedText, &acctBlocked},
			{"realized_pnl", realizedAcctText, &acctRealized},
			{"total_charges_paid", chargesText, &acctCharges},
			{"day_start_equity", dayStartText, &acctDayStart},
		} {
			v, parseErr := decimal.NewFromString(item.text)
			if parseErr != nil {
				return Outcome{}, fmt.Errorf("accounting: parse %s: %w", item.name, parseErr)
			}
			*item.dest = v
		}
		newCash = acctCash.Add(netCashFlow).Round(4)
		newBlocked = acctBlocked.Add(marginDelta).Round(4)
		if newBlocked.IsNegative() {
			newBlocked = decimal.Zero
		}
		if newCash.IsNegative() || newCash.LessThan(newBlocked) {
			return Outcome{}, ErrInsufficientFunds
		}
		settlementAmt := gross
		if req.Side == SideBuy {
			settlementAmt = gross.Neg()
		}
		settlementBalance = acctCash.Add(settlementAmt).Round(4)
	}

	// Resolve day-start equity for account_daily_stats.
	dayStartEquity := decimal.Zero
	if req.DayStartEquity != nil && req.DayStartEquity.IsPositive() {
		dayStartEquity = req.DayStartEquity.Round(4)
	} else if isPaper {
		dayStartEquity = acctDayStart
	} else {
		dayStartEquity, err = p.resolveLiveDayStartEquity(ctx, tx, req.AccountID, tradeDate)
		if err != nil {
			return Outcome{}, err
		}
	}
	if !dayStartEquity.IsPositive() {
		return Outcome{}, fmt.Errorf("%w: day_start_equity must be positive", ErrInvalidFill)
	}

	// 1. Insert the immutable fill.
	fillID := uuid.New()
	_, err = tx.Exec(ctx, `
		INSERT INTO fills (
			id, order_id, account_id, instrument_id, broker_fill_id, side,
			quantity, price, brokerage, stt_ctt, exchange_txn_fee, sebi_fee,
			gst, stamp_duty, total_charges, net_cash_flow, filled_at
		) VALUES (
			$1::uuid, $2::uuid, $3::uuid, $4, $5, $6::order_side,
			$7, $8::numeric, $9::numeric, $10::numeric, $11::numeric, $12::numeric,
			$13::numeric, $14::numeric, $15::numeric, $16::numeric, $17
		)
	`,
		fillID.String(), req.OrderID.String(), req.AccountID.String(), req.InstrumentID,
		req.BrokerFillID, string(req.Side), req.Quantity, price.StringFixed(4),
		charges.Brokerage.StringFixed(4), charges.STTCTT.StringFixed(4),
		charges.ExchangeTxn.StringFixed(4), charges.SEBIFee.StringFixed(4),
		charges.GST.StringFixed(4), charges.StampDuty.StringFixed(4),
		charges.TotalCharges.StringFixed(4), netCashFlow.StringFixed(4), req.FilledAt,
	)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "fills_account_broker_fill_uniq" {
			// Lost a race with an identical fill.
			var racedID string
			if qErr := tx.QueryRow(ctx, `
				SELECT id::text FROM fills WHERE account_id = $1::uuid AND broker_fill_id = $2
			`, req.AccountID.String(), req.BrokerFillID).Scan(&racedID); qErr == nil {
				id, _ := uuid.Parse(racedID)
				return Outcome{FillID: id, Duplicate: true, GrossValue: gross, NetCashFlow: netCashFlow, TotalCharges: charges.TotalCharges}, nil
			}
		}
		return Outcome{}, fmt.Errorf("accounting: insert fill: %w", err)
	}

	// 2. Paper ledger and wallet.
	if isPaper {
		settlementAmt := gross
		if req.Side == SideBuy {
			settlementAmt = gross.Neg()
		}
		description := fmt.Sprintf("Paper fill %s %d @ %s", req.Side, req.Quantity, price.StringFixed(4))
		if _, err := tx.Exec(ctx, `
			INSERT INTO paper_ledger_entries (
				account_id, fill_id, entry_type, amount, balance_after,
				reference_type, reference_id, description
			) VALUES (
				$1::uuid, $2::uuid, 'TRADE_SETTLEMENT', $3::numeric, $4::numeric,
				'FILL', $5, $6
			)
		`, req.AccountID.String(), fillID.String(), settlementAmt.StringFixed(4),
			settlementBalance.StringFixed(4), fillID.String(), description); err != nil {
			return Outcome{}, fmt.Errorf("accounting: post settlement ledger entry: %w", err)
		}
		if charges.TotalCharges.IsPositive() {
			if _, err := tx.Exec(ctx, `
				INSERT INTO paper_ledger_entries (
					account_id, fill_id, entry_type, amount, balance_after,
					reference_type, reference_id, description
				) VALUES (
					$1::uuid, $2::uuid, 'CHARGE', $3::numeric, $4::numeric,
					'FILL', $5, $6
				)
			`, req.AccountID.String(), fillID.String(), charges.TotalCharges.Neg().StringFixed(4),
				newCash.StringFixed(4), fillID.String(), "Paper fill statutory charges"); err != nil {
				return Outcome{}, fmt.Errorf("accounting: post charge ledger entry: %w", err)
			}
		}
		if _, err := tx.Exec(ctx, `
			UPDATE paper_accounts
			SET cash_balance = $2::numeric,
			    blocked_margin = $3::numeric,
			    realized_pnl = realized_pnl + $4::numeric,
			    total_charges_paid = total_charges_paid + $5::numeric
			WHERE account_id = $1::uuid
		`, req.AccountID.String(), newCash.StringFixed(4), newBlocked.StringFixed(4),
			realizedDelta.StringFixed(4), charges.TotalCharges.StringFixed(4)); err != nil {
			return Outcome{}, fmt.Errorf("accounting: update paper wallet: %w", err)
		}
	}

	// 3. Position upsert.
	var avgParam any
	if nextPos.AvgPrice != nil {
		avgParam = nextPos.AvgPrice.StringFixed(4)
	}
	var closedAt any
	if nextPos.NetQty == 0 {
		closedAt = req.FilledAt
	}
	openedAt := req.FilledAt
	if positionExists && pos.NetQty != 0 && existingOpenAt.Valid {
		openedAt = existingOpenAt.Time
	}
	if nextPos.NetQty == 0 {
		// Keep opened_at for a position that is now flat, but a never-opened
		// flat row keeps it NULL.
		if !existingOpenAt.Valid {
			openedAt = time.Time{}
		} else {
			openedAt = existingOpenAt.Time
		}
	}
	var openedAtParam any
	if !openedAt.IsZero() {
		openedAtParam = openedAt
	}
	if positionExists {
		_, err = tx.Exec(ctx, `
			UPDATE positions
			SET net_quantity = $2,
			    avg_price = $3::numeric,
			    realized_pnl = $4::numeric,
			    unrealized_pnl = $5::numeric,
			    last_price = $6::numeric,
			    margin_blocked = $7::numeric,
			    opened_at = $8,
			    closed_at = $9
			WHERE account_id = $1::uuid AND instrument_id = $10
			  AND product_type = $11::product_type AND trade_date = $12::date
		`, req.AccountID.String(), nextPos.NetQty, avgParam, nextPos.RealizedPnL.StringFixed(4),
			newUnrealized.StringFixed(4), lastPrice.StringFixed(4), newPosMargin.StringFixed(4),
			openedAtParam, closedAt, req.InstrumentID, productText, tradeDate)
	} else {
		_, err = tx.Exec(ctx, `
			INSERT INTO positions (
				account_id, instrument_id, product_type, trade_date,
				net_quantity, avg_price, realized_pnl, unrealized_pnl,
				last_price, margin_blocked, opened_at, closed_at
			) VALUES (
				$1::uuid, $2, $3::product_type, $4::date,
				$5, $6::numeric, $7::numeric, $8::numeric,
				$9::numeric, $10::numeric, $11, $12
			)
		`, req.AccountID.String(), req.InstrumentID, productText, tradeDate,
			nextPos.NetQty, avgParam, nextPos.RealizedPnL.StringFixed(4),
			newUnrealized.StringFixed(4), lastPrice.StringFixed(4),
			newPosMargin.StringFixed(4), openedAtParam, closedAt)
	}
	if err != nil {
		return Outcome{}, fmt.Errorf("accounting: upsert position: %w", err)
	}

	// 4. Recompute daily aggregates from positions and upsert stats.
	var sumRealizedText, sumUnrealizedText string
	var openCount int
	err = tx.QueryRow(ctx, `
		SELECT COALESCE(SUM(realized_pnl), 0)::text,
		       COALESCE(SUM(unrealized_pnl), 0)::text,
		       COUNT(*) FILTER (WHERE net_quantity <> 0)
		FROM positions
		WHERE account_id = $1::uuid AND trade_date = $2::date
	`, req.AccountID.String(), tradeDate).Scan(&sumRealizedText, &sumUnrealizedText, &openCount)
	if err != nil {
		return Outcome{}, fmt.Errorf("accounting: aggregate positions: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO account_daily_stats (
			account_id, trade_date, day_start_equity, realized_pnl,
			unrealized_pnl, charges_paid, open_positions
		) VALUES (
			$1::uuid, $2::date, $3::numeric, $4::numeric,
			$5::numeric, $6::numeric, $7
		)
		ON CONFLICT (account_id, trade_date) DO UPDATE
		SET realized_pnl = EXCLUDED.realized_pnl,
		    unrealized_pnl = EXCLUDED.unrealized_pnl,
		    charges_paid = account_daily_stats.charges_paid + $6::numeric,
		    open_positions = EXCLUDED.open_positions
	`,
		req.AccountID.String(), tradeDate, dayStartEquity.StringFixed(4),
		sumRealizedText, sumUnrealizedText, charges.TotalCharges.StringFixed(4), openCount); err != nil {
		return Outcome{}, fmt.Errorf("accounting: upsert daily stats: %w", err)
	}

	outcome := Outcome{
		FillID:        fillID,
		GrossValue:    gross,
		NetCashFlow:   netCashFlow,
		RealizedPnL:   realizedDelta,
		NetQuantity:   nextPos.NetQty,
		AvgPrice:      nextPos.AvgPrice,
		MarginBlocked: newPosMargin,
		UnrealizedPnL: newUnrealized,
		TotalCharges:  charges.TotalCharges,
		TradeDate:     tradeDate,
	}
	if isPaper {
		cashCopy, blockedCopy := newCash, newBlocked
		outcome.PaperCashBalance = &cashCopy
		outcome.PaperBlocked = &blockedCopy
	}
	_ = orderUser
	return outcome, nil
}

func (p *Processor) resolveLiveDayStartEquity(ctx context.Context, tx pgx.Tx, accountID uuid.UUID, tradeDate string) (decimal.Decimal, error) {
	var existing string
	err := tx.QueryRow(ctx, `
		SELECT day_start_equity::text FROM account_daily_stats
		WHERE account_id = $1::uuid AND trade_date = $2::date
	`, accountID.String(), tradeDate).Scan(&existing)
	if err == nil {
		return decimal.NewFromString(existing)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return decimal.Zero, fmt.Errorf("accounting: load existing day_start_equity: %w", err)
	}
	var implied sql.NullString
	err = tx.QueryRow(ctx, `
		SELECT (max_daily_loss_amount * 100 / max_daily_loss_pct)::numeric(18,4)::text
		FROM risk_settings WHERE account_id = $1::uuid
	`, accountID.String()).Scan(&implied)
	if err == nil && implied.Valid {
		return decimal.NewFromString(implied.String)
	}
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return decimal.Zero, fmt.Errorf("accounting: derive day_start_equity: %w", err)
	}
	return decimal.Zero, fmt.Errorf("%w: cannot resolve day_start_equity for live account %s", ErrInvalidFill, accountID)
}

// MarkToMarket updates last_price and unrealized P&L for every open position
// in instrumentID, then refreshes the affected account_daily_stats rows.
func (p *Processor) MarkToMarket(ctx context.Context, q DBTX, instrumentID int64, price decimal.Decimal, at time.Time) error {
	if instrumentID <= 0 || !price.IsPositive() {
		return fmt.Errorf("%w: valid instrument and price are required for mark", ErrInvalidFill)
	}
	if at.IsZero() {
		at = p.now()
	}
	rows, err := q.Query(ctx, `
		SELECT account_id::text, product_type::text, trade_date::text,
		       net_quantity, avg_price::text
		FROM positions
		WHERE instrument_id = $1 AND net_quantity <> 0
		FOR UPDATE
	`, instrumentID)
	if err != nil {
		return fmt.Errorf("accounting: load open positions for mark: %w", err)
	}
	type markRow struct {
		accountID  string
		product    string
		tradeDate  string
		netQty     int64
		avg        decimal.Decimal
		unrealized decimal.Decimal
	}
	var marks []markRow
	for rows.Next() {
		var (
			m       markRow
			avgText string
		)
		if err := rows.Scan(&m.accountID, &m.product, &m.tradeDate, &m.netQty, &avgText); err != nil {
			rows.Close()
			return fmt.Errorf("accounting: scan position for mark: %w", err)
		}
		avg, err := decimal.NewFromString(avgText)
		if err != nil {
			rows.Close()
			return fmt.Errorf("accounting: parse avg price for mark: %w", err)
		}
		m.avg = avg
		m.unrealized = UnrealizedPnL(m.netQty, avg, price)
		marks = append(marks, m)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("accounting: iterate positions for mark: %w", err)
	}
	rows.Close()

	affected := map[string]string{}
	for _, m := range marks {
		if _, err := q.Exec(ctx, `
			UPDATE positions
			SET last_price = $5::numeric, unrealized_pnl = $6::numeric
			WHERE account_id = $1::uuid AND instrument_id = $2
			  AND product_type = $3::product_type AND trade_date = $4::date
		`, m.accountID, instrumentID, m.product, m.tradeDate,
			price.Round(4).StringFixed(4), m.unrealized.StringFixed(4)); err != nil {
			return fmt.Errorf("accounting: update mark: %w", err)
		}
		affected[m.accountID] = m.tradeDate
	}
	for accountID, tradeDate := range affected {
		var sumUnrealized string
		if err := q.QueryRow(ctx, `
			SELECT COALESCE(SUM(unrealized_pnl), 0)::text
			FROM positions
			WHERE account_id = $1::uuid AND trade_date = $2::date
		`, accountID, tradeDate).Scan(&sumUnrealized); err != nil {
			return fmt.Errorf("accounting: sum unrealized after mark: %w", err)
		}
		if _, err := q.Exec(ctx, `
			UPDATE account_daily_stats
			SET unrealized_pnl = $3::numeric
			WHERE account_id = $1::uuid AND trade_date = $2::date
		`, accountID, tradeDate, sumUnrealized); err != nil {
			return fmt.Errorf("accounting: update daily unrealized: %w", err)
		}
	}
	return nil
}

// IncrementOrdersPlaced bumps account_daily_stats.orders_placed for the given
// IST trade date. If no stats row exists yet the update is a no-op (the row is
// created by the first fill).
func (p *Processor) IncrementOrdersPlaced(ctx context.Context, q DBTX, accountID uuid.UUID, tradeDate time.Time) error {
	dateText := tradeDate.In(istZone).Format("2006-01-02")
	tag, err := q.Exec(ctx, `
		UPDATE account_daily_stats
		SET orders_placed = orders_placed + 1
		WHERE account_id = $1::uuid AND trade_date = $2::date
	`, accountID.String(), dateText)
	if err != nil {
		return fmt.Errorf("accounting: increment orders placed: %w", err)
	}
	if tag.RowsAffected() > 0 {
		return nil
	}
	// No stats row yet for the day: create it using the paper day-start
	// equity, falling back to the live account's implied equity.
	var equityText string
	err = q.QueryRow(ctx, `
		SELECT day_start_equity::text FROM paper_accounts WHERE account_id = $1::uuid
	`, accountID.String()).Scan(&equityText)
	if errors.Is(err, pgx.ErrNoRows) {
		var implied sql.NullString
		qErr := q.QueryRow(ctx, `
			SELECT (max_daily_loss_amount * 100 / max_daily_loss_pct)::numeric(18,4)::text
			FROM risk_settings WHERE account_id = $1::uuid
		`, accountID.String()).Scan(&implied)
		if qErr != nil || !implied.Valid {
			// No equity source; nothing to record yet. Fills will create the row.
			return nil
		}
		equityText = implied.String
	} else if err != nil {
		return fmt.Errorf("accounting: resolve day_start_equity for orders count: %w", err)
	}
	if _, err := q.Exec(ctx, `
		INSERT INTO account_daily_stats (account_id, trade_date, day_start_equity, orders_placed)
		VALUES ($1::uuid, $2::date, $3::numeric, 1)
		ON CONFLICT (account_id, trade_date) DO UPDATE
		SET orders_placed = account_daily_stats.orders_placed + 1
	`, accountID.String(), dateText, equityText); err != nil {
		return fmt.Errorf("accounting: insert orders placed stats: %w", err)
	}
	return nil
}
