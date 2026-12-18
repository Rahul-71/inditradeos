package execution_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/shopspring/decimal"

	"inditradeos/oms-go/internal/audit"
	"inditradeos/oms-go/internal/broker"
	"inditradeos/oms-go/internal/execution"
	"inditradeos/oms-go/internal/rms"
	"inditradeos/oms-go/internal/testutil"
)

type fakeAdapter struct {
	mu        sync.Mutex
	pool      *pgxpool.Pool
	placed    []broker.PlaceOrderRequest
	failNext  error
	nextID    int
	cancelled []uuid.UUID
}

func (f *fakeAdapter) Broker() broker.Broker { return broker.BrokerPaper }

func (f *fakeAdapter) PlaceOrder(_ context.Context, req broker.PlaceOrderRequest) (broker.Order, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failNext != nil {
		err := f.failNext
		f.failNext = nil
		return broker.Order{}, err
	}
	f.placed = append(f.placed, req)
	f.nextID++
	brokerOrderID := "FAKE-" + uuid.NewString()[:8]
	orderID := uuid.New()
	if f.pool != nil {
		_, err := f.pool.Exec(context.Background(), `
			INSERT INTO orders (
				id, user_id, account_id, trading_mode, execution_broker, instrument_id,
				client_order_id, broker_order_id, side, order_type, product_type,
				validity, quantity, status, source
			) VALUES (
				$1::uuid, $2::uuid, $3::uuid, 'PAPER', 'PAPER', $4,
				$5, $6, $7::order_side, $8::order_type, $9::product_type,
				$10::order_validity, $11, 'OPEN', $12::order_source
			)
		`, orderID.String(), req.UserID.String(), req.AccountID.String(), req.InstrumentID,
			req.ClientOrderID, brokerOrderID, string(req.Side), string(req.OrderType),
			string(req.ProductType), string(req.Validity), req.Quantity, string(req.Source))
		if err != nil {
			return broker.Order{}, err
		}
	}
	return broker.Order{
		ID:            orderID,
		UserID:        req.UserID,
		AccountID:     req.AccountID,
		InstrumentID:  req.InstrumentID,
		ClientOrderID: req.ClientOrderID,
		BrokerOrderID: brokerOrderID,
		Side:          req.Side,
		OrderType:     req.OrderType,
		ProductType:   req.ProductType,
		Status:        broker.StatusOpen,
		Quantity:      req.Quantity,
	}, nil
}

func (f *fakeAdapter) ModifyOrder(context.Context, broker.ModifyOrderRequest) (broker.Order, error) {
	return broker.Order{}, nil
}
func (f *fakeAdapter) CancelOrder(_ context.Context, req broker.CancelOrderRequest) (broker.Order, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cancelled = append(f.cancelled, req.OrderID)
	return broker.Order{ID: req.OrderID, Status: broker.StatusCancelled}, nil
}
func (f *fakeAdapter) GetOrder(context.Context, uuid.UUID, uuid.UUID) (broker.Order, error) {
	return broker.Order{}, broker.ErrOrderNotFound
}
func (f *fakeAdapter) GetFunds(context.Context, uuid.UUID) (broker.Funds, error) {
	return broker.Funds{}, nil
}
func (f *fakeAdapter) GetPositions(context.Context, uuid.UUID, time.Time) ([]broker.Position, error) {
	return nil, nil
}

func TestExecutionPlaceApprovedDispatchAndAuditChain(t *testing.T) {
	pool := testutil.Pool(t)
	ctx := context.Background()
	user := testutil.NewUser(t, pool, "500000")
	instID := testutil.SeedInstrument(t, pool, testutil.InstrumentSpec{Exchange: "NSE", Type: "EQ"})
	fake := &fakeAdapter{pool: pool}
	now := time.Date(2026, 12, 17, 4, 0, 0, 0, time.UTC)
	engine := rms.NewEngine(pool, rms.Config{MaxOrderQuantity: 1000, MISEntryCutoffMinutes: 910})
	auditor := audit.NewWriter(pool)
	service := execution.NewService(pool, map[broker.Broker]broker.Adapter{broker.BrokerPaper: fake}, engine, auditor)

	res, err := service.Place(ctx, execution.PlaceRequest{
		UserID: user.UserID, AccountID: user.AccountID, InstrumentID: instID,
		ClientOrderID: "exec-ok-1", Side: broker.SideBuy, OrderType: broker.OrderTypeMarket,
		ProductType: broker.ProductCNC, Validity: broker.ValidityDAY, Quantity: 10,
		Source: broker.SourceTerminal, LTP: testutil.MD(t, "100"), Now: now,
	})
	if err != nil {
		t.Fatalf("Place: %v", err)
	}
	if res.Rejected || len(res.Orders) != 1 || len(fake.placed) != 1 {
		t.Fatalf("result = %+v, placed = %d", res, len(fake.placed))
	}
	if fake.placed[0].Quantity != 10 || fake.placed[0].ClientOrderID != "exec-ok-1" {
		t.Fatalf("dispatched = %+v", fake.placed[0])
	}

	rows, err := pool.Query(ctx, `
		SELECT event_type FROM audit_events
		WHERE account_id = $1::uuid ORDER BY id
	`, user.AccountID.String())
	if err != nil {
		t.Fatalf("load audit: %v", err)
	}
	var events []string
	for rows.Next() {
		var ev string
		if err := rows.Scan(&ev); err != nil {
			t.Fatalf("scan audit: %v", err)
		}
		events = append(events, ev)
	}
	rows.Close()
	want := []string{audit.EventRMSCheckPassed, audit.EventOrderDispatched, audit.EventBrokerAck}
	if len(events) < 3 || events[len(events)-3] != want[0] || events[len(events)-2] != want[1] || events[len(events)-1] != want[2] {
		t.Fatalf("audit chain = %v, want suffix %v", events, want)
	}
	var placed int
	if err := pool.QueryRow(ctx, `
		SELECT orders_placed FROM account_daily_stats
		WHERE account_id = $1::uuid AND trade_date = '2026-12-17'
	`, user.AccountID.String()).Scan(&placed); err != nil {
		t.Fatalf("load daily stats: %v", err)
	}
	if placed != 1 {
		t.Fatalf("orders_placed = %d, want 1", placed)
	}
}

func TestExecutionRejectsOnRMSWithPersistedOrderAndAudit(t *testing.T) {
	pool := testutil.Pool(t)
	ctx := context.Background()
	user := testutil.NewUser(t, pool, "500000")
	instID := testutil.SeedInstrument(t, pool, testutil.InstrumentSpec{Exchange: "NSE", Type: "EQ"})
	fake := &fakeAdapter{pool: pool}
	now := time.Date(2026, 12, 17, 4, 0, 0, 0, time.UTC)
	engine := rms.NewEngine(pool, rms.Config{MaxOrderQuantity: 5, MISEntryCutoffMinutes: 910})
	auditor := audit.NewWriter(pool)
	service := execution.NewService(pool, map[broker.Broker]broker.Adapter{broker.BrokerPaper: fake}, engine, auditor)

	res, err := service.Place(ctx, execution.PlaceRequest{
		UserID: user.UserID, AccountID: user.AccountID, InstrumentID: instID,
		ClientOrderID: "exec-fat-1", Side: broker.SideBuy, OrderType: broker.OrderTypeMarket,
		ProductType: broker.ProductCNC, Validity: broker.ValidityDAY, Quantity: 10,
		Source: broker.SourceTerminal, LTP: testutil.MD(t, "100"), Now: now,
	})
	if err != nil {
		t.Fatalf("Place: %v", err)
	}
	if !res.Rejected || res.RMS.Code != rms.CodeFatFingerQuantity || len(res.Orders) != 0 {
		t.Fatalf("result = %+v", res)
	}
	if len(fake.placed) != 0 {
		t.Fatalf("adapter called on RMS rejection: %+v", fake.placed)
	}
	var status, reason string
	if err := pool.QueryRow(ctx, `
		SELECT status::text, COALESCE(reject_reason, '') FROM orders
		WHERE account_id = $1::uuid AND client_order_id = 'exec-fat-1'
	`, user.AccountID.String()).Scan(&status, &reason); err != nil {
		t.Fatalf("load rejected order: %v", err)
	}
	if status != "RISK_REJECTED" || !strings.Contains(reason, rms.CodeFatFingerQuantity) {
		t.Fatalf("order status=%s reason=%q", status, reason)
	}
	var failedEvents int
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM audit_events
		WHERE account_id = $1::uuid AND event_type = 'RMS_CHECK_FAILED'
	`, user.AccountID.String()).Scan(&failedEvents); err != nil {
		t.Fatalf("count audit: %v", err)
	}
	if failedEvents != 1 {
		t.Fatalf("RMS_CHECK_FAILED events = %d", failedEvents)
	}

	// Kill switch active rejects immediately.
	if _, err := pool.Exec(ctx, `UPDATE kill_switch_state SET is_active = TRUE, activated_at = now() WHERE user_id = $1::uuid`, user.UserID.String()); err != nil {
		t.Fatalf("activate kill switch: %v", err)
	}
	res, err = service.Place(ctx, execution.PlaceRequest{
		UserID: user.UserID, AccountID: user.AccountID, InstrumentID: instID,
		ClientOrderID: "exec-ks-1", Side: broker.SideBuy, OrderType: broker.OrderTypeMarket,
		ProductType: broker.ProductCNC, Validity: broker.ValidityDAY, Quantity: 1,
		Source: broker.SourceTerminal, LTP: testutil.MD(t, "100"), Now: now,
	})
	if err != nil {
		t.Fatalf("Place under kill switch: %v", err)
	}
	if !res.Rejected || res.RMS.Code != rms.CodeKillSwitchActive {
		t.Fatalf("kill switch result = %+v", res)
	}
}

func TestExecutionSlicesFreezeQuantityIntoChildOrders(t *testing.T) {
	pool := testutil.Pool(t)
	ctx := context.Background()
	user := testutil.NewUser(t, pool, "500000")
	optID := testutil.SeedInstrument(t, pool, testutil.InstrumentSpec{
		Exchange: "NFO", Type: "CE", Underlying: "NIFTY", OptionType: "CE", Expiry: "2026-12-31",
		Strike: "25000", LotSize: 50, TickSize: "0.0500", FreezeQuantity: 200,
	})
	fake := &fakeAdapter{pool: pool}
	now := time.Date(2026, 12, 17, 4, 0, 0, 0, time.UTC)
	engine := rms.NewEngine(pool, rms.Config{MaxOrderQuantity: 100000, MISEntryCutoffMinutes: 910})
	auditor := audit.NewWriter(pool)
	service := execution.NewService(pool, map[broker.Broker]broker.Adapter{broker.BrokerPaper: fake}, engine, auditor)

	baseID := "NIFTY-ATM-CE-" + strings.Repeat("x", 57)
	res, err := service.Place(ctx, execution.PlaceRequest{
		UserID: user.UserID, AccountID: user.AccountID, InstrumentID: optID,
		ClientOrderID: baseID, Side: broker.SideBuy, OrderType: broker.OrderTypeMarket,
		ProductType: broker.ProductNRML, Validity: broker.ValidityDAY, Quantity: 450,
		Source: broker.SourceTerminal, LTP: testutil.MD(t, "100"), Now: now,
	})
	if err != nil {
		t.Fatalf("Place: %v", err)
	}
	if len(res.Orders) != 3 || len(fake.placed) != 3 {
		t.Fatalf("orders=%d placed=%d, want 3 slices", len(res.Orders), len(fake.placed))
	}
	wantQty := []int64{200, 200, 50}
	for i, req := range fake.placed {
		if req.Quantity != wantQty[i] {
			t.Fatalf("slice %d qty = %d, want %d", i, req.Quantity, wantQty[i])
		}
		if len(req.ClientOrderID) > 80 {
			t.Fatalf("slice %d client order id length = %d", i, len(req.ClientOrderID))
		}
		if !strings.HasSuffix(req.ClientOrderID, "-"+string(rune('1'+i))) {
			t.Fatalf("slice %d client order id = %q", i, req.ClientOrderID)
		}
	}
	var slicedEvents int
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM audit_events WHERE account_id = $1::uuid AND event_type = 'ORDER_SLICED'
	`, user.AccountID.String()).Scan(&slicedEvents); err != nil {
		t.Fatalf("count ORDER_SLICED: %v", err)
	}
	if slicedEvents != 1 {
		t.Fatalf("ORDER_SLICED events = %d", slicedEvents)
	}
}

func TestExecutionAdapterFailureAuditedAndReturned(t *testing.T) {
	pool := testutil.Pool(t)
	ctx := context.Background()
	user := testutil.NewUser(t, pool, "500000")
	instID := testutil.SeedInstrument(t, pool, testutil.InstrumentSpec{Exchange: "NSE", Type: "EQ"})
	fake := &fakeAdapter{pool: pool, failNext: errors.New("broker unavailable")}
	now := time.Date(2026, 12, 17, 4, 0, 0, 0, time.UTC)
	engine := rms.NewEngine(pool, rms.Config{MaxOrderQuantity: 1000, MISEntryCutoffMinutes: 910})
	auditor := audit.NewWriter(pool)
	service := execution.NewService(pool, map[broker.Broker]broker.Adapter{broker.BrokerPaper: fake}, engine, auditor)

	res, err := service.Place(ctx, execution.PlaceRequest{
		UserID: user.UserID, AccountID: user.AccountID, InstrumentID: instID,
		ClientOrderID: "exec-fail-1", Side: broker.SideBuy, OrderType: broker.OrderTypeMarket,
		ProductType: broker.ProductCNC, Validity: broker.ValidityDAY, Quantity: 1,
		Source: broker.SourceTerminal, LTP: testutil.MD(t, "100"), Now: now,
	})
	if err == nil || !strings.Contains(err.Error(), "broker unavailable") {
		t.Fatalf("err = %v, want broker unavailable", err)
	}
	if len(res.Orders) != 0 {
		t.Fatalf("orders = %+v", res.Orders)
	}
	var rejectedEvents int
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM audit_events WHERE account_id = $1::uuid AND event_type = 'ORDER_REJECTED'
	`, user.AccountID.String()).Scan(&rejectedEvents); err != nil {
		t.Fatalf("count ORDER_REJECTED: %v", err)
	}
	if rejectedEvents != 1 {
		t.Fatalf("ORDER_REJECTED events = %d", rejectedEvents)
	}
	_ = decimal.Zero
}
