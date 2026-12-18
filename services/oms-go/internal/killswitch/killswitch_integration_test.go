package killswitch_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"inditradeos/oms-go/internal/audit"
	"inditradeos/oms-go/internal/broker"
	"inditradeos/oms-go/internal/execution"
	"inditradeos/oms-go/internal/killswitch"
	"inditradeos/oms-go/internal/rms"
	"inditradeos/oms-go/internal/testutil"
)

var ist = time.FixedZone("IST", 5*3600+30*60)

type fakeAdapter struct {
	mu        sync.Mutex
	pool      *pgxpool.Pool
	cancelled []uuid.UUID
	placed    []broker.PlaceOrderRequest
	cancelErr error
}

func (f *fakeAdapter) Broker() broker.Broker { return broker.BrokerPaper }

func (f *fakeAdapter) PlaceOrder(ctx context.Context, req broker.PlaceOrderRequest) (broker.Order, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.placed = append(f.placed, req)
	orderID := uuid.New()
	brokerOrderID := "KS-" + uuid.NewString()[:8]
	_, err := f.pool.Exec(ctx, `
		INSERT INTO orders (
			id, user_id, account_id, trading_mode, execution_broker, instrument_id,
			strategy_id, client_order_id, broker_order_id,
			side, order_type, product_type, validity, quantity, status, source
		) VALUES (
			$1::uuid, $2::uuid, $3::uuid, 'PAPER', 'PAPER', $4,
			$5::uuid, $6, $7,
			$8::order_side, $9::order_type, $10::product_type, $11::order_validity, $12,
			'OPEN', $13::order_source
		)
	`, orderID.String(), req.UserID.String(), req.AccountID.String(), req.InstrumentID,
		nullableUUID(req.StrategyID), req.ClientOrderID, brokerOrderID,
		string(req.Side), string(req.OrderType), string(req.ProductType),
		string(req.Validity), req.Quantity, string(req.Source))
	if err != nil {
		return broker.Order{}, err
	}
	return broker.Order{
		ID: orderID, UserID: req.UserID, AccountID: req.AccountID, InstrumentID: req.InstrumentID,
		ClientOrderID: req.ClientOrderID, BrokerOrderID: brokerOrderID, Side: req.Side,
		OrderType: req.OrderType, ProductType: req.ProductType, Status: broker.StatusOpen,
		Quantity: req.Quantity,
	}, nil
}

func (f *fakeAdapter) ModifyOrder(context.Context, broker.ModifyOrderRequest) (broker.Order, error) {
	return broker.Order{}, nil
}

func (f *fakeAdapter) CancelOrder(_ context.Context, req broker.CancelOrderRequest) (broker.Order, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.cancelErr != nil {
		return broker.Order{}, f.cancelErr
	}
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

func nullableUUID(id *uuid.UUID) any {
	if id == nil || *id == uuid.Nil {
		return nil
	}
	return id.String()
}

func seedOpenOrder(t *testing.T, pool *pgxpool.Pool, userID, accountID uuid.UUID, instrumentID int64) uuid.UUID {
	t.Helper()
	id := uuid.New()
	_, err := pool.Exec(context.Background(), `
		INSERT INTO orders (
			id, user_id, account_id, trading_mode, execution_broker, instrument_id,
			client_order_id, side, order_type, product_type, validity, quantity, status, source
		) VALUES (
			$1::uuid, $2::uuid, $3::uuid, 'PAPER', 'PAPER', $4,
			$5, 'BUY', 'MARKET', 'MIS', 'DAY', 1, 'OPEN', 'SYSTEM'
		)
	`, id.String(), userID.String(), accountID.String(), instrumentID, "open-"+id.String()[:12])
	if err != nil {
		t.Fatalf("seed open order: %v", err)
	}
	return id
}

func seedPosition(t *testing.T, pool *pgxpool.Pool, accountID uuid.UUID, instrumentID int64, product string, qty int64, tradeDate string) {
	t.Helper()
	_, err := pool.Exec(context.Background(), `
		INSERT INTO positions (account_id, instrument_id, product_type, trade_date, net_quantity, avg_price, last_price)
		VALUES ($1::uuid, $2, $3::product_type, $4::date, $5, 100, 100)
	`, accountID.String(), instrumentID, product, tradeDate, qty)
	if err != nil {
		t.Fatalf("seed position: %v", err)
	}
}

func countAudit(t *testing.T, pool *pgxpool.Pool, accountID uuid.UUID, eventType string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), `
		SELECT count(*) FROM audit_events WHERE account_id = $1::uuid AND event_type = $2
	`, accountID.String(), eventType).Scan(&n); err != nil {
		t.Fatalf("count audit %s: %v", eventType, err)
	}
	return n
}

func newStack(t *testing.T, pool *pgxpool.Pool, now time.Time) (*fakeAdapter, *killswitch.Service, *execution.Service) {
	t.Helper()
	fake := &fakeAdapter{pool: pool}
	auditor := audit.NewWriter(pool)
	engine := rms.NewEngine(pool, rms.Config{MaxOrderQuantity: 100000, MISEntryCutoffMinutes: 910})
	execSvc := execution.NewService(pool, map[broker.Broker]broker.Adapter{broker.BrokerPaper: fake}, engine, auditor)
	svc := killswitch.NewService(pool, map[broker.Broker]broker.Adapter{broker.BrokerPaper: fake},
		execSvc, auditor, killswitch.WithClock(func() time.Time { return now }))
	return fake, svc, execSvc
}

func TestKillSwitchAccountCascadeAndDeactivate(t *testing.T) {
	pool := testutil.Pool(t)
	ctx := context.Background()
	user := testutil.NewUser(t, pool, "500000")
	instID := testutil.SeedInstrument(t, pool, testutil.InstrumentSpec{Exchange: "NSE", Type: "EQ"})
	strat := testutil.SeedStrategy(t, pool, user.UserID, user.AccountID, "ACTIVE")
	orderID := seedOpenOrder(t, pool, user.UserID, user.AccountID, instID)
	seedPosition(t, pool, user.AccountID, instID, "MIS", 10, "2026-12-17")
	// Irrelevant CNC position must not be squared off.
	cncInst := testutil.SeedInstrument(t, pool, testutil.InstrumentSpec{Exchange: "NSE", Type: "EQ"})
	seedPosition(t, pool, user.AccountID, cncInst, "CNC", 7, "2026-12-17")

	now := time.Date(2026, 12, 17, 10, 0, 0, 0, ist)
	fake, svc, execSvc := newStack(t, pool, now)

	// Ownership boundary: another user cannot activate this account.
	other := testutil.NewUser(t, pool, "100000")
	if _, err := svc.ActivateAccount(ctx, user.AccountID, other.UserID, other.UserID, "intruder", uuid.Nil); !errors.Is(err, broker.ErrAccountNotFound) {
		t.Fatalf("wrong owner err = %v, want ErrAccountNotFound", err)
	}

	outcome, err := svc.ActivateAccount(ctx, user.AccountID, user.UserID, user.UserID, "manual panic", uuid.Nil)
	if err != nil {
		t.Fatalf("ActivateAccount: %v", err)
	}
	if outcome.PausedStrategies != 1 || outcome.CancelledOrders != 1 || outcome.SquareOffOrders != 1 || outcome.FailedCount != 0 {
		t.Fatalf("outcome = %+v", outcome)
	}
	if len(fake.cancelled) != 1 || fake.cancelled[0] != orderID {
		t.Fatalf("cancelled orders = %v, want %s", fake.cancelled, orderID)
	}
	if len(fake.placed) != 1 {
		t.Fatalf("placed square-off orders = %d, want 1", len(fake.placed))
	}
	sq := fake.placed[0]
	if sq.Side != broker.SideSell || sq.Quantity != 10 || sq.ProductType != broker.ProductMIS ||
		sq.OrderType != broker.OrderTypeMarket || sq.Source != broker.SourceKillSwitch || sq.InstrumentID != instID {
		t.Fatalf("square-off request = %+v", sq)
	}

	var active bool
	if err := pool.QueryRow(ctx, `
		SELECT is_active FROM account_kill_switch_state WHERE account_id = $1::uuid
	`, user.AccountID.String()).Scan(&active); err != nil {
		t.Fatalf("load account kill switch: %v", err)
	}
	if !active {
		t.Fatal("account kill switch not active")
	}
	var status, pausedReason string
	if err := pool.QueryRow(ctx, `SELECT status::text, COALESCE(paused_reason, '') FROM strategies WHERE id = $1::uuid`, strat.ID.String()).Scan(&status, &pausedReason); err != nil {
		t.Fatalf("load strategy: %v", err)
	}
	if status != "PAUSED" || pausedReason != "KILL_SWITCH" {
		t.Fatalf("strategy = %s / %q", status, pausedReason)
	}
	var eventCount int
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM kill_switch_events WHERE user_id = $1::uuid AND event_type = 'ACTIVATED'
	`, user.UserID.String()).Scan(&eventCount); err != nil || eventCount != 1 {
		t.Fatalf("ACTIVATED events = %d, err %v", eventCount, err)
	}
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM kill_switch_events WHERE user_id = $1::uuid AND event_type = 'SQUARE_OFF_COMPLETED'
	`, user.UserID.String()).Scan(&eventCount); err != nil || eventCount != 1 {
		t.Fatalf("SQUARE_OFF_COMPLETED events = %d, err %v", eventCount, err)
	}
	for _, ev := range []string{audit.EventKillSwitchActivated, audit.EventOrderCancelled, audit.EventAutoSquareOff} {
		if n := countAudit(t, pool, user.AccountID, ev); n != 1 {
			t.Fatalf("audit %s count = %d, want 1", ev, n)
		}
	}
	// The cascade outcome event is user-scoped.
	var outcomeAudits int
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM audit_events WHERE user_id = $1::uuid AND event_type = $2
	`, user.UserID.String(), audit.EventKillSwitchOutcome).Scan(&outcomeAudits); err != nil || outcomeAudits != 1 {
		t.Fatalf("audit KILL_SWITCH_OUTCOME count = %d, err %v", outcomeAudits, err)
	}

	// Ordinary dispatch is now rejected for plan orders flagged KILL_SWITCH? RMS blocks.
	res, err := execSvc.Place(ctx, execution.PlaceRequest{
		UserID: user.UserID, AccountID: user.AccountID, InstrumentID: instID,
		ClientOrderID: "post-kill-1", Side: broker.SideBuy, OrderType: broker.OrderTypeMarket,
		ProductType: broker.ProductCNC, Validity: broker.ValidityDAY, Quantity: 1,
		Source: broker.SourceTerminal, LTP: testutil.MD(t, "100"), Now: now,
	})
	if err != nil {
		t.Fatalf("Place after kill switch: %v", err)
	}
	if !res.Rejected || res.RMS.Code != rms.CodeKillSwitchActive {
		t.Fatalf("post-kill place = %+v", res)
	}

	// Deactivate clears state but does not silently resume strategies.
	if err := svc.DeactivateAccount(ctx, user.AccountID, user.UserID, user.UserID, "resume trading"); err != nil {
		t.Fatalf("DeactivateAccount: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT is_active FROM account_kill_switch_state WHERE account_id = $1::uuid`, user.AccountID.String()).Scan(&active); err != nil {
		t.Fatalf("reload account state: %v", err)
	}
	if active {
		t.Fatal("account kill switch still active after deactivate")
	}
	if err := pool.QueryRow(ctx, `SELECT status::text FROM strategies WHERE id = $1::uuid`, strat.ID.String()).Scan(&status); err != nil {
		t.Fatalf("reload strategy: %v", err)
	}
	if status != "PAUSED" {
		t.Fatalf("strategy status after deactivate = %s, want PAUSED", status)
	}
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM kill_switch_events WHERE user_id = $1::uuid AND event_type = 'DEACTIVATED'
	`, user.UserID.String()).Scan(&eventCount); err != nil || eventCount != 1 {
		t.Fatalf("DEACTIVATED events = %d, err %v", eventCount, err)
	}
	if n := countAudit(t, pool, user.AccountID, audit.EventKillSwitchDeact); n != 1 {
		t.Fatalf("KILL_SWITCH_DEACTIVATED count = %d", n)
	}
}

func TestKillSwitchUserCascadeCoversAllAccounts(t *testing.T) {
	pool := testutil.Pool(t)
	ctx := context.Background()
	user := testutil.NewUser(t, pool, "500000")
	secondAccount := testutil.ReserveTradingAccountID(t, pool, user.UserID)
	instID := testutil.SeedInstrument(t, pool, testutil.InstrumentSpec{Exchange: "NSE", Type: "EQ"})
	strat1 := testutil.SeedStrategy(t, pool, user.UserID, user.AccountID, "ACTIVE")
	strat2 := testutil.SeedStrategy(t, pool, user.UserID, secondAccount, "ACTIVE")
	// A paused/draft strategy must not be counted or changed.
	testutil.SeedStrategy(t, pool, user.UserID, user.AccountID, "DRAFT")

	openOrder := seedOpenOrder(t, pool, user.UserID, secondAccount, instID)
	seedPosition(t, pool, user.AccountID, instID, "MIS", -5, "2026-12-17") // short 5

	now := time.Date(2026, 12, 17, 11, 0, 0, 0, ist)
	fake, svc, _ := newStack(t, pool, now)

	outcome, err := svc.ActivateUser(ctx, user.UserID, user.UserID, "user panic", uuid.Nil)
	if err != nil {
		t.Fatalf("ActivateUser: %v", err)
	}
	if outcome.PausedStrategies != 2 || outcome.CancelledOrders != 1 || outcome.SquareOffOrders != 1 || outcome.FailedCount != 0 {
		t.Fatalf("outcome = %+v", outcome)
	}
	if len(fake.cancelled) != 1 || fake.cancelled[0] != openOrder {
		t.Fatalf("cancelled = %v, want %s", fake.cancelled, openOrder)
	}
	if len(fake.placed) != 1 {
		t.Fatalf("placed = %d, want 1", len(fake.placed))
	}
	sq := fake.placed[0]
	if sq.Side != broker.SideBuy || sq.Quantity != 5 || sq.Source != broker.SourceKillSwitch || sq.ProductType != broker.ProductMIS {
		t.Fatalf("short square-off request = %+v", sq)
	}
	for _, sid := range []uuid.UUID{strat1.ID, strat2.ID} {
		var status, reason string
		if err := pool.QueryRow(ctx, `SELECT status::text, COALESCE(paused_reason, '') FROM strategies WHERE id = $1::uuid`, sid.String()).Scan(&status, &reason); err != nil {
			t.Fatalf("load strategy %s: %v", sid, err)
		}
		if status != "PAUSED" || reason != "KILL_SWITCH" {
			t.Fatalf("strategy %s = %s/%q", sid, status, reason)
		}
	}
	var active bool
	if err := pool.QueryRow(ctx, `SELECT is_active FROM kill_switch_state WHERE user_id = $1::uuid`, user.UserID.String()).Scan(&active); err != nil {
		t.Fatalf("load user kill switch: %v", err)
	}
	if !active {
		t.Fatal("user kill switch not active")
	}
	var outcomeEvents int
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM kill_switch_events
		WHERE user_id = $1::uuid AND event_type = 'SQUARE_OFF_COMPLETED'
	`, user.UserID.String()).Scan(&outcomeEvents); err != nil || outcomeEvents != 1 {
		t.Fatalf("SQUARE_OFF_COMPLETED = %d, err %v", outcomeEvents, err)
	}
	if n := countAudit(t, pool, user.AccountID, audit.EventAutoSquareOff); n != 1 {
		t.Fatalf("AUTO_SQUARE_OFF audit count = %d", n)
	}

	if err := svc.DeactivateUser(ctx, user.UserID, user.UserID, "all clear"); err != nil {
		t.Fatalf("DeactivateUser: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT is_active FROM kill_switch_state WHERE user_id = $1::uuid`, user.UserID.String()).Scan(&active); err != nil {
		t.Fatalf("reload user state: %v", err)
	}
	if active {
		t.Fatal("user kill switch still active after deactivation")
	}
}

func TestAutoSquareOffRunDueClaimsOncePerAccountDay(t *testing.T) {
	pool := testutil.Pool(t)
	ctx := context.Background()
	user := testutil.NewUser(t, pool, "500000")
	other := testutil.NewUser(t, pool, "500000")
	instID := testutil.SeedInstrument(t, pool, testutil.InstrumentSpec{Exchange: "NSE", Type: "EQ"})

	// Isolate the job to this account: disable auto square-off for every other
	// account in the shared test database.
	if _, err := pool.Exec(ctx, `UPDATE risk_settings SET auto_square_off_enabled = FALSE WHERE account_id <> $1::uuid`, user.AccountID.String()); err != nil {
		t.Fatalf("disable other auto square-offs: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		UPDATE risk_settings SET auto_square_off_enabled = TRUE, auto_square_off_time = '15:15:00'
		WHERE account_id = $1::uuid
	`, user.AccountID.String()); err != nil {
		t.Fatalf("enable account auto square-off: %v", err)
	}
	seedPosition(t, pool, user.AccountID, instID, "MIS", -5, "2026-12-17")
	seedPosition(t, pool, other.AccountID, instID, "MIS", 3, "2026-12-17")

	fake, svc, _ := newStack(t, pool, time.Date(2026, 12, 17, 15, 14, 0, 0, ist))
	job := killswitch.NewAutoSquareOff(svc, time.Second)

	// 15:14:59 IST is before the 15:15 cutoff.
	if n, err := job.RunDue(ctx, time.Date(2026, 12, 17, 15, 14, 59, 0, ist)); err != nil || n != 0 {
		t.Fatalf("RunDue 15:14:59 = %d, %v", n, err)
	}
	if len(fake.placed) != 0 {
		t.Fatalf("placed before cutoff: %d", len(fake.placed))
	}

	// 15:15:00 IST triggers exactly one closing order for our account.
	if n, err := job.RunDue(ctx, time.Date(2026, 12, 17, 15, 15, 0, 0, ist)); err != nil || n != 1 {
		t.Fatalf("RunDue 15:15:00 = %d, %v", n, err)
	}
	if len(fake.placed) != 1 {
		t.Fatalf("placed at cutoff = %d, want 1", len(fake.placed))
	}
	sq := fake.placed[0]
	if sq.Side != broker.SideBuy || sq.Quantity != 5 || sq.Source != broker.SourceSquareOff ||
		sq.ProductType != broker.ProductMIS || sq.AccountID != user.AccountID {
		t.Fatalf("square-off request = %+v", sq)
	}

	var status string
	var records int
	var scheduledFor time.Time
	if err := pool.QueryRow(ctx, `
		SELECT status::text, records_processed, scheduled_for
		FROM job_runs
		WHERE job_name = 'mis_square_off' AND scope_key = $1
	`, user.AccountID.String()).Scan(&status, &records, &scheduledFor); err != nil {
		t.Fatalf("load job run: %v", err)
	}
	if status != "SUCCEEDED" || records != 1 {
		t.Fatalf("job run status=%s records=%d", status, records)
	}
	// Scheduled time is the IST cutoff stored as UTC (15:15 IST = 09:45 UTC).
	wantScheduled := time.Date(2026, 12, 17, 9, 45, 0, 0, time.UTC)
	if !scheduledFor.Equal(wantScheduled) {
		t.Fatalf("scheduled_for = %s, want %s", scheduledFor, wantScheduled)
	}
	// Two AUTO_SQUARE_OFF audits: one per closing order and one job summary.
	if n := countAudit(t, pool, user.AccountID, audit.EventAutoSquareOff); n != 2 {
		t.Fatalf("AUTO_SQUARE_OFF audit count = %d, want 2", n)
	}

	// Re-running later the same day must not square off twice.
	if n, err := job.RunDue(ctx, time.Date(2026, 12, 17, 15, 16, 0, 0, ist)); err != nil || n != 0 {
		t.Fatalf("second RunDue = %d, %v", n, err)
	}
	if len(fake.placed) != 1 {
		t.Fatalf("placed after second run = %d, want 1", len(fake.placed))
	}

	// Close out the still-open order from the fake broker so the next day has
	// no pending work. The next day claims a fresh job slot; the 17th position
	// is not today's MIS position, so the job succeeds with zero records (SKIPPED).
	if _, err := pool.Exec(ctx, `UPDATE orders SET status = 'CANCELLED' WHERE account_id = $1::uuid`, user.AccountID.String()); err != nil {
		t.Fatalf("close open orders: %v", err)
	}
	if n, err := job.RunDue(ctx, time.Date(2026, 12, 18, 15, 16, 0, 0, ist)); err != nil || n != 1 {
		t.Fatalf("next-day RunDue = %d, %v", n, err)
	}
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM job_runs WHERE job_name = 'mis_square_off' AND scope_key = $1
	`, user.AccountID.String()).Scan(&records); err != nil {
		t.Fatalf("count job runs: %v", err)
	}
	if records != 2 {
		t.Fatalf("job runs after next day = %d, want 2", records)
	}
	var nextDayStatus string
	if err := pool.QueryRow(ctx, `
		SELECT status::text FROM job_runs
		WHERE job_name = 'mis_square_off' AND scope_key = $1
		ORDER BY scheduled_for DESC LIMIT 1
	`, user.AccountID.String()).Scan(&nextDayStatus); err != nil {
		t.Fatalf("load next-day job: %v", err)
	}
	if nextDayStatus != "SKIPPED" {
		t.Fatalf("next-day job status = %s, want SKIPPED", nextDayStatus)
	}
	if len(fake.placed) != 1 {
		t.Fatalf("placed after next day = %d, want 1", len(fake.placed))
	}
}
