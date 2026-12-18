package notify_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"inditradeos/oms-go/internal/audit"
	"inditradeos/oms-go/internal/notify"
	"inditradeos/oms-go/internal/testutil"
)

func TestTelegramSenderDisabledAndHTTP(t *testing.T) {
	if notify.NewTelegramSender("   ") != nil {
		t.Fatal("empty token must yield nil sender")
	}

	const token = "123456:super-secret-bot-token"
	var (
		mu        sync.Mutex
		gotPath   string
		gotChatID string
		gotText   string
		status    = http.StatusOK
		okFlag    = true
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotPath = r.URL.Path
		ok := okFlag
		mu.Unlock()
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		gotChatID, _ = body["chat_id"].(string)
		gotText, _ = body["text"].(string)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": ok, "description": "test response"})
	}))
	defer server.Close()

	sender := notify.NewTelegramSender(token,
		notify.WithTelegramBaseURL(server.URL),
		notify.WithTelegramHTTPClient(server.Client()))
	if err := sender.SendMessage(context.Background(), "-100123", "[WARNING] test alert"); err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	mu.Lock()
	if gotPath != "/bot"+token+"/sendMessage" || gotChatID != "-100123" || gotText != "[WARNING] test alert" {
		t.Fatalf("request path=%q chat=%q text=%q", gotPath, gotChatID, gotText)
	}
	status = http.StatusInternalServerError
	okFlag = false
	mu.Unlock()
	err := sender.SendMessage(context.Background(), "-100123", "x")
	if err == nil || strings.Contains(err.Error(), token) {
		t.Fatalf("error = %v, must fail without leaking token", err)
	}
}

func TestDispatcherProcessesOutboxAndRetries(t *testing.T) {
	pool := testutil.Pool(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `DELETE FROM alert_outbox`); err != nil {
		t.Fatalf("clean alert_outbox: %v", err)
	}
	user := testutil.NewUser(t, pool, "")
	writer := audit.NewWriter(pool)
	if _, err := pool.Exec(ctx, `
		INSERT INTO notification_channels (user_id, channel, destination, min_severity, is_active, is_verified, verified_at)
		VALUES ($1::uuid, 'TELEGRAM', 'chat-1', 'INFO', TRUE, TRUE, now())
	`, user.UserID.String()); err != nil {
		t.Fatalf("seed channel: %v", err)
	}
	if _, err := writer.Record(ctx, pool, audit.Event{
		UserID:           &user.UserID,
		AccountID:        &user.AccountID,
		EventType:        audit.EventKillSwitchActivated,
		ActorType:        audit.ActorUser,
		Severity:         audit.SeverityCritical,
		Summary:          "panic",
		NotifyRecipients: true,
		OccurredAt:       time.Date(2026, 12, 17, 4, 0, 0, 0, time.UTC),
	}); err != nil {
		t.Fatalf("Record: %v", err)
	}

	// Disabled dispatcher does nothing.
	disabled := notify.NewDispatcher(pool, nil)
	if disabled.Enabled() {
		t.Fatal("dispatcher without sender must be disabled")
	}
	if n, err := disabled.ProcessOnce(ctx); n != 0 || err != nil {
		t.Fatalf("disabled ProcessOnce = %d, %v", n, err)
	}

	// Successful delivery.
	sent := &captureSender{}
	d := notify.NewDispatcher(pool, sent, notify.WithWorkerID("test-worker"))
	now := time.Now().UTC().Add(time.Minute)
	d = notify.NewDispatcher(pool, sent, notify.WithWorkerID("test-worker"), notify.WithWorkerClock(func() time.Time { return now }))
	n, err := d.ProcessOnce(ctx)
	if err != nil || n != 1 {
		t.Fatalf("ProcessOnce = %d, %v", n, err)
	}
	if len(sent.messages) != 1 || sent.messages[0].dest != "chat-1" || !strings.Contains(sent.messages[0].text, "KILL_SWITCH_ACTIVATED") {
		t.Fatalf("sent = %+v", sent.messages)
	}
	var status string
	var sentAt *time.Time
	var attempts int
	if err := pool.QueryRow(ctx, `
		SELECT status::text, sent_at, attempts FROM alert_outbox
		WHERE destination = 'chat-1'
	`).Scan(&status, &sentAt, &attempts); err != nil {
		t.Fatalf("load outbox: %v", err)
	}
	if status != "SENT" || sentAt == nil || attempts != 1 {
		t.Fatalf("outbox status=%s sentAt=%v attempts=%d", status, sentAt, attempts)
	}

	// Failing sender schedules a retry and never leaks a token-like string
	// from the sender error beyond what the sender provides.
	failing := &captureSender{err: errors.New("telegram: send failed status=500 description=Internal Server Error")}
	d2 := notify.NewDispatcher(pool, failing, notify.WithWorkerID("test-worker"), notify.WithWorkerClock(func() time.Time { return now }))
	if _, err := writer.Record(ctx, pool, audit.Event{
		UserID:           &user.UserID,
		AccountID:        &user.AccountID,
		EventType:        audit.EventOrderRejected,
		ActorType:        audit.ActorBroker,
		Severity:         audit.SeverityError,
		Summary:          "rejected",
		NotifyRecipients: true,
		OccurredAt:       time.Date(2026, 12, 17, 4, 1, 0, 0, time.UTC),
	}); err != nil {
		t.Fatalf("Record retry event: %v", err)
	}
	if _, err := d2.ProcessOnce(ctx); err != nil {
		t.Fatalf("ProcessOnce failing: %v", err)
	}
	var nextAttempt time.Time
	var lastErr string
	if err := pool.QueryRow(ctx, `
		SELECT status::text, attempts, next_attempt_at, COALESCE(last_error, '')
		FROM alert_outbox WHERE status = 'PENDING'
	`).Scan(&status, &attempts, &nextAttempt, &lastErr); err != nil {
		t.Fatalf("load retry row: %v", err)
	}
	if status != "PENDING" || attempts != 1 || !nextAttempt.After(now) || !strings.Contains(lastErr, "status=500") {
		t.Fatalf("retry row status=%s attempts=%d next=%s err=%q", status, attempts, nextAttempt, lastErr)
	}

	// Exhausted attempts become DEAD.
	if _, err := pool.Exec(ctx, `UPDATE alert_outbox SET max_attempts = 2, next_attempt_at = $1 WHERE status = 'PENDING'`, now.Add(-time.Second)); err != nil {
		t.Fatalf("prepare dead row: %v", err)
	}
	if _, err := d2.ProcessOnce(ctx); err != nil {
		t.Fatalf("ProcessOnce dead: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT status::text FROM alert_outbox WHERE destination = 'chat-1' AND status = 'DEAD'`).Scan(&status); err != nil || status != "DEAD" {
		t.Fatalf("dead row status=%s err=%v", status, err)
	}
}

type captureSender struct {
	messages []struct{ dest, text string }
	err      error
}

func (c *captureSender) SendMessage(_ context.Context, destination, text string) error {
	if c.err != nil {
		return c.err
	}
	c.messages = append(c.messages, struct{ dest, text string }{destination, text})
	return nil
}

var _ = uuid.Nil
