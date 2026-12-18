// Package killswitch implements the user-level and account-level kill switches
// and the scheduled IST auto-square-off job.
//
// Activating a kill switch atomically flips state, pauses active strategies,
// appends kill_switch_events + immutable audit_events (and enqueues alerts),
// then cascades to every adapter: open/pending orders are cancelled and open
// MIS positions get closing MARKET orders. The cascade never trusts itself to
// mutate state directly outside the broker adapter/execution engine.
package killswitch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"inditradeos/oms-go/internal/audit"
	"inditradeos/oms-go/internal/broker"
	"inditradeos/oms-go/internal/execution"
)

// Outcome summarises the cascade triggered by a kill switch activation.
type Outcome struct {
	CancelledOrders  int      `json:"cancelled_orders"`
	SquareOffOrders  int      `json:"square_off_orders"`
	PausedStrategies int      `json:"paused_strategies"`
	FailedCount      int      `json:"failed_count"`
	Errors           []string `json:"-"`
}

type Service struct {
	pool     *pgxpool.Pool
	adapters map[broker.Broker]broker.Adapter
	engine   *execution.Service
	auditor  *audit.Writer
	now      func() time.Time
	logger   *slog.Logger
}

type Option func(*Service)

func WithClock(clock func() time.Time) Option {
	return func(s *Service) {
		if clock != nil {
			s.now = clock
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

func NewService(pool *pgxpool.Pool, adapters map[broker.Broker]broker.Adapter,
	engine *execution.Service, auditor *audit.Writer, opts ...Option) *Service {
	adapterCopy := make(map[broker.Broker]broker.Adapter, len(adapters))
	for k, v := range adapters {
		adapterCopy[k] = v
	}
	s := &Service{
		pool:     pool,
		adapters: adapterCopy,
		engine:   engine,
		auditor:  auditor,
		now:      time.Now,
		logger:   slog.Default(),
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

var istZone = time.FixedZone("IST", 5*60*60+30*60)

// ActivateUser flips the per-user PANIC switch, pauses all ACTIVE strategies
// and cascades across every account owned by the user.
func (s *Service) ActivateUser(ctx context.Context, userID, actorID uuid.UUID, reason string, correlation uuid.UUID) (Outcome, error) {
	if s == nil || s.pool == nil {
		return Outcome{}, errors.New("killswitch: service is not configured")
	}
	if userID == uuid.Nil {
		return Outcome{}, errors.New("killswitch: user id is required")
	}
	now := s.now().UTC()
	if correlation == uuid.Nil {
		correlation = uuid.New()
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "kill switch activated"
	}

	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return Outcome{}, fmt.Errorf("killswitch: begin activation: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var actor any
	if actorID != uuid.Nil {
		actor = actorID.String()
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO kill_switch_state (
			user_id, is_active, reason, activated_at, activated_by, deactivated_at
		) VALUES ($1::uuid, TRUE, $2, $3, $4::uuid, NULL)
		ON CONFLICT (user_id) DO UPDATE
		SET is_active = TRUE, reason = EXCLUDED.reason,
		    activated_at = EXCLUDED.activated_at,
		    activated_by = EXCLUDED.activated_by, deactivated_at = NULL
	`, userID.String(), reason, now, actor); err != nil {
		return Outcome{}, fmt.Errorf("killswitch: activate user state: %w", err)
	}

	paused, err := pauseStrategies(ctx, tx, userID, nil, now)
	if err != nil {
		return Outcome{}, err
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO kill_switch_events (user_id, event_type, reason, triggered_by, correlation_id, summary)
		VALUES ($1::uuid, 'ACTIVATED', $2, $3::uuid, $4::uuid, $5::jsonb)
	`, userID.String(), reason, actor, correlation.String(),
		fmt.Sprintf(`{"scope":"user","paused_strategies":%d}`, paused)); err != nil {
		return Outcome{}, fmt.Errorf("killswitch: record activation event: %w", err)
	}
	s.audit(ctx, tx, audit.Event{
		CorrelationID:    correlation,
		UserID:           &userID,
		EventType:        audit.EventKillSwitchActivated,
		ActorType:        audit.ActorUser,
		ActorID:          actorString(actorID),
		Severity:         audit.SeverityCritical,
		Summary:          "user kill switch activated: " + reason,
		NotifyRecipients: true,
		OccurredAt:       now,
		Payload: map[string]any{
			"scope": "user", "reason": reason, "paused_strategies": paused,
		},
	})
	if err := tx.Commit(ctx); err != nil {
		return Outcome{}, fmt.Errorf("killswitch: commit activation: %w", err)
	}

	rows, err := s.pool.Query(ctx, `
		SELECT id::text FROM trading_accounts WHERE user_id = $1::uuid
	`, userID.String())
	if err != nil {
		return Outcome{}, fmt.Errorf("killswitch: list accounts: %w", err)
	}
	var accountIDs []uuid.UUID
	for rows.Next() {
		var idText string
		if err := rows.Scan(&idText); err != nil {
			rows.Close()
			return Outcome{}, err
		}
		if id, parseErr := uuid.Parse(idText); parseErr == nil {
			accountIDs = append(accountIDs, id)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return Outcome{}, err
	}

	outcome := Outcome{PausedStrategies: paused}
	for _, accountID := range accountIDs {
		s.cascadeAccount(ctx, userID, accountID, broker.SourceKillSwitch, correlation, now, &outcome)
	}
	s.finishOutcome(ctx, userID, actorID, correlation, "user", reason, now, outcome)
	return outcome, nil
}

// ActivateAccount flips the account-scoped kill switch only.
func (s *Service) ActivateAccount(ctx context.Context, accountID, userID, actorID uuid.UUID, reason string, correlation uuid.UUID) (Outcome, error) {
	if s == nil || s.pool == nil {
		return Outcome{}, errors.New("killswitch: service is not configured")
	}
	if accountID == uuid.Nil || userID == uuid.Nil {
		return Outcome{}, errors.New("killswitch: account and user ids are required")
	}
	now := s.now().UTC()
	if correlation == uuid.Nil {
		correlation = uuid.New()
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "account kill switch activated"
	}

	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return Outcome{}, fmt.Errorf("killswitch: begin account activation: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var owner string
	err = tx.QueryRow(ctx, `
		SELECT user_id::text FROM trading_accounts WHERE id = $1::uuid FOR SHARE
	`, accountID.String()).Scan(&owner)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && owner != userID.String()) {
		return Outcome{}, broker.ErrAccountNotFound
	}
	if err != nil {
		return Outcome{}, fmt.Errorf("killswitch: load account: %w", err)
	}
	var actor any
	if actorID != uuid.Nil {
		actor = actorID.String()
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO account_kill_switch_state (
			account_id, user_id, is_active, reason, activated_at, activated_by, deactivated_at
		) VALUES ($1::uuid, $2::uuid, TRUE, $3, $4, $5::uuid, NULL)
		ON CONFLICT (account_id) DO UPDATE
		SET is_active = TRUE, reason = EXCLUDED.reason,
		    activated_at = EXCLUDED.activated_at,
		    activated_by = EXCLUDED.activated_by, deactivated_at = NULL
	`, accountID.String(), userID.String(), reason, now, actor); err != nil {
		return Outcome{}, fmt.Errorf("killswitch: activate account state: %w", err)
	}

	paused, err := pauseStrategies(ctx, tx, userID, &accountID, now)
	if err != nil {
		return Outcome{}, err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO kill_switch_events (user_id, event_type, reason, triggered_by, correlation_id, summary)
		VALUES ($1::uuid, 'ACTIVATED', $2, $3::uuid, $4::uuid, $5::jsonb)
	`, userID.String(), reason, actor, correlation.String(),
		fmt.Sprintf(`{"scope":"account","account_id":"%s","paused_strategies":%d}`, accountID, paused)); err != nil {
		return Outcome{}, fmt.Errorf("killswitch: record account activation event: %w", err)
	}
	s.audit(ctx, tx, audit.Event{
		CorrelationID:    correlation,
		UserID:           &userID,
		AccountID:        &accountID,
		EventType:        audit.EventKillSwitchActivated,
		ActorType:        audit.ActorUser,
		ActorID:          actorString(actorID),
		Severity:         audit.SeverityCritical,
		Summary:          "account kill switch activated: " + reason,
		NotifyRecipients: true,
		OccurredAt:       now,
		Payload: map[string]any{
			"scope": "account", "account_id": accountID, "reason": reason, "paused_strategies": paused,
		},
	})
	if err := tx.Commit(ctx); err != nil {
		return Outcome{}, fmt.Errorf("killswitch: commit account activation: %w", err)
	}

	outcome := Outcome{PausedStrategies: paused}
	s.cascadeAccount(ctx, userID, accountID, broker.SourceKillSwitch, correlation, now, &outcome)
	s.finishOutcome(ctx, userID, actorID, correlation, "account", reason, now, outcome)
	return outcome, nil
}

// DeactivateUser clears the user-level switch. Strategies stay paused until
// explicitly re-activated by the user.
func (s *Service) DeactivateUser(ctx context.Context, userID, actorID uuid.UUID, reason string) error {
	if s == nil || s.pool == nil {
		return errors.New("killswitch: service is not configured")
	}
	now := s.now().UTC()
	correlation := uuid.New()
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return fmt.Errorf("killswitch: begin deactivation: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `
		UPDATE kill_switch_state
		SET is_active = FALSE, activated_at = NULL, activated_by = NULL,
		    deactivated_at = $2, reason = COALESCE(NULLIF($3, ''), reason)
		WHERE user_id = $1::uuid
	`, userID.String(), now, strings.TrimSpace(reason)); err != nil {
		return fmt.Errorf("killswitch: deactivate user state: %w", err)
	}
	var actor any
	if actorID != uuid.Nil {
		actor = actorID.String()
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO kill_switch_events (user_id, event_type, reason, triggered_by, correlation_id, summary)
		VALUES ($1::uuid, 'DEACTIVATED', $2, $3::uuid, $4::uuid, '{}'::jsonb)
	`, userID.String(), strings.TrimSpace(reason), actor, correlation.String()); err != nil {
		return fmt.Errorf("killswitch: record deactivation event: %w", err)
	}
	s.audit(ctx, tx, audit.Event{
		CorrelationID: correlation,
		UserID:        &userID,
		EventType:     audit.EventKillSwitchDeact,
		ActorType:     audit.ActorUser,
		ActorID:       actorString(actorID),
		Severity:      audit.SeverityWarning,
		Summary:       "user kill switch deactivated",
		OccurredAt:    now,
		Payload: map[string]any{
			"scope": "user", "reason": strings.TrimSpace(reason),
		},
	})
	return tx.Commit(ctx)
}

// DeactivateAccount clears the account-scoped switch.
func (s *Service) DeactivateAccount(ctx context.Context, accountID, userID, actorID uuid.UUID, reason string) error {
	if s == nil || s.pool == nil {
		return errors.New("killswitch: service is not configured")
	}
	now := s.now().UTC()
	correlation := uuid.New()
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return fmt.Errorf("killswitch: begin account deactivation: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `
		UPDATE account_kill_switch_state
		SET is_active = FALSE, activated_at = NULL, activated_by = NULL,
		    deactivated_at = $3, reason = COALESCE(NULLIF($4, ''), reason)
		WHERE account_id = $1::uuid AND user_id = $2::uuid
	`, accountID.String(), userID.String(), now, strings.TrimSpace(reason)); err != nil {
		return fmt.Errorf("killswitch: deactivate account state: %w", err)
	}
	var actor any
	if actorID != uuid.Nil {
		actor = actorID.String()
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO kill_switch_events (user_id, event_type, reason, triggered_by, correlation_id, summary)
		VALUES ($1::uuid, 'DEACTIVATED', $2, $3::uuid, $4::uuid, $5::jsonb)
	`, userID.String(), strings.TrimSpace(reason), actor, correlation.String(),
		fmt.Sprintf(`{"scope":"account","account_id":"%s"}`, accountID)); err != nil {
		return fmt.Errorf("killswitch: record account deactivation event: %w", err)
	}
	s.audit(ctx, tx, audit.Event{
		CorrelationID: correlation,
		UserID:        &userID,
		AccountID:     &accountID,
		EventType:     audit.EventKillSwitchDeact,
		ActorType:     audit.ActorUser,
		ActorID:       actorString(actorID),
		Severity:      audit.SeverityWarning,
		Summary:       "account kill switch deactivated",
		OccurredAt:    now,
		Payload: map[string]any{
			"scope": "account", "account_id": accountID, "reason": strings.TrimSpace(reason),
		},
	})
	return tx.Commit(ctx)
}

func pauseStrategies(ctx context.Context, tx pgx.Tx, userID uuid.UUID, accountID *uuid.UUID, now time.Time) (int, error) {
	var (
		tag pgconn.CommandTag
		err error
	)
	if accountID != nil {
		tag, err = tx.Exec(ctx, `
			UPDATE strategies
			SET status = 'PAUSED', paused_reason = 'KILL_SWITCH', paused_at = $3
			WHERE user_id = $1::uuid AND account_id = $2::uuid AND status = 'ACTIVE'
		`, userID.String(), accountID.String(), now)
	} else {
		tag, err = tx.Exec(ctx, `
			UPDATE strategies
			SET status = 'PAUSED', paused_reason = 'KILL_SWITCH', paused_at = $2
			WHERE user_id = $1::uuid AND status = 'ACTIVE'
		`, userID.String(), now)
	}
	if err != nil {
		return 0, fmt.Errorf("killswitch: pause strategies: %w", err)
	}
	return int(tag.RowsAffected()), nil
}

// cascadeAccount cancels open/pending orders and places closing orders for
// open MIS positions on one account. Failures are accumulated, never fatal to
// the activation itself.
func (s *Service) cascadeAccount(ctx context.Context, userID, accountID uuid.UUID,
	source broker.OrderSource, correlation uuid.UUID, now time.Time, outcome *Outcome) {

	// 1. Cancel open / partially filled / pending-submit orders.
	type orderRow struct {
		id        uuid.UUID
		broker    broker.Broker
		orderUser uuid.UUID
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id::text, execution_broker::text, user_id::text
		FROM orders
		WHERE account_id = $1::uuid AND user_id = $2::uuid
		  AND status IN ('OPEN', 'PARTIALLY_FILLED', 'PENDING_SUBMIT')
		ORDER BY created_at, id
	`, accountID.String(), userID.String())
	if err != nil {
		outcome.FailedCount++
		outcome.Errors = append(outcome.Errors, "load open orders: "+err.Error())
	} else {
		var open []orderRow
		for rows.Next() {
			var idText, brokerText, userText string
			if err := rows.Scan(&idText, &brokerText, &userText); err != nil {
				outcome.FailedCount++
				outcome.Errors = append(outcome.Errors, err.Error())
				continue
			}
			id, _ := uuid.Parse(idText)
			uid, _ := uuid.Parse(userText)
			open = append(open, orderRow{id: id, broker: broker.Broker(brokerText), orderUser: uid})
		}
		rows.Close()
		for _, o := range open {
			adapter := s.adapters[o.broker]
			if adapter == nil {
				outcome.FailedCount++
				outcome.Errors = append(outcome.Errors, fmt.Sprintf("no adapter for %s (order %s)", o.broker, o.id))
				continue
			}
			if _, cancelErr := adapter.CancelOrder(ctx, broker.CancelOrderRequest{
				UserID: o.orderUser, AccountID: accountID, OrderID: o.id,
			}); cancelErr != nil {
				outcome.FailedCount++
				outcome.Errors = append(outcome.Errors, fmt.Sprintf("cancel order %s: %v", o.id, cancelErr))
				continue
			}
			outcome.CancelledOrders++
			s.audit(ctx, s.pool, audit.Event{
				CorrelationID: correlation,
				UserID:        &userID,
				AccountID:     &accountID,
				OrderID:       &o.id,
				EventType:     audit.EventOrderCancelled,
				ActorType:     audit.ActorSystem,
				Severity:      audit.SeverityWarning,
				Summary:       "order cancelled by " + strings.ToLower(string(source)),
				OccurredAt:    now,
				Payload: map[string]any{
					"source": string(source), "order_id": o.id, "account_id": accountID,
				},
			})
		}
	}

	// 2. Square off open MIS positions (today's IST trade date).
	tradeDate := now.In(istZone).Format("2006-01-02")
	type posRow struct {
		instrumentID int64
		netQty       int64
	}
	posRows, err := s.pool.Query(ctx, `
		SELECT instrument_id, net_quantity
		FROM positions
		WHERE account_id = $1::uuid AND product_type = 'MIS'
		  AND trade_date = $2::date AND net_quantity <> 0
		ORDER BY instrument_id
	`, accountID.String(), tradeDate)
	if err != nil {
		outcome.FailedCount++
		outcome.Errors = append(outcome.Errors, "load open positions: "+err.Error())
	} else {
		var positions []posRow
		for posRows.Next() {
			var p posRow
			if err := posRows.Scan(&p.instrumentID, &p.netQty); err != nil {
				outcome.FailedCount++
				outcome.Errors = append(outcome.Errors, err.Error())
				continue
			}
			positions = append(positions, p)
		}
		posRows.Close()
		for _, p := range positions {
			if p.netQty == 0 {
				continue
			}
			side := broker.SideSell
			qty := p.netQty
			if qty < 0 {
				side = broker.SideBuy
				qty = -qty
			}
			prefix := "KS"
			if source == broker.SourceSquareOff {
				prefix = "SQOFF"
			}
			res, placeErr := s.engine.Place(ctx, execution.PlaceRequest{
				UserID:        userID,
				AccountID:     accountID,
				InstrumentID:  p.instrumentID,
				ClientOrderID: fmt.Sprintf("%s-%s-%d-%s", prefix, accountID.String()[:8], p.instrumentID, uuid.NewString()[:8]),
				Side:          side,
				OrderType:     broker.OrderTypeMarket,
				ProductType:   broker.ProductMIS,
				Validity:      broker.ValidityDAY,
				Quantity:      qty,
				Source:        source,
				CorrelationID: correlation,
				Now:           now,
			})
			if placeErr != nil {
				outcome.FailedCount++
				outcome.Errors = append(outcome.Errors, fmt.Sprintf("square off instrument %d: %v", p.instrumentID, placeErr))
				continue
			}
			if res.Rejected {
				outcome.FailedCount++
				outcome.Errors = append(outcome.Errors, fmt.Sprintf("square off instrument %d rejected: %s", p.instrumentID, res.RejectReason))
				continue
			}
			outcome.SquareOffOrders += len(res.Orders)
			s.audit(ctx, s.pool, audit.Event{
				CorrelationID: correlation,
				UserID:        &userID,
				AccountID:     &accountID,
				EventType:     audit.EventAutoSquareOff,
				ActorType:     audit.ActorScheduler,
				Severity:      audit.SeverityWarning,
				Summary:       fmt.Sprintf("%s closing order placed for instrument %d qty %d", source, p.instrumentID, qty),
				OccurredAt:    now,
				Payload: map[string]any{
					"source": string(source), "instrument_id": p.instrumentID,
					"side": string(side), "quantity": qty,
				},
			})
		}
	}
}

func (s *Service) finishOutcome(ctx context.Context, userID, actorID, correlation uuid.UUID,
	scope, reason string, now time.Time, outcome Outcome) {
	eventType := "SQUARE_OFF_COMPLETED"
	switch {
	case outcome.FailedCount > 0 && (outcome.CancelledOrders > 0 || outcome.SquareOffOrders > 0):
		eventType = "SQUARE_OFF_PARTIAL"
	case outcome.FailedCount > 0:
		eventType = "SQUARE_OFF_FAILED"
	}
	summary, _ := json.Marshal(map[string]any{
		"scope":             scope,
		"cancelled_orders":  outcome.CancelledOrders,
		"square_off_orders": outcome.SquareOffOrders,
		"failed_count":      outcome.FailedCount,
	})
	_, err := s.pool.Exec(ctx, `
		INSERT INTO kill_switch_events (user_id, event_type, reason, triggered_by, correlation_id, summary)
		VALUES ($1::uuid, $2::kill_switch_event_type, $3, $4::uuid, $5::uuid, $6::jsonb)
	`, userID.String(), eventType, reason, nullableUUIDValue(actorID), correlation.String(), string(summary))
	if err != nil && s.logger != nil {
		s.logger.Warn("failed to record kill switch outcome", "error", err.Error())
	}
	severity := audit.SeverityWarning
	if outcome.FailedCount > 0 {
		severity = audit.SeverityError
	}
	s.audit(ctx, s.pool, audit.Event{
		CorrelationID:    correlation,
		UserID:           &userID,
		EventType:        audit.EventKillSwitchOutcome,
		ActorType:        audit.ActorSystem,
		ActorID:          actorString(actorID),
		Severity:         severity,
		Summary:          fmt.Sprintf("%s kill switch cascade: cancelled=%d square_off=%d failed=%d", scope, outcome.CancelledOrders, outcome.SquareOffOrders, outcome.FailedCount),
		NotifyRecipients: true,
		OccurredAt:       now,
		Payload: map[string]any{
			"scope": scope, "event_type": eventType,
			"cancelled_orders": outcome.CancelledOrders, "square_off_orders": outcome.SquareOffOrders,
			"paused_strategies": outcome.PausedStrategies, "failed_count": outcome.FailedCount,
			"errors": outcome.Errors,
		},
	})
}

func (s *Service) audit(ctx context.Context, q audit.DBTX, ev audit.Event) {
	if s.auditor == nil {
		return
	}
	if _, err := s.auditor.Record(ctx, q, ev); err != nil && s.logger != nil {
		s.logger.Error("audit write failed", "event", ev.EventType, "error", err.Error())
	}
}

func actorString(actorID uuid.UUID) string {
	if actorID == uuid.Nil {
		return ""
	}
	return actorID.String()
}

func nullableUUIDValue(id uuid.UUID) any {
	if id == uuid.Nil {
		return nil
	}
	return id.String()
}
