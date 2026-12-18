// Package bootstrap explicitly provisions IndiTradeOS user defaults inside one
// PostgreSQL transaction. The schema intentionally has no provisioning
// triggers; every account-creation path must call this package (or perform the
// same inserts in its own transaction).
package bootstrap

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/shopspring/decimal"
)

const (
	DefaultInitialCapital = "500000.0000"
	DefaultPaperAccount   = "Paper Trading (Dummy ₹)"
	DefaultTimezone       = "Asia/Kolkata"
)

var (
	ErrInvalidInput   = errors.New("bootstrap: invalid input")
	ErrDuplicateEmail = errors.New("bootstrap: email already registered")
)

// Input describes a new user. InitialCapital zero means the default
// INR 5,00,000 paper wallet; otherwise it must be positive with at most four
// decimal places.
type Input struct {
	Email          string
	PasswordHash   string
	DisplayName    string
	Timezone       string
	InitialCapital decimal.Decimal
}

// Result identifies the rows created by BootstrapUser.
type Result struct {
	UserID         uuid.UUID
	AccountID      uuid.UUID
	InitialCapital decimal.Decimal
}

// BootstrapUser creates, atomically:
//   - users
//   - kill_switch_state (inactive)
//   - a default PAPER/PAPER trading_accounts row
//   - risk_settings with schema defaults (daily loss limits, MPP 25 bps,
//     paper slippage 5 bps, MIS square-off 15:15 IST)
//   - paper_accounts wallet funded with the initial capital
//   - an OPENING_BALANCE paper_ledger_entries row
//
// Any failure rolls the whole transaction back, so no partially provisioned
// user can exist.
func BootstrapUser(ctx context.Context, pool *pgxpool.Pool, input Input) (Result, error) {
	if pool == nil {
		return Result{}, fmt.Errorf("%w: nil pool", ErrInvalidInput)
	}

	email := strings.ToLower(strings.TrimSpace(input.Email))
	if email == "" || strings.ContainsAny(email, " \t\r\n") || !strings.Contains(email, "@") {
		return Result{}, fmt.Errorf("%w: email is invalid", ErrInvalidInput)
	}
	passwordHash := input.PasswordHash
	if strings.TrimSpace(passwordHash) == "" {
		return Result{}, fmt.Errorf("%w: password hash is required", ErrInvalidInput)
	}
	timezone := strings.TrimSpace(input.Timezone)
	if timezone == "" {
		timezone = DefaultTimezone
	}

	capital := input.InitialCapital
	if capital.IsZero() {
		capital = decimal.RequireFromString(DefaultInitialCapital)
	}
	if err := validateCapital(capital); err != nil {
		return Result{}, err
	}
	capitalText := capital.StringFixed(4)

	tx, err := pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return Result{}, fmt.Errorf("bootstrap: begin transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var userIDText string
	err = tx.QueryRow(ctx, `
		INSERT INTO users (email, password_hash, display_name, timezone)
		VALUES ($1, $2, $3, $4)
		RETURNING id::text
	`, email, passwordHash, strings.TrimSpace(input.DisplayName), timezone).Scan(&userIDText)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "uq_users_email_lower" {
			return Result{}, ErrDuplicateEmail
		}
		return Result{}, fmt.Errorf("bootstrap: insert user: %w", err)
	}
	userID, err := uuid.Parse(userIDText)
	if err != nil {
		return Result{}, fmt.Errorf("bootstrap: parse user id: %w", err)
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO kill_switch_state (user_id)
		VALUES ($1::uuid)
	`, userIDText); err != nil {
		return Result{}, fmt.Errorf("bootstrap: insert kill switch state: %w", err)
	}

	var accountIDText string
	err = tx.QueryRow(ctx, `
		INSERT INTO trading_accounts (user_id, name, mode, execution_broker, is_default)
		VALUES ($1::uuid, $2, 'PAPER', 'PAPER', TRUE)
		RETURNING id::text
	`, userIDText, DefaultPaperAccount).Scan(&accountIDText)
	if err != nil {
		return Result{}, fmt.Errorf("bootstrap: insert default paper account: %w", err)
	}
	accountID, err := uuid.Parse(accountIDText)
	if err != nil {
		return Result{}, fmt.Errorf("bootstrap: parse account id: %w", err)
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO risk_settings (account_id)
		VALUES ($1::uuid)
	`, accountIDText); err != nil {
		return Result{}, fmt.Errorf("bootstrap: insert risk settings: %w", err)
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO paper_accounts (account_id, initial_capital, cash_balance, day_start_equity)
		VALUES ($1::uuid, $2::numeric, $2::numeric, $2::numeric)
	`, accountIDText, capitalText); err != nil {
		return Result{}, fmt.Errorf("bootstrap: insert paper account: %w", err)
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO paper_ledger_entries (
			account_id, entry_type, amount, balance_after,
			reference_type, reference_id, description
		)
		VALUES (
			$1::uuid, 'OPENING_BALANCE', $2::numeric, $2::numeric,
			'ACCOUNT', $3, 'Default virtual INR wallet'
		)
	`, accountIDText, capitalText, accountIDText); err != nil {
		return Result{}, fmt.Errorf("bootstrap: insert opening balance: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return Result{}, fmt.Errorf("bootstrap: commit transaction: %w", err)
	}

	return Result{UserID: userID, AccountID: accountID, InitialCapital: capital}, nil
}

func validateCapital(capital decimal.Decimal) error {
	if !capital.IsPositive() {
		return fmt.Errorf("%w: initial capital must be positive", ErrInvalidInput)
	}
	if !capital.Equal(capital.Round(4)) {
		return fmt.Errorf("%w: initial capital supports at most 4 decimal places", ErrInvalidInput)
	}
	limit := decimal.New(1, 14) // NUMERIC(18,4) max is just under 10^14
	if capital.GreaterThanOrEqual(limit) {
		return fmt.Errorf("%w: initial capital exceeds NUMERIC(18,4) range", ErrInvalidInput)
	}
	return nil
}
