// Package execution is the broker-neutral order entry point used by the
// terminal, TradingView webhooks and strategy engines. It runs Pre-Trade RMS
// atomically before dispatching to a broker adapter, splits freeze-quantity
// orders into child orders and emits the audit lifecycle events.
package execution

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/shopspring/decimal"

	"inditradeos/oms-go/internal/accounting"
	"inditradeos/oms-go/internal/audit"
	"inditradeos/oms-go/internal/broker"
	"inditradeos/oms-go/internal/rms"
)

// PlaceRequest is one order intent.
type PlaceRequest struct {
	UserID          uuid.UUID
	AccountID       uuid.UUID
	InstrumentID    int64
	ClientOrderID   string
	Side            broker.Side
	OrderType       broker.OrderType
	ProductType     broker.ProductType
	Validity        broker.Validity
	Quantity        int64
	Price           *decimal.Decimal
	TriggerPrice    *decimal.Decimal
	ProtectionPrice *decimal.Decimal
	StrategyID      *uuid.UUID
	ForwardTestID   *uuid.UUID
	SignalID        *uuid.UUID
	Source          broker.OrderSource
	LTP             decimal.Decimal
	CorrelationID   uuid.UUID
	Now             time.Time
}

// PlaceResult reports the outcome of Place. Orders contains the successfully
// placed orders; Rejected is true when RMS rejected the intent and no adapter
// was called.
type PlaceResult struct {
	Orders       []broker.Order
	RMS          rms.Decision
	Rejected     bool
	RejectReason string
	Correlation  uuid.UUID
	Errors       []error
}

// Service coordinates RMS, broker adapters and audit.
type Service struct {
	pool       *pgxpool.Pool
	adapters   map[broker.Broker]broker.Adapter
	rms        *rms.Engine
	auditor    *audit.Writer
	accounting *accounting.Processor
	now        func() time.Time
	idGen      func() uuid.UUID
	logger     *slog.Logger
}

// Option customises Service.
type Option func(*Service)

func WithClock(clock func() time.Time) Option {
	return func(s *Service) {
		if clock != nil {
			s.now = clock
		}
	}
}

func WithIDGenerator(gen func() uuid.UUID) Option {
	return func(s *Service) {
		if gen != nil {
			s.idGen = gen
		}
	}
}

func WithLogger(logger *slog.Logger) Option {
	return func(s *Service) {
		if logger != nil {
			s.logger = logger
		}
	}
}

func NewService(pool *pgxpool.Pool, adapters map[broker.Broker]broker.Adapter, engine *rms.Engine,
	auditor *audit.Writer, opts ...Option) *Service {
	adapterCopy := make(map[broker.Broker]broker.Adapter, len(adapters))
	for k, v := range adapters {
		adapterCopy[k] = v
	}
	s := &Service{
		pool:       pool,
		adapters:   adapterCopy,
		rms:        engine,
		auditor:    auditor,
		accounting: accounting.NewProcessor(pool),
		now:        time.Now,
		idGen:      uuid.New,
		logger:     slog.Default(),
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

func (s *Service) record(ctx context.Context, q audit.DBTX, ev audit.Event) {
	if s == nil || s.auditor == nil {
		return
	}
	if _, err := s.auditor.Record(ctx, q, ev); err != nil && s.logger != nil {
		s.logger.Error("audit write failed", "event", ev.EventType, "error", err.Error())
	}
}

// Place validates, risk-checks and dispatches one order (possibly sliced into
// freeze-quantity child orders).
func (s *Service) Place(ctx context.Context, req PlaceRequest) (PlaceResult, error) {
	if s == nil || s.pool == nil || s.rms == nil {
		return PlaceResult{}, errors.New("execution: service is not configured")
	}
	if req.UserID == uuid.Nil || req.AccountID == uuid.Nil {
		return PlaceResult{}, fmt.Errorf("%w: user and account ids are required", broker.ErrInvalidOrder)
	}
	now := req.Now
	if now.IsZero() {
		now = s.now()
	}
	now = now.UTC()
	correlation := req.CorrelationID
	if correlation == uuid.Nil {
		correlation = s.idGen()
	}

	pReq := broker.PlaceOrderRequest{
		UserID:          req.UserID,
		AccountID:       req.AccountID,
		InstrumentID:    req.InstrumentID,
		ClientOrderID:   req.ClientOrderID,
		StrategyID:      req.StrategyID,
		ForwardTestID:   req.ForwardTestID,
		SignalID:        req.SignalID,
		Side:            req.Side,
		OrderType:       req.OrderType,
		ProductType:     req.ProductType,
		Validity:        req.Validity,
		Quantity:        req.Quantity,
		Price:           req.Price,
		TriggerPrice:    req.TriggerPrice,
		ProtectionPrice: req.ProtectionPrice,
		Source:          req.Source,
	}
	if err := broker.ValidatePlaceRequest(&pReq); err != nil {
		return PlaceResult{Correlation: correlation}, err
	}

	// --- Atomic route lookup + pre-trade RMS + rejection persistence ---
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return PlaceResult{Correlation: correlation}, fmt.Errorf("execution: begin rms transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var (
		routeUser, mode, execBroker string
		accountActive               bool
	)
	err = tx.QueryRow(ctx, `
		SELECT user_id::text, mode::text, execution_broker::text, is_active
		FROM trading_accounts WHERE id = $1::uuid
		FOR SHARE
	`, req.AccountID.String()).Scan(&routeUser, &mode, &execBroker, &accountActive)
	if errors.Is(err, pgx.ErrNoRows) {
		return PlaceResult{Correlation: correlation}, broker.ErrAccountNotFound
	}
	if err != nil {
		return PlaceResult{Correlation: correlation}, fmt.Errorf("execution: load account route: %w", err)
	}
	if routeUser != req.UserID.String() {
		return PlaceResult{Correlation: correlation}, broker.ErrAccountNotFound
	}
	if !accountActive {
		return PlaceResult{Correlation: correlation}, fmt.Errorf("%w: trading account %s is inactive", broker.ErrAccountNotFound, req.AccountID)
	}
	adapter := s.adapters[broker.Broker(execBroker)]
	if adapter == nil {
		return PlaceResult{Correlation: correlation}, fmt.Errorf("execution: no adapter registered for broker %q", execBroker)
	}

	decision, err := s.rms.Check(ctx, tx, rms.Request{
		UserID:          req.UserID,
		AccountID:       req.AccountID,
		InstrumentID:    req.InstrumentID,
		Side:            pReq.Side,
		OrderType:       pReq.OrderType,
		ProductType:     pReq.ProductType,
		Quantity:        pReq.Quantity,
		Price:           pReq.Price,
		TriggerPrice:    pReq.TriggerPrice,
		ProtectionPrice: pReq.ProtectionPrice,
		LTP:             req.LTP,
		Source:          pReq.Source,
		Now:             now,
	})
	if err != nil {
		return PlaceResult{Correlation: correlation}, fmt.Errorf("execution: rms check: %w", err)
	}

	accountID := req.AccountID
	userID := req.UserID
	if !decision.Approved {
		rejectReason := strings.TrimSpace(decision.Code + ": " + decision.Reason)
		if rejectReason == "" {
			rejectReason = "risk rejected"
		}
		orderID := s.idGen()
		_, err = tx.Exec(ctx, `
			INSERT INTO orders (
				id, user_id, account_id, trading_mode, execution_broker, instrument_id,
				strategy_id, forward_test_id, signal_id, client_order_id,
				side, order_type, product_type, validity, quantity,
				price, trigger_price, protection_price, status, source,
				reject_reason, completed_at
			) VALUES (
				$1::uuid, $2::uuid, $3::uuid, $4::trading_mode, $5::broker_name, $6,
				$7::uuid, $8::uuid, $9::uuid, $10,
				$11::order_side, $12::order_type, $13::product_type, $14::order_validity, $15,
				$16::numeric, $17::numeric, $18::numeric, 'RISK_REJECTED', $19::order_source,
				$20, $21
			)
		`,
			orderID.String(), req.UserID.String(), req.AccountID.String(), mode, execBroker,
			req.InstrumentID, nullableUUID(req.StrategyID), nullableUUID(req.ForwardTestID),
			nullableUUID(req.SignalID), pReq.ClientOrderID,
			string(pReq.Side), string(pReq.OrderType), string(pReq.ProductType),
			string(pReq.Validity), pReq.Quantity,
			nullableDecimal(pReq.Price), nullableDecimal(pReq.TriggerPrice),
			nullableDecimal(pReq.ProtectionPrice), string(pReq.Source), rejectReason, now,
		)
		if err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "orders_client_order_uniq" {
				return PlaceResult{Correlation: correlation}, fmt.Errorf("%w: client_order_id %q already used", broker.ErrDuplicateOrder, pReq.ClientOrderID)
			}
			return PlaceResult{Correlation: correlation}, fmt.Errorf("execution: persist risk rejection: %w", err)
		}
		s.record(ctx, tx, audit.Event{
			CorrelationID:    correlation,
			UserID:           &userID,
			AccountID:        &accountID,
			StrategyID:       req.StrategyID,
			OrderID:          &orderID,
			SignalID:         req.SignalID,
			EventType:        audit.EventRMSCheckFailed,
			ActorType:        audit.ActorRisk,
			Severity:         audit.SeverityWarning,
			Summary:          "RMS rejected order: " + rejectReason,
			NotifyRecipients: true,
			OccurredAt:       now,
			Payload: map[string]any{
				"code":            decision.Code,
				"reason":          decision.Reason,
				"instrument_id":   req.InstrumentID,
				"side":            string(pReq.Side),
				"quantity":        pReq.Quantity,
				"product_type":    string(pReq.ProductType),
				"order_value":     decision.OrderValue,
				"effective_price": decision.EffectivePrice,
			},
		})
		if err := tx.Commit(ctx); err != nil {
			return PlaceResult{Correlation: correlation}, fmt.Errorf("execution: commit risk rejection: %w", err)
		}
		return PlaceResult{
			RMS:          decision,
			Rejected:     true,
			RejectReason: rejectReason,
			Correlation:  correlation,
		}, nil
	}

	s.record(ctx, tx, audit.Event{
		CorrelationID: correlation,
		UserID:        &userID,
		AccountID:     &accountID,
		StrategyID:    req.StrategyID,
		SignalID:      req.SignalID,
		EventType:     audit.EventRMSCheckPassed,
		ActorType:     audit.ActorRisk,
		Severity:      audit.SeverityInfo,
		Summary:       fmt.Sprintf("RMS approved %s %d %s %s", pReq.Side, pReq.Quantity, pReq.ProductType, pReq.OrderType),
		OccurredAt:    now,
		Payload: map[string]any{
			"instrument_id":    req.InstrumentID,
			"side":             string(pReq.Side),
			"quantity":         pReq.Quantity,
			"order_type":       string(pReq.OrderType),
			"product_type":     string(pReq.ProductType),
			"child_quantities": decision.ChildQuantities,
			"sliced":           decision.Sliced,
			"freeze_quantity":  decision.FreezeQuantity,
			"order_value":      decision.OrderValue,
			"effective_price":  decision.EffectivePrice,
		},
	})
	if err := tx.Commit(ctx); err != nil {
		return PlaceResult{Correlation: correlation}, fmt.Errorf("execution: commit rms approval: %w", err)
	}

	children := decision.ChildQuantities
	if len(children) == 0 {
		children = []int64{pReq.Quantity}
	}
	if decision.Sliced {
		s.record(ctx, s.pool, audit.Event{
			CorrelationID: correlation,
			UserID:        &userID,
			AccountID:     &accountID,
			StrategyID:    req.StrategyID,
			SignalID:      req.SignalID,
			EventType:     audit.EventOrderSliced,
			ActorType:     audit.ActorSystem,
			Severity:      audit.SeverityInfo,
			Summary:       fmt.Sprintf("sliced quantity %d into %d child orders (freeze %d)", pReq.Quantity, len(children), decision.FreezeQuantity),
			OccurredAt:    now,
			Payload: map[string]any{
				"instrument_id":    req.InstrumentID,
				"quantity":         pReq.Quantity,
				"freeze_quantity":  decision.FreezeQuantity,
				"child_quantities": children,
			},
		})
	}

	result := PlaceResult{RMS: decision, Correlation: correlation}
	for idx, qty := range children {
		child := pReq
		child.Quantity = qty
		child.ClientOrderID = pReq.ClientOrderID
		if len(children) > 1 {
			child.ClientOrderID = childClientOrderID(pReq.ClientOrderID, idx+1)
		}
		s.record(ctx, s.pool, audit.Event{
			CorrelationID: correlation,
			UserID:        &userID,
			AccountID:     &accountID,
			StrategyID:    req.StrategyID,
			SignalID:      req.SignalID,
			EventType:     audit.EventOrderDispatched,
			ActorType:     audit.ActorSystem,
			Severity:      audit.SeverityInfo,
			Summary:       fmt.Sprintf("dispatching %s %d %s to %s", child.Side, child.Quantity, child.OrderType, execBroker),
			OccurredAt:    now,
			Payload: map[string]any{
				"broker":           execBroker,
				"client_order_id":  child.ClientOrderID,
				"instrument_id":    child.InstrumentID,
				"side":             string(child.Side),
				"order_type":       string(child.OrderType),
				"product_type":     string(child.ProductType),
				"validity":         string(child.Validity),
				"quantity":         child.Quantity,
				"price":            child.Price,
				"trigger_price":    child.TriggerPrice,
				"protection_price": child.ProtectionPrice,
				"source":           string(child.Source),
				"slice_index":      idx + 1,
				"slices_total":     len(children),
			},
		})
		order, err := adapter.PlaceOrder(ctx, child)
		if err != nil {
			s.record(ctx, s.pool, audit.Event{
				CorrelationID:    correlation,
				UserID:           &userID,
				AccountID:        &accountID,
				StrategyID:       req.StrategyID,
				SignalID:         req.SignalID,
				EventType:        audit.EventOrderRejected,
				ActorType:        audit.ActorBroker,
				Severity:         audit.SeverityError,
				Summary:          "order dispatch failed: " + truncate(err.Error(), 400),
				NotifyRecipients: true,
				OccurredAt:       now,
				Payload: map[string]any{
					"broker":          execBroker,
					"client_order_id": child.ClientOrderID,
					"instrument_id":   child.InstrumentID,
					"quantity":        child.Quantity,
					"error":           truncate(err.Error(), 400),
				},
			})
			result.Errors = append(result.Errors, fmt.Errorf("slice %d/%d client_order_id %s: %w",
				idx+1, len(children), child.ClientOrderID, err))
			continue
		}
		result.Orders = append(result.Orders, order)
		s.record(ctx, s.pool, audit.Event{
			CorrelationID: correlation,
			UserID:        &userID,
			AccountID:     &accountID,
			StrategyID:    req.StrategyID,
			OrderID:       &order.ID,
			SignalID:      req.SignalID,
			EventType:     audit.EventBrokerAck,
			ActorType:     audit.ActorBroker,
			Severity:      audit.SeverityInfo,
			Summary:       fmt.Sprintf("broker acknowledged order %s (%s)", order.ClientOrderID, order.Status),
			OccurredAt:    now,
			Payload: map[string]any{
				"broker":           execBroker,
				"client_order_id":  order.ClientOrderID,
				"broker_order_id":  order.BrokerOrderID,
				"status":           string(order.Status),
				"quantity":         order.Quantity,
				"price":            order.Price,
				"trigger_price":    order.TriggerPrice,
				"protection_price": order.ProtectionPrice,
			},
		})
		if s.accounting != nil {
			if incErr := s.accounting.IncrementOrdersPlaced(ctx, s.pool, req.AccountID, now); incErr != nil && s.logger != nil {
				s.logger.Warn("failed to increment orders_placed", "error", incErr.Error())
			}
		}
	}
	if len(result.Errors) > 0 {
		return result, errors.Join(result.Errors...)
	}
	return result, nil
}

// childClientOrderID builds a <=80 char child client_order_id by suffixing the
// base with -<n> and truncating the base if needed.
func childClientOrderID(base string, n int) string {
	suffix := fmt.Sprintf("-%d", n)
	maxBase := 80 - len(suffix)
	runes := []rune(base)
	if len(runes) > maxBase {
		base = string(runes[:maxBase])
	}
	return base + suffix
}

func truncate(s string, maxRunes int) string {
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	return string([]rune(s)[:maxRunes])
}

func nullableUUID(id *uuid.UUID) any {
	if id == nil || *id == uuid.Nil {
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
