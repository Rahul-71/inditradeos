package rms_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/shopspring/decimal"

	"inditradeos/oms-go/internal/broker"
	"inditradeos/oms-go/internal/rms"
	"inditradeos/oms-go/internal/testutil"
)

var ist = time.FixedZone("IST", 5*3600+30*60)

func ptr(d decimal.Decimal) *decimal.Decimal { return &d }

func check(t *testing.T, pool *pgxpool.Pool, engine *rms.Engine, req rms.Request) rms.Decision {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	decision, err := engine.Check(ctx, tx, req)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	return decision
}

func TestRMSRejectionsAndFreezeSlicing(t *testing.T) {
	pool := testutil.Pool(t)
	ctx := context.Background()
	user := testutil.NewUser(t, pool, "500000")
	testutil.SetRisk(t, pool, user.AccountID, "10000.0000", "2.0000", "100000.0000", 2)

	eqID := testutil.SeedInstrument(t, pool, testutil.InstrumentSpec{Exchange: "NSE", Type: "EQ", LotSize: 1, TickSize: "0.0500"})
	optID := testutil.SeedInstrument(t, pool, testutil.InstrumentSpec{
		Exchange: "NFO", Type: "CE", Underlying: "NIFTY", OptionType: "CE", Expiry: "2026-12-31",
		Strike: "25000", LotSize: 50, TickSize: "0.0500", FreezeQuantity: 200,
	})
	inactive := false
	inactiveID := testutil.SeedInstrument(t, pool, testutil.InstrumentSpec{Exchange: "NSE", Type: "EQ", IsActive: &inactive})

	engine := rms.NewEngine(pool, rms.Config{MaxOrderQuantity: 1000, MISEntryCutoffMinutes: 15*60 + 10})
	at := time.Date(2026, 12, 17, 9, 30, 0, 0, ist)
	base := rms.Request{
		UserID: user.UserID, AccountID: user.AccountID, InstrumentID: eqID,
		Side: broker.SideBuy, OrderType: broker.OrderTypeMarket, ProductType: broker.ProductCNC,
		Quantity: 10, LTP: testutil.MD(t, "100"), Now: at,
	}

	// Approved baseline.
	if d := check(t, pool, engine, base); !d.Approved || d.Code != rms.CodeApproved || len(d.ChildQuantities) != 1 || d.ChildQuantities[0] != 10 {
		t.Fatalf("baseline decision = %+v", d)
	}

	// Kill switch user-level blocks; square-off source bypasses.
	if _, err := pool.Exec(ctx, `UPDATE kill_switch_state SET is_active = TRUE, activated_at = now() WHERE user_id = $1::uuid`, user.UserID.String()); err != nil {
		t.Fatalf("activate user kill switch: %v", err)
	}
	if d := check(t, pool, engine, base); d.Approved || d.Code != rms.CodeKillSwitchActive {
		t.Fatalf("user kill switch decision = %+v", d)
	}
	bypass := base
	bypass.Source = broker.SourceKillSwitch
	if d := check(t, pool, engine, bypass); !d.Approved {
		t.Fatalf("kill-switch bypass rejected: %+v", d)
	}
	if _, err := pool.Exec(ctx, `UPDATE kill_switch_state SET is_active = FALSE, activated_at = NULL, activated_by = NULL WHERE user_id = $1::uuid`, user.UserID.String()); err != nil {
		t.Fatalf("deactivate user kill switch: %v", err)
	}

	// Account-level kill switch.
	if _, err := pool.Exec(ctx, `
		INSERT INTO account_kill_switch_state (account_id, user_id, is_active, reason, activated_at)
		VALUES ($1::uuid, $2::uuid, TRUE, 'test', now())
	`, user.AccountID.String(), user.UserID.String()); err != nil {
		t.Fatalf("activate account kill switch: %v", err)
	}
	if d := check(t, pool, engine, base); d.Approved || d.Code != rms.CodeKillSwitchActive {
		t.Fatalf("account kill switch decision = %+v", d)
	}
	if _, err := pool.Exec(ctx, `
		UPDATE account_kill_switch_state SET is_active = FALSE, activated_at = NULL, activated_by = NULL
		WHERE account_id = $1::uuid
	`, user.AccountID.String()); err != nil {
		t.Fatalf("deactivate account kill switch: %v", err)
	}

	// Tick size validation on LIMIT price.
	tickReq := base
	tickReq.OrderType = broker.OrderTypeLimit
	tickReq.Price = ptr(testutil.MD(t, "100.03"))
	if d := check(t, pool, engine, tickReq); d.Approved || d.Code != rms.CodeTickSize {
		t.Fatalf("tick decision = %+v", d)
	}
	tickReq.Price = ptr(testutil.MD(t, "100.05"))
	if d := check(t, pool, engine, tickReq); !d.Approved {
		t.Fatalf("valid tick rejected: %+v", d)
	}

	// Lot size validation on option.
	optReq := base
	optReq.InstrumentID = optID
	optReq.ProductType = broker.ProductNRML
	optReq.Quantity = 25
	optReq.LTP = testutil.MD(t, "120")
	if d := check(t, pool, engine, optReq); d.Approved || d.Code != rms.CodeLotSize {
		t.Fatalf("lot decision = %+v", d)
	}

	// Fat-finger opening quantity cap, closing quantity exempt.
	fat := base
	fat.Quantity = 1001
	if d := check(t, pool, engine, fat); d.Approved || d.Code != rms.CodeFatFingerQuantity {
		t.Fatalf("fat finger decision = %+v", d)
	}

	// Max capital per trade: 15 * 100 = 1500 allowed; 10 @ 100000 exceeds 100k.
	capReq := base
	capReq.Quantity = 10
	capReq.LTP = testutil.MD(t, "20000")
	if d := check(t, pool, engine, capReq); d.Approved || d.Code != rms.CodeMaxCapitalPerTrade {
		t.Fatalf("capital decision = %+v", d)
	}

	// Inactive instrument and missing price.
	inactiveReq := base
	inactiveReq.InstrumentID = inactiveID
	if d := check(t, pool, engine, inactiveReq); d.Approved || d.Code != rms.CodeInstrumentInactive {
		t.Fatalf("inactive decision = %+v", d)
	}
	noPrice := base
	noPrice.LTP = decimal.Zero
	if d := check(t, pool, engine, noPrice); d.Approved || d.Code != rms.CodePriceUnavailable {
		t.Fatalf("no price decision = %+v", d)
	}

	// Freeze-quantity slicing: 450 option qty with lot 50 / freeze 200 -> 200,200,50.
	sliceReq := optReq
	sliceReq.Quantity = 450
	sliceReq.LTP = testutil.MD(t, "100")
	d := check(t, pool, engine, sliceReq)
	if !d.Approved || !d.Sliced {
		t.Fatalf("sliced decision = %+v", d)
	}
	if len(d.ChildQuantities) != 3 || d.ChildQuantities[0] != 200 || d.ChildQuantities[1] != 200 || d.ChildQuantities[2] != 50 {
		t.Fatalf("child quantities = %v", d.ChildQuantities)
	}
	for _, q := range d.ChildQuantities {
		if q > 200 || q%50 != 0 {
			t.Fatalf("bad child quantity %d", q)
		}
	}
	// Exactly freeze quantity is not sliced.
	sliceReq.Quantity = 200
	if d := check(t, pool, engine, sliceReq); !d.Approved || d.Sliced || len(d.ChildQuantities) != 1 || d.ChildQuantities[0] != 200 {
		t.Fatalf("unsliced decision = %+v", d)
	}

	// Max open positions: two other open positions already exist -> new instrument rejected.
	for i := 0; i < 2; i++ {
		other := testutil.SeedInstrument(t, pool, testutil.InstrumentSpec{Exchange: "NSE", Type: "EQ"})
		if _, err := pool.Exec(ctx, `
			INSERT INTO positions (account_id, instrument_id, product_type, trade_date, net_quantity, avg_price, last_price)
			VALUES ($1::uuid, $2, 'CNC', $3::date, 1, 100, 100)
		`, user.AccountID.String(), other, "2026-12-17"); err != nil {
			t.Fatalf("seed open position: %v", err)
		}
	}
	if d := check(t, pool, engine, base); d.Approved || d.Code != rms.CodeMaxOpenPositions {
		t.Fatalf("max open positions decision = %+v", d)
	}
	// Adding to an existing position is allowed even at the open-position cap.
	if _, err := pool.Exec(ctx, `
		INSERT INTO positions (account_id, instrument_id, product_type, trade_date, net_quantity, avg_price, last_price)
		VALUES ($1::uuid, $2, 'CNC', $3::date, 10, 100, 100)
	`, user.AccountID.String(), eqID, "2026-12-17"); err != nil {
		t.Fatalf("seed eq position: %v", err)
	}
	if d := check(t, pool, engine, base); !d.Approved {
		t.Fatalf("scale-in at max open positions rejected: %+v", d)
	}
	// Selling 10 against the long is a closing quantity: no capital/fat-finger/limit checks.
	closeReq := base
	closeReq.Side = broker.SideSell
	closeReq.Quantity = 10
	if d := check(t, pool, engine, closeReq); !d.Approved || d.ClosingQuantity != 10 || d.OpeningQuantity != 0 {
		t.Fatalf("closing decision = %+v", d)
	}
	// Closing quantity over the existing position: opening portion is still checked
	// (selling 15 vs long 10 => opening short 5).
	oversell := closeReq
	oversell.Quantity = 15
	if d := check(t, pool, engine, oversell); !d.Approved || d.ClosingQuantity != 10 || d.OpeningQuantity != 5 {
		t.Fatalf("oversell decision = %+v", d)
	}
}

func TestRMSDailyLossAndMISCutoff(t *testing.T) {
	pool := testutil.Pool(t)
	ctx := context.Background()
	user := testutil.NewUser(t, pool, "100000")
	testutil.SetRisk(t, pool, user.AccountID, "10000.0000", "2.0000", "100000.0000", 5)
	instID := testutil.SeedInstrument(t, pool, testutil.InstrumentSpec{Exchange: "NSE", Type: "EQ"})
	engine := rms.NewEngine(pool, rms.Config{MaxOrderQuantity: 100000, MISEntryCutoffMinutes: 15*60 + 10})
	at := time.Date(2026, 12, 17, 9, 30, 0, 0, ist) // 09:30 IST
	req := rms.Request{
		UserID: user.UserID, AccountID: user.AccountID, InstrumentID: instID,
		Side: broker.SideBuy, OrderType: broker.OrderTypeMarket, ProductType: broker.ProductMIS,
		Quantity: 10, LTP: testutil.MD(t, "100"), Now: at,
	}

	insertStats := func(realized, unrealized, charges string) {
		t.Helper()
		if _, err := pool.Exec(ctx, `
			INSERT INTO account_daily_stats (
				account_id, trade_date, day_start_equity, realized_pnl, unrealized_pnl, charges_paid
			) VALUES ($1::uuid, '2026-12-17', 100000, $2::numeric, $3::numeric, $4::numeric)
			ON CONFLICT (account_id, trade_date) DO UPDATE
			SET realized_pnl = EXCLUDED.realized_pnl,
			    unrealized_pnl = EXCLUDED.unrealized_pnl,
			    charges_paid = EXCLUDED.charges_paid
		`, user.AccountID.String(), realized, unrealized, charges); err != nil {
			t.Fatalf("upsert stats: %v", err)
		}
	}

	// Net loss 1600 (realized -1000 + unrealized -500 - charges 100) is under
	// both the amount limit (10000) and 2% of 100000 equity (2000).
	insertStats("-1000", "-500", "100")
	if d := check(t, pool, engine, req); !d.Approved {
		t.Fatalf("within daily loss rejected: %+v", d)
	}

	// Amount breach only: raise pct limit to 50% so loss 10000.50 breaches the
	// 10000 amount limit while staying below 50% of equity.
	testutil.SetRisk(t, pool, user.AccountID, "10000.0000", "50.0000", "100000.0000", 5)
	insertStats("-8000.5000", "-1500", "500")
	if d := check(t, pool, engine, req); d.Approved || d.Code != rms.CodeDailyLossLimit {
		t.Fatalf("amount breach decision = %+v", d)
	}

	// Percentage breach: loss 2000.50 > 2% of 100000; raise amount limit so pct triggers.
	testutil.SetRisk(t, pool, user.AccountID, "50000.0000", "2.0000", "100000.0000", 5)
	insertStats("-1500", "-1000", "500.5000")
	if d := check(t, pool, engine, req); d.Approved || d.Code != rms.CodeDailyLossLimit {
		t.Fatalf("percent breach decision = %+v", d)
	}

	// Exactly at limit is not a breach (breach is strictly greater).
	insertStats("-2000", "0", "0")
	if d := check(t, pool, engine, req); !d.Approved {
		t.Fatalf("exact limit rejected: %+v", d)
	}

	// Reset stats for MIS cutoff checks.
	if _, err := pool.Exec(ctx, `DELETE FROM account_daily_stats WHERE account_id = $1::uuid`, user.AccountID.String()); err != nil {
		t.Fatalf("delete stats: %v", err)
	}
	// 15:09 IST allowed.
	req.Now = time.Date(2026, 12, 17, 15, 9, 0, 0, ist)
	if d := check(t, pool, engine, req); !d.Approved {
		t.Fatalf("MIS at 15:09 rejected: %+v", d)
	}
	// 15:10 IST rejected.
	req.Now = time.Date(2026, 12, 17, 15, 10, 0, 0, ist)
	if d := check(t, pool, engine, req); d.Approved || d.Code != rms.CodeMISEntryCutoff {
		t.Fatalf("MIS at 15:10 decision = %+v", d)
	}
	// CNC after cutoff allowed.
	req.ProductType = broker.ProductCNC
	if d := check(t, pool, engine, req); !d.Approved {
		t.Fatalf("CNC at 15:10 rejected: %+v", d)
	}
	// Closing an existing MIS short after cutoff allowed.
	if _, err := pool.Exec(ctx, `
		INSERT INTO positions (account_id, instrument_id, product_type, trade_date, net_quantity, avg_price, last_price)
		VALUES ($1::uuid, $2, 'MIS', '2026-12-17', -5, 100, 100)
	`, user.AccountID.String(), instID); err != nil {
		t.Fatalf("seed short: %v", err)
	}
	req.ProductType = broker.ProductMIS
	req.Side = broker.SideBuy
	req.Quantity = 5
	if d := check(t, pool, engine, req); !d.Approved || d.ClosingQuantity != 5 {
		t.Fatalf("MIS close after cutoff rejected: %+v", d)
	}

	// Midnight cutoff (0 minutes) is valid and blocks any MIS entry at 00:00.
	midnight := rms.NewEngine(pool, rms.Config{MaxOrderQuantity: 100000, MISEntryCutoffMinutes: 0})
	req.Now = time.Date(2026, 12, 17, 0, 0, 0, 0, ist)
	req.Side = broker.SideSell
	req.Quantity = 1
	req.ProductType = broker.ProductMIS
	if d := check(t, pool, midnight, req); d.Approved || d.Code != rms.CodeMISEntryCutoff {
		t.Fatalf("midnight cutoff decision = %+v", d)
	}
}

func TestRMSMissingRiskSettingsIsError(t *testing.T) {
	pool := testutil.Pool(t)
	ctx := context.Background()
	user := testutil.NewUser(t, pool, "")
	instID := testutil.SeedInstrument(t, pool, testutil.InstrumentSpec{Exchange: "NSE", Type: "EQ"})
	if _, err := pool.Exec(ctx, `DELETE FROM risk_settings WHERE account_id = $1::uuid`, user.AccountID.String()); err != nil {
		t.Fatalf("delete risk settings: %v", err)
	}
	engine := rms.NewEngine(pool, rms.Config{MaxOrderQuantity: 100, MISEntryCutoffMinutes: 910})
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	_, err = engine.Check(ctx, tx, rms.Request{
		UserID: user.UserID, AccountID: user.AccountID, InstrumentID: instID,
		Side: broker.SideBuy, OrderType: broker.OrderTypeMarket, ProductType: broker.ProductCNC,
		Quantity: 1, LTP: testutil.MD(t, "10"), Now: time.Now(),
	})
	if err == nil {
		t.Fatal("expected error for missing risk_settings")
	}
	_ = uuid.Nil
}
