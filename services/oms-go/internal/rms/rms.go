// Package rms implements atomic pre-trade risk checks enforced before any
// order is dispatched to a broker adapter or PaperBroker.
package rms

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/shopspring/decimal"

	"inditradeos/oms-go/internal/broker"
)

// Rejection codes returned in Decision.Code.
const (
	CodeApproved           = "OK"
	CodeKillSwitchActive   = "KILL_SWITCH_ACTIVE"
	CodeDailyLossLimit     = "DAILY_LOSS_LIMIT"
	CodeMaxOpenPositions   = "MAX_OPEN_POSITIONS"
	CodeMaxCapitalPerTrade = "MAX_CAPITAL_PER_TRADE"
	CodeFatFingerQuantity  = "FAT_FINGER_QUANTITY"
	CodeTickSize           = "TICK_SIZE"
	CodeLotSize            = "LOT_SIZE"
	CodeMISEntryCutoff     = "MIS_ENTRY_CUTOFF"
	CodePriceUnavailable   = "PRICE_UNAVAILABLE"
	CodeInstrumentInactive = "INSTRUMENT_INACTIVE"
	CodeInvalidOrder       = "INVALID_ORDER"
)

// Config holds service-level RMS limits not stored per account.
type Config struct {
	// MaxOrderQuantity caps the opening quantity of a single order. Closing
	// (risk-reducing) quantity is exempt so exits can never be trapped.
	MaxOrderQuantity int64
	// MISEntryCutoffMinutes is minutes since 00:00 IST after which new MIS
	// entries are blocked (default 15:10 IST = 910). Zero is a valid midnight
	// cutoff; negative values select the default.
	MISEntryCutoffMinutes int
}

// DefaultConfig returns the Step 4 defaults.
func DefaultConfig() Config {
	return Config{MaxOrderQuantity: 100000, MISEntryCutoffMinutes: 15*60 + 10}
}

// Request is one order intent to evaluate. All monetary fields are decimals.
type Request struct {
	UserID          uuid.UUID
	AccountID       uuid.UUID
	InstrumentID    int64
	Side            broker.Side
	OrderType       broker.OrderType
	ProductType     broker.ProductType
	Quantity        int64
	Price           *decimal.Decimal
	TriggerPrice    *decimal.Decimal
	ProtectionPrice *decimal.Decimal
	// LTP is the latest traded price used to value MARKET / SL-M orders.
	LTP    decimal.Decimal
	Source broker.OrderSource
	Now    time.Time
}

// Decision is the outcome of Check. ChildQuantities is always populated for an
// approved order and splits freeze-quantity breaches into compliant children.
type Decision struct {
	Approved        bool
	Code            string
	Reason          string
	OrderValue      decimal.Decimal
	EffectivePrice  decimal.Decimal
	ChildQuantities []int64
	Sliced          bool
	FreezeQuantity  int64
	ClosingQuantity int64
	OpeningQuantity int64
}

// Engine evaluates pre-trade RMS inside the caller's transaction.
type Engine struct {
	pool *pgxpool.Pool
	cfg  Config
	now  func() time.Time
}

// Option customises Engine.
type Option func(*Engine)

func WithClock(clock func() time.Time) Option {
	return func(e *Engine) {
		if clock != nil {
			e.now = clock
		}
	}
}

func NewEngine(pool *pgxpool.Pool, cfg Config, opts ...Option) *Engine {
	def := DefaultConfig()
	if cfg.MaxOrderQuantity <= 0 {
		cfg.MaxOrderQuantity = def.MaxOrderQuantity
	}
	if cfg.MISEntryCutoffMinutes < 0 {
		cfg.MISEntryCutoffMinutes = def.MISEntryCutoffMinutes
	}
	e := &Engine{pool: pool, cfg: cfg, now: time.Now}
	for _, opt := range opts {
		opt(e)
	}
	return e
}

func (e *Engine) Config() Config { return e.cfg }

var istZone = time.FixedZone("IST", 5*60*60+30*60)

func reject(code, format string, args ...any) Decision {
	return Decision{Approved: false, Code: code, Reason: fmt.Sprintf(format, args...)}
}

// Check enforces kill switch, daily loss, max open positions, max capital per
// trade, fat-finger quantity cap, tick/lot validation, MIS cutoff and
// freeze-quantity slicing. It locks risk_settings FOR UPDATE so concurrent
// pre-trade checks for the same account serialize.
func (e *Engine) Check(ctx context.Context, tx pgx.Tx, req Request) (Decision, error) {
	if tx == nil {
		return Decision{}, errors.New("rms: transaction is required")
	}
	if req.UserID == uuid.Nil || req.AccountID == uuid.Nil || req.InstrumentID <= 0 {
		return reject(CodeInvalidOrder, "user, account and instrument are required"), nil
	}
	now := req.Now
	if now.IsZero() {
		now = e.now()
	}
	nowIST := now.In(istZone)
	tradeDate := nowIST.Format("2006-01-02")
	bypass := req.Source == broker.SourceSquareOff || req.Source == broker.SourceKillSwitch

	// 1. Lock risk settings (also confirms the account has RMS limits).
	var (
		maxDailyAmountText, maxDailyPctText, maxCapitalText string
		maxOpenPositions                                    int
	)
	err := tx.QueryRow(ctx, `
		SELECT max_daily_loss_amount::text, max_daily_loss_pct::text,
		       max_open_positions, max_capital_per_trade::text
		FROM risk_settings WHERE account_id = $1::uuid
		FOR UPDATE
	`, req.AccountID.String()).Scan(&maxDailyAmountText, &maxDailyPctText, &maxOpenPositions, &maxCapitalText)
	if errors.Is(err, pgx.ErrNoRows) {
		return Decision{}, fmt.Errorf("rms: risk_settings missing for account %s", req.AccountID)
	}
	if err != nil {
		return Decision{}, fmt.Errorf("rms: load risk settings: %w", err)
	}
	maxDailyAmount, err := decimal.NewFromString(maxDailyAmountText)
	if err != nil {
		return Decision{}, fmt.Errorf("rms: parse max_daily_loss_amount: %w", err)
	}
	maxDailyPct, err := decimal.NewFromString(maxDailyPctText)
	if err != nil {
		return Decision{}, fmt.Errorf("rms: parse max_daily_loss_pct: %w", err)
	}
	maxCapital, err := decimal.NewFromString(maxCapitalText)
	if err != nil {
		return Decision{}, fmt.Errorf("rms: parse max_capital_per_trade: %w", err)
	}

	// 2. Kill switch (user-level and account-level). Exit orders raised by the
	// kill switch / square-off path are allowed to proceed.
	if !bypass {
		var active bool
		err = tx.QueryRow(ctx, `
			SELECT is_active FROM kill_switch_state WHERE user_id = $1::uuid
		`, req.UserID.String()).Scan(&active)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return Decision{}, fmt.Errorf("rms: load user kill switch: %w", err)
		}
		if active {
			return reject(CodeKillSwitchActive, "user kill switch is active"), nil
		}
		active = false
		err = tx.QueryRow(ctx, `
			SELECT is_active FROM account_kill_switch_state
			WHERE account_id = $1::uuid AND user_id = $2::uuid
		`, req.AccountID.String(), req.UserID.String()).Scan(&active)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return Decision{}, fmt.Errorf("rms: load account kill switch: %w", err)
		}
		if active {
			return reject(CodeKillSwitchActive, "account %s kill switch is active", req.AccountID), nil
		}
	}

	// 3. Instrument master and order shape validation.
	var (
		lotSize, freezeQty         int64
		tickText                   string
		active                     bool
		exchangeText, instTypeText string
	)
	err = tx.QueryRow(ctx, `
		SELECT exchange::text, instrument_type::text, lot_size, tick_size::text,
		       freeze_quantity, is_active
		FROM instruments WHERE id = $1
	`, req.InstrumentID).Scan(&exchangeText, &instTypeText, &lotSize, &tickText, &freezeQty, &active)
	if errors.Is(err, pgx.ErrNoRows) {
		return reject(CodeInstrumentInactive, "instrument %d not found", req.InstrumentID), nil
	}
	if err != nil {
		return Decision{}, fmt.Errorf("rms: load instrument: %w", err)
	}
	if !active {
		return reject(CodeInstrumentInactive, "instrument %d is inactive", req.InstrumentID), nil
	}
	_ = exchangeText
	_ = instTypeText
	tick, err := decimal.NewFromString(tickText)
	if err != nil {
		return Decision{}, fmt.Errorf("rms: parse tick size: %w", err)
	}
	if err := validateShape(req); err != nil {
		return reject(CodeInvalidOrder, "%s", err.Error()), nil
	}
	if req.Quantity%lotSize != 0 {
		return reject(CodeLotSize, "quantity %d is not a multiple of lot size %d", req.Quantity, lotSize), nil
	}
	for name, v := range map[string]*decimal.Decimal{
		"price": req.Price, "trigger_price": req.TriggerPrice, "protection_price": req.ProtectionPrice,
	} {
		if v == nil {
			continue
		}
		if !v.IsPositive() {
			return reject(CodeInvalidOrder, "%s must be positive", name), nil
		}
		if !v.Mod(tick).IsZero() {
			return reject(CodeTickSize, "%s %s is not a multiple of tick size %s", name, v.String(), tick.String()), nil
		}
	}

	// 4. Existing position for this instrument/product/day determines exit vs entry.
	var netQty int64
	err = tx.QueryRow(ctx, `
		SELECT net_quantity FROM positions
		WHERE account_id = $1::uuid AND instrument_id = $2
		  AND product_type = $3::product_type AND trade_date = $4::date
	`, req.AccountID.String(), req.InstrumentID, string(req.ProductType), tradeDate).Scan(&netQty)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return Decision{}, fmt.Errorf("rms: load position: %w", err)
	}
	var closingQty int64
	switch {
	case req.Side == broker.SideBuy && netQty < 0:
		closingQty = minInt64(req.Quantity, -netQty)
	case req.Side == broker.SideSell && netQty > 0:
		closingQty = minInt64(req.Quantity, netQty)
	}
	openingQty := req.Quantity - closingQty

	// 5. Effective price for notional and capital checks.
	effectivePrice := effectiveOrderPrice(req)
	if openingQty > 0 && !effectivePrice.IsPositive() {
		return reject(CodePriceUnavailable, "no LTP, price or protection price available to value the order"), nil
	}
	orderValue := decimal.Zero
	if effectivePrice.IsPositive() {
		orderValue = effectivePrice.Mul(decimal.NewFromInt(openingQty)).Round(4)
	}

	// 6. Fat-finger quantity cap (entry portion only).
	if openingQty > e.cfg.MaxOrderQuantity {
		return reject(CodeFatFingerQuantity,
			"opening quantity %d exceeds fat-finger cap %d", openingQty, e.cfg.MaxOrderQuantity), nil
	}

	// 7. Max capital per trade.
	if openingQty > 0 && orderValue.GreaterThan(maxCapital) {
		return reject(CodeMaxCapitalPerTrade,
			"order value %s exceeds max capital per trade %s", orderValue.StringFixed(4), maxCapital.StringFixed(4)), nil
	}

	// 8. Max open positions.
	if openingQty > 0 && netQty == 0 {
		var openCount int
		if err := tx.QueryRow(ctx, `
			SELECT COUNT(*) FROM positions
			WHERE account_id = $1::uuid AND trade_date = $2::date AND net_quantity <> 0
		`, req.AccountID.String(), tradeDate).Scan(&openCount); err != nil {
			return Decision{}, fmt.Errorf("rms: count open positions: %w", err)
		}
		if openCount >= maxOpenPositions {
			return reject(CodeMaxOpenPositions,
				"open positions %d already at limit %d", openCount, maxOpenPositions), nil
		}
	}

	// 9. Max daily loss (realized + unrealized MTM - charges) vs amount OR pct.
	if openingQty > 0 {
		breached, netPnL, loss, detail, err := e.dailyLossBreach(ctx, tx, req.AccountID, tradeDate,
			maxDailyAmount, maxDailyPct)
		if err != nil {
			return Decision{}, err
		}
		if breached {
			return reject(CodeDailyLossLimit,
				"daily loss limit breached: net_pnl %s loss %s (%s)",
				netPnL.StringFixed(4), loss.StringFixed(4), detail), nil
		}
	}

	// 10. Intraday cutoff: block new MIS entries at/after 15:10 IST.
	if openingQty > 0 && req.ProductType == broker.ProductMIS && !bypass {
		cutoff := time.Date(nowIST.Year(), nowIST.Month(), nowIST.Day(),
			e.cfg.MISEntryCutoffMinutes/60, e.cfg.MISEntryCutoffMinutes%60, 0, 0, istZone)
		if !nowIST.Before(cutoff) {
			return reject(CodeMISEntryCutoff,
				"new MIS entries blocked after %s IST", cutoff.Format("15:04")), nil
		}
	}

	// 11. Freeze-quantity auto-slicing for derivatives (NFO/MCX etc).
	children := []int64{req.Quantity}
	sliced := false
	if freezeQty > 0 && req.Quantity > freezeQty {
		chunk := freezeQty
		if chunk%lotSize != 0 {
			chunk = (chunk / lotSize) * lotSize
		}
		if chunk >= lotSize {
			children = nil
			remaining := req.Quantity
			for remaining > 0 {
				take := minInt64(remaining, chunk)
				children = append(children, take)
				remaining -= take
			}
			sliced = len(children) > 1
		}
	}

	return Decision{
		Approved:        true,
		Code:            CodeApproved,
		OrderValue:      orderValue,
		EffectivePrice:  effectivePrice,
		ChildQuantities: children,
		Sliced:          sliced,
		FreezeQuantity:  freezeQty,
		ClosingQuantity: closingQty,
		OpeningQuantity: openingQty,
	}, nil
}

func (e *Engine) dailyLossBreach(ctx context.Context, tx pgx.Tx, accountID uuid.UUID, tradeDate string,
	maxAmount, maxPct decimal.Decimal) (bool, decimal.Decimal, decimal.Decimal, string, error) {
	var (
		dayStartEquity       decimal.Decimal
		realized, unrealized decimal.Decimal
		charges              decimal.Decimal
	)
	err := tx.QueryRow(ctx, `
		SELECT day_start_equity::text, realized_pnl::text, unrealized_pnl::text, charges_paid::text
		FROM account_daily_stats
		WHERE account_id = $1::uuid AND trade_date = $2::date
	`, accountID.String(), tradeDate).Scan(newString(&dayStartEquity), newString(&realized),
		newString(&unrealized), newString(&charges))
	if err == nil {
		// use scanned scalars
	} else if errors.Is(err, pgx.ErrNoRows) {
		// Derive from positions + fills for the IST day and starting equity.
		var realizedText, unrealizedText string
		if err := tx.QueryRow(ctx, `
			SELECT COALESCE(SUM(realized_pnl), 0)::text, COALESCE(SUM(unrealized_pnl), 0)::text
			FROM positions WHERE account_id = $1::uuid AND trade_date = $2::date
		`, accountID.String(), tradeDate).Scan(&realizedText, &unrealizedText); err != nil {
			return false, decimal.Zero, decimal.Zero, "", fmt.Errorf("rms: aggregate positions: %w", err)
		}
		realized, _ = decimal.NewFromString(realizedText)
		unrealized, _ = decimal.NewFromString(unrealizedText)
		parsedDate, parseErr := time.ParseInLocation("2006-01-02", tradeDate, istZone)
		if parseErr != nil {
			return false, decimal.Zero, decimal.Zero, "", fmt.Errorf("rms: parse trade date: %w", parseErr)
		}
		start := parsedDate
		end := parsedDate.AddDate(0, 0, 1)
		var chargesText string
		if err := tx.QueryRow(ctx, `
			SELECT COALESCE(SUM(total_charges), 0)::text FROM fills
			WHERE account_id = $1::uuid AND filled_at >= $2 AND filled_at < $3
		`, accountID.String(), start, end).Scan(&chargesText); err != nil {
			return false, decimal.Zero, decimal.Zero, "", fmt.Errorf("rms: sum day charges: %w", err)
		}
		charges, _ = decimal.NewFromString(chargesText)
		var equityText sql.NullString
		if err := tx.QueryRow(ctx, `
			SELECT day_start_equity::text FROM paper_accounts WHERE account_id = $1::uuid
		`, accountID.String()).Scan(&equityText); err == nil && equityText.Valid {
			dayStartEquity, _ = decimal.NewFromString(equityText.String)
		} else {
			var implied sql.NullString
			if qErr := tx.QueryRow(ctx, `
				SELECT (max_daily_loss_amount * 100 / max_daily_loss_pct)::numeric(18,4)::text
				FROM risk_settings WHERE account_id = $1::uuid
			`, accountID.String()).Scan(&implied); qErr == nil && implied.Valid {
				dayStartEquity, _ = decimal.NewFromString(implied.String)
			}
		}
	} else {
		return false, decimal.Zero, decimal.Zero, "", fmt.Errorf("rms: load daily stats: %w", err)
	}
	netPnL := realized.Add(unrealized).Sub(charges).Round(4)
	if !netPnL.IsNegative() {
		return false, netPnL, decimal.Zero, "", nil
	}
	loss := netPnL.Neg()
	pctLimit := dayStartEquity.Mul(maxPct).Div(decimal.NewFromInt(100))
	amountBreach := loss.GreaterThan(maxAmount)
	pctBreach := loss.GreaterThan(pctLimit)
	detail := fmt.Sprintf("amount_limit=%s pct_limit=%s equity=%s",
		maxAmount.StringFixed(4), pctLimit.Round(4).StringFixed(4), dayStartEquity.StringFixed(4))
	return amountBreach || pctBreach, netPnL, loss, detail, nil
}

// decimalScanner adapts text scanning directly into decimal.Decimal.
type decimalScanner struct{ dest *decimal.Decimal }

func newString(dest *decimal.Decimal) *decimalScanner { return &decimalScanner{dest: dest} }

func (s *decimalScanner) Scan(src any) error {
	var text string
	switch v := src.(type) {
	case string:
		text = v
	case []byte:
		text = string(v)
	case nil:
		*s.dest = decimal.Zero
		return nil
	default:
		text = fmt.Sprint(v)
	}
	d, err := decimal.NewFromString(strings.TrimSpace(text))
	if err != nil {
		return err
	}
	*s.dest = d
	return nil
}

func validateShape(req Request) error {
	switch req.Side {
	case broker.SideBuy, broker.SideSell:
	default:
		return fmt.Errorf("invalid side %q", req.Side)
	}
	switch req.ProductType {
	case broker.ProductMIS, broker.ProductNRML, broker.ProductCNC:
	default:
		return fmt.Errorf("invalid product type %q", req.ProductType)
	}
	if req.Quantity <= 0 {
		return fmt.Errorf("quantity must be positive")
	}
	switch req.OrderType {
	case broker.OrderTypeMarket, broker.OrderTypeSLM:
		if req.Price != nil {
			return fmt.Errorf("%s must not carry price", req.OrderType)
		}
	case broker.OrderTypeLimit, broker.OrderTypeSL:
		if req.Price == nil {
			return fmt.Errorf("%s requires price", req.OrderType)
		}
	default:
		return fmt.Errorf("invalid order type %q", req.OrderType)
	}
	switch req.OrderType {
	case broker.OrderTypeSL, broker.OrderTypeSLM:
		if req.TriggerPrice == nil {
			return fmt.Errorf("%s requires trigger_price", req.OrderType)
		}
	case broker.OrderTypeMarket, broker.OrderTypeLimit:
		if req.TriggerPrice != nil {
			return fmt.Errorf("%s must not carry trigger_price", req.OrderType)
		}
	}
	if req.ProtectionPrice != nil && req.OrderType != broker.OrderTypeMarket && req.OrderType != broker.OrderTypeSLM {
		return fmt.Errorf("protection_price only applies to MARKET/SL-M")
	}
	return nil
}

func effectiveOrderPrice(req Request) decimal.Decimal {
	switch req.OrderType {
	case broker.OrderTypeLimit, broker.OrderTypeSL:
		if req.Price != nil {
			return *req.Price
		}
	case broker.OrderTypeMarket:
		if req.ProtectionPrice != nil {
			return *req.ProtectionPrice
		}
		return req.LTP
	case broker.OrderTypeSLM:
		if req.ProtectionPrice != nil {
			return *req.ProtectionPrice
		}
		if req.LTP.IsPositive() {
			return req.LTP
		}
		if req.TriggerPrice != nil {
			return *req.TriggerPrice
		}
	}
	return decimal.Zero
}

func minInt64(a, b int64) int64 {
	if a < b {
		return a
	}
	return b
}
