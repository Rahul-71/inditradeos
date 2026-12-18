package broker

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/shopspring/decimal"

	"inditradeos/oms-go/internal/accounting"
	"inditradeos/oms-go/internal/instruments"
)

// PaperBroker is the in-process broker adapter for PAPER accounts. It stores
// orders, fills and the immutable double-entry paper ledger in PostgreSQL.
// Every fill is evaluated and settled inside one transaction.
type PaperBroker struct {
	pool       *pgxpool.Pool
	fees       FeeSchedule
	now        func() time.Time
	newID      func() uuid.UUID
	accounting *accounting.Processor
}

type PaperOption func(*PaperBroker)

func WithFeeSchedule(schedule FeeSchedule) PaperOption {
	return func(p *PaperBroker) { p.fees = schedule }
}

func WithClock(clock func() time.Time) PaperOption {
	return func(p *PaperBroker) {
		if clock != nil {
			p.now = clock
		}
	}
}

func WithIDGenerator(gen func() uuid.UUID) PaperOption {
	return func(p *PaperBroker) {
		if gen != nil {
			p.newID = gen
		}
	}
}

func NewPaperBroker(pool *pgxpool.Pool, opts ...PaperOption) (*PaperBroker, error) {
	if pool == nil {
		return nil, fmt.Errorf("%w: nil pool", ErrInvalidOrder)
	}
	p := &PaperBroker{
		pool:       pool,
		fees:       DefaultIndianFeeSchedule(),
		now:        time.Now,
		newID:      uuid.New,
		accounting: accounting.NewProcessor(pool),
	}
	for _, opt := range opts {
		opt(p)
	}
	return p, nil
}

func (p *PaperBroker) Broker() Broker { return BrokerPaper }

var _ Adapter = (*PaperBroker)(nil)

func (p *PaperBroker) clock() time.Time { return p.now().UTC() }

func (p *PaperBroker) PlaceOrder(ctx context.Context, req PlaceOrderRequest) (Order, error) {
	if err := normalizeAndValidatePlaceRequest(&req); err != nil {
		return Order{}, err
	}

	tx, err := p.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return Order{}, fmt.Errorf("paper: begin place order: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var accountUserID, mode, executionBroker string
	var active bool
	err = tx.QueryRow(ctx, `
		SELECT user_id::text, mode::text, execution_broker::text, is_active
		FROM trading_accounts WHERE id = $1::uuid
	`, req.AccountID.String()).Scan(&accountUserID, &mode, &executionBroker, &active)
	if errors.Is(err, pgx.ErrNoRows) {
		return Order{}, ErrAccountNotFound
	}
	if err != nil {
		return Order{}, fmt.Errorf("paper: load account: %w", err)
	}
	if accountUserID != req.UserID.String() || mode != "PAPER" || executionBroker != "PAPER" || !active {
		return Order{}, ErrNotPaperAccount
	}

	var exchange, instType, tickText string
	var lotSize int64
	var instrumentActive bool
	err = tx.QueryRow(ctx, `
		SELECT exchange::text, instrument_type::text, lot_size, tick_size::text, is_active
		FROM instruments WHERE id = $1
	`, req.InstrumentID).Scan(&exchange, &instType, &lotSize, &tickText, &instrumentActive)
	if errors.Is(err, pgx.ErrNoRows) {
		return Order{}, ErrInstrumentNotFound
	}
	if err != nil {
		return Order{}, fmt.Errorf("paper: load instrument: %w", err)
	}
	if !instrumentActive {
		return Order{}, ErrInstrumentInactive
	}
	tick, err := decimal.NewFromString(tickText)
	if err != nil {
		return Order{}, fmt.Errorf("paper: parse tick size: %w", err)
	}
	if req.Quantity%lotSize != 0 {
		return Order{}, fmt.Errorf("%w: quantity %d is not a multiple of lot size %d", ErrInvalidOrder, req.Quantity, lotSize)
	}
	if err := validatePrices(req.Price, req.TriggerPrice, req.ProtectionPrice, tick); err != nil {
		return Order{}, err
	}

	orderID := p.newID()
	if orderID == uuid.Nil {
		return Order{}, fmt.Errorf("%w: generated nil order id", ErrInvalidOrder)
	}
	brokerOrderID := "PAPER-" + orderID.String()
	now := p.clock()
	_, err = tx.Exec(ctx, `
		INSERT INTO orders (
			id, user_id, account_id, trading_mode, execution_broker, instrument_id,
			strategy_id, forward_test_id, signal_id, client_order_id, broker_order_id,
			side, order_type, product_type, validity, quantity,
			price, trigger_price, protection_price, status, source, acked_at
		) VALUES (
			$1::uuid, $2::uuid, $3::uuid, 'PAPER', 'PAPER', $4,
			$5::uuid, $6::uuid, $7::uuid, $8, $9,
			$10::order_side, $11::order_type, $12::product_type, $13::order_validity, $14,
			$15::numeric, $16::numeric, $17::numeric, 'OPEN', $18::order_source, $19
		)
	`,
		orderID.String(), req.UserID.String(), req.AccountID.String(), req.InstrumentID,
		nullableUUID(req.StrategyID), nullableUUID(req.ForwardTestID), nullableUUID(req.SignalID),
		req.ClientOrderID, brokerOrderID,
		string(req.Side), string(req.OrderType), string(req.ProductType), string(req.Validity), req.Quantity,
		nullableDecimal(req.Price), nullableDecimal(req.TriggerPrice), nullableDecimal(req.ProtectionPrice),
		string(req.Source), now,
	)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "orders_client_order_uniq" {
			return Order{}, fmt.Errorf("%w: client_order_id %q already used", ErrDuplicateOrder, req.ClientOrderID)
		}
		return Order{}, fmt.Errorf("paper: insert order: %w", err)
	}

	order, err := getOrderTx(ctx, tx, req.AccountID, orderID, false)
	if err != nil {
		return Order{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Order{}, fmt.Errorf("paper: commit place order: %w", err)
	}
	return order, nil
}

func (p *PaperBroker) ModifyOrder(ctx context.Context, req ModifyOrderRequest) (Order, error) {
	if req.AccountID == uuid.Nil || req.OrderID == uuid.Nil {
		return Order{}, fmt.Errorf("%w: account and order ids are required", ErrInvalidOrder)
	}
	tx, err := p.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return Order{}, fmt.Errorf("paper: begin modify order: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	order, err := getOrderTx(ctx, tx, req.AccountID, req.OrderID, true)
	if err != nil {
		return Order{}, err
	}
	if req.UserID == uuid.Nil || order.UserID != req.UserID {
		return Order{}, ErrOrderNotFound
	}
	if order.Status != StatusOpen && order.Status != StatusPartiallyFilled {
		return Order{}, ErrOrderNotOpen
	}

	var lotSize int64
	var tickText string
	var instrumentActive bool
	err = tx.QueryRow(ctx, `
		SELECT lot_size, tick_size::text, is_active FROM instruments WHERE id = $1
	`, order.InstrumentID).Scan(&lotSize, &tickText, &instrumentActive)
	if errors.Is(err, pgx.ErrNoRows) {
		return Order{}, ErrInstrumentNotFound
	}
	if err != nil {
		return Order{}, fmt.Errorf("paper: load instrument for modify: %w", err)
	}
	if !instrumentActive {
		return Order{}, ErrInstrumentInactive
	}
	tick, err := decimal.NewFromString(tickText)
	if err != nil {
		return Order{}, fmt.Errorf("paper: parse tick size: %w", err)
	}

	newPrice := order.Price
	if req.Price != nil {
		v := *req.Price
		newPrice = &v
	}
	newTrigger := order.TriggerPrice
	if req.TriggerPrice != nil {
		v := *req.TriggerPrice
		newTrigger = &v
	}
	newQty := order.Quantity
	if req.Quantity != nil {
		newQty = *req.Quantity
	}
	if newQty <= order.FilledQuantity {
		return Order{}, fmt.Errorf("%w: new quantity must exceed filled quantity", ErrInvalidOrder)
	}
	if newQty%lotSize != 0 {
		return Order{}, fmt.Errorf("%w: quantity %d is not a multiple of lot size %d", ErrInvalidOrder, newQty, lotSize)
	}

	shapeReq := PlaceOrderRequest{
		Side:            order.Side,
		OrderType:       order.OrderType,
		ProductType:     order.ProductType,
		Validity:        order.Validity,
		Quantity:        newQty,
		Price:           newPrice,
		TriggerPrice:    newTrigger,
		ProtectionPrice: order.ProtectionPrice,
	}
	if err := validateOrderShape(shapeReq); err != nil {
		return Order{}, err
	}
	if err := validatePrices(newPrice, newTrigger, order.ProtectionPrice, tick); err != nil {
		return Order{}, err
	}

	triggerChanged := (order.TriggerPrice == nil) != (newTrigger == nil)
	if order.TriggerPrice != nil && newTrigger != nil && !order.TriggerPrice.Equal(*newTrigger) {
		triggerChanged = true
	}
	_, err = tx.Exec(ctx, `
		UPDATE orders
		SET quantity = $2,
		    price = $3::numeric,
		    trigger_price = $4::numeric,
		    triggered_at = CASE WHEN $5 THEN NULL ELSE triggered_at END
		WHERE id = $1::uuid AND account_id = $6::uuid
	`, order.ID.String(), newQty, nullableDecimal(newPrice), nullableDecimal(newTrigger), triggerChanged, order.AccountID.String())
	if err != nil {
		return Order{}, fmt.Errorf("paper: update order: %w", err)
	}
	updated, err := getOrderTx(ctx, tx, order.AccountID, order.ID, false)
	if err != nil {
		return Order{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Order{}, fmt.Errorf("paper: commit modify order: %w", err)
	}
	return updated, nil
}

func (p *PaperBroker) CancelOrder(ctx context.Context, req CancelOrderRequest) (Order, error) {
	if req.AccountID == uuid.Nil || req.OrderID == uuid.Nil {
		return Order{}, fmt.Errorf("%w: account and order ids are required", ErrInvalidOrder)
	}
	tx, err := p.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return Order{}, fmt.Errorf("paper: begin cancel order: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	order, err := getOrderTx(ctx, tx, req.AccountID, req.OrderID, true)
	if err != nil {
		return Order{}, err
	}
	if req.UserID == uuid.Nil || order.UserID != req.UserID {
		return Order{}, ErrOrderNotFound
	}
	if order.Status != StatusOpen && order.Status != StatusPartiallyFilled {
		return Order{}, ErrOrderNotOpen
	}
	cancelled := order.Quantity - order.FilledQuantity
	_, err = tx.Exec(ctx, `
		UPDATE orders
		SET status = 'CANCELLED', cancelled_quantity = $2, completed_at = $3
		WHERE id = $1::uuid AND account_id = $4::uuid
	`, order.ID.String(), cancelled, p.clock(), order.AccountID.String())
	if err != nil {
		return Order{}, fmt.Errorf("paper: cancel order: %w", err)
	}
	updated, err := getOrderTx(ctx, tx, order.AccountID, order.ID, false)
	if err != nil {
		return Order{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Order{}, fmt.Errorf("paper: commit cancel order: %w", err)
	}
	return updated, nil
}

func (p *PaperBroker) GetOrder(ctx context.Context, accountID, orderID uuid.UUID) (Order, error) {
	if accountID == uuid.Nil || orderID == uuid.Nil {
		return Order{}, ErrOrderNotFound
	}
	order, err := getOrderQuery(ctx, p.pool, accountID, orderID)
	if err != nil {
		return Order{}, err
	}
	return order, nil
}

func (p *PaperBroker) GetFunds(ctx context.Context, accountID uuid.UUID) (Funds, error) {
	if accountID == uuid.Nil {
		return Funds{}, ErrAccountNotFound
	}
	var currency, cashText, blockedText, realizedText, chargesText string
	err := p.pool.QueryRow(ctx, `
		SELECT currency, cash_balance::text, blocked_margin::text,
		       realized_pnl::text, total_charges_paid::text
		FROM paper_accounts WHERE account_id = $1::uuid
	`, accountID.String()).Scan(&currency, &cashText, &blockedText, &realizedText, &chargesText)
	if errors.Is(err, pgx.ErrNoRows) {
		return Funds{}, ErrAccountNotFound
	}
	if err != nil {
		return Funds{}, fmt.Errorf("paper: load funds: %w", err)
	}
	cash, err := decimal.NewFromString(cashText)
	if err != nil {
		return Funds{}, fmt.Errorf("paper: parse cash balance: %w", err)
	}
	blocked, err := decimal.NewFromString(blockedText)
	if err != nil {
		return Funds{}, fmt.Errorf("paper: parse blocked margin: %w", err)
	}
	realized, err := decimal.NewFromString(realizedText)
	if err != nil {
		return Funds{}, fmt.Errorf("paper: parse realized pnl: %w", err)
	}
	charges, err := decimal.NewFromString(chargesText)
	if err != nil {
		return Funds{}, fmt.Errorf("paper: parse total charges: %w", err)
	}
	return Funds{
		AccountID:        accountID,
		Currency:         currency,
		CashBalance:      cash,
		BlockedMargin:    blocked,
		AvailableCash:    cash.Sub(blocked),
		RealizedPnL:      realized,
		TotalChargesPaid: charges,
	}, nil
}

func (p *PaperBroker) GetPositions(ctx context.Context, accountID uuid.UUID, tradeDate time.Time) ([]Position, error) {
	if accountID == uuid.Nil {
		return nil, ErrAccountNotFound
	}
	if tradeDate.IsZero() {
		tradeDate = p.now().In(istZone)
	}
	dateText := tradeDate.Format(instruments.DateLayout)
	rows, err := p.pool.Query(ctx, `
		SELECT instrument_id, product_type::text, trade_date::text, net_quantity,
		       avg_price::text, realized_pnl::text, unrealized_pnl::text,
		       last_price::text, margin_blocked::text
		FROM positions
		WHERE account_id = $1::uuid AND trade_date = $2::date
		ORDER BY instrument_id, product_type
	`, accountID.String(), dateText)
	if err != nil {
		return nil, fmt.Errorf("paper: query positions: %w", err)
	}
	defer rows.Close()

	var positions []Position
	for rows.Next() {
		var (
			pos                                      Position
			prod, tradeDateText                      string
			avgText, lastText                        sql.NullString
			realizedText, unrealizedText, marginText string
		)
		if err := rows.Scan(
			&pos.InstrumentID, &prod, &tradeDateText, &pos.NetQuantity,
			&avgText, &realizedText, &unrealizedText, &lastText, &marginText,
		); err != nil {
			return nil, fmt.Errorf("paper: scan position: %w", err)
		}
		pos.AccountID = accountID
		pos.ProductType = ProductType(prod)
		if t, err := time.Parse(instruments.DateLayout, tradeDateText); err == nil {
			pos.TradeDate = t
		}
		if pos.AvgPrice, err = parseNullDecimal(avgText); err != nil {
			return nil, fmt.Errorf("paper: parse avg price: %w", err)
		}
		if pos.LastPrice, err = parseNullDecimal(lastText); err != nil {
			return nil, fmt.Errorf("paper: parse last price: %w", err)
		}
		if pos.RealizedPnL, err = decimal.NewFromString(realizedText); err != nil {
			return nil, fmt.Errorf("paper: parse realized pnl: %w", err)
		}
		if pos.UnrealizedPnL, err = decimal.NewFromString(unrealizedText); err != nil {
			return nil, fmt.Errorf("paper: parse unrealized pnl: %w", err)
		}
		if pos.MarginBlocked, err = decimal.NewFromString(marginText); err != nil {
			return nil, fmt.Errorf("paper: parse margin blocked: %w", err)
		}
		positions = append(positions, pos)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("paper: iterate positions: %w", err)
	}
	return positions, nil
}

// ProcessQuote matches every open PAPER order for the quote's instrument
// against LastPrice. Matching, fill insertion, ledger posting, wallet update
// and order transition happen in one database transaction per quote. Orders
// locked by a concurrent quote are skipped.
func (p *PaperBroker) ProcessQuote(ctx context.Context, quote Quote) ([]MatchResult, error) {
	if quote.InstrumentID <= 0 || !quote.LastPrice.IsPositive() {
		return nil, ErrNoQuote
	}
	now := p.clock()
	quoteTime := quote.At.UTC()
	if quote.At.IsZero() {
		quoteTime = now
	}

	tx, err := p.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return nil, fmt.Errorf("paper: begin quote processing: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	rows, err := tx.Query(ctx, `
		SELECT o.id::text, o.account_id::text, o.user_id::text, o.instrument_id,
		       COALESCE(o.broker_order_id, ''), o.client_order_id,
		       o.side::text, o.order_type::text, o.product_type::text, o.validity::text,
		       o.quantity, o.filled_quantity, o.cancelled_quantity,
		       o.price::text, o.trigger_price::text, o.protection_price::text,
		       o.average_fill_price::text, o.status::text, COALESCE(o.reject_reason, ''),
		       o.triggered_at, o.acked_at, o.completed_at, o.created_at, o.updated_at,
		       i.exchange::text, i.instrument_type::text, i.tick_size::text,
		       COALESCE(rs.paper_slippage_bps, 5.0000)::text
		FROM orders o
		JOIN instruments i ON i.id = o.instrument_id
		LEFT JOIN risk_settings rs ON rs.account_id = o.account_id
		WHERE o.instrument_id = $1
		  AND o.execution_broker = 'PAPER'
		  AND o.status IN ('OPEN', 'PARTIALLY_FILLED')
		ORDER BY o.created_at, o.id
		FOR UPDATE OF o SKIP LOCKED
	`, quote.InstrumentID)
	if err != nil {
		return nil, fmt.Errorf("paper: load open orders: %w", err)
	}

	type pendingOrder struct {
		order       Order
		exchange    instruments.Exchange
		instType    instruments.InstrumentType
		tickSize    decimal.Decimal
		slippageBps decimal.Decimal
	}
	var pending []pendingOrder
	for rows.Next() {
		var (
			item                                             pendingOrder
			idText, accountText, userText                    string
			sideText, typeText, productText, validityText    string
			statusText, exchangeText, instTypeText, tickText string
			slippageText                                     string
			price, trigger, protection, avg                  sql.NullString
			triggered, acked, completed                      sql.NullTime
		)
		err := rows.Scan(
			&idText, &accountText, &userText, &item.order.InstrumentID,
			&item.order.BrokerOrderID, &item.order.ClientOrderID,
			&sideText, &typeText, &productText, &validityText,
			&item.order.Quantity, &item.order.FilledQuantity, &item.order.CancelledQuantity,
			&price, &trigger, &protection, &avg, &statusText, &item.order.RejectReason,
			&triggered, &acked, &completed, &item.order.CreatedAt, &item.order.UpdatedAt,
			&exchangeText, &instTypeText, &tickText, &slippageText,
		)
		if err != nil {
			rows.Close()
			return nil, fmt.Errorf("paper: scan open order: %w", err)
		}
		if item.order.ID, err = parseUUID("order id", idText); err != nil {
			rows.Close()
			return nil, err
		}
		if item.order.AccountID, err = parseUUID("account id", accountText); err != nil {
			rows.Close()
			return nil, err
		}
		if item.order.UserID, err = parseUUID("user id", userText); err != nil {
			rows.Close()
			return nil, err
		}
		item.order.Side = Side(sideText)
		item.order.OrderType = OrderType(typeText)
		item.order.ProductType = ProductType(productText)
		item.order.Validity = Validity(validityText)
		item.order.Status = OrderStatus(statusText)
		if item.order.Price, err = parseNullDecimal(price); err != nil {
			rows.Close()
			return nil, err
		}
		if item.order.TriggerPrice, err = parseNullDecimal(trigger); err != nil {
			rows.Close()
			return nil, err
		}
		if item.order.ProtectionPrice, err = parseNullDecimal(protection); err != nil {
			rows.Close()
			return nil, err
		}
		if item.order.AverageFillPrice, err = parseNullDecimal(avg); err != nil {
			rows.Close()
			return nil, err
		}
		if triggered.Valid {
			t := triggered.Time
			item.order.TriggeredAt = &t
		}
		if acked.Valid {
			t := acked.Time
			item.order.AckedAt = &t
		}
		if completed.Valid {
			t := completed.Time
			item.order.CompletedAt = &t
		}
		item.exchange = instruments.Exchange(exchangeText)
		item.instType = instruments.InstrumentType(instTypeText)
		if item.tickSize, err = decimal.NewFromString(tickText); err != nil {
			rows.Close()
			return nil, fmt.Errorf("paper: parse tick size: %w", err)
		}
		if item.slippageBps, err = decimal.NewFromString(slippageText); err != nil {
			rows.Close()
			return nil, fmt.Errorf("paper: parse paper slippage: %w", err)
		}
		pending = append(pending, item)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, fmt.Errorf("paper: iterate open orders: %w", err)
	}
	rows.Close()

	var results []MatchResult
	for i := range pending {
		item := pending[i]
		order := item.order

		decision, err := EvaluateOrder(MatchInput{
			Side:            order.Side,
			OrderType:       order.OrderType,
			Price:           order.Price,
			TriggerPrice:    order.TriggerPrice,
			ProtectionPrice: order.ProtectionPrice,
			Triggered:       order.TriggeredAt != nil,
			Quote:           quote.LastPrice,
			TickSize:        item.tickSize,
			SlippageBps:     item.slippageBps,
		})
		if err != nil {
			return nil, fmt.Errorf("paper: match order %s: %w", order.ID, err)
		}
		newlyTriggered := decision.Triggered && order.TriggeredAt == nil

		if !decision.Filled {
			if newlyTriggered {
				if _, err := tx.Exec(ctx, `
					UPDATE orders SET triggered_at = $3
					WHERE id = $1::uuid AND account_id = $2::uuid
				`, order.ID.String(), order.AccountID.String(), now); err != nil {
					return nil, fmt.Errorf("paper: persist stop trigger: %w", err)
				}
				results = append(results, MatchResult{
					OrderID: order.ID, AccountID: order.AccountID,
					Status: order.Status, Triggered: true,
				})
			}
			continue
		}

		remaining := order.Quantity - order.FilledQuantity
		if remaining <= 0 {
			continue
		}
		charges, err := p.fees.Calculate(
			item.exchange, item.instType, order.ProductType, order.Side, decision.Price, remaining,
		)
		if err != nil {
			return nil, fmt.Errorf("paper: calculate charges for order %s: %w", order.ID, err)
		}
		fillID := p.newID()
		if fillID == uuid.Nil {
			return nil, fmt.Errorf("%w: generated nil fill id", ErrInvalidOrder)
		}
		brokerFillID := "PAPER-FILL-" + fillID.String()
		outcome, applyErr := p.accounting.ApplyFill(ctx, tx, accounting.FillRequest{
			OrderID:      order.ID,
			AccountID:    order.AccountID,
			InstrumentID: order.InstrumentID,
			BrokerFillID: brokerFillID,
			Side:         accounting.Side(order.Side),
			Quantity:     remaining,
			Price:        decision.Price,
			Charges: accounting.Charges{
				Brokerage:    charges.Brokerage,
				STTCTT:       charges.STTCTT,
				ExchangeTxn:  charges.ExchangeTxn,
				SEBIFee:      charges.SEBIFee,
				GST:          charges.GST,
				StampDuty:    charges.StampDuty,
				TotalCharges: charges.TotalCharges,
			},
			FilledAt: quoteTime,
		})
		if errors.Is(applyErr, accounting.ErrInsufficientFunds) {
			rejectReason := "insufficient paper wallet funds"
			var triggerValue any
			if newlyTriggered {
				triggerValue = now
			}
			if _, err := tx.Exec(ctx, `
				UPDATE orders
				SET status = 'REJECTED', reject_reason = $3, completed_at = $4,
				    triggered_at = COALESCE($5, triggered_at)
				WHERE id = $1::uuid AND account_id = $2::uuid
			`, order.ID.String(), order.AccountID.String(), rejectReason, now, triggerValue); err != nil {
				return nil, fmt.Errorf("paper: reject unfunded order: %w", err)
			}
			results = append(results, MatchResult{
				OrderID: order.ID, AccountID: order.AccountID,
				Status: StatusRejected, Triggered: decision.Triggered, Reason: rejectReason,
			})
			continue
		}
		if applyErr != nil {
			return nil, fmt.Errorf("paper: apply fill: %w", applyErr)
		}
		fillID = outcome.FillID
		gross := outcome.GrossValue
		netCashFlow := outcome.NetCashFlow

		newFilled := order.FilledQuantity + remaining
		avgPrice := decision.Price
		if order.FilledQuantity > 0 {
			var priorNotionalText string
			if err := tx.QueryRow(ctx, `
				SELECT COALESCE(SUM(price * quantity), 0)::text
				FROM fills WHERE order_id = $1::uuid
			`, order.ID.String()).Scan(&priorNotionalText); err != nil {
				return nil, fmt.Errorf("paper: sum prior fills: %w", err)
			}
			priorNotional, err := decimal.NewFromString(priorNotionalText)
			if err != nil {
				return nil, fmt.Errorf("paper: parse prior notional: %w", err)
			}
			avgPrice = priorNotional.Add(decision.Price.Mul(decimal.NewFromInt(remaining))).
				Div(decimal.NewFromInt(newFilled)).Round(4)
		}
		var triggerValue any
		if newlyTriggered {
			triggerValue = now
		}
		if _, err := tx.Exec(ctx, `
			UPDATE orders
			SET status = 'FILLED', filled_quantity = $2, average_fill_price = $3::numeric,
			    completed_at = $4, triggered_at = COALESCE($5, triggered_at)
			WHERE id = $1::uuid AND account_id = $6::uuid
		`, order.ID.String(), newFilled, avgPrice.StringFixed(4), now,
			triggerValue, order.AccountID.String()); err != nil {
			return nil, fmt.Errorf("paper: mark order filled: %w", err)
		}

		results = append(results, MatchResult{
			OrderID: order.ID, AccountID: order.AccountID, Status: StatusFilled,
			Triggered: decision.Triggered,
			Fill: &FillResult{
				FillID: fillID, OrderID: order.ID, AccountID: order.AccountID,
				InstrumentID: order.InstrumentID, Side: order.Side, Quantity: remaining,
				Price: decision.Price, GrossValue: gross, Charges: charges,
				NetCashFlow: netCashFlow, FilledAt: quoteTime,
			},
		})
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("paper: commit quote processing: %w", err)
	}
	return results, nil
}

// istZone is India Standard Time, fixed at UTC+05:30 (no DST).
var istZone = time.FixedZone("IST", 5*60*60+30*60)

// --- request validation ---

func normalizeAndValidatePlaceRequest(req *PlaceOrderRequest) error {
	if req.UserID == uuid.Nil || req.AccountID == uuid.Nil {
		return fmt.Errorf("%w: user and account ids are required", ErrInvalidOrder)
	}
	if req.InstrumentID <= 0 {
		return fmt.Errorf("%w: instrument id must be positive", ErrInvalidOrder)
	}
	req.ClientOrderID = strings.TrimSpace(req.ClientOrderID)
	if n := utf8.RuneCountInString(req.ClientOrderID); n < 1 || n > 80 {
		return fmt.Errorf("%w: client_order_id must be 1-80 characters", ErrInvalidOrder)
	}
	if req.Validity == "" {
		req.Validity = ValidityDAY
	}
	if req.Source == "" {
		req.Source = SourceTerminal
	}
	if req.Quantity <= 0 {
		return fmt.Errorf("%w: quantity must be positive", ErrInvalidOrder)
	}
	for name, id := range map[string]*uuid.UUID{
		"strategy_id": req.StrategyID, "forward_test_id": req.ForwardTestID, "signal_id": req.SignalID,
	} {
		if id != nil && *id == uuid.Nil {
			return fmt.Errorf("%w: %s must not be nil UUID", ErrInvalidOrder, name)
		}
	}
	switch req.Source {
	case SourceTerminal, SourceWebhook, SourceStrategy, SourceForwardTest,
		SourceSquareOff, SourceKillSwitch, SourceSystem:
	default:
		return fmt.Errorf("%w: invalid order source %q", ErrInvalidOrder, req.Source)
	}
	return validateOrderShape(*req)
}

func validateOrderShape(req PlaceOrderRequest) error {
	switch req.Side {
	case SideBuy, SideSell:
	default:
		return fmt.Errorf("%w: invalid side %q", ErrInvalidOrder, req.Side)
	}
	switch req.ProductType {
	case ProductMIS, ProductNRML, ProductCNC:
	default:
		return fmt.Errorf("%w: invalid product type %q", ErrInvalidOrder, req.ProductType)
	}
	switch req.Validity {
	case ValidityDAY, ValidityIOC:
	default:
		return fmt.Errorf("%w: invalid validity %q", ErrInvalidOrder, req.Validity)
	}
	if req.Quantity <= 0 {
		return fmt.Errorf("%w: quantity must be positive", ErrInvalidOrder)
	}

	positive := func(name string, v *decimal.Decimal) error {
		if v == nil {
			return nil
		}
		if !v.IsPositive() {
			return fmt.Errorf("%w: %s must be positive", ErrInvalidOrder, name)
		}
		return nil
	}
	if err := positive("price", req.Price); err != nil {
		return err
	}
	if err := positive("trigger_price", req.TriggerPrice); err != nil {
		return err
	}
	if err := positive("protection_price", req.ProtectionPrice); err != nil {
		return err
	}

	switch req.OrderType {
	case OrderTypeMarket, OrderTypeSLM:
		if req.Price != nil {
			return fmt.Errorf("%w: %s must not carry price", ErrInvalidOrder, req.OrderType)
		}
	case OrderTypeLimit, OrderTypeSL:
		if req.Price == nil {
			return fmt.Errorf("%w: %s requires price", ErrInvalidOrder, req.OrderType)
		}
	default:
		return fmt.Errorf("%w: invalid order type %q", ErrInvalidOrder, req.OrderType)
	}

	switch req.OrderType {
	case OrderTypeSL, OrderTypeSLM:
		if req.TriggerPrice == nil {
			return fmt.Errorf("%w: %s requires trigger_price", ErrInvalidOrder, req.OrderType)
		}
	case OrderTypeMarket, OrderTypeLimit:
		if req.TriggerPrice != nil {
			return fmt.Errorf("%w: %s must not carry trigger_price", ErrInvalidOrder, req.OrderType)
		}
	}

	if req.ProtectionPrice != nil && req.OrderType != OrderTypeMarket && req.OrderType != OrderTypeSLM {
		return fmt.Errorf("%w: protection_price only applies to MARKET/SL-M", ErrInvalidOrder)
	}
	return nil
}

func validatePrices(price, trigger, protection *decimal.Decimal, tick decimal.Decimal) error {
	for name, v := range map[string]*decimal.Decimal{
		"price": price, "trigger_price": trigger, "protection_price": protection,
	} {
		if v == nil {
			continue
		}
		if !isTickAligned(*v, tick) {
			return fmt.Errorf("%w: %s %s is not a multiple of tick size %s", ErrInvalidOrder, name, v.String(), tick.String())
		}
	}
	return nil
}

// --- order persistence helpers ---

const orderSelectColumns = `
	SELECT id::text, user_id::text, account_id::text, COALESCE(broker_order_id, ''),
	       instrument_id, client_order_id, side::text, order_type::text,
	       product_type::text, validity::text, quantity, filled_quantity,
	       cancelled_quantity, price::text, trigger_price::text,
	       protection_price::text, average_fill_price::text, status::text,
	       COALESCE(reject_reason, ''), triggered_at, acked_at, completed_at,
	       created_at, updated_at
	FROM orders
`

type queryRower interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func getOrderQuery(ctx context.Context, q queryRower, accountID, orderID uuid.UUID) (Order, error) {
	row := q.QueryRow(ctx, orderSelectColumns+`
		WHERE id = $1::uuid AND account_id = $2::uuid
	`, orderID.String(), accountID.String())
	order, err := scanOrder(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return Order{}, ErrOrderNotFound
	}
	if err != nil {
		return Order{}, fmt.Errorf("paper: load order: %w", err)
	}
	return order, nil
}

func getOrderTx(ctx context.Context, tx pgx.Tx, accountID, orderID uuid.UUID, forUpdate bool) (Order, error) {
	query := orderSelectColumns + ` WHERE id = $1::uuid AND account_id = $2::uuid`
	if forUpdate {
		query += ` FOR UPDATE`
	}
	order, err := scanOrder(tx.QueryRow(ctx, query, orderID.String(), accountID.String()))
	if errors.Is(err, pgx.ErrNoRows) {
		return Order{}, ErrOrderNotFound
	}
	if err != nil {
		return Order{}, fmt.Errorf("paper: load order: %w", err)
	}
	return order, nil
}

func scanOrder(row pgx.Row) (Order, error) {
	var (
		order                                    Order
		id, userID, accountID                    string
		price, trigger, protection, avg          sql.NullString
		side, orderType, product, validity, stat string
		triggered, acked, completed              sql.NullTime
	)
	err := row.Scan(
		&id, &userID, &accountID, &order.BrokerOrderID,
		&order.InstrumentID, &order.ClientOrderID, &side, &orderType,
		&product, &validity, &order.Quantity, &order.FilledQuantity,
		&order.CancelledQuantity, &price, &trigger,
		&protection, &avg, &stat,
		&order.RejectReason, &triggered, &acked, &completed,
		&order.CreatedAt, &order.UpdatedAt,
	)
	if err != nil {
		return Order{}, err
	}
	if order.ID, err = parseUUID("order id", id); err != nil {
		return Order{}, err
	}
	if order.UserID, err = parseUUID("user id", userID); err != nil {
		return Order{}, err
	}
	if order.AccountID, err = parseUUID("account id", accountID); err != nil {
		return Order{}, err
	}
	order.Side = Side(side)
	order.OrderType = OrderType(orderType)
	order.ProductType = ProductType(product)
	order.Validity = Validity(validity)
	order.Status = OrderStatus(stat)
	if order.Price, err = parseNullDecimal(price); err != nil {
		return Order{}, err
	}
	if order.TriggerPrice, err = parseNullDecimal(trigger); err != nil {
		return Order{}, err
	}
	if order.ProtectionPrice, err = parseNullDecimal(protection); err != nil {
		return Order{}, err
	}
	if order.AverageFillPrice, err = parseNullDecimal(avg); err != nil {
		return Order{}, err
	}
	if triggered.Valid {
		t := triggered.Time
		order.TriggeredAt = &t
	}
	if acked.Valid {
		t := acked.Time
		order.AckedAt = &t
	}
	if completed.Valid {
		t := completed.Time
		order.CompletedAt = &t
	}
	return order, nil
}

func parseUUID(field, raw string) (uuid.UUID, error) {
	id, err := uuid.Parse(raw)
	if err != nil {
		return uuid.Nil, fmt.Errorf("paper: parse %s: %w", field, err)
	}
	return id, nil
}

func nullableUUID(id *uuid.UUID) any {
	if id == nil {
		return nil
	}
	return id.String()
}

func nullableDecimal(v *decimal.Decimal) any {
	if v == nil {
		return nil
	}
	return v.StringFixed(4)
}

func parseNullDecimal(v sql.NullString) (*decimal.Decimal, error) {
	if !v.Valid {
		return nil, nil
	}
	d, err := decimal.NewFromString(v.String)
	if err != nil {
		return nil, fmt.Errorf("paper: parse decimal %q: %w", v.String, err)
	}
	return &d, nil
}
