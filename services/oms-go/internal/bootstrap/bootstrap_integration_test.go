package bootstrap_test

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/shopspring/decimal"

	"inditradeos/oms-go/internal/bootstrap"
)

// Integration tests require a dedicated, freshly migrated database:
//
//	OMS_TEST_DATABASE_URL=postgres://... go test ./...
func testPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("OMS_TEST_DATABASE_URL")
	if strings.TrimSpace(dsn) == "" {
		t.Skip("set OMS_TEST_DATABASE_URL to run PostgreSQL integration tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("connect test database: %v", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		t.Fatalf("ping test database: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func TestBootstrapUserExplicitTransaction(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()

	// Without DB triggers, a bare user insert must not provision anything.
	directEmail := "direct-" + uuid.NewString() + "@example.test"
	var directID string
	err := pool.QueryRow(ctx, `
		INSERT INTO users (email, password_hash) VALUES ($1, 'hash')
		RETURNING id::text
	`, directEmail).Scan(&directID)
	if err != nil {
		t.Fatalf("direct user insert: %v", err)
	}
	var count int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM kill_switch_state WHERE user_id = $1::uuid`, directID).Scan(&count); err != nil {
		t.Fatalf("count kill switch: %v", err)
	}
	if count != 0 {
		t.Fatalf("bare user insert created %d kill_switch_state rows; trigger still present?", count)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM trading_accounts WHERE user_id = $1::uuid`, directID).Scan(&count); err != nil {
		t.Fatalf("count accounts: %v", err)
	}
	if count != 0 {
		t.Fatalf("bare user insert created %d trading_accounts rows; trigger still present?", count)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM users WHERE id = $1::uuid`, directID); err != nil {
		t.Fatalf("cleanup direct user: %v", err)
	}

	email := "  Bootstrap-" + uuid.NewString() + "@Example.Test "
	capital := decimal.RequireFromString("250000.5000")
	res, err := bootstrap.BootstrapUser(ctx, pool, bootstrap.Input{
		Email:          email,
		PasswordHash:   "$argon2id$v=19$test-hash",
		DisplayName:    "  Test Trader ",
		InitialCapital: capital,
	})
	if err != nil {
		t.Fatalf("BootstrapUser: %v", err)
	}
	if res.UserID == uuid.Nil || res.AccountID == uuid.Nil || !res.InitialCapital.Equal(capital) {
		t.Fatalf("unexpected result: %+v", res)
	}

	var gotEmail, displayName, timezone string
	if err := pool.QueryRow(ctx, `
		SELECT email, display_name, timezone FROM users WHERE id = $1::uuid
	`, res.UserID.String()).Scan(&gotEmail, &displayName, &timezone); err != nil {
		t.Fatalf("load user: %v", err)
	}
	if gotEmail != strings.ToLower(strings.TrimSpace(email)) || displayName != "Test Trader" || timezone != "Asia/Kolkata" {
		t.Fatalf("user = %q/%q/%q", gotEmail, displayName, timezone)
	}

	var killActive bool
	if err := pool.QueryRow(ctx, `SELECT is_active FROM kill_switch_state WHERE user_id = $1::uuid`, res.UserID.String()).Scan(&killActive); err != nil {
		t.Fatalf("load kill switch: %v", err)
	}
	if killActive {
		t.Fatal("kill switch provisioned active")
	}

	var mode, broker, name string
	var isDefault, isActive bool
	if err := pool.QueryRow(ctx, `
		SELECT mode::text, execution_broker::text, name, is_default, is_active
		FROM trading_accounts WHERE id = $1::uuid AND user_id = $2::uuid
	`, res.AccountID.String(), res.UserID.String()).Scan(&mode, &broker, &name, &isDefault, &isActive); err != nil {
		t.Fatalf("load account: %v", err)
	}
	if mode != "PAPER" || broker != "PAPER" || name != bootstrap.DefaultPaperAccount || !isDefault || !isActive {
		t.Fatalf("account = mode=%s broker=%s name=%q default=%v active=%v", mode, broker, name, isDefault, isActive)
	}

	var lossAmt, lossPct, capTrade, squareOff, mppBps, paperSlip string
	var maxOpen int
	var autoSquare bool
	if err := pool.QueryRow(ctx, `
		SELECT max_daily_loss_amount::text, max_daily_loss_pct::text,
		       max_open_positions, max_capital_per_trade::text,
		       auto_square_off_enabled, auto_square_off_time::text,
		       mpp_slippage_bps::text, paper_slippage_bps::text
		FROM risk_settings WHERE account_id = $1::uuid
	`, res.AccountID.String()).Scan(&lossAmt, &lossPct, &maxOpen, &capTrade, &autoSquare, &squareOff, &mppBps, &paperSlip); err != nil {
		t.Fatalf("load risk settings: %v", err)
	}
	if lossAmt != "10000.0000" || lossPct != "2.0000" || maxOpen != 5 || capTrade != "100000.0000" ||
		!autoSquare || squareOff != "15:15:00" || mppBps != "25.0000" || paperSlip != "5.0000" {
		t.Fatalf("unexpected risk defaults: %s %s %d %s %v %s %s %s",
			lossAmt, lossPct, maxOpen, capTrade, autoSquare, squareOff, mppBps, paperSlip)
	}

	var initial, cash, realized, chargesPaid, dayEquity string
	if err := pool.QueryRow(ctx, `
		SELECT initial_capital::text, cash_balance::text, realized_pnl::text,
		       total_charges_paid::text, day_start_equity::text
		FROM paper_accounts WHERE account_id = $1::uuid
	`, res.AccountID.String()).Scan(&initial, &cash, &realized, &chargesPaid, &dayEquity); err != nil {
		t.Fatalf("load paper account: %v", err)
	}
	if initial != "250000.5000" || cash != "250000.5000" || realized != "0.0000" ||
		chargesPaid != "0.0000" || dayEquity != "250000.5000" {
		t.Fatalf("unexpected paper wallet: %s %s %s %s %s", initial, cash, realized, chargesPaid, dayEquity)
	}

	var entryType, amount, balanceAfter, refType, refID, description string
	if err := pool.QueryRow(ctx, `
		SELECT entry_type::text, amount::text, balance_after::text,
		       reference_type, reference_id, description
		FROM paper_ledger_entries WHERE account_id = $1::uuid
	`, res.AccountID.String()).Scan(&entryType, &amount, &balanceAfter, &refType, &refID, &description); err != nil {
		t.Fatalf("load opening ledger entry: %v", err)
	}
	if entryType != "OPENING_BALANCE" || amount != "250000.5000" || balanceAfter != "250000.5000" ||
		refType != "ACCOUNT" || refID != res.AccountID.String() || description == "" {
		t.Fatalf("unexpected opening ledger: %s %s %s %s %s %q", entryType, amount, balanceAfter, refType, refID, description)
	}

	// Duplicate email (case-insensitive) must fail without adding any rows.
	_, err = bootstrap.BootstrapUser(ctx, pool, bootstrap.Input{
		Email:        strings.ToUpper(email),
		PasswordHash: "other-hash",
	})
	if !errors.Is(err, bootstrap.ErrDuplicateEmail) {
		t.Fatalf("duplicate err = %v, want ErrDuplicateEmail", err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM users WHERE lower(email) = lower($1)`, strings.TrimSpace(email)).Scan(&count); err != nil {
		t.Fatalf("count users: %v", err)
	}
	if count != 1 {
		t.Fatalf("users count = %d, want 1", count)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM trading_accounts WHERE user_id = $1::uuid`, res.UserID.String()).Scan(&count); err != nil {
		t.Fatalf("count accounts: %v", err)
	}
	if count != 1 {
		t.Fatalf("accounts count = %d, want 1", count)
	}

	// Invalid input fails before opening a transaction and creates nothing.
	badEmail := "bad-" + uuid.NewString() + "@example.test"
	_, err = bootstrap.BootstrapUser(ctx, pool, bootstrap.Input{Email: badEmail, PasswordHash: "hash", InitialCapital: decimal.NewFromInt(-1)})
	if !errors.Is(err, bootstrap.ErrInvalidInput) {
		t.Fatalf("negative capital err = %v, want ErrInvalidInput", err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM users WHERE email = $1`, badEmail).Scan(&count); err != nil {
		t.Fatalf("count bad user: %v", err)
	}
	if count != 0 {
		t.Fatalf("invalid bootstrap created %d users", count)
	}
}
