// Package audit appends immutable lifecycle events to audit_events and, in the
// same transaction, enqueues matching async alert_outbox rows.
//
// Secrets are scrubbed recursively before marshalling and money values are
// always emitted as decimal strings. The database additionally rejects known
// secret keys at the top level as defence in depth.
package audit

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/shopspring/decimal"
)

// DBTX is satisfied by both *pgxpool.Pool and pgx.Tx.
type DBTX interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// ActorType mirrors the audit_actor_type enum.
type ActorType string

const (
	ActorUser      ActorType = "USER"
	ActorSystem    ActorType = "SYSTEM"
	ActorWebhook   ActorType = "WEBHOOK"
	ActorBroker    ActorType = "BROKER"
	ActorRisk      ActorType = "RISK"
	ActorScheduler ActorType = "SCHEDULER"
)

// Severity mirrors the alert_severity enum.
type Severity string

const (
	SeverityInfo     Severity = "INFO"
	SeverityWarning  Severity = "WARNING"
	SeverityError    Severity = "ERROR"
	SeverityCritical Severity = "CRITICAL"
)

// Lifecycle event types. All match ^[A-Z][A-Z0-9_]{2,63}$.
const (
	EventSignalReceived      = "SIGNAL_RECEIVED"
	EventWebhookAccepted     = "WEBHOOK_ACCEPTED"
	EventWebhookRejected     = "WEBHOOK_REJECTED"
	EventWebhookDuplicate    = "WEBHOOK_DUPLICATE"
	EventRMSCheckPassed      = "RMS_CHECK_PASSED"
	EventRMSCheckFailed      = "RMS_CHECK_FAILED"
	EventOrderDispatched     = "ORDER_DISPATCHED"
	EventBrokerAck           = "BROKER_ACK"
	EventOrderFilled         = "ORDER_FILLED"
	EventOrderRejected       = "ORDER_REJECTED"
	EventOrderCancelled      = "ORDER_CANCELLED"
	EventOrderModified       = "ORDER_MODIFIED"
	EventOrderReconciled     = "ORDER_RECONCILED"
	EventKillSwitchActivated = "KILL_SWITCH_ACTIVATED"
	EventKillSwitchDeact     = "KILL_SWITCH_DEACTIVATED"
	EventAutoSquareOff       = "AUTO_SQUARE_OFF"
	EventPostbackRejected    = "POSTBACK_REJECTED"
	EventOrderSliced         = "ORDER_SLICED"
	EventKillSwitchPause     = "KILL_SWITCH_STRATEGIES_PAUSED"
	EventKillSwitchOutcome   = "KILL_SWITCH_OUTCOME"
)

// Event describes one append-only audit record.
type Event struct {
	CorrelationID    uuid.UUID
	UserID           *uuid.UUID
	AccountID        *uuid.UUID
	StrategyID       *uuid.UUID
	OrderID          *uuid.UUID
	SignalID         *uuid.UUID
	WebhookDelivery  *uuid.UUID
	EventType        string
	ActorType        ActorType
	ActorID          string
	Severity         Severity
	Summary          string
	Payload          map[string]any
	OccurredAt       time.Time
	NotifyRecipients bool
}

// Writer appends audit events and alert outbox entries.
type Writer struct {
	pool *pgxpool.Pool
	now  func() time.Time
}

// Option customises Writer.
type Option func(*Writer)

// WithClock overrides the clock used for event timestamps.
func WithClock(clock func() time.Time) Option {
	return func(w *Writer) {
		if clock != nil {
			w.now = clock
		}
	}
}

func NewWriter(pool *pgxpool.Pool, opts ...Option) *Writer {
	w := &Writer{pool: pool, now: time.Now}
	for _, opt := range opts {
		opt(w)
	}
	return w
}

func (w *Writer) clock() time.Time {
	if w != nil && w.now != nil {
		return w.now()
	}
	return time.Now()
}

var forbiddenExact = map[string]struct{}{
	"api_key": {}, "api_secret": {}, "access_token": {}, "refresh_token": {},
	"token": {}, "url_token": {}, "hmac_secret": {}, "secret_token": {},
	"password": {}, "secret": {}, "webhook_secret": {}, "authorization": {},
	"master_key": {},
}

func isSecretKey(key string) bool {
	k := strings.ToLower(strings.TrimSpace(key))
	if _, ok := forbiddenExact[k]; ok {
		return true
	}
	for _, part := range []string{"secret", "password", "token", "authorization", "api_key", "master_key"} {
		if strings.Contains(k, part) {
			return true
		}
	}
	return false
}

// Sanitize returns a JSON-safe copy of v: secret-looking keys are removed at
// every nesting level, decimals become decimal strings and binary floats become
// strings (never JSON numbers).
func Sanitize(v any) any {
	switch val := v.(type) {
	case nil:
		return nil
	case map[string]any:
		out := make(map[string]any, len(val))
		for k, item := range val {
			if isSecretKey(k) {
				continue
			}
			out[k] = Sanitize(item)
		}
		return out
	case map[string]string:
		out := make(map[string]any, len(val))
		for k, item := range val {
			if isSecretKey(k) {
				continue
			}
			out[k] = item
		}
		return out
	case []any:
		out := make([]any, 0, len(val))
		for _, item := range val {
			out = append(out, Sanitize(item))
		}
		return out
	case []string:
		out := make([]any, 0, len(val))
		for _, item := range val {
			out = append(out, item)
		}
		return out
	case decimal.Decimal:
		return val.StringFixed(4)
	case *decimal.Decimal:
		if val == nil {
			return nil
		}
		return val.StringFixed(4)
	case uuid.UUID:
		return val.String()
	case *uuid.UUID:
		if val == nil {
			return nil
		}
		return val.String()
	case time.Time:
		return val.UTC().Format(time.RFC3339Nano)
	case *time.Time:
		if val == nil {
			return nil
		}
		return val.UTC().Format(time.RFC3339Nano)
	case json.Number:
		return val.String()
	case float64:
		return strconv.FormatFloat(val, 'f', -1, 64)
	case float32:
		return strconv.FormatFloat(float64(val), 'f', -1, 32)
	case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, bool, string:
		return val
	default:
		// Unknown values are marshalled through JSON so structs with json tags
		// (decimal strings etc.) stay safe; if that fails, omit the value.
		raw, err := json.Marshal(val)
		if err != nil {
			return fmt.Sprintf("<unsupported:%T>", val)
		}
		dec := json.NewDecoder(strings.NewReader(string(raw)))
		dec.UseNumber()
		var generic any
		if err := dec.Decode(&generic); err != nil {
			return fmt.Sprintf("<unsupported:%T>", val)
		}
		return Sanitize(generic)
	}
}

// Record inserts one audit event and, when the event carries a user, enqueues
// notification outbox rows for that user's active verified channels whose
// min_severity is met. All work uses q, so it can join a caller transaction.
func (w *Writer) Record(ctx context.Context, q DBTX, ev Event) (int64, error) {
	if q == nil {
		return 0, fmt.Errorf("audit: nil database handle")
	}
	if ev.EventType == "" {
		return 0, fmt.Errorf("audit: event type is required")
	}
	if ev.ActorType == "" {
		ev.ActorType = ActorSystem
	}
	if ev.Severity == "" {
		ev.Severity = SeverityInfo
	}
	summary := strings.TrimSpace(ev.Summary)
	if summary == "" {
		summary = strings.ToLower(strings.ReplaceAll(ev.EventType, "_", " "))
	}
	if len([]rune(summary)) > 500 {
		summary = string([]rune(summary)[:500])
	}
	var correlation any
	if ev.CorrelationID != uuid.Nil {
		correlation = ev.CorrelationID.String()
	} else {
		correlation = uuid.NewString()
	}
	payloadObj := map[string]any{}
	if ev.Payload != nil {
		if sanitized, ok := Sanitize(ev.Payload).(map[string]any); ok {
			payloadObj = sanitized
		}
	}
	payloadRaw, err := json.Marshal(payloadObj)
	if err != nil {
		return 0, fmt.Errorf("audit: marshal payload: %w", err)
	}
	occurred := ev.OccurredAt
	if occurred.IsZero() {
		occurred = w.clock()
	}
	var actorID any
	if ev.ActorID != "" {
		actorID = ev.ActorID
	}
	var id int64
	err = q.QueryRow(ctx, `
		INSERT INTO audit_events (
			correlation_id, user_id, account_id, strategy_id, order_id,
			signal_id, webhook_delivery_id, event_type, actor_type, actor_id,
			severity, summary, payload, occurred_at
		) VALUES (
			COALESCE($1::uuid, gen_random_uuid()), $2::uuid, $3::uuid, $4::uuid, $5::uuid,
			$6::uuid, $7::uuid, $8, $9::audit_actor_type, $10,
			$11::alert_severity, $12, $13::jsonb, $14
		)
		RETURNING id
	`,
		correlation, nullableUUID(ev.UserID), nullableUUID(ev.AccountID),
		nullableUUID(ev.StrategyID), nullableUUID(ev.OrderID),
		nullableUUID(ev.SignalID), nullableUUID(ev.WebhookDelivery),
		ev.EventType, string(ev.ActorType), actorID,
		string(ev.Severity), summary, string(payloadRaw), occurred,
	).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("audit: insert event %s: %w", ev.EventType, err)
	}

	if ev.NotifyRecipients && ev.UserID != nil && *ev.UserID != uuid.Nil {
		if err := enqueueAlerts(ctx, q, id, ev, summary); err != nil {
			return 0, err
		}
	}
	return id, nil
}

func enqueueAlerts(ctx context.Context, q DBTX, auditID int64, ev Event, summary string) error {
	rows, err := q.Query(ctx, `
		SELECT channel::text, destination, min_severity::text
		FROM notification_channels
		WHERE user_id = $1::uuid AND is_active = TRUE AND is_verified = TRUE
	`, ev.UserID.String())
	if err != nil {
		return fmt.Errorf("audit: load notification channels: %w", err)
	}
	defer rows.Close()
	message := renderMessage(ev, summary)
	if len([]rune(message)) > 4096 {
		message = string([]rune(message)[:4096])
	}
	for rows.Next() {
		var channel, destination, minSeverity string
		if err := rows.Scan(&channel, &destination, &minSeverity); err != nil {
			return fmt.Errorf("audit: scan notification channel: %w", err)
		}
		if severityRank(ev.Severity) < severityRank(Severity(minSeverity)) {
			continue
		}
		if _, err := q.Exec(ctx, `
			INSERT INTO alert_outbox (audit_event_id, channel, destination, message)
			VALUES ($1, $2::notification_channel_type, $3, $4)
			ON CONFLICT (audit_event_id, channel, destination) DO NOTHING
		`, auditID, channel, destination, message); err != nil {
			return fmt.Errorf("audit: enqueue alert: %w", err)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("audit: iterate notification channels: %w", err)
	}
	return nil
}

func renderMessage(ev Event, summary string) string {
	var b strings.Builder
	b.WriteString("[" + string(ev.Severity) + "] " + ev.EventType + "\n")
	b.WriteString(summary)
	if ev.OrderID != nil && *ev.OrderID != uuid.Nil {
		b.WriteString("\norder: " + ev.OrderID.String())
	}
	if ev.CorrelationID != uuid.Nil {
		b.WriteString("\ncorrelation: " + ev.CorrelationID.String())
	}
	return b.String()
}

func severityRank(s Severity) int {
	switch s {
	case SeverityInfo:
		return 1
	case SeverityWarning:
		return 2
	case SeverityError:
		return 3
	case SeverityCritical:
		return 4
	default:
		return 0
	}
}

func nullableUUID(id *uuid.UUID) any {
	if id == nil || *id == uuid.Nil {
		return nil
	}
	return id.String()
}
