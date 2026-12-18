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

	"inditradeos/oms-go/internal/audit"
	"inditradeos/oms-go/internal/broker"
)

// AutoSquareOff runs the per-account 15:15 IST MIS square-off job. Each
// account-day is claimed through job_runs' unique (job_name, scope_key,
// scheduled_for) key so multiple oms-go replicas never square off twice.
type AutoSquareOff struct {
	service  *Service
	interval time.Duration
	logger   *slog.Logger
}

func NewAutoSquareOff(service *Service, interval time.Duration) *AutoSquareOff {
	if interval <= 0 {
		interval = 15 * time.Second
	}
	logger := slog.Default()
	if service != nil && service.logger != nil {
		logger = service.logger
	}
	return &AutoSquareOff{service: service, interval: interval, logger: logger}
}

// Run blocks until ctx is cancelled.
func (a *AutoSquareOff) Run(ctx context.Context) {
	if a == nil || a.service == nil {
		return
	}
	ticker := time.NewTicker(a.interval)
	defer ticker.Stop()
	for {
		if _, err := a.RunDue(ctx, a.service.now()); err != nil && ctx.Err() == nil {
			a.logger.Warn("auto square-off pass failed", "error", err.Error())
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

type dueAccount struct {
	accountID uuid.UUID
	userID    uuid.UUID
	cutoff    time.Time
}

// RunDue squares off every account whose configured auto_square_off_time has
// been reached on the current IST trade date and whose job slot is not yet
// claimed. Returns the number of accounts processed.
func (a *AutoSquareOff) RunDue(ctx context.Context, now time.Time) (int, error) {
	if a == nil || a.service == nil || a.service.pool == nil {
		return 0, errors.New("killswitch: auto square-off is not configured")
	}
	nowIST := now.In(istZone)
	tradeDate := nowIST.Format("2006-01-02")
	rows, err := a.service.pool.Query(ctx, `
		SELECT ta.id::text, ta.user_id::text, rs.auto_square_off_time::text
		FROM risk_settings rs
		JOIN trading_accounts ta ON ta.id = rs.account_id
		WHERE rs.auto_square_off_enabled = TRUE AND ta.is_active = TRUE
		ORDER BY ta.id
	`)
	if err != nil {
		return 0, fmt.Errorf("killswitch: list auto square-off accounts: %w", err)
	}
	var due []dueAccount
	for rows.Next() {
		var accountText, userText, timeText string
		if err := rows.Scan(&accountText, &userText, &timeText); err != nil {
			rows.Close()
			return 0, err
		}
		accountID, err := uuid.Parse(accountText)
		if err != nil {
			rows.Close()
			return 0, err
		}
		userID, err := uuid.Parse(userText)
		if err != nil {
			rows.Close()
			return 0, err
		}
		h, m, s, err := parseClockTime(strings.TrimSpace(timeText))
		if err != nil {
			rows.Close()
			return 0, fmt.Errorf("killswitch: account %s auto_square_off_time %q: %w", accountID, timeText, err)
		}
		cutoff := time.Date(nowIST.Year(), nowIST.Month(), nowIST.Day(), h, m, s, 0, istZone)
		if nowIST.Before(cutoff) {
			continue
		}
		due = append(due, dueAccount{accountID: accountID, userID: userID, cutoff: cutoff})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}

	processed := 0
	for _, acct := range due {
		claimed, jobID, err := a.claimJob(ctx, acct, now)
		if err != nil {
			a.logger.Warn("auto square-off claim failed", "account_id", acct.accountID, "error", err.Error())
			continue
		}
		if !claimed {
			continue
		}
		processed++
		correlation := uuid.New()
		outcome := Outcome{}
		a.service.cascadeAccount(ctx, acct.userID, acct.accountID, broker.SourceSquareOff, correlation, now.UTC(), &outcome)
		records := outcome.CancelledOrders + outcome.SquareOffOrders
		status := "SUCCEEDED"
		var errorMessage any
		if outcome.FailedCount > 0 {
			status = "FAILED"
			msg := strings.Join(outcome.Errors, "; ")
			if msg == "" {
				msg = "one or more square-off actions failed"
			}
			if len(msg) > 1000 {
				msg = msg[:1000]
			}
			errorMessage = msg
		} else if records == 0 {
			status = "SKIPPED"
		}
		details, _ := json.Marshal(map[string]any{
			"cancelled_orders": outcome.CancelledOrders, "square_off_orders": outcome.SquareOffOrders,
			"failed_count": outcome.FailedCount,
		})
		if _, err := a.service.pool.Exec(ctx, `
			UPDATE job_runs
			SET status = $2::job_status, finished_at = $3,
			    records_processed = $4, error_message = $5, details = $6::jsonb
			WHERE id = $1
		`, jobID, status, now.UTC(), records, errorMessage, string(details)); err != nil {
			a.logger.Warn("auto square-off job update failed", "job_id", jobID, "error", err.Error())
		}
		a.service.audit(ctx, a.service.pool, audit.Event{
			CorrelationID: correlation,
			UserID:        &acct.userID,
			AccountID:     &acct.accountID,
			EventType:     audit.EventAutoSquareOff,
			ActorType:     audit.ActorScheduler,
			Severity:      audit.SeverityInfo,
			Summary:       fmt.Sprintf("auto square-off %s for %s: cancelled=%d square_off=%d failed=%d", strings.ToLower(status), tradeDate, outcome.CancelledOrders, outcome.SquareOffOrders, outcome.FailedCount),
			OccurredAt:    now.UTC(),
			Payload: map[string]any{
				"job": "mis_square_off", "trade_date": tradeDate, "status": status,
				"cancelled_orders": outcome.CancelledOrders, "square_off_orders": outcome.SquareOffOrders,
				"failed_count": outcome.FailedCount,
			},
		})
	}
	return processed, nil
}

func (a *AutoSquareOff) claimJob(ctx context.Context, acct dueAccount, now time.Time) (bool, int64, error) {
	tx, err := a.service.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return false, 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var jobID int64
	err = tx.QueryRow(ctx, `
		INSERT INTO job_runs (job_name, scope_key, scheduled_for, status, started_at)
		VALUES ('mis_square_off', $1, $2, 'RUNNING', $3)
		ON CONFLICT (job_name, scope_key, scheduled_for) DO NOTHING
		RETURNING id
	`, acct.accountID.String(), acct.cutoff.UTC(), now.UTC()).Scan(&jobID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, 0, nil
	}
	if err != nil {
		return false, 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, 0, err
	}
	return true, jobID, nil
}

func parseClockTime(raw string) (int, int, int, error) {
	parts := strings.Split(strings.TrimSpace(raw), ":")
	if len(parts) < 2 || len(parts) > 3 {
		return 0, 0, 0, errors.New("invalid clock time")
	}
	var vals [3]int
	for i, p := range parts {
		n := 0
		if _, err := fmt.Sscanf(p, "%d", &n); err != nil {
			return 0, 0, 0, errors.New("invalid clock time")
		}
		vals[i] = n
	}
	if vals[0] < 0 || vals[0] > 23 || vals[1] < 0 || vals[1] > 59 || vals[2] < 0 || vals[2] > 59 {
		return 0, 0, 0, errors.New("clock time out of range")
	}
	return vals[0], vals[1], vals[2], nil
}
