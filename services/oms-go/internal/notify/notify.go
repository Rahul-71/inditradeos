// Package notify delivers alert_outbox rows asynchronously (Telegram).
//
// The dispatcher is gracefully disabled when no bot token is configured.
// Claims use FOR UPDATE SKIP LOCKED so multiple oms-go replicas can drain the
// outbox safely. Bot tokens come from environment configuration only and are
// never stored in the database or included in errors/logs.
package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Sender delivers one plain-text message to a destination (Telegram chat id).
type Sender interface {
	SendMessage(ctx context.Context, destination, text string) error
}

// TelegramSender calls the Telegram Bot API sendMessage method.
type TelegramSender struct {
	client  *http.Client
	baseURL string
	token   string
}

type TelegramOption func(*TelegramSender)

// WithTelegramBaseURL overrides the API base URL (tests use a local server).
func WithTelegramBaseURL(u string) TelegramOption {
	return func(s *TelegramSender) {
		if strings.TrimSpace(u) != "" {
			s.baseURL = strings.TrimRight(strings.TrimSpace(u), "/")
		}
	}
}

// WithTelegramHTTPClient overrides the HTTP client.
func WithTelegramHTTPClient(h *http.Client) TelegramOption {
	return func(s *TelegramSender) {
		if h != nil {
			s.client = h
		}
	}
}

// NewTelegramSender returns nil when botToken is empty so the dispatcher stays
// disabled cleanly.
func NewTelegramSender(botToken string, opts ...TelegramOption) *TelegramSender {
	token := strings.TrimSpace(botToken)
	if token == "" {
		return nil
	}
	s := &TelegramSender{
		client:  &http.Client{Timeout: 10 * time.Second},
		baseURL: "https://api.telegram.org",
		token:   token,
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

func (s *TelegramSender) SendMessage(ctx context.Context, destination, text string) error {
	if s == nil || s.token == "" {
		return errors.New("telegram: sender is disabled")
	}
	body, err := json.Marshal(map[string]any{
		"chat_id":                  destination,
		"text":                     text,
		"disable_web_page_preview": true,
	})
	if err != nil {
		return fmt.Errorf("telegram: encode request: %w", err)
	}
	// The endpoint embeds the bot token; never include the URL or raw request
	// in returned errors.
	endpoint := s.baseURL + "/bot" + s.token + "/sendMessage"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return errors.New("telegram: build request failed")
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		return fmt.Errorf("telegram: transport error: %s", sanitizeTransportError(err))
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	var payload struct {
		OK          bool   `json:"ok"`
		Description string `json:"description"`
	}
	_ = json.Unmarshal(raw, &payload)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || !payload.OK {
		desc := strings.TrimSpace(payload.Description)
		if len(desc) > 200 {
			desc = desc[:200]
		}
		if desc == "" {
			desc = http.StatusText(resp.StatusCode)
		}
		return fmt.Errorf("telegram: send failed status=%d description=%s", resp.StatusCode, desc)
	}
	return nil
}

// sanitizeTransportError strips the request URL (which contains the token)
// from net/http errors.
func sanitizeTransportError(err error) string {
	var uerr interface{ Unwrap() error }
	for errors.As(err, &uerr) {
	}
	msg := err.Error()
	if idx := strings.Index(msg, "http"); idx >= 0 {
		// Keep only the trailing operation/error where possible.
		if c := strings.Index(msg, ":"); c >= 0 && c < len(msg) {
			// Fall through to generic message below; avoiding URL echo is safer.
		}
	}
	return "request failed"
}

// WorkerOption customises Dispatcher.
type WorkerOption func(*Dispatcher)

// WithWorkerID sets the locked_by identifier.
func WithWorkerID(id string) WorkerOption {
	return func(d *Dispatcher) {
		if strings.TrimSpace(id) != "" {
			d.workerID = id
		}
	}
}

// WithPollInterval sets how often Run polls for due rows.
func WithPollInterval(interval time.Duration) WorkerOption {
	return func(d *Dispatcher) {
		if interval > 0 {
			d.poll = interval
		}
	}
}

// WithWorkerClock overrides the dispatcher clock (tests).
func WithWorkerClock(clock func() time.Time) WorkerOption {
	return func(d *Dispatcher) {
		if clock != nil {
			d.now = clock
		}
	}
}

// WithLogger attaches a structured logger.
func WithLogger(logger *slog.Logger) WorkerOption {
	return func(d *Dispatcher) {
		if logger != nil {
			d.logger = logger
		}
	}
}

// Dispatcher drains alert_outbox rows.
type Dispatcher struct {
	pool     *pgxpool.Pool
	sender   Sender
	workerID string
	poll     time.Duration
	batch    int
	now      func() time.Time
	logger   *slog.Logger
}

func NewDispatcher(pool *pgxpool.Pool, sender Sender, opts ...WorkerOption) *Dispatcher {
	d := &Dispatcher{
		pool:     pool,
		sender:   sender,
		workerID: "oms-go-" + time.Now().UTC().Format("20060102150405"),
		poll:     500 * time.Millisecond,
		batch:    50,
		now:      time.Now,
		logger:   slog.Default(),
	}
	for _, opt := range opts {
		opt(d)
	}
	return d
}

// Enabled reports whether a sender was configured.
func (d *Dispatcher) Enabled() bool { return d != nil && d.sender != nil && d.pool != nil }

// Run polls until ctx is cancelled. It is a no-op when disabled.
func (d *Dispatcher) Run(ctx context.Context) {
	if !d.Enabled() {
		return
	}
	ticker := time.NewTicker(d.poll)
	defer ticker.Stop()
	for {
		if _, err := d.ProcessOnce(ctx); err != nil && ctx.Err() == nil {
			d.logger.Warn("alert dispatcher pass failed", "error", err.Error())
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

type claimedAlert struct {
	id          int64
	destination string
	message     string
	attempts    int
	maxAttempts int
}

// ProcessOnce claims a batch of due outbox rows, sends them outside the claim
// transaction and records outcomes. Returns the number of rows attempted.
func (d *Dispatcher) ProcessOnce(ctx context.Context) (int, error) {
	if !d.Enabled() {
		return 0, nil
	}
	now := d.now().UTC()
	tx, err := d.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return 0, fmt.Errorf("notify: begin claim: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	rows, err := tx.Query(ctx, `
		SELECT id, destination, message, attempts, max_attempts
		FROM alert_outbox
		WHERE status IN ('PENDING', 'PROCESSING')
		  AND next_attempt_at <= $1
		  AND (locked_at IS NULL OR locked_at < $1 - interval '5 minutes')
		  AND attempts < max_attempts
		ORDER BY next_attempt_at, id
		LIMIT $2
		FOR UPDATE SKIP LOCKED
	`, now, d.batch)
	if err != nil {
		return 0, fmt.Errorf("notify: claim rows: %w", err)
	}
	var claimed []claimedAlert
	for rows.Next() {
		var a claimedAlert
		if err := rows.Scan(&a.id, &a.destination, &a.message, &a.attempts, &a.maxAttempts); err != nil {
			rows.Close()
			return 0, fmt.Errorf("notify: scan claimed row: %w", err)
		}
		claimed = append(claimed, a)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, fmt.Errorf("notify: iterate claimed rows: %w", err)
	}
	rows.Close()
	for i := range claimed {
		if err := tx.QueryRow(ctx, `
			UPDATE alert_outbox
			SET status = 'PROCESSING', attempts = attempts + 1,
			    locked_at = $1, locked_by = $2
			WHERE id = $3
			RETURNING attempts
		`, now, d.workerID, claimed[i].id).Scan(&claimed[i].attempts); err != nil {
			return 0, fmt.Errorf("notify: mark claimed row: %w", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("notify: commit claim: %w", err)
	}

	for _, a := range claimed {
		sendErr := d.sender.SendMessage(ctx, a.destination, a.message)
		if sendErr == nil {
			if _, err := d.pool.Exec(ctx, `
				UPDATE alert_outbox
				SET status = 'SENT', sent_at = $2, last_error = NULL,
				    locked_at = NULL, locked_by = NULL
				WHERE id = $1
			`, a.id, d.now().UTC()); err != nil {
				return len(claimed), fmt.Errorf("notify: mark sent: %w", err)
			}
			continue
		}
		lastErr := sendErr.Error()
		if len(lastErr) > 500 {
			lastErr = lastErr[:500]
		}
		if a.attempts >= a.maxAttempts {
			if _, err := d.pool.Exec(ctx, `
				UPDATE alert_outbox
				SET status = 'DEAD', last_error = $2, locked_at = NULL, locked_by = NULL
				WHERE id = $1
			`, a.id, lastErr); err != nil {
				return len(claimed), fmt.Errorf("notify: mark dead: %w", err)
			}
			continue
		}
		backoff := time.Duration(1<<min(a.attempts, 6)) * time.Second
		if _, err := d.pool.Exec(ctx, `
			UPDATE alert_outbox
			SET status = 'PENDING', last_error = $2, locked_at = NULL, locked_by = NULL,
			    next_attempt_at = $3
			WHERE id = $1
		`, a.id, lastErr, d.now().UTC().Add(backoff)); err != nil {
			return len(claimed), fmt.Errorf("notify: schedule retry: %w", err)
		}
	}
	return len(claimed), nil
}
