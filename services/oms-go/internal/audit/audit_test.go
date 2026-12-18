package audit_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"inditradeos/oms-go/internal/audit"
	"inditradeos/oms-go/internal/testutil"
)

func TestSanitizeScrubsSecretsRecursivelyAndFormatsDecimals(t *testing.T) {
	uid := uuid.New()
	pw := decimal.RequireFromString("1250.5")
	at := time.Date(2026, 12, 17, 4, 0, 0, 0, time.UTC)
	raw := map[string]any{
		"order_value": pw,
		"filled_at":   at,
		"user_id":     uid,
		"quantity":    10,
		"limit_price": decimal.RequireFromString("100.12345"),
		"float_ratio": 0.1,
		"token":       "url-token-secret",
		"api_key":     "key",
		"nested": map[string]any{
			"x_webhook_secret": "secret",
			"authorization":    "Bearer abc",
			"password_hash":    "hash",
			"keep":             "value",
			"deeper": map[string]any{
				"access_token": "tok",
				"amount":       pw,
			},
		},
		"list": []any{
			map[string]any{"hmac_secret": "h", "ok": true},
		},
		"struct": struct {
			Token  string          `json:"token"`
			Amount decimal.Decimal `json:"amount"`
		}{Token: "inner-secret", Amount: pw},
	}
	sanitized, ok := audit.Sanitize(raw).(map[string]any)
	if !ok {
		t.Fatalf("sanitized is not a map: %T", sanitized)
	}
	encoded, err := json.Marshal(sanitized)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	out := string(encoded)
	for _, leaked := range []string{"url-token-secret", "key\"", "x_webhook_secret", "Bearer abc", "password_hash", "inner-secret", "access_token"} {
		if strings.Contains(out, leaked) {
			t.Fatalf("sanitized output leaked %q: %s", leaked, out)
		}
	}
	if !strings.Contains(out, `"order_value":"1250.5000"`) {
		t.Fatalf("decimal not rendered as fixed string: %s", out)
	}
	if !strings.Contains(out, `"limit_price":"100.1235"`) {
		t.Fatalf("decimal rounding wrong: %s", out)
	}
	if !strings.Contains(out, `"float_ratio":"0.1"`) {
		t.Fatalf("float not rendered as string: %s", out)
	}
	if !strings.Contains(out, `"filled_at":"2026-12-17T04:00:00Z"`) {
		t.Fatalf("time not rendered as RFC3339: %s", out)
	}
	if !strings.Contains(out, `"user_id":"`+uid.String()+`"`) {
		t.Fatalf("uuid not rendered as string: %s", out)
	}
	nested := sanitized["nested"].(map[string]any)
	if nested["keep"] != "value" {
		t.Fatalf("nested keep lost: %v", nested)
	}
	if _, exists := nested["x_webhook_secret"]; exists {
		t.Fatalf("secret survived nested: %v", nested)
	}
	deeper := nested["deeper"].(map[string]any)
	if deeper["amount"] != "1250.5000" {
		t.Fatalf("nested decimal = %v", deeper["amount"])
	}
	if _, exists := deeper["access_token"]; exists {
		t.Fatalf("access_token survived: %v", deeper)
	}
	listItem := sanitized["list"].([]any)[0].(map[string]any)
	if _, exists := listItem["hmac_secret"]; exists || listItem["ok"] != true {
		t.Fatalf("list item = %v", listItem)
	}
	storedStruct := sanitized["struct"].(map[string]any)
	if _, exists := storedStruct["token"]; exists || storedStruct["amount"] != "1250.5" {
		t.Fatalf("struct = %v", storedStruct)
	}
}

func TestAuditRecordAndAlertOutboxEnqueue(t *testing.T) {
	pool := testutil.Pool(t)
	ctx := context.Background()
	user := testutil.NewUser(t, pool, "")
	writer := audit.NewWriter(pool)

	// One verified active channel at WARNING, one unverified, one high threshold.
	if _, err := pool.Exec(ctx, `
		INSERT INTO notification_channels (user_id, channel, destination, min_severity, is_active, is_verified, verified_at)
		VALUES
			($1::uuid, 'TELEGRAM', 'chat-warning', 'WARNING', TRUE, TRUE, now()),
			($1::uuid, 'TELEGRAM', 'chat-unverified', 'INFO', TRUE, FALSE, NULL),
			($1::uuid, 'TELEGRAM', 'chat-critical', 'CRITICAL', TRUE, TRUE, now()),
			($1::uuid, 'TELEGRAM', 'chat-inactive', 'INFO', FALSE, TRUE, now())
	`, user.UserID.String()); err != nil {
		t.Fatalf("seed channels: %v", err)
	}

	// INFO event: below WARNING threshold -> no outbox rows.
	id, err := writer.Record(ctx, pool, audit.Event{
		UserID:           &user.UserID,
		AccountID:        &user.AccountID,
		EventType:        audit.EventSignalReceived,
		ActorType:        audit.ActorWebhook,
		Severity:         audit.SeverityInfo,
		Summary:          "signal received",
		NotifyRecipients: true,
		OccurredAt:       time.Date(2026, 12, 17, 4, 0, 0, 0, time.UTC),
		Payload: map[string]any{
			"amount":   decimal.RequireFromString("10"),
			"password": "hunter2",
			"nested":   map[string]any{"secret_token": "shh", "kept": "yes"},
		},
	})
	if err != nil || id == 0 {
		t.Fatalf("Record INFO: id=%d err=%v", id, err)
	}
	var outbox int
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM alert_outbox o
		JOIN audit_events e ON e.id = o.audit_event_id
		WHERE e.user_id = $1::uuid
	`, user.UserID.String()).Scan(&outbox); err != nil {
		t.Fatalf("count outbox: %v", err)
	}
	if outbox != 0 {
		t.Fatalf("outbox rows after INFO = %d, want 0", outbox)
	}

	// WARNING event -> exactly chat-warning.
	orderID := uuid.New()
	// Need a real order for FK? omit order id.
	id, err = writer.Record(ctx, pool, audit.Event{
		UserID:           &user.UserID,
		AccountID:        &user.AccountID,
		EventType:        audit.EventRMSCheckFailed,
		ActorType:        audit.ActorRisk,
		Severity:         audit.SeverityWarning,
		Summary:          "rms rejected",
		NotifyRecipients: true,
		OccurredAt:       time.Date(2026, 12, 17, 4, 1, 0, 0, time.UTC),
	})
	if err != nil || id == 0 {
		t.Fatalf("Record WARNING: id=%d err=%v", id, err)
	}
	var destination, message string
	if err := pool.QueryRow(ctx, `
		SELECT o.destination, o.message FROM alert_outbox o
		JOIN audit_events e ON e.id = o.audit_event_id
		WHERE e.user_id = $1::uuid AND e.event_type = 'RMS_CHECK_FAILED'
		ORDER BY o.id DESC LIMIT 1
	`, user.UserID.String()).Scan(&destination, &message); err != nil {
		t.Fatalf("load outbox: %v", err)
	}
	if destination != "chat-warning" || !strings.Contains(message, "RMS_CHECK_FAILED") || !strings.Contains(message, "rms rejected") {
		t.Fatalf("outbox = %s / %s", destination, message)
	}

	// CRITICAL event -> chat-warning and chat-critical.
	if _, err := writer.Record(ctx, pool, audit.Event{
		UserID:           &user.UserID,
		AccountID:        &user.AccountID,
		EventType:        audit.EventKillSwitchActivated,
		ActorType:        audit.ActorUser,
		Severity:         audit.SeverityCritical,
		Summary:          "kill switch",
		NotifyRecipients: true,
		OccurredAt:       time.Date(2026, 12, 17, 4, 2, 0, 0, time.UTC),
	}); err != nil {
		t.Fatalf("Record CRITICAL: %v", err)
	}
	rows, err := pool.Query(ctx, `
		SELECT destination FROM alert_outbox
		WHERE audit_event_id = (
			SELECT max(id) FROM audit_events WHERE user_id = $1::uuid AND event_type = 'KILL_SWITCH_ACTIVATED'
		) ORDER BY destination
	`, user.UserID.String())
	if err != nil {
		t.Fatalf("load critical outbox: %v", err)
	}
	var dests []string
	for rows.Next() {
		var d string
		if err := rows.Scan(&d); err != nil {
			t.Fatalf("scan dest: %v", err)
		}
		dests = append(dests, d)
	}
	rows.Close()
	if len(dests) != 2 || dests[0] != "chat-critical" || dests[1] != "chat-warning" {
		t.Fatalf("critical destinations = %v", dests)
	}

	// Stored payload scrubbed secrets and preserved decimal string.
	var payload string
	if err := pool.QueryRow(ctx, `
		SELECT payload::text FROM audit_events
		WHERE user_id = $1::uuid AND event_type = 'SIGNAL_RECEIVED' ORDER BY id DESC LIMIT 1
	`, user.UserID.String()).Scan(&payload); err != nil {
		t.Fatalf("load payload: %v", err)
	}
	if strings.Contains(payload, "hunter2") || strings.Contains(payload, "secret_token") || strings.Contains(payload, "shh") {
		t.Fatalf("stored payload leaked secret: %s", payload)
	}
	if !strings.Contains(payload, `"amount": "10.0000"`) || !strings.Contains(payload, `"kept": "yes"`) {
		t.Fatalf("stored payload = %s", payload)
	}
	_ = orderID
}
