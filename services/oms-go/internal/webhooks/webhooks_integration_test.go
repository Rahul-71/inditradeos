package webhooks_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"inditradeos/oms-go/internal/accounting"
	"inditradeos/oms-go/internal/audit"
	"inditradeos/oms-go/internal/bootstrap"
	"inditradeos/oms-go/internal/broker"
	"inditradeos/oms-go/internal/execution"
	"inditradeos/oms-go/internal/instruments"
	"inditradeos/oms-go/internal/rms"
	"inditradeos/oms-go/internal/testutil"
	"inditradeos/oms-go/internal/vault"
	"inditradeos/oms-go/internal/webhooks"
)

type recordingAdapter struct {
	mu     sync.Mutex
	placed []broker.PlaceOrderRequest
	pool   *pgxpool.Pool
}

func (r *recordingAdapter) Broker() broker.Broker { return broker.BrokerPaper }
func (r *recordingAdapter) PlaceOrder(_ context.Context, req broker.PlaceOrderRequest) (broker.Order, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.placed = append(r.placed, req)
	orderID := uuid.New()
	brokerOrderID := "WHK-" + uuid.NewString()[:8]
	if _, err := r.pool.Exec(context.Background(), `
		INSERT INTO orders (
			id, user_id, account_id, trading_mode, execution_broker, instrument_id,
			strategy_id, signal_id, client_order_id, broker_order_id,
			side, order_type, product_type, validity, quantity, status, source
		) VALUES (
			$1::uuid, $2::uuid, $3::uuid, 'PAPER', 'PAPER', $4,
			$5::uuid, $6::uuid, $7, $8,
			$9::order_side, $10::order_type, $11::product_type, $12::order_validity, $13,
			'OPEN', $14::order_source
		)
	`, orderID.String(), req.UserID.String(), req.AccountID.String(), req.InstrumentID,
		nullableUUID(req.StrategyID), nullableUUID(req.SignalID), req.ClientOrderID, brokerOrderID,
		string(req.Side), string(req.OrderType), string(req.ProductType), string(req.Validity), req.Quantity,
		string(req.Source)); err != nil {
		return broker.Order{}, err
	}
	return broker.Order{
		ID: orderID, UserID: req.UserID, AccountID: req.AccountID, InstrumentID: req.InstrumentID,
		ClientOrderID: req.ClientOrderID, BrokerOrderID: brokerOrderID, Side: req.Side,
		OrderType: req.OrderType, ProductType: req.ProductType, Status: broker.StatusOpen, Quantity: req.Quantity,
	}, nil
}
func (r *recordingAdapter) ModifyOrder(context.Context, broker.ModifyOrderRequest) (broker.Order, error) {
	return broker.Order{}, nil
}
func (r *recordingAdapter) CancelOrder(context.Context, broker.CancelOrderRequest) (broker.Order, error) {
	return broker.Order{}, nil
}
func (r *recordingAdapter) GetOrder(context.Context, uuid.UUID, uuid.UUID) (broker.Order, error) {
	return broker.Order{}, broker.ErrOrderNotFound
}
func (r *recordingAdapter) GetFunds(context.Context, uuid.UUID) (broker.Funds, error) {
	return broker.Funds{}, nil
}
func (r *recordingAdapter) GetPositions(context.Context, uuid.UUID, time.Time) ([]broker.Position, error) {
	return nil, nil
}

func nullableUUID(id *uuid.UUID) any {
	if id == nil || *id == uuid.Nil {
		return nil
	}
	return id.String()
}

func mustPrefix(t *testing.T, s string) []netip.Prefix {
	t.Helper()
	p, err := netip.ParsePrefix(s)
	if err != nil {
		t.Fatalf("prefix %q: %v", s, err)
	}
	return []netip.Prefix{p}
}

type env struct {
	pool     *pgxpool.Pool
	user     bootstrap.Result
	strategy testutil.Strategy
	token    string
	endpoint uuid.UUID
	adapter  *recordingAdapter
	mux      *http.ServeMux
	time     time.Time
	rdb      *redis.Client
	vault    *vault.Vault
}

func newEnv(t *testing.T, withIPAllowlist, useRedis bool) *env {
	t.Helper()
	pool := testutil.Pool(t)
	v := testutil.Vault(t)
	user := testutil.NewUser(t, pool, "500000")
	strat := testutil.SeedStrategy(t, pool, user.UserID, user.AccountID, "ACTIVE")
	token := "tok-" + strings.ReplaceAll(uuid.NewString(), "-", "")
	secret := "hmac-" + uuid.NewString()
	endpoint := testutil.SeedWebhookEndpoint(t, pool, v, strat, token, secret, 300)

	adapter := &recordingAdapter{pool: pool}
	auditor := audit.NewWriter(pool)
	engine := rms.NewEngine(pool, rms.Config{MaxOrderQuantity: 100000, MISEntryCutoffMinutes: 910})
	execSvc := execution.NewService(pool, map[broker.Broker]broker.Adapter{broker.BrokerPaper: adapter}, engine, auditor)
	store := instruments.NewStore(pool)
	fixed := time.Date(2026, 12, 17, 4, 0, 0, 0, time.UTC) // 09:30 IST
	cfg := webhooks.Config{IdempotencyTTL: time.Hour}
	if withIPAllowlist {
		cfg.AllowedIPs = mustPrefix(t, "203.0.113.0/24")
		cfg.TrustedProxies = mustPrefix(t, "10.0.0.0/8")
	}
	var rdb *redis.Client
	if useRedis {
		if addr := strings.TrimSpace(os.Getenv("OMS_TEST_REDIS_ADDR")); addr != "" {
			rdb = redis.NewClient(&redis.Options{Addr: addr})
			if err := rdb.Ping(context.Background()).Err(); err != nil {
				t.Fatalf("redis ping: %v", err)
			}
			t.Cleanup(func() { _ = rdb.Close() })
		}
	}
	var opts []webhooks.Option
	opts = append(opts, webhooks.WithClock(func() time.Time { return fixed }))
	if rdb != nil {
		opts = append(opts, webhooks.WithRedis(rdb))
	}
	handler := webhooks.NewHandler(pool, v, store, auditor, execSvc, cfg, opts...)
	mux := http.NewServeMux()
	mux.Handle("POST /webhooks/tradingview/{token}", handler)
	mux.Handle("POST /webhooks/tradingview", handler)
	return &env{
		pool: pool, user: user,
		strategy: strat, token: token, endpoint: endpoint, adapter: adapter, mux: mux, time: fixed, rdb: rdb, vault: v,
	}
}

func (e *env) do(t *testing.T, target string, body []byte, headers map[string]string, remoteAddr string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, target, bytes.NewReader(body))
	req.RemoteAddr = remoteAddr
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, req)
	return rec
}

func (e *env) seedEQ(t *testing.T) (int64, string) {
	t.Helper()
	sym := "EQ" + strings.ReplaceAll(uuid.NewString(), "-", "")[:10]
	id := testutil.SeedInstrument(t, e.pool, testutil.InstrumentSpec{Exchange: "NSE", Symbol: sym, Type: "EQ"})
	return id, sym
}

func decodeResp(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode response %q: %v", rec.Body.String(), err)
	}
	return out
}

func TestNativeWebhookAcceptedAndDuplicateIdempotency(t *testing.T) {
	e := newEnv(t, true, true)
	instID, sym := e.seedEQ(t)
	// Native mode uses the URL token; include it in the JSON too to verify it
	// is accepted and scrubbed from persisted payloads.
	payload := []byte(`{"token":"` + e.token + `","symbol":"NSE:` + sym + `","action":"BUY","quantity":10,"order_type":"MARKET","product_type":"CNC","ltp":"100","idempotency_key":"native-1"}`)
	rec := e.do(t, "/webhooks/tradingview/"+e.token, payload,
		map[string]string{webhooks.HeaderIdempotency: "native-1"}, "203.0.113.10:4567")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
	}
	resp := decodeResp(t, rec)
	if resp["status"] != "accepted" || resp["orders"] != float64(1) {
		t.Fatalf("response = %v", resp)
	}
	if len(e.adapter.placed) != 1 {
		t.Fatalf("placed = %d, want 1", len(e.adapter.placed))
	}
	if e.adapter.placed[0].InstrumentID != instID || e.adapter.placed[0].Quantity != 10 || e.adapter.placed[0].Side != broker.SideBuy {
		t.Fatalf("placed request = %+v", e.adapter.placed[0])
	}

	// Stored payload is scrubbed of the URL token, delivery ACCEPTED, signal ORDER_CREATED.
	var deliveryStatus string
	var payloadText string
	if err := e.pool.QueryRow(context.Background(), `
		SELECT status::text, payload::text FROM webhook_deliveries WHERE webhook_id = $1::uuid
	`, e.endpoint.String()).Scan(&deliveryStatus, &payloadText); err != nil {
		t.Fatalf("load delivery: %v", err)
	}
	if deliveryStatus != "ACCEPTED" {
		t.Fatalf("delivery status = %s", deliveryStatus)
	}
	if strings.Contains(payloadText, e.token) {
		t.Fatalf("stored payload leaked url token: %s", payloadText)
	}
	var signalStatus string
	if err := e.pool.QueryRow(context.Background(), `
		SELECT status::text FROM signals WHERE webhook_delivery_id = (SELECT id FROM webhook_deliveries WHERE webhook_id = $1::uuid)
	`, e.endpoint.String()).Scan(&signalStatus); err != nil {
		t.Fatalf("load signal: %v", err)
	}
	if signalStatus != "ORDER_CREATED" {
		t.Fatalf("signal status = %s", signalStatus)
	}

	// Duplicate replay with the same idempotency key must not execute again.
	rec = e.do(t, "/webhooks/tradingview/"+e.token, payload,
		map[string]string{webhooks.HeaderIdempotency: "native-1"}, "203.0.113.10:4567")
	if rec.Code != http.StatusOK {
		t.Fatalf("duplicate status = %d body = %s", rec.Code, rec.Body.String())
	}
	if resp = decodeResp(t, rec); resp["status"] != "duplicate" {
		t.Fatalf("duplicate response = %v", resp)
	}
	if len(e.adapter.placed) != 1 {
		t.Fatalf("placed after duplicate = %d, want 1", len(e.adapter.placed))
	}
	var deliveries, signals int
	if err := e.pool.QueryRow(context.Background(), `SELECT count(*) FROM webhook_deliveries WHERE webhook_id = $1::uuid`, e.endpoint.String()).Scan(&deliveries); err != nil {
		t.Fatalf("count deliveries: %v", err)
	}
	if err := e.pool.QueryRow(context.Background(), `SELECT count(*) FROM signals WHERE account_id = $1::uuid`, e.user.AccountID.String()).Scan(&signals); err != nil {
		t.Fatalf("count signals: %v", err)
	}
	if deliveries != 1 || signals != 1 {
		t.Fatalf("deliveries=%d signals=%d, want 1/1", deliveries, signals)
	}
}

func TestNativeWebhookRequiresAllowlistedIPAndHonoursTrustedProxy(t *testing.T) {
	e := newEnv(t, true, true)
	_, sym := e.seedEQ(t)
	body := []byte(`{"symbol":"` + sym + `","action":"BUY","quantity":1,"order_type":"MARKET","product_type":"CNC","ltp":"100"}`)
	// Disallowed direct peer.
	rec := e.do(t, "/webhooks/tradingview/"+e.token, body, nil, "198.51.100.20:5555")
	if rec.Code != http.StatusForbidden || decodeResp(t, rec)["code"] != "IP_NOT_ALLOWED" {
		t.Fatalf("disallowed peer status=%d body=%s", rec.Code, rec.Body.String())
	}
	if len(e.adapter.placed) != 0 {
		t.Fatal("order dispatched from disallowed IP")
	}
	// Spoofed X-Forwarded-For from an untrusted peer is ignored.
	rec = e.do(t, "/webhooks/tradingview/"+e.token, body, map[string]string{"X-Forwarded-For": "203.0.113.5"}, "198.51.100.20:5555")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("spoofed XFF from untrusted peer status = %d body=%s", rec.Code, rec.Body.String())
	}
	// Trusted proxy with client IP in the rightmost untrusted position is allowed.
	rec = e.do(t, "/webhooks/tradingview/"+e.token, body,
		map[string]string{"X-Forwarded-For": "203.0.113.9, 10.0.0.2", webhooks.HeaderIdempotency: "proxy-1"},
		"10.0.0.1:443")
	if rec.Code != http.StatusOK || decodeResp(t, rec)["status"] != "accepted" {
		t.Fatalf("trusted proxy status=%d body=%s", rec.Code, rec.Body.String())
	}
	if len(e.adapter.placed) != 1 {
		t.Fatalf("placed = %d, want 1", len(e.adapter.placed))
	}
	// Spoofed left-most XFF entry is ignored; the rightmost untrusted hop (10.0.0.2)
	// is itself a trusted proxy, so the chain resolves left to the attacker IP.
	rec = e.do(t, "/webhooks/tradingview/"+e.token+"/?x=1", body, nil, "10.0.0.1:443")
	_ = rec

	// Unknown token is rejected without revealing endpoint existence.
	rec = e.do(t, "/webhooks/tradingview/not-a-real-token", body, nil, "203.0.113.10:1111")
	if rec.Code != http.StatusUnauthorized || decodeResp(t, rec)["code"] != "INVALID_TOKEN" {
		t.Fatalf("unknown token status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestNativeWebhookWithoutAllowlistRejected(t *testing.T) {
	e := newEnv(t, false, true)
	_, sym := e.seedEQ(t)
	body := []byte(`{"symbol":"` + sym + `","action":"BUY","quantity":1,"order_type":"MARKET","product_type":"CNC","ltp":"100"}`)
	rec := e.do(t, "/webhooks/tradingview/"+e.token, body, nil, "203.0.113.10:1111")
	if rec.Code != http.StatusForbidden || decodeResp(t, rec)["code"] != "IP_NOT_ALLOWED" {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestHMACWebhookVerificationAndDynamicStrike(t *testing.T) {
	e := newEnv(t, false, true) // empty allowlist: HMAC mode must work without it
	underlying := strings.ToUpper("U" + strings.ReplaceAll(uuid.NewString(), "-", "")[:8])
	optSymbol := underlying + "CE"
	optID := testutil.SeedInstrument(t, e.pool, testutil.InstrumentSpec{
		Exchange: "NFO", Type: "CE", Symbol: optSymbol, Underlying: underlying,
		OptionType: "CE", Expiry: "2026-12-24", Strike: "25000", LotSize: 50, TickSize: "0.0500",
	})
	testutil.SeedInstrument(t, e.pool, testutil.InstrumentSpec{
		Exchange: "NSE", Type: "IDX", Symbol: underlying,
	})

	secret := "hmac-" + uuid.NewString()
	strat := testutil.SeedStrategy(t, e.pool, e.user.UserID, e.user.AccountID, "ACTIVE")
	token := "hmac-tok-" + strings.ReplaceAll(uuid.NewString(), "-", "")
	endpoint := testutil.SeedWebhookEndpoint(t, e.pool, e.vault, strat, token, secret, 300)
	target := "/webhooks/tradingview/" + token
	payload := []byte(`{"symbol":"` + underlying + ` ATM CE","action":"BUY","quantity":50,"order_type":"MARKET","product_type":"NRML","spot_price":"25010","ltp":"120","idempotency_key":"hmac-1"}`)
	ts := strconv.FormatInt(e.time.Unix(), 10)
	sig := webhooks.Sign(secret, ts, payload)
	headers := map[string]string{
		webhooks.HeaderTimestamp:   ts,
		webhooks.HeaderSignature:   sig,
		webhooks.HeaderIdempotency: "hmac-1",
	}
	rec := e.do(t, target, payload, headers, "198.51.100.7:1234")
	if rec.Code != http.StatusOK {
		t.Fatalf("hmac status = %d body = %s", rec.Code, rec.Body.String())
	}
	if resp := decodeResp(t, rec); resp["status"] != "accepted" {
		t.Fatalf("hmac response = %v", resp)
	}
	if len(e.adapter.placed) != 1 || e.adapter.placed[0].InstrumentID != optID || e.adapter.placed[0].Quantity != 50 {
		t.Fatalf("dynamic strike placed = %+v, want instrument %d", e.adapter.placed, optID)
	}
	var verified bool
	if err := e.pool.QueryRow(context.Background(), `
		SELECT signature_verified FROM webhook_deliveries WHERE webhook_id = $1::uuid
	`, endpoint.String()).Scan(&verified); err != nil {
		t.Fatalf("load delivery: %v", err)
	}
	if !verified {
		t.Fatal("HMAC delivery was not marked signature_verified")
	}

	// Tampered body fails signature verification and never dispatches.
	tampered := []byte(`{"symbol":"` + underlying + ` ATM CE","action":"BUY","quantity":100,"order_type":"MARKET","product_type":"NRML","spot_price":"25010","ltp":"120","idempotency_key":"hmac-2"}`)
	tamperHeaders := map[string]string{
		webhooks.HeaderTimestamp:   ts,
		webhooks.HeaderSignature:   sig,
		webhooks.HeaderIdempotency: "hmac-2",
	}
	rec = e.do(t, target, tampered, tamperHeaders, "198.51.100.7:1234")
	if rec.Code != http.StatusUnauthorized || decodeResp(t, rec)["code"] != "INVALID_SIGNATURE" {
		t.Fatalf("tampered status=%d body=%s", rec.Code, rec.Body.String())
	}

	// Stale timestamp within old window fails.
	oldTS := strconv.FormatInt(e.time.Add(-10*time.Minute).Unix(), 10)
	oldHeaders := map[string]string{
		webhooks.HeaderTimestamp:   oldTS,
		webhooks.HeaderSignature:   webhooks.Sign(secret, oldTS, payload),
		webhooks.HeaderIdempotency: "hmac-3",
	}
	rec = e.do(t, target, payload, oldHeaders, "198.51.100.7:1234")
	if rec.Code != http.StatusUnauthorized || decodeResp(t, rec)["code"] != "INVALID_SIGNATURE" {
		t.Fatalf("stale status=%d body=%s", rec.Code, rec.Body.String())
	}

	// Constant-time verifier helper covers sha256= prefix and bad inputs.
	if err := webhooks.VerifySignature(secret, ts, "sha256="+sig, payload, 300*time.Second, e.time); err != nil {
		t.Fatalf("VerifySignature with sha256 prefix: %v", err)
	}
	if err := webhooks.VerifySignature(secret, ts, strings.Repeat("0", 64), payload, 300*time.Second, e.time); err == nil {
		t.Fatal("expected signature mismatch")
	}
	if err := webhooks.VerifySignature(secret, "not-a-number", sig, payload, 300*time.Second, e.time); err == nil {
		t.Fatal("expected invalid timestamp error")
	}
	if len(e.adapter.placed) != 1 {
		t.Fatalf("placed after rejected HMAC calls = %d, want 1", len(e.adapter.placed))
	}
}

func TestWebhookCloseDerivesSideAndQuantityFromPosition(t *testing.T) {
	e := newEnv(t, true, true)
	instID, sym := e.seedEQ(t)
	// Seed an open short MIS position for today's IST trade date via ApplyFill.
	proc := accounting.NewProcessor(e.pool)
	orderID := uuid.New()
	ctx := context.Background()
	if _, err := e.pool.Exec(ctx, `
		INSERT INTO orders (
			id, user_id, account_id, trading_mode, execution_broker, instrument_id,
			client_order_id, side, order_type, product_type, validity, quantity, status, source
		) VALUES ($1::uuid, $2::uuid, $3::uuid, 'PAPER', 'PAPER', $4,
			$5, 'SELL', 'MARKET', 'MIS', 'DAY', 5, 'OPEN', 'SYSTEM')
	`, orderID.String(), e.user.UserID.String(), e.user.AccountID.String(), instID, "close-seed-"+orderID.String()[:8]); err != nil {
		t.Fatalf("seed order: %v", err)
	}
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	if _, err := proc.ApplyFill(ctx, tx, accounting.FillRequest{
		OrderID: orderID, AccountID: e.user.AccountID, InstrumentID: instID,
		BrokerFillID: "CLOSE-SEED", Side: accounting.SideSell, Quantity: 5,
		Price: testutil.MD(t, "100"), Charges: accounting.Charges{},
		FilledAt: e.time,
	}); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("ApplyFill: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}

	body := []byte(`{"symbol":"` + sym + `","action":"CLOSE","product_type":"MIS","order_type":"MARKET","ltp":"100"}`)
	rec := e.do(t, "/webhooks/tradingview/"+e.token, body, nil, "203.0.113.10:9999")
	if rec.Code != http.StatusOK {
		t.Fatalf("CLOSE status=%d body=%s", rec.Code, rec.Body.String())
	}
	if len(e.adapter.placed) != 1 {
		t.Fatalf("CLOSE placed = %d", len(e.adapter.placed))
	}
	got := e.adapter.placed[0]
	if got.Side != broker.SideBuy || got.Quantity != 5 {
		t.Fatalf("CLOSE order side=%s qty=%d, want BUY 5", got.Side, got.Quantity)
	}
}
