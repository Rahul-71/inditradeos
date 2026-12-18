package live_test

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/shopspring/decimal"

	"inditradeos/oms-go/internal/broker"
	"inditradeos/oms-go/internal/broker/live"
	"inditradeos/oms-go/internal/vault"
)

// Integration tests expect a dedicated, freshly migrated database in
// OMS_TEST_DATABASE_URL. They share advisory lock 7700202 with the other
// integration suites so seeded state cannot interfere.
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

func testVault(t *testing.T) *vault.Vault {
	t.Helper()
	key := make([]byte, vault.KeySize)
	if _, err := rand.Read(key); err != nil {
		t.Fatalf("test key: %v", err)
	}
	v, err := vault.New(map[uint16][]byte{1: key}, 1)
	if err != nil {
		t.Fatalf("test vault: %v", err)
	}
	return v
}

// fixture is a fully seeded user → broker connection → LIVE account →
// instrument + broker token chain for one broker.
type fixture struct {
	pool   *pgxpool.Pool
	vault  *vault.Vault
	loader *live.Loader
	userID uuid.UUID
	connID uuid.UUID
	acctID uuid.UUID
	instID int64
	token  string
}

func seed(t *testing.T, brokerName string) *fixture {
	t.Helper()
	pool := testPool(t)
	v := testVault(t)
	ctx := context.Background()

	userID := uuid.New()
	if _, err := pool.Exec(ctx, `
		INSERT INTO users (id, email, password_hash)
		VALUES ($1::uuid, $2, 'x')
	`, userID.String(), fmt.Sprintf("live-%s-%s@test.local", strings.ToLower(brokerName), userID.String()[:8])); err != nil {
		t.Fatalf("seed user: %v", err)
	}

	// Encrypt credentials with the exact AAD binding the loader expects.
	connID := uuid.New()
	encrypt := func(field, plain string) vault.Envelope {
		aad, err := vault.BrokerCredentialAAD(connID, userID, brokerName, field)
		if err != nil {
			t.Fatalf("AAD for %s: %v", field, err)
		}
		env, err := v.Encrypt([]byte(plain), aad)
		if err != nil {
			t.Fatalf("encrypt %s: %v", field, err)
		}
		return env
	}
	keyEnv := encrypt("api_key", "test-api-key")
	secEnv := encrypt("api_secret", "test-api-secret")
	tokEnv := encrypt("access_token", "test-access-token")
	if _, err := pool.Exec(ctx, `
		INSERT INTO broker_connections (
			id, user_id, broker, label,
			api_key_ciphertext, api_key_nonce, api_key_key_version,
			api_secret_ciphertext, api_secret_nonce, api_secret_key_version,
			access_token_ciphertext, access_token_nonce, access_token_key_version,
			auth_status, token_issued_at, token_expires_at
		) VALUES (
			$1::uuid, $2::uuid, $3::broker_name, $4,
			$5, $6, $7::smallint,
			$8, $9, $10::smallint,
			$11, $12, $13::smallint,
			'ACTIVE', now() - interval '1 hour', now() + interval '1 day'
		)
	`, connID.String(), userID.String(), brokerName, "test connection",
		keyEnv.Ciphertext, keyEnv.Nonce, keyEnv.KeyVersion,
		secEnv.Ciphertext, secEnv.Nonce, secEnv.KeyVersion,
		tokEnv.Ciphertext, tokEnv.Nonce, tokEnv.KeyVersion,
	); err != nil {
		t.Fatalf("seed broker connection: %v", err)
	}

	acctID := uuid.New()
	if _, err := pool.Exec(ctx, `
		INSERT INTO trading_accounts (id, user_id, name, mode, execution_broker, broker_connection_id)
		VALUES ($1::uuid, $2::uuid, $3, 'LIVE', $4::broker_name, $5::uuid)
	`, acctID.String(), userID.String(), "live test account", brokerName, connID.String()); err != nil {
		t.Fatalf("seed trading account: %v", err)
	}

	symbol := fmt.Sprintf("LIVETEST%s", strings.ToUpper(userID.String()[:6]))
	token := fmt.Sprintf("9%05d", time.Now().UnixNano()%100000)
	var instID int64
	if err := pool.QueryRow(ctx, `
		INSERT INTO instruments (exchange, tradingsymbol, instrument_type, lot_size, tick_size)
		VALUES ('NSE', $1, 'EQ', 5, 0.0500)
		RETURNING id
	`, symbol).Scan(&instID); err != nil {
		t.Fatalf("seed instrument: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO instrument_broker_tokens (instrument_id, broker, broker_token, exchange_segment, trading_symbol)
		VALUES ($1::bigint, $2::broker_name, $3, 'NSE_EQ', $1::text)
	`, instID, brokerName, token); err != nil {
		t.Fatalf("seed broker token: %v", err)
	}

	t.Cleanup(func() {
		ctx := context.Background()
		_, _ = pool.Exec(ctx, `DELETE FROM orders WHERE account_id = $1::uuid`, acctID.String())
		_, _ = pool.Exec(ctx, `DELETE FROM trading_accounts WHERE id = $1::uuid`, acctID.String())
		_, _ = pool.Exec(ctx, `DELETE FROM broker_connections WHERE id = $1::uuid`, connID.String())
		_, _ = pool.Exec(ctx, `DELETE FROM instrument_broker_tokens WHERE instrument_id = $1`, instID)
		_, _ = pool.Exec(ctx, `DELETE FROM instruments WHERE id = $1`, instID)
		_, _ = pool.Exec(ctx, `DELETE FROM users WHERE id = $1::uuid`, userID.String())
	})

	return &fixture{
		pool: pool, vault: v,
		loader: &live.Loader{Pool: pool, Vault: v},
		userID: userID, connID: connID, acctID: acctID,
		instID: instID, token: token,
	}
}

func placeRequest(f *fixture, clientOrderID string) broker.PlaceOrderRequest {
	limit := decimal.RequireFromString("100.05")
	return broker.PlaceOrderRequest{
		UserID:        f.userID,
		AccountID:     f.acctID,
		InstrumentID:  f.instID,
		ClientOrderID: clientOrderID,
		Side:          broker.SideBuy,
		OrderType:     broker.OrderTypeLimit,
		ProductType:   broker.ProductMIS,
		Validity:      broker.ValidityDAY,
		Quantity:      10,
		Price:         &limit,
		Source:        broker.SourceTerminal,
	}
}

func TestLoadAccount(t *testing.T) {
	f := seed(t, "ZERODHA")
	ctx := context.Background()

	acct, err := f.loader.LoadAccount(ctx, f.pool, f.acctID, live.BrokerZerodha)
	if err != nil {
		t.Fatalf("load account: %v", err)
	}
	if acct.UserID != f.userID || acct.ConnectionID != f.connID || acct.BrokerName != live.BrokerZerodha {
		t.Fatalf("unexpected account: %+v", acct)
	}

	// Wrong broker on the same account must not resolve.
	if _, err := f.loader.LoadAccount(ctx, f.pool, f.acctID, live.BrokerDhan); !errors.Is(err, broker.ErrAccountNotFound) {
		t.Fatalf("wrong broker: got %v, want ErrAccountNotFound", err)
	}
	// Unknown account.
	if _, err := f.loader.LoadAccount(ctx, f.pool, uuid.New(), live.BrokerZerodha); !errors.Is(err, broker.ErrAccountNotFound) {
		t.Fatalf("unknown account: got %v, want ErrAccountNotFound", err)
	}
	// Nil account id.
	if _, err := f.loader.LoadAccount(ctx, f.pool, uuid.Nil, live.BrokerZerodha); !errors.Is(err, broker.ErrInvalidOrder) {
		t.Fatalf("nil account id: got %v, want ErrInvalidOrder", err)
	}
	// Deactivated account must not resolve.
	if _, err := f.pool.Exec(ctx, `UPDATE trading_accounts SET is_active = FALSE WHERE id = $1::uuid`,
		f.acctID.String()); err != nil {
		t.Fatalf("deactivate: %v", err)
	}
	if _, err := f.loader.LoadAccount(ctx, f.pool, f.acctID, live.BrokerZerodha); !errors.Is(err, broker.ErrAccountNotFound) {
		t.Fatalf("inactive account: got %v, want ErrAccountNotFound", err)
	}
}

func TestLoadCredentialsRoundTrip(t *testing.T) {
	f := seed(t, "DHAN")
	ctx := context.Background()

	acct, err := f.loader.LoadAccount(ctx, f.pool, f.acctID, live.BrokerDhan)
	if err != nil {
		t.Fatalf("load account: %v", err)
	}
	creds, err := f.loader.LoadCredentials(ctx, f.pool, acct)
	if err != nil {
		t.Fatalf("load credentials: %v", err)
	}
	if creds.APIKey != "test-api-key" || creds.APISecret != "test-api-secret" || creds.AccessToken != "test-access-token" {
		t.Fatalf("decrypted credentials do not match seeded plaintext")
	}

	// Tampered ciphertext (wrong bytes) must fail GCM authentication and
	// never return plaintext.
	if _, err := f.pool.Exec(ctx,
		`UPDATE broker_connections SET api_key_ciphertext = decode('deadbeef', 'hex') WHERE id = $1::uuid`,
		f.connID.String()); err != nil {
		t.Fatalf("tamper: %v", err)
	}
	if _, err := f.loader.LoadCredentials(ctx, f.pool, acct); err == nil {
		t.Fatal("tampered ciphertext must not decrypt")
	}
}

func TestLoadCredentialsRequiresToken(t *testing.T) {
	f := seed(t, "ZERODHA")
	ctx := context.Background()

	acct, err := f.loader.LoadAccount(ctx, f.pool, f.acctID, live.BrokerZerodha)
	if err != nil {
		t.Fatalf("load account: %v", err)
	}
	if _, err := f.pool.Exec(ctx, `
		UPDATE broker_connections
		SET access_token_ciphertext = NULL, access_token_nonce = NULL, access_token_key_version = NULL,
		    auth_status = 'PENDING_AUTH'
		WHERE id = $1::uuid`, f.connID.String()); err != nil {
		t.Fatalf("clear token: %v", err)
	}
	if _, err := f.loader.LoadCredentials(ctx, f.pool, acct); !errors.Is(err, broker.ErrAccountNotFound) {
		t.Fatalf("missing token: got %v, want ErrAccountNotFound", err)
	}
}

func TestLoadInstrument(t *testing.T) {
	f := seed(t, "ZERODHA")
	ctx := context.Background()

	inst, err := f.loader.LoadInstrument(ctx, f.pool, f.instID, live.BrokerZerodha)
	if err != nil {
		t.Fatalf("load instrument: %v", err)
	}
	if inst.BrokerToken != f.token || inst.Exchange != "NSE" || inst.Tradingsymbol == "" ||
		inst.LotSize != 5 || !inst.TickSize.Equal(decimal.RequireFromString("0.05")) ||
		inst.ExchangeSegment != "NSE_EQ" {
		t.Fatalf("unexpected instrument: %+v", inst)
	}
	if inst.IsDerivative() {
		t.Fatal("EQ NSE instrument must not be a derivative")
	}

	// Wrong broker has no token row for this instrument.
	if _, err := f.loader.LoadInstrument(ctx, f.pool, f.instID, live.BrokerDhan); !errors.Is(err, broker.ErrInstrumentNotFound) {
		t.Fatalf("missing token: got %v, want ErrInstrumentNotFound", err)
	}
	// Unknown instrument.
	if _, err := f.loader.LoadInstrument(ctx, f.pool, 987654321, live.BrokerZerodha); !errors.Is(err, broker.ErrInstrumentNotFound) {
		t.Fatalf("unknown instrument: got %v, want ErrInstrumentNotFound", err)
	}
	// Inactive instrument.
	if _, err := f.pool.Exec(ctx, `UPDATE instruments SET is_active = FALSE WHERE id = $1`, f.instID); err != nil {
		t.Fatalf("deactivate: %v", err)
	}
	if _, err := f.loader.LoadInstrument(ctx, f.pool, f.instID, live.BrokerZerodha); !errors.Is(err, broker.ErrInstrumentInactive) {
		t.Fatalf("inactive instrument: got %v, want ErrInstrumentInactive", err)
	}
}

func TestResolveInstrumentByToken(t *testing.T) {
	f := seed(t, "DHAN")
	ctx := context.Background()

	id, err := live.ResolveInstrumentByToken(ctx, f.pool, live.BrokerDhan, f.token)
	if err != nil {
		t.Fatalf("resolve token: %v", err)
	}
	if id != f.instID {
		t.Fatalf("resolved %d, want %d", id, f.instID)
	}
	if _, err := live.ResolveInstrumentByToken(ctx, f.pool, live.BrokerDhan, "00000"); err == nil {
		t.Fatal("unknown token must fail")
	}
}

func TestOrderLifecycle(t *testing.T) {
	f := seed(t, "ZERODHA")
	ctx := context.Background()

	// 1. Insert as PENDING_SUBMIT.
	req := placeRequest(f, "cli-life-1")
	if err := broker.ValidatePlaceRequest(&req); err != nil {
		t.Fatalf("validate: %v", err)
	}
	acct, err := f.loader.LoadAccount(ctx, f.pool, f.acctID, live.BrokerZerodha)
	if err != nil {
		t.Fatalf("load account: %v", err)
	}
	orderID, err := live.InsertPending(ctx, f.pool, req, acct)
	if err != nil {
		t.Fatalf("insert pending: %v", err)
	}

	var status string
	if err := f.pool.QueryRow(ctx, `SELECT status::text FROM orders WHERE id = $1::uuid`,
		orderID.String()).Scan(&status); err != nil {
		t.Fatalf("read status: %v", err)
	}
	if status != "PENDING_SUBMIT" {
		t.Fatalf("status = %s, want PENDING_SUBMIT", status)
	}

	// 2. Duplicate client_order_id is rejected before any broker side effect.
	dup := req
	dup.ClientOrderID = "cli-life-1"
	if _, err := live.InsertPending(ctx, f.pool, dup, acct); !errors.Is(err, broker.ErrDuplicateOrder) {
		t.Fatalf("duplicate: got %v, want ErrDuplicateOrder", err)
	}

	// 3. Mark submitted.
	if err := live.MarkSubmitted(ctx, f.pool, f.acctID, orderID, "260000000001"); err != nil {
		t.Fatalf("mark submitted: %v", err)
	}

	// 4. Load and verify the scanned row.
	order, err := live.LoadOrder(ctx, f.pool, f.acctID, orderID)
	if err != nil {
		t.Fatalf("load order: %v", err)
	}
	if order.Status != broker.StatusOpen || order.BrokerOrderID != "260000000001" {
		t.Fatalf("unexpected order: %+v", order)
	}
	if order.Price == nil || !order.Price.Equal(decimal.RequireFromString("100.05")) {
		t.Fatalf("price = %v, want 100.05", order.Price)
	}
	if order.Quantity != 10 || order.FilledQuantity != 0 || order.Validity != broker.ValidityDAY ||
		order.Side != broker.SideBuy || order.ProductType != broker.ProductMIS {
		t.Fatalf("unexpected order fields: %+v", order)
	}
	if order.AckedAt == nil || order.CompletedAt != nil {
		t.Fatalf("expected acked_at set and completed_at nil: %+v", order)
	}

	// 5. Apply a modification (LIMIT order: quantity + price).
	newQty := int64(20)
	newPrice := decimal.RequireFromString("101.10")
	if err := live.ApplyModification(ctx, f.pool, f.acctID, orderID, &newQty, &newPrice, nil); err != nil {
		t.Fatalf("apply modification: %v", err)
	}
	order, err = live.LoadOrder(ctx, f.pool, f.acctID, orderID)
	if err != nil {
		t.Fatalf("load after modification: %v", err)
	}
	if order.Quantity != 20 || order.Price == nil || !order.Price.Equal(decimal.RequireFromString("101.1")) {
		t.Fatalf("modification not applied: %+v", order)
	}

	// 6. Cancel with the remaining quantity.
	if err := live.MarkCancelled(ctx, f.pool, f.acctID, orderID, 20); err != nil {
		t.Fatalf("mark cancelled: %v", err)
	}
	order, err = live.LoadOrder(ctx, f.pool, f.acctID, orderID)
	if err != nil {
		t.Fatalf("load after cancel: %v", err)
	}
	if order.Status != broker.StatusCancelled || order.CancelledQuantity != 20 || order.CompletedAt == nil {
		t.Fatalf("unexpected cancelled order: %+v", order)
	}

	// 7. Cancelling again must fail (terminal state).
	if err := live.MarkCancelled(ctx, f.pool, f.acctID, orderID, 1); err == nil {
		t.Fatal("cancelling a terminal order must fail")
	}
}

func TestRejectionPath(t *testing.T) {
	f := seed(t, "DHAN")
	ctx := context.Background()

	req := placeRequest(f, "cli-reject-1")
	if err := broker.ValidatePlaceRequest(&req); err != nil {
		t.Fatalf("validate: %v", err)
	}
	acct, err := f.loader.LoadAccount(ctx, f.pool, f.acctID, live.BrokerDhan)
	if err != nil {
		t.Fatalf("load account: %v", err)
	}
	orderID, err := live.InsertPending(ctx, f.pool, req, acct)
	if err != nil {
		t.Fatalf("insert pending: %v", err)
	}
	if err := live.MarkRejected(ctx, f.pool, f.acctID, orderID, "insufficient margin"); err != nil {
		t.Fatalf("mark rejected: %v", err)
	}
	order, err := live.LoadOrder(ctx, f.pool, f.acctID, orderID)
	if err != nil {
		t.Fatalf("load rejected order: %v", err)
	}
	if order.Status != broker.StatusRejected || order.RejectReason != "insufficient margin" || order.CompletedAt == nil {
		t.Fatalf("unexpected rejected order: %+v", order)
	}
	// Empty reason falls back to a generic message (reject_reason must be non-blank).
	req2 := placeRequest(f, "cli-reject-2")
	if err := broker.ValidatePlaceRequest(&req2); err != nil {
		t.Fatalf("validate: %v", err)
	}
	orderID2, err := live.InsertPending(ctx, f.pool, req2, acct)
	if err != nil {
		t.Fatalf("insert pending 2: %v", err)
	}
	if err := live.MarkRejected(ctx, f.pool, f.acctID, orderID2, ""); err != nil {
		t.Fatalf("mark rejected with empty reason: %v", err)
	}
}

func TestMPPIntentRoundTrip(t *testing.T) {
	f := seed(t, "ZERODHA")
	ctx := context.Background()

	// Canonical MARKET + protection price must persist as MARKET intent with
	// protection_price set (wire translation happens in the adapter).
	pp := decimal.RequireFromString("250.20")
	req := broker.PlaceOrderRequest{
		UserID:          f.userID,
		AccountID:       f.acctID,
		InstrumentID:    f.instID,
		ClientOrderID:   "cli-mpp-1",
		Side:            broker.SideBuy,
		OrderType:       broker.OrderTypeMarket,
		ProductType:     broker.ProductMIS,
		Validity:        broker.ValidityDAY,
		Quantity:        5,
		ProtectionPrice: &pp,
		Source:          broker.SourceStrategy,
	}
	if err := broker.ValidatePlaceRequest(&req); err != nil {
		t.Fatalf("validate: %v", err)
	}
	acct, err := f.loader.LoadAccount(ctx, f.pool, f.acctID, live.BrokerZerodha)
	if err != nil {
		t.Fatalf("load account: %v", err)
	}
	orderID, err := live.InsertPending(ctx, f.pool, req, acct)
	if err != nil {
		t.Fatalf("insert pending: %v", err)
	}
	var orderType, priceOK, protection string
	if err := f.pool.QueryRow(ctx, `
		SELECT order_type::text, (price IS NULL)::text, protection_price::text
		FROM orders WHERE id = $1::uuid`, orderID.String(),
	).Scan(&orderType, &priceOK, &protection); err != nil {
		t.Fatalf("read order: %v", err)
	}
	if orderType != "MARKET" || priceOK != "true" || protection != "250.2000" {
		t.Fatalf("MPP intent not persisted: type=%s priceNULL=%s protection=%s", orderType, priceOK, protection)
	}
}

func TestValidateInstrumentConstraints(t *testing.T) {
	f := seed(t, "ZERODHA")
	ctx := context.Background()
	inst, err := f.loader.LoadInstrument(ctx, f.pool, f.instID, live.BrokerZerodha)
	if err != nil {
		t.Fatalf("load instrument: %v", err)
	}

	good := decimal.RequireFromString("100.05")
	badTick := decimal.RequireFromString("100.03")

	req := placeRequest(f, "cli-con-1")
	req.Quantity = 10
	if err := live.ValidateInstrumentConstraints(&req, inst); err != nil {
		t.Fatalf("lot-aligned quantity must pass: %v", err)
	}

	req.Quantity = 7
	if err := live.ValidateInstrumentConstraints(&req, inst); !errors.Is(err, broker.ErrInvalidOrder) {
		t.Fatalf("lot-misaligned quantity: got %v, want ErrInvalidOrder", err)
	}

	req.Quantity = 10
	req.Price = &badTick
	if err := live.ValidateInstrumentConstraints(&req, inst); !errors.Is(err, broker.ErrInvalidOrder) {
		t.Fatalf("tick-misaligned price: got %v, want ErrInvalidOrder", err)
	}

	req.Price = &good
	negative := decimal.RequireFromString("-1")
	req.Price = &negative
	if err := live.ValidateInstrumentConstraints(&req, inst); !errors.Is(err, broker.ErrInvalidOrder) {
		t.Fatalf("negative price: got %v, want ErrInvalidOrder", err)
	}
}

func TestLoadOrderScopedToAccount(t *testing.T) {
	f := seed(t, "ZERODHA")
	ctx := context.Background()

	req := placeRequest(f, "cli-scope-1")
	if err := broker.ValidatePlaceRequest(&req); err != nil {
		t.Fatalf("validate: %v", err)
	}
	acct, err := f.loader.LoadAccount(ctx, f.pool, f.acctID, live.BrokerZerodha)
	if err != nil {
		t.Fatalf("load account: %v", err)
	}
	orderID, err := live.InsertPending(ctx, f.pool, req, acct)
	if err != nil {
		t.Fatalf("insert pending: %v", err)
	}
	// Reading with a different (non-existent) account must not leak the order.
	if _, err := live.LoadOrder(ctx, f.pool, uuid.New(), orderID); !errors.Is(err, broker.ErrOrderNotFound) {
		t.Fatalf("cross-account read: got %v, want ErrOrderNotFound", err)
	}
}
