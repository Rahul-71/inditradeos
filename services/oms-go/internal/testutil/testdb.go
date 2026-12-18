// Package testutil holds shared helpers for Step 4 integration tests. All
// helpers require a migrated test database in OMS_TEST_DATABASE_URL and take
// the same advisory lock (7700202) as the earlier suites.
package testutil

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/shopspring/decimal"

	"inditradeos/oms-go/internal/bootstrap"
	"inditradeos/oms-go/internal/vault"
)

func Pool(t *testing.T) *pgxpool.Pool {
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
	lock, err := pool.Acquire(ctx)
	if err != nil {
		pool.Close()
		t.Fatalf("acquire advisory lock connection: %v", err)
	}
	if _, err := lock.Exec(ctx, `SELECT pg_advisory_lock(7700202)`); err != nil {
		lock.Release()
		pool.Close()
		t.Fatalf("acquire advisory lock: %v", err)
	}
	t.Cleanup(func() {
		_, _ = lock.Exec(context.Background(), `SELECT pg_advisory_unlock(7700202)`)
		lock.Release()
		pool.Close()
	})
	return pool
}

func Vault(t *testing.T) *vault.Vault {
	t.Helper()
	key := make([]byte, vault.KeySize)
	if _, err := rand.Read(key); err != nil {
		t.Fatalf("test key: %v", err)
	}
	v, err := vault.New(map[uint16][]byte{1: key}, 1)
	if err != nil {
		t.Fatalf("vault.New: %v", err)
	}
	return v
}

func MD(t *testing.T, s string) decimal.Decimal {
	t.Helper()
	d, err := decimal.NewFromString(s)
	if err != nil {
		t.Fatalf("decimal %q: %v", s, err)
	}
	return d
}

func NewUser(t *testing.T, pool *pgxpool.Pool, capital string) bootstrap.Result {
	t.Helper()
	input := bootstrap.Input{
		Email:        "test-" + uuid.NewString() + "@example.test",
		PasswordHash: "$argon2id$v=19$test-hash",
		DisplayName:  "Step4 Test",
	}
	if capital != "" {
		input.InitialCapital = MD(t, capital)
	}
	res, err := bootstrap.BootstrapUser(context.Background(), pool, input)
	if err != nil {
		t.Fatalf("BootstrapUser: %v", err)
	}
	return res
}

type InstrumentSpec struct {
	Exchange       string
	Symbol         string
	Type           string // EQ, FUT, CE, PE, IDX
	Underlying     string
	OptionType     string // CE / PE for options
	Expiry         string // YYYY-MM-DD
	Strike         string
	LotSize        int64
	TickSize       string
	FreezeQuantity int64
	IsActive       *bool
}

func SeedInstrument(t *testing.T, pool *pgxpool.Pool, spec InstrumentSpec) int64 {
	t.Helper()
	if spec.Exchange == "" {
		spec.Exchange = "NSE"
	}
	if spec.Type == "" {
		spec.Type = "EQ"
	}
	if spec.LotSize == 0 {
		spec.LotSize = 1
	}
	if spec.TickSize == "" {
		spec.TickSize = "0.0500"
	}
	if spec.Symbol == "" {
		spec.Symbol = "T" + strings.ReplaceAll(uuid.NewString(), "-", "")[:10]
	}
	active := true
	if spec.IsActive != nil {
		active = *spec.IsActive
	}
	var (
		underlying, optionType, expiry, strike any
	)
	if spec.Underlying != "" {
		underlying = spec.Underlying
	}
	if spec.OptionType != "" {
		optionType = spec.OptionType
	}
	if spec.Expiry != "" {
		expiry = spec.Expiry
	}
	if spec.Strike != "" {
		strike = spec.Strike
	}
	var id int64
	err := pool.QueryRow(context.Background(), `
		INSERT INTO instruments (
			exchange, tradingsymbol, name, instrument_type, underlying,
			expiry_date, strike_price, option_type, lot_size, tick_size,
			freeze_quantity, is_active
		) VALUES (
			$1::exchange_code, $2, 'Test instrument', $3::instrument_type, $4,
			$5::date, $6::numeric, $7::option_type, $8, $9::numeric, $10, $11
		)
		RETURNING id
	`, spec.Exchange, spec.Symbol, spec.Type, underlying, expiry, strike,
		optionType, spec.LotSize, spec.TickSize, spec.FreezeQuantity, active).Scan(&id)
	if err != nil {
		t.Fatalf("seed instrument %s: %v", spec.Symbol, err)
	}
	return id
}

type Strategy struct {
	ID        uuid.UUID
	AccountID uuid.UUID
	UserID    uuid.UUID
}

func SeedStrategy(t *testing.T, pool *pgxpool.Pool, userID, accountID uuid.UUID, status string) Strategy {
	t.Helper()
	if status == "" {
		status = "ACTIVE"
	}
	var idText string
	err := pool.QueryRow(context.Background(), `
		INSERT INTO strategies (user_id, account_id, name, status, definition)
		VALUES ($1::uuid, $2::uuid, $3, $4::strategy_status, '{"kind":"webhook"}'::jsonb)
		RETURNING id::text
	`, userID.String(), accountID.String(), "Strat-"+uuid.NewString()[:8], status).Scan(&idText)
	if err != nil {
		t.Fatalf("seed strategy: %v", err)
	}
	id, _ := uuid.Parse(idText)
	return Strategy{ID: id, AccountID: accountID, UserID: userID}
}

// SeedWebhookEndpoint creates a webhook endpoint row. token is hashed with
// SHA-256; hmacSecret is encrypted with the vault and the webhook AAD.
func SeedWebhookEndpoint(t *testing.T, pool *pgxpool.Pool, v *vault.Vault,
	strat Strategy, token, hmacSecret string, windowSeconds int) uuid.UUID {
	t.Helper()
	if windowSeconds == 0 {
		windowSeconds = 300
	}
	sum := sha256.Sum256([]byte(token))
	prefix := token
	if len(prefix) > 8 {
		prefix = prefix[:8]
	}
	if len(prefix) < 4 {
		prefix = prefix + "0000"
	}
	hash := uuid.New()
	// We need the AAD to include the endpoint id; generate it explicitly.
	aad, err := vault.WebhookSecretAAD(hash, strat.UserID, strat.ID, "hmac_secret")
	if err != nil {
		t.Fatalf("webhook AAD: %v", err)
	}
	env, err := v.Encrypt([]byte(hmacSecret), aad)
	if err != nil {
		t.Fatalf("encrypt webhook secret: %v", err)
	}
	if _, err := pool.Exec(context.Background(), `
		INSERT INTO webhook_endpoints (
			id, user_id, strategy_id, account_id, url_token_hash, url_token_prefix,
			hmac_secret_ciphertext, hmac_secret_nonce, hmac_key_version, hmac_window_seconds
		) VALUES (
			$1::uuid, $2::uuid, $3::uuid, $4::uuid, $5, $6,
			$7, $8, $9, $10
		)
	`, hash.String(), strat.UserID.String(), strat.ID.String(), strat.AccountID.String(),
		sum[:], prefix, env.Ciphertext, env.Nonce, env.KeyVersion, windowSeconds); err != nil {
		t.Fatalf("seed webhook endpoint: %v", err)
	}
	return hash
}

func SetRisk(t *testing.T, pool *pgxpool.Pool, accountID uuid.UUID,
	maxDailyAmount, maxDailyPct, maxCapital string, maxOpenPositions int) {
	t.Helper()
	_, err := pool.Exec(context.Background(), `
		UPDATE risk_settings
		SET max_daily_loss_amount = $2::numeric,
		    max_daily_loss_pct = $3::numeric,
		    max_capital_per_trade = $4::numeric,
		    max_open_positions = $5
		WHERE account_id = $1::uuid
	`, accountID.String(), maxDailyAmount, maxDailyPct, maxCapital, maxOpenPositions)
	if err != nil {
		t.Fatalf("update risk settings: %v", err)
	}
}

// ReserveTradingAccountID is a small convenience for tests that need a second
// paper account for the same user.
func ReserveTradingAccountID(t *testing.T, pool *pgxpool.Pool, userID uuid.UUID) uuid.UUID {
	t.Helper()
	var idText string
	err := pool.QueryRow(context.Background(), `
		INSERT INTO trading_accounts (user_id, name, mode, execution_broker, is_default)
		VALUES ($1::uuid, $2, 'PAPER', 'PAPER', FALSE)
		RETURNING id::text
	`, userID.String(), "Paper-2-"+uuid.NewString()[:8]).Scan(&idText)
	if err != nil {
		t.Fatalf("seed second account: %v", err)
	}
	id, _ := uuid.Parse(idText)
	if _, err := pool.Exec(context.Background(), `
		INSERT INTO risk_settings (account_id) VALUES ($1::uuid)
	`, id.String()); err != nil {
		t.Fatalf("seed second account risk: %v", err)
	}
	if _, err := pool.Exec(context.Background(), `
		INSERT INTO paper_accounts (account_id, initial_capital, cash_balance, day_start_equity)
		VALUES ($1::uuid, 500000, 500000, 500000)
	`, id.String()); err != nil {
		t.Fatalf("seed second paper account: %v", err)
	}
	return id
}
