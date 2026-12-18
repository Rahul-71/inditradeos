package reconcile_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/shopspring/decimal"

	"inditradeos/oms-go/internal/audit"
	"inditradeos/oms-go/internal/broker"
	"inditradeos/oms-go/internal/broker/dhan"
	"inditradeos/oms-go/internal/broker/kite"
	"inditradeos/oms-go/internal/broker/live"
	"inditradeos/oms-go/internal/reconcile"
	"inditradeos/oms-go/internal/testutil"
	"inditradeos/oms-go/internal/vault"
)

var ist = time.FixedZone("IST", 5*3600+30*60)

// ---- shared test harness --------------------------------------------------

type harness struct {
	pool    *pgxpool.Pool
	vault   *vault.Vault
	userID  uuid.UUID
	acctID  uuid.UUID
	instID  int64
	broker  broker.Broker
	kiteSrv *httptest.Server
	dhanSrv *httptest.Server
	lookup  *reconcile.RESTLookup
	rec     *reconcile.Reconciler
	auditor *audit.Writer
}

func seedHarness(t *testing.T, broker broker.Broker) *harness {
	t.Helper()
	pool := testutil.Pool(t)
	v := testutil.Vault(t)
	ctx := context.Background()

	userID := uuid.New()
	if _, err := pool.Exec(ctx, `
		INSERT INTO users (id, email, password_hash)
		VALUES ($1::uuid, $2, 'x')
	`, userID.String(), fmt.Sprintf("recon-%s-%s@test.local", strings.ToLower(string(broker)), userID.String()[:8])); err != nil {
		t.Fatalf("seed user: %v", err)
	}

	connID := uuid.New()
	keyEnv, err := v.Encrypt([]byte("test-api-key"), mustAAD(t, connID, userID, string(broker), "api_key"))
	if err != nil {
		t.Fatalf("encrypt api_key: %v", err)
	}
	secEnv, err := v.Encrypt([]byte("test-api-secret"), mustAAD(t, connID, userID, string(broker), "api_secret"))
	if err != nil {
		t.Fatalf("encrypt api_secret: %v", err)
	}
	tokEnv, err := v.Encrypt([]byte("test-access-token"), mustAAD(t, connID, userID, string(broker), "access_token"))
	if err != nil {
		t.Fatalf("encrypt access_token: %v", err)
	}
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
	`, connID.String(), userID.String(), broker, "test conn",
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
	`, acctID.String(), userID.String(), "live test account", broker, connID.String()); err != nil {
		t.Fatalf("seed trading account: %v", err)
	}

	symbol := "RECON" + strings.ToUpper(userID.String()[:6])
	instID := testutil.SeedInstrument(t, pool, testutil.InstrumentSpec{
		Exchange: "NSE", Symbol: symbol, Type: "EQ", LotSize: 1, TickSize: "0.0500",
	})

	// Seed daily stats so the accounting processor can resolve day_start_equity
	// for live-account reconciled fills.
	if _, err := pool.Exec(ctx, `
		INSERT INTO account_daily_stats (account_id, trade_date, day_start_equity, orders_placed)
		VALUES ($1::uuid, '2026-12-17', 500000, 0)
	`, acctID.String()); err != nil {
		t.Fatalf("seed daily stats: %v", err)
	}

	h := &harness{pool: pool, vault: v, userID: userID, acctID: acctID, instID: instID, broker: broker}
	h.auditor = audit.NewWriter(pool)
	t.Cleanup(func() {
		ctx := context.Background()
		_, _ = pool.Exec(ctx, `DELETE FROM orders WHERE account_id = $1::uuid`, acctID.String())
		_, _ = pool.Exec(ctx, `DELETE FROM trading_accounts WHERE id = $1::uuid`, acctID.String())
		_, _ = pool.Exec(ctx, `DELETE FROM broker_connections WHERE id = $1::uuid`, connID.String())
		_, _ = pool.Exec(ctx, `DELETE FROM instruments WHERE id = $1`, instID)
		_, _ = pool.Exec(ctx, `DELETE FROM users WHERE id = $1::uuid`, userID.String())
		if h.kiteSrv != nil {
			h.kiteSrv.Close()
		}
		if h.dhanSrv != nil {
			h.dhanSrv.Close()
		}
	})
	return h
}

func mustAAD(t *testing.T, connID, userID uuid.UUID, broker, field string) []byte {
	t.Helper()
	aad, err := vault.BrokerCredentialAAD(connID, userID, broker, field)
	if err != nil {
		t.Fatalf("AAD: %v", err)
	}
	return aad
}

func (h *harness) startKiteMock(t *testing.T, orders map[string]kite.Order) {
	t.Helper()
	mu := &sync.Mutex{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		path := r.URL.Path
		if strings.HasPrefix(path, "/orders/") && r.Method == http.MethodGet {
			id := strings.TrimPrefix(path, "/orders/")
			if id == "orders" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			ord, ok := orders[id]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(map[string]any{"status": "error", "error_type": "OrderNotFound", "code": 1003, "message": "order not found"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": ord})
			return
		}
		if path == "/orders" && r.Method == http.MethodGet {
			list := make([]kite.Order, 0, len(orders))
			for _, o := range orders {
				list = append(list, o)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": list})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	h.kiteSrv = srv
	h.lookup = reconcile.NewRESTLookup(h.pool, h.vault, reconcile.WithKiteBaseURL(srv.URL))
	h.rec = reconcile.NewReconciler(h.pool, h.lookup, h.auditor, reconcile.WithClock(func() time.Time { return time.Date(2026, 12, 17, 4, 0, 0, 0, time.UTC) }))
}

func (h *harness) startDhanMock(t *testing.T, orders map[string]dhan.OrderDetail) {
	t.Helper()
	mu := &sync.Mutex{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		path := r.URL.Path
		switch {
		case strings.HasPrefix(path, "/orders/external/") && r.Method == http.MethodGet:
			corr := strings.TrimPrefix(path, "/orders/external/")
			for _, od := range orders {
				if od.CorrelationID == corr {
					_ = json.NewEncoder(w).Encode(od)
					return
				}
			}
			w.WriteHeader(http.StatusNotFound)
			return
		case strings.HasPrefix(path, "/orders/") && r.Method == http.MethodGet:
			id := strings.TrimPrefix(path, "/orders/")
			if id == "orders" {
				break
			}
			if od, ok := orders[id]; ok {
				_ = json.NewEncoder(w).Encode(od)
				return
			}
			w.WriteHeader(http.StatusNotFound)
			return
		case path == "/orders" && r.Method == http.MethodGet:
			list := make([]dhan.OrderDetail, 0, len(orders))
			for _, od := range orders {
				list = append(list, od)
			}
			_ = json.NewEncoder(w).Encode(list)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	h.dhanSrv = srv
	h.lookup = reconcile.NewRESTLookup(h.pool, h.vault, reconcile.WithDhanBaseURL(srv.URL))
	h.rec = reconcile.NewReconciler(h.pool, h.lookup, h.auditor, reconcile.WithClock(func() time.Time { return time.Date(2026, 12, 17, 4, 0, 0, 0, time.UTC) }))
}

func (h *harness) insertPENDINGOrder(t *testing.T, clientOrderID string, brokerOrderID string, qty int64, side broker.Side, product broker.ProductType) uuid.UUID {
	t.Helper()
	id := uuid.New()
	var brokerID any
	if brokerOrderID != "" {
		brokerID = brokerOrderID
	}
	_, err := h.pool.Exec(context.Background(), `
		INSERT INTO orders (
			id, user_id, account_id, trading_mode, execution_broker, instrument_id,
			client_order_id, broker_order_id, side, order_type, product_type,
			validity, quantity, filled_quantity, status, source
		) VALUES (
			$1::uuid, $2::uuid, $3::uuid, 'LIVE', $4::broker_name, $5,
			$6, $7, $8::order_side, 'MARKET', $9::product_type, 'DAY', $10, 0,
			'PENDING_SUBMIT', 'SYSTEM'
		)
	`, id.String(), h.userID.String(), h.acctID.String(), h.broker, h.instID,
		clientOrderID, brokerID, string(side), string(product), qty)
	if err != nil {
		t.Fatalf("insert PENDING_SUBMIT order: %v", err)
	}
	return id
}

func (h *harness) insertOPENOrder(t *testing.T, clientOrderID string, brokerOrderID string, qty int64, side broker.Side, product broker.ProductType, filled int64, avgPrice string) uuid.UUID {
	t.Helper()
	id := uuid.New()
	var avg any
	if avgPrice != "" {
		d := testutil.MD(t, avgPrice)
		avg = d.StringFixed(4)
	}
	_, err := h.pool.Exec(context.Background(), `
		INSERT INTO orders (
			id, user_id, account_id, trading_mode, execution_broker, instrument_id,
			client_order_id, broker_order_id, side, order_type, product_type,
			validity, quantity, filled_quantity, average_fill_price, status, source
		) VALUES (
			$1::uuid, $2::uuid, $3::uuid, 'LIVE', $4::broker_name, $5,
			$6, $7, $8::order_side, 'MARKET', $9::product_type, 'DAY', $10, $11,
			$12, 'OPEN', 'SYSTEM'
		)
	`, id.String(), h.userID.String(), h.acctID.String(), h.broker, h.instID,
		clientOrderID, brokerOrderID, string(side), string(product), qty, filled, avg)
	if err != nil {
		t.Fatalf("insert OPEN order: %v", err)
	}
	return id
}

func (h *harness) statusOf(t *testing.T, orderID uuid.UUID) broker.OrderStatus {
	t.Helper()
	var s string
	if err := h.pool.QueryRow(context.Background(), `SELECT status::text FROM orders WHERE id = $1::uuid`, orderID.String()).Scan(&s); err != nil {
		t.Fatalf("load status: %v", err)
	}
	return broker.OrderStatus(s)
}

func (h *harness) filledOf(t *testing.T, orderID uuid.UUID) int64 {
	t.Helper()
	var f int64
	if err := h.pool.QueryRow(context.Background(), `SELECT filled_quantity FROM orders WHERE id = $1::uuid`, orderID.String()).Scan(&f); err != nil {
		t.Fatalf("load filled: %v", err)
	}
	return f
}

func (h *harness) brokerOrderIDOf(t *testing.T, orderID uuid.UUID) string {
	t.Helper()
	var b string
	if err := h.pool.QueryRow(context.Background(), `SELECT COALESCE(broker_order_id, '') FROM orders WHERE id = $1::uuid`, orderID.String()).Scan(&b); err != nil {
		t.Fatalf("load broker_order_id: %v", err)
	}
	return b
}

func (h *harness) countAudit(t *testing.T, accountID uuid.UUID, eventType string) int {
	t.Helper()
	var n int
	if err := h.pool.QueryRow(context.Background(), `
		SELECT count(*) FROM audit_events WHERE account_id = $1::uuid AND event_type = $2
	`, accountID.String(), eventType).Scan(&n); err != nil {
		t.Fatalf("count audit %s: %v", eventType, err)
	}
	return n
}

// ---- tests ----------------------------------------------------------------

func TestReconcilePendingSubmitToFilled(t *testing.T) {
	h := seedHarness(t, broker.BrokerZerodha)
	ctx := context.Background()

	orderID := h.insertPENDINGOrder(t, "PEND-1", "BROKER-123", 10, broker.SideBuy, broker.ProductMIS)

	kiteOrders := map[string]kite.Order{
		"BROKER-123": {
			OrderID:           "BROKER-123",
			Tradingsymbol:     "RECONTEST",
			TransactionType:   "BUY",
			Quantity:          10,
			FilledQuantity:    10,
			AveragePrice:      testutil.MD(t, "100.05"),
			Status:            "COMPLETE",
			StatusMessage:     "",
			OrderTimestamp:    "2026-12-17 09:30:00",
			ExchangeTimestamp: "2026-12-17 09:30:00",
		},
	}
	h.startKiteMock(t, kiteOrders)

	state, err := h.rec.ReconcileOrder(ctx, h.acctID, orderID)
	if err != nil {
		t.Fatalf("ReconcileOrder: %v", err)
	}
	if state.Status != broker.StatusFilled || !state.Terminal {
		t.Fatalf("broker state = %+v", state)
	}
	if state.FilledQty != 10 {
		t.Fatalf("filled qty = %d", state.FilledQty)
	}
	if h.statusOf(t, orderID) != broker.StatusFilled {
		t.Fatalf("local status = %s", h.statusOf(t, orderID))
	}
	if h.filledOf(t, orderID) != 10 {
		t.Fatalf("local filled = %d", h.filledOf(t, orderID))
	}
	if h.brokerOrderIDOf(t, orderID) != "BROKER-123" {
		t.Fatalf("broker_order_id = %q", h.brokerOrderIDOf(t, orderID))
	}
	if h.countAudit(t, h.acctID, audit.EventOrderFilled) != 1 {
		t.Fatalf("expected 1 ORDER_FILLED audit, got %d", h.countAudit(t, h.acctID, audit.EventOrderFilled))
	}

	// The fill must flow through unified accounting: position + daily stats.
	var netQty int64
	var avg any
	if err := h.pool.QueryRow(ctx, `
		SELECT net_quantity, COALESCE(avg_price::text, '')
		FROM positions WHERE account_id = $1::uuid AND instrument_id = $2
	`, h.acctID.String(), h.instID).Scan(&netQty, &avg); err != nil {
		t.Fatalf("load position: %v", err)
	}
	if netQty != 10 {
		t.Fatalf("position net qty = %d", netQty)
	}
	if avg == nil || avg.(string) == "" {
		t.Fatalf("position avg price missing")
	}
}

func TestReconcileOpenToRejected(t *testing.T) {
	h := seedHarness(t, broker.BrokerZerodha)
	ctx := context.Background()

	orderID := h.insertOPENOrder(t, "REJ-1", "BROKER-REJ", 5, broker.SideSell, broker.ProductMIS, 0, "")

	kiteOrders := map[string]kite.Order{
		"BROKER-REJ": {
			OrderID:           "BROKER-REJ",
			Tradingsymbol:     "RECONTEST",
			TransactionType:   "SELL",
			Quantity:          5,
			FilledQuantity:    0,
			AveragePrice:      decimal.Zero,
			Status:            "REJECTED",
			StatusMessage:     "Insufficient margin",
			OrderTimestamp:    "2026-12-17 09:30:00",
			ExchangeTimestamp: "2026-12-17 09:30:00",
		},
	}
	h.startKiteMock(t, kiteOrders)

	state, err := h.rec.ReconcileOrder(ctx, h.acctID, orderID)
	if err != nil {
		t.Fatalf("ReconcileOrder: %v", err)
	}
	if state.Status != broker.StatusRejected || !state.Terminal {
		t.Fatalf("broker state = %+v", state)
	}
	if h.statusOf(t, orderID) != broker.StatusRejected {
		t.Fatalf("local status = %s", h.statusOf(t, orderID))
	}
	var reason string
	if err := h.pool.QueryRow(ctx, `SELECT COALESCE(reject_reason, '') FROM orders WHERE id = $1::uuid`, orderID.String()).Scan(&reason); err != nil {
		t.Fatalf("load reject reason: %v", err)
	}
	if !strings.Contains(reason, "Insufficient margin") {
		t.Fatalf("reject reason = %q", reason)
	}
	if h.countAudit(t, h.acctID, audit.EventOrderRejected) != 1 {
		t.Fatalf("expected 1 ORDER_REJECTED audit, got %d", h.countAudit(t, h.acctID, audit.EventOrderRejected))
	}
}

func TestReconcileOpenToCancelled(t *testing.T) {
	h := seedHarness(t, broker.BrokerZerodha)
	ctx := context.Background()

	orderID := h.insertOPENOrder(t, "CAN-1", "BROKER-CAN", 8, broker.SideBuy, broker.ProductCNC, 3, "100.00")

	kiteOrders := map[string]kite.Order{
		"BROKER-CAN": {
			OrderID:           "BROKER-CAN",
			Tradingsymbol:     "RECONTEST",
			TransactionType:   "BUY",
			Quantity:          8,
			FilledQuantity:    3,
			CancelledQuantity: 5,
			AveragePrice:      testutil.MD(t, "100.00"),
			Status:            "CANCELLED",
			StatusMessage:     "",
			OrderTimestamp:    "2026-12-17 09:30:00",
			ExchangeTimestamp: "2026-12-17 09:30:00",
		},
	}
	h.startKiteMock(t, kiteOrders)

	state, err := h.rec.ReconcileOrder(ctx, h.acctID, orderID)
	if err != nil {
		t.Fatalf("ReconcileOrder: %v", err)
	}
	if state.Status != broker.StatusCancelled || !state.Terminal {
		t.Fatalf("broker state = %+v", state)
	}
	if h.statusOf(t, orderID) != broker.StatusCancelled {
		t.Fatalf("local status = %s", h.statusOf(t, orderID))
	}
	if h.filledOf(t, orderID) != 3 {
		t.Fatalf("local filled = %d", h.filledOf(t, orderID))
	}
	var cancelled int64
	if err := h.pool.QueryRow(ctx, `SELECT cancelled_quantity FROM orders WHERE id = $1::uuid`, orderID.String()).Scan(&cancelled); err != nil {
		t.Fatalf("load cancelled qty: %v", err)
	}
	if cancelled != 5 {
		t.Fatalf("cancelled qty = %d", cancelled)
	}
	if h.countAudit(t, h.acctID, audit.EventOrderCancelled) != 1 {
		t.Fatalf("expected 1 ORDER_CANCELLED audit, got %d", h.countAudit(t, h.acctID, audit.EventOrderCancelled))
	}
}

func TestReconcileKiteViaGetOrdersTagMatch(t *testing.T) {
	h := seedHarness(t, broker.BrokerZerodha)
	ctx := context.Background()

	orderID := h.insertPENDINGOrder(t, "TAG-ORDER-1", "", 4, broker.SideBuy, broker.ProductMIS)

	tag := kite.KiteTag("TAG-ORDER-1")
	kiteOrders := map[string]kite.Order{
		"BROKER-TAG": {
			OrderID:           "BROKER-TAG",
			Tradingsymbol:     "RECONTEST",
			TransactionType:   "BUY",
			Quantity:          4,
			FilledQuantity:    4,
			AveragePrice:      testutil.MD(t, "99.50"),
			Status:            "COMPLETE",
			StatusMessage:     "",
			OrderTimestamp:    "2026-12-17 09:30:00",
			ExchangeTimestamp: "2026-12-17 09:30:00",
			Tag:               tag,
		},
		"BROKER-DECOY": {
			OrderID:           "BROKER-DECOY",
			Tradingsymbol:     "RECONTEST",
			TransactionType:   "SELL",
			Quantity:          2,
			FilledQuantity:    2,
			AveragePrice:      testutil.MD(t, "200.00"),
			Status:            "COMPLETE",
			StatusMessage:     "",
			OrderTimestamp:    "2026-12-17 09:30:00",
			ExchangeTimestamp: "2026-12-17 09:30:00",
			Tag:               "OTHER-TAG",
		},
	}
	h.startKiteMock(t, kiteOrders)

	state, err := h.rec.ReconcileOrder(ctx, h.acctID, orderID)
	if err != nil {
		t.Fatalf("ReconcileOrder: %v", err)
	}
	if state.BrokerOrderID != "BROKER-TAG" {
		t.Fatalf("broker_order_id = %q, want BROKER-TAG", state.BrokerOrderID)
	}
	if h.statusOf(t, orderID) != broker.StatusFilled {
		t.Fatalf("local status = %s", h.statusOf(t, orderID))
	}
	if h.brokerOrderIDOf(t, orderID) != "BROKER-TAG" {
		t.Fatalf("broker_order_id persisted = %q", h.brokerOrderIDOf(t, orderID))
	}
}

func TestReconcileOrderNotFoundStaysPending(t *testing.T) {
	h := seedHarness(t, broker.BrokerZerodha)
	ctx := context.Background()

	orderID := h.insertPENDINGOrder(t, "NF-1", "", 1, broker.SideBuy, broker.ProductMIS)

	h.startKiteMock(t, map[string]kite.Order{})

	_, err := h.rec.ReconcileOrder(ctx, h.acctID, orderID)
	if !errors.Is(err, reconcile.ErrNotFound) {
		t.Fatalf("err = %v, want reconcile.ErrNotFound", err)
	}
	if h.statusOf(t, orderID) != broker.StatusPendingSubmit {
		t.Fatalf("local status = %s, want PENDING_SUBMIT", h.statusOf(t, orderID))
	}
}

func TestReconcileNoDowngradeTerminal(t *testing.T) {
	h := seedHarness(t, broker.BrokerZerodha)
	ctx := context.Background()

	orderID := h.insertOPENOrder(t, "ND-1", "BROKER-ND", 2, broker.SideBuy, broker.ProductMIS, 2, "100.00")
	if _, err := h.pool.Exec(ctx, `UPDATE orders SET status = 'FILLED' WHERE id = $1::uuid`, orderID.String()); err != nil {
		t.Fatalf("set filled: %v", err)
	}

	kiteOrders := map[string]kite.Order{
		"BROKER-ND": {
			OrderID:           "BROKER-ND",
			Tradingsymbol:     "RECONTEST",
			TransactionType:   "BUY",
			Quantity:          2,
			FilledQuantity:    1,
			AveragePrice:      testutil.MD(t, "100.00"),
			Status:            "OPEN",
			StatusMessage:     "",
			OrderTimestamp:    "2026-12-17 09:30:00",
			ExchangeTimestamp: "2026-12-17 09:30:00",
		},
	}
	h.startKiteMock(t, kiteOrders)

	if _, err := h.rec.ReconcileOrder(ctx, h.acctID, orderID); err != nil {
		t.Fatalf("ReconcileOrder: %v", err)
	}
	if h.statusOf(t, orderID) != broker.StatusFilled {
		t.Fatalf("local status = %s, want FILLED (no downgrade)", h.statusOf(t, orderID))
	}
}

func TestReconcileDhanByCorrelationID(t *testing.T) {
	h := seedHarness(t, broker.BrokerDhan)
	ctx := context.Background()

	orderID := h.insertPENDINGOrder(t, "DHAN-CORR-1", "", 25, broker.SideSell, broker.ProductNRML)

	dhanOrders := map[string]dhan.OrderDetail{
		"DHAN-1": {
			OrderID:         "DHAN-1",
			CorrelationID:   "DHAN-CORR-1",
			OrderStatus:     dhan.OrderStatusTraded,
			TransactionType: "SELL",
			Quantity:        25,
			FilledQty:       25,
			TradedQuantity:  25,
			TradedPrice:     testutil.MD(t, "120.25"),
		},
	}
	h.startDhanMock(t, dhanOrders)

	state, err := h.rec.ReconcileOrder(ctx, h.acctID, orderID)
	if err != nil {
		t.Fatalf("ReconcileOrder: %v", err)
	}
	if state.Status != broker.StatusFilled || !state.Terminal {
		t.Fatalf("broker state = %+v", state)
	}
	if h.statusOf(t, orderID) != broker.StatusFilled {
		t.Fatalf("local status = %s", h.statusOf(t, orderID))
	}
	if h.filledOf(t, orderID) != 25 {
		t.Fatalf("local filled = %d", h.filledOf(t, orderID))
	}
	if h.countAudit(t, h.acctID, audit.EventOrderFilled) != 1 {
		t.Fatalf("expected 1 ORDER_FILLED audit")
	}
}

func TestReconcileDhanRejected(t *testing.T) {
	h := seedHarness(t, broker.BrokerDhan)
	ctx := context.Background()

	orderID := h.insertOPENOrder(t, "DHAN-REJ-1", "DHAN-R1", 10, broker.SideBuy, broker.ProductMIS, 0, "")

	dhanOrders := map[string]dhan.OrderDetail{
		"DHAN-R1": {
			OrderID:             "DHAN-R1",
			CorrelationID:       "DHAN-REJ-1",
			OrderStatus:         dhan.OrderStatusRejected,
			TransactionType:     "BUY",
			Quantity:            10,
			FilledQty:           0,
			OmsErrorCode:        "1005",
			OmsErrorDescription: "Invalid price",
		},
	}
	h.startDhanMock(t, dhanOrders)

	state, err := h.rec.ReconcileOrder(ctx, h.acctID, orderID)
	if err != nil {
		t.Fatalf("ReconcileOrder: %v", err)
	}
	if state.Status != broker.StatusRejected || !state.Terminal {
		t.Fatalf("broker state = %+v", state)
	}
	if h.statusOf(t, orderID) != broker.StatusRejected {
		t.Fatalf("local status = %s", h.statusOf(t, orderID))
	}
	var reason string
	if err := h.pool.QueryRow(ctx, `SELECT COALESCE(reject_reason, '') FROM orders WHERE id = $1::uuid`, orderID.String()).Scan(&reason); err != nil {
		t.Fatalf("load reject reason: %v", err)
	}
	if !strings.Contains(reason, "Invalid price") {
		t.Fatalf("reject reason = %q", reason)
	}
	if h.countAudit(t, h.acctID, audit.EventOrderRejected) != 1 {
		t.Fatalf("expected 1 ORDER_REJECTED audit")
	}
}

func TestReconcileOnceScansLiveOrders(t *testing.T) {
	h := seedHarness(t, broker.BrokerZerodha)
	ctx := context.Background()

	o1 := h.insertPENDINGOrder(t, "SCAN-1", "", 2, broker.SideBuy, broker.ProductMIS)
	o2 := h.insertPENDINGOrder(t, "SCAN-2", "", 3, broker.SideSell, broker.ProductMIS)

	kiteOrders := map[string]kite.Order{
		"BROKER-S1": {OrderID: "BROKER-S1", TransactionType: "BUY", Quantity: 2, FilledQuantity: 2, AveragePrice: testutil.MD(t, "50.00"), Status: "COMPLETE", Tag: kite.KiteTag("SCAN-1")},
		"BROKER-S2": {OrderID: "BROKER-S2", TransactionType: "SELL", Quantity: 3, FilledQuantity: 3, AveragePrice: testutil.MD(t, "51.00"), Status: "COMPLETE", Tag: kite.KiteTag("SCAN-2")},
	}
	h.startKiteMock(t, kiteOrders)

	n, err := h.rec.ReconcileOnce(ctx)
	if err != nil {
		t.Fatalf("ReconcileOnce: %v", err)
	}
	if n != 2 {
		t.Fatalf("ReconcileOnce = %d, want 2", n)
	}
	if h.statusOf(t, o1) != broker.StatusFilled || h.statusOf(t, o2) != broker.StatusFilled {
		t.Fatalf("orders not both filled: %s / %s", h.statusOf(t, o1), h.statusOf(t, o2))
	}
}

// ---- Kite postback -------------------------------------------------------

func kitePostbackBody(orderID, orderTimestamp, apiSecret string) []byte {
	sum := sha256.Sum256([]byte(orderID + orderTimestamp + apiSecret))
	return []byte(fmt.Sprintf(`{"order_id":"%s","order_timestamp":"%s","status":"COMPLETE","checksum":"%s"}`, orderID, orderTimestamp, hex.EncodeToString(sum[:])))
}

func TestKitePostbackChecksumThenReconcile(t *testing.T) {
	h := seedHarness(t, broker.BrokerZerodha)

	orderID := h.insertPENDINGOrder(t, "KPB-1", "BROKER-KPB", 7, broker.SideBuy, broker.ProductMIS)

	kiteOrders := map[string]kite.Order{
		"BROKER-KPB": {OrderID: "BROKER-KPB", TransactionType: "BUY", Quantity: 7, FilledQuantity: 7, AveragePrice: testutil.MD(t, "200.00"), Status: "COMPLETE", Tag: kite.KiteTag("KPB-1")},
	}
	h.startKiteMock(t, kiteOrders)

	ts := "2026-12-17 09:30:00"
	body := kitePostbackBody("BROKER-KPB", ts, "test-api-secret")

	mux := http.NewServeMux()
	mux.HandleFunc("/webhooks/broker/kite", func(w http.ResponseWriter, r *http.Request) {
		handler := reconcile.NewPostbackHandler(h.pool, &live.Loader{Pool: h.pool, Vault: h.vault}, h.rec, h.auditor,
			reconcile.PostbackConfig{})
		handler.ServeKitePostback(w, r)
	})
	tsServer := httptest.NewServer(mux)
	defer tsServer.Close()

	req := httptest.NewRequest(http.MethodPost, tsServer.URL+"/webhooks/broker/kite", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = "203.0.113.10:443"
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("postback status = %d body = %s", rec.Code, rec.Body.String())
	}
	if h.statusOf(t, orderID) != broker.StatusFilled {
		t.Fatalf("local status = %s, want FILLED", h.statusOf(t, orderID))
	}
	if h.countAudit(t, h.acctID, audit.EventOrderFilled) != 1 {
		t.Fatalf("expected ORDER_FILLED audit after postback")
	}
}

func TestKitePostbackBadChecksumRejected(t *testing.T) {
	h := seedHarness(t, broker.BrokerZerodha)

	// Insert an order so the lookup finds candidates (checksum mismatch is checked after order match).
	h.insertPENDINGOrder(t, "KPB-BAD", "BROKER-BAD", 5, broker.SideBuy, broker.ProductMIS)

	body := []byte(`{"order_id":"BROKER-BAD","order_timestamp":"2026-12-17 09:30:00","status":"COMPLETE","checksum":"deadbeef"}`)

	mux := http.NewServeMux()
	mux.HandleFunc("/webhooks/broker/kite", func(w http.ResponseWriter, r *http.Request) {
		handler := reconcile.NewPostbackHandler(h.pool, &live.Loader{Pool: h.pool, Vault: h.vault}, h.rec, h.auditor,
			reconcile.PostbackConfig{})
		handler.ServeKitePostback(w, r)
	})
	tsServer := httptest.NewServer(mux)
	defer tsServer.Close()

	req := httptest.NewRequest(http.MethodPost, tsServer.URL+"/webhooks/broker/kite", strings.NewReader(string(body)))
	req.RemoteAddr = "203.0.113.10:443"
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("postback status = %d body = %s, want 401", rec.Code, rec.Body.String())
	}
	if h.countAudit(t, h.acctID, audit.EventPostbackRejected) != 1 {
		t.Fatalf("expected POSTBACK_REJECTED audit, got %d", h.countAudit(t, h.acctID, audit.EventPostbackRejected))
	}
}

// ---- Dhan postback -------------------------------------------------------

func TestDhanPostbackAllowlistAndCorrelation(t *testing.T) {
	h := seedHarness(t, broker.BrokerDhan)

	orderID := h.insertPENDINGOrder(t, "DPB-1", "", 12, broker.SideBuy, broker.ProductCNC)

	dhanOrders := map[string]dhan.OrderDetail{
		"DPB-1": {OrderID: "DPB-1", CorrelationID: "DPB-1", OrderStatus: dhan.OrderStatusTraded, TransactionType: "BUY", Quantity: 12, FilledQty: 12, TradedQuantity: 12, TradedPrice: testutil.MD(t, "75.00")},
	}
	h.startDhanMock(t, dhanOrders)

	allowedIP, _ := netip.ParsePrefix("203.0.113.0/24")
	trusted, _ := netip.ParsePrefix("10.0.0.0/8")

	body := []byte(`{"orderId":"DPB-1","correlationId":"DPB-1","orderStatus":"TRADED","filled_qty":12,"tradedQuantity":12,"tradedPrice":"75.00"}`)

	mux := http.NewServeMux()
	mux.HandleFunc("/webhooks/broker/dhan", func(w http.ResponseWriter, r *http.Request) {
		handler := reconcile.NewPostbackHandler(h.pool, &live.Loader{Pool: h.pool, Vault: h.vault}, h.rec, h.auditor,
			reconcile.PostbackConfig{AllowedIPs: []netip.Prefix{allowedIP}, TrustedProxies: []netip.Prefix{trusted}})
		handler.ServeDhanPostback(w, r)
	})
	tsServer := httptest.NewServer(mux)
	defer tsServer.Close()

	req := httptest.NewRequest(http.MethodPost, tsServer.URL+"/webhooks/broker/dhan", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = "203.0.113.10:443"
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("postback status = %d body = %s", rec.Code, rec.Body.String())
	}
	if h.statusOf(t, orderID) != broker.StatusFilled {
		t.Fatalf("local status = %s, want FILLED", h.statusOf(t, orderID))
	}
}

func TestDhanPostbackDisallowedIPRejected(t *testing.T) {
	h := seedHarness(t, broker.BrokerDhan)

	allowedIP, _ := netip.ParsePrefix("203.0.113.0/24")

	body := []byte(`{"orderId":"DPB-X","orderStatus":"TRADED"}`)

	mux := http.NewServeMux()
	mux.HandleFunc("/webhooks/broker/dhan", func(w http.ResponseWriter, r *http.Request) {
		handler := reconcile.NewPostbackHandler(h.pool, &live.Loader{Pool: h.pool, Vault: h.vault}, h.rec, h.auditor,
			reconcile.PostbackConfig{AllowedIPs: []netip.Prefix{allowedIP}})
		handler.ServeDhanPostback(w, r)
	})
	tsServer := httptest.NewServer(mux)
	defer tsServer.Close()

	req := httptest.NewRequest(http.MethodPost, tsServer.URL+"/webhooks/broker/dhan", strings.NewReader(string(body)))
	req.RemoteAddr = "198.51.100.20:443" // not allowlisted
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("postback status = %d body = %s, want 403", rec.Code, rec.Body.String())
	}
}

// ---- option setters -------------------------------------------------------

func TestReconcileOptionSetters(t *testing.T) {
	r := reconcile.NewReconciler(nil, nil, nil)
	_ = r
	// Verify the option types compile and are non-nil.
	_ = reconcile.WithClock(func() time.Time { return time.Time{} })
	_ = reconcile.WithInterval(time.Second)
	_ = reconcile.WithLogger(nil)
	_ = reconcile.WithDayStartEquity(func(ctx context.Context, accountID uuid.UUID, tradeDate string) (decimal.Decimal, error) {
		return decimal.Zero, nil
	})
}

// ---- accounting side-effect test -----------------------------------------

func TestReconcileAppliesFillThroughAccounting(t *testing.T) {
	h := seedHarness(t, broker.BrokerZerodha)
	ctx := context.Background()

	orderID := h.insertPENDINGOrder(t, "ACC-1", "", 10, broker.SideBuy, broker.ProductMIS)

	kiteOrders := map[string]kite.Order{
		"BROKER-ACC": {OrderID: "BROKER-ACC", TransactionType: "BUY", Quantity: 10, FilledQuantity: 10, AveragePrice: testutil.MD(t, "100.00"), Status: "COMPLETE", Tag: kite.KiteTag("ACC-1")},
	}
	h.startKiteMock(t, kiteOrders)

	if _, err := h.rec.ReconcileOrder(ctx, h.acctID, orderID); err != nil {
		t.Fatalf("ReconcileOrder: %v", err)
	}

	var netQty int64
	var avg any
	if err := h.pool.QueryRow(ctx, `
		SELECT net_quantity, COALESCE(avg_price::text, '')
		FROM positions WHERE account_id = $1::uuid AND instrument_id = $2
	`, h.acctID.String(), h.instID).Scan(&netQty, &avg); err != nil {
		t.Fatalf("load position: %v", err)
	}
	if netQty != 10 {
		t.Fatalf("net qty = %d", netQty)
	}
	if avg == nil || avg.(string) == "" {
		t.Fatal("avg price missing on position")
	}

	var realized, charges string
	var openPos int
	if err := h.pool.QueryRow(ctx, `
		SELECT COALESCE(realized_pnl::text,'0'), COALESCE(charges_paid::text,'0'), open_positions
		FROM account_daily_stats WHERE account_id = $1::uuid
	`, h.acctID.String()).Scan(&realized, &charges, &openPos); err != nil {
		t.Fatalf("load daily stats: %v", err)
	}
	if openPos != 1 {
		t.Fatalf("open_positions = %d, want 1", openPos)
	}
	_ = realized
	_ = charges
}
