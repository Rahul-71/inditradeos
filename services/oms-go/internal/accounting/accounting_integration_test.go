package accounting_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"inditradeos/oms-go/internal/accounting"
	"inditradeos/oms-go/internal/testutil"
)

func insertOrder(t *testing.T, pool *pgxpool.Pool, userID, accountID uuid.UUID, instrumentID int64,
	side string, product string, qty int64) uuid.UUID {
	t.Helper()
	id := uuid.New()
	_, err := pool.Exec(context.Background(), `
		INSERT INTO orders (
			id, user_id, account_id, trading_mode, execution_broker, instrument_id,
			client_order_id, side, order_type, product_type, validity, quantity,
			status, source
		) VALUES (
			$1::uuid, $2::uuid, $3::uuid, 'PAPER', 'PAPER', $4,
			$5, $6::order_side, 'MARKET', $7::product_type, 'DAY', $8,
			'OPEN', 'SYSTEM'
		)
	`, id.String(), userID.String(), accountID.String(), instrumentID,
		"ord-"+id.String()[:18], side, product, qty)
	if err != nil {
		t.Fatalf("insert order: %v", err)
	}
	return id
}

func applyFill(t *testing.T, pool *pgxpool.Pool, proc *accounting.Processor, req accounting.FillRequest) accounting.Outcome {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	out, err := proc.ApplyFill(ctx, tx, req)
	if err != nil {
		t.Fatalf("ApplyFill: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	return out
}

func TestApplyFillUnifiedPaperAccounting(t *testing.T) {
	pool := testutil.Pool(t)
	ctx := context.Background()
	proc := accounting.NewProcessor(pool)
	user := testutil.NewUser(t, pool, "100000")
	instID := testutil.SeedInstrument(t, pool, testutil.InstrumentSpec{Exchange: "NSE", Type: "EQ"})

	fillAt := time.Date(2026, 12, 17, 4, 0, 0, 0, time.UTC) // 09:30 IST
	buyOrder := insertOrder(t, pool, user.UserID, user.AccountID, instID, "BUY", "MIS", 10)
	sellOrder := insertOrder(t, pool, user.UserID, user.AccountID, instID, "SELL", "MIS", 10)

	// --- Open long 10 @ 100 with charges 5 ---
	out := applyFill(t, pool, proc, accounting.FillRequest{
		OrderID: buyOrder, AccountID: user.AccountID, InstrumentID: instID,
		BrokerFillID: "F-1", Side: accounting.SideBuy, Quantity: 10,
		Price:    dec(t, "100"),
		Charges:  accounting.Charges{Brokerage: dec(t, "5")},
		FilledAt: fillAt,
	})
	if out.Duplicate || out.NetQuantity != 10 {
		t.Fatalf("outcome = %+v", out)
	}
	assertAvg(t, "avg", out.AvgPrice, "100.0000")
	assertDec(t, "incremental realized", out.RealizedPnL, "0")
	// MIS blocks 20% of 10 * 100 = 200.
	assertDec(t, "margin blocked", out.MarginBlocked, "200.0000")
	assertDec(t, "gross", out.GrossValue, "1000.0000")
	assertDec(t, "net cash flow", out.NetCashFlow, "-1005.0000")
	assertDec(t, "paper cash", *out.PaperCashBalance, "98995.0000")
	assertDec(t, "paper blocked", *out.PaperBlocked, "200.0000")
	assertDec(t, "total charges", out.TotalCharges, "5.0000")

	var cash, blocked, realized, chargesPaid string
	if err := pool.QueryRow(ctx, `
		SELECT cash_balance::text, blocked_margin::text, realized_pnl::text,
		       total_charges_paid::text
		FROM paper_accounts WHERE account_id = $1::uuid
	`, user.AccountID.String()).Scan(&cash, &blocked, &realized, &chargesPaid); err != nil {
		t.Fatalf("load wallet: %v", err)
	}
	assertDec(t, "wallet cash", dec(t, cash), "98995.0000")
	assertDec(t, "wallet blocked", dec(t, blocked), "200.0000")
	assertDec(t, "wallet realized", dec(t, realized), "0")
	assertDec(t, "wallet charges", dec(t, chargesPaid), "5.0000")

	// Ledger: settlement -1000 then charge -5, balances 99000 then 98995.
	rows, err := pool.Query(ctx, `
		SELECT entry_type::text, amount::text, balance_after::text
		FROM paper_ledger_entries WHERE fill_id = $1::uuid ORDER BY id
	`, out.FillID.String())
	if err != nil {
		t.Fatalf("load ledger: %v", err)
	}
	var entries []struct{ typ, amt, bal string }
	for rows.Next() {
		var e struct{ typ, amt, bal string }
		if err := rows.Scan(&e.typ, &e.amt, &e.bal); err != nil {
			t.Fatalf("scan ledger: %v", err)
		}
		entries = append(entries, e)
	}
	rows.Close()
	if len(entries) != 2 || entries[0].typ != "TRADE_SETTLEMENT" || entries[1].typ != "CHARGE" {
		t.Fatalf("ledger entries = %+v", entries)
	}
	assertDec(t, "settlement amount", dec(t, entries[0].amt), "-1000.0000")
	assertDec(t, "settlement balance", dec(t, entries[0].bal), "99000.0000")
	assertDec(t, "charge amount", dec(t, entries[1].amt), "-5.0000")
	assertDec(t, "charge balance", dec(t, entries[1].bal), "98995.0000")

	// Daily stats after open.
	var stRealized, stUnrealized, stCharges string
	var stOpen int
	if err := pool.QueryRow(ctx, `
		SELECT realized_pnl::text, unrealized_pnl::text, charges_paid::text, open_positions
		FROM account_daily_stats WHERE account_id = $1::uuid AND trade_date = $2::date
	`, user.AccountID.String(), out.TradeDate).Scan(&stRealized, &stUnrealized, &stCharges, &stOpen); err != nil {
		t.Fatalf("load daily stats: %v", err)
	}
	if stOpen != 1 {
		t.Fatalf("open positions = %d", stOpen)
	}
	assertDec(t, "stats charges", dec(t, stCharges), "5.0000")

	// --- Replay the same broker fill id: idempotent no-op ---
	dup := applyFill(t, pool, proc, accounting.FillRequest{
		OrderID: buyOrder, AccountID: user.AccountID, InstrumentID: instID,
		BrokerFillID: "F-1", Side: accounting.SideBuy, Quantity: 10,
		Price: dec(t, "100"), Charges: accounting.Charges{Brokerage: dec(t, "5")}, FilledAt: fillAt,
	})
	if !dup.Duplicate || dup.FillID != out.FillID {
		t.Fatalf("duplicate outcome = %+v", dup)
	}
	var fillCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM fills WHERE order_id = $1::uuid`, buyOrder.String()).Scan(&fillCount); err != nil {
		t.Fatalf("count fills: %v", err)
	}
	if fillCount != 1 {
		t.Fatalf("fills after replay = %d, want 1", fillCount)
	}
	if err := pool.QueryRow(ctx, `SELECT blocked_margin::text FROM paper_accounts WHERE account_id = $1::uuid`, user.AccountID.String()).Scan(&blocked); err != nil {
		t.Fatalf("load blocked: %v", err)
	}
	assertDec(t, "blocked after replay", dec(t, blocked), "200.0000")

	// --- Partial sell 6 @ 110 with charges 4 ---
	out = applyFill(t, pool, proc, accounting.FillRequest{
		OrderID: sellOrder, AccountID: user.AccountID, InstrumentID: instID,
		BrokerFillID: "F-2", Side: accounting.SideSell, Quantity: 6,
		Price: dec(t, "110"), Charges: accounting.Charges{Brokerage: dec(t, "4")}, FilledAt: fillAt,
	})
	if out.NetQuantity != 4 {
		t.Fatalf("net after sell = %d", out.NetQuantity)
	}
	assertAvg(t, "avg after partial sell", out.AvgPrice, "100.0000")
	assertDec(t, "realized on sell", out.RealizedPnL, "60.0000")
	// Margin released proportionally: 4 * 100 * 20% = 80.
	assertDec(t, "margin after sell", out.MarginBlocked, "80.0000")
	assertDec(t, "cash after sell", *out.PaperCashBalance, "99651.0000")
	assertDec(t, "blocked after sell", *out.PaperBlocked, "80.0000")

	if err := pool.QueryRow(ctx, `
		SELECT realized_pnl::text, unrealized_pnl::text, charges_paid::text, open_positions
		FROM account_daily_stats WHERE account_id = $1::uuid AND trade_date = $2::date
	`, user.AccountID.String(), out.TradeDate).Scan(&stRealized, &stUnrealized, &stCharges, &stOpen); err != nil {
		t.Fatalf("reload daily stats: %v", err)
	}
	assertDec(t, "stats realized", dec(t, stRealized), "60.0000")
	assertDec(t, "stats charges", dec(t, stCharges), "9.0000")
	if stOpen != 1 {
		t.Fatalf("open positions = %d", stOpen)
	}
	if err := pool.QueryRow(ctx, `SELECT realized_pnl::text, total_charges_paid::text FROM paper_accounts WHERE account_id = $1::uuid`, user.AccountID.String()).Scan(&realized, &chargesPaid); err != nil {
		t.Fatalf("reload wallet: %v", err)
	}
	assertDec(t, "wallet realized", dec(t, realized), "60.0000")
	assertDec(t, "wallet charges", dec(t, chargesPaid), "9.0000")

	// --- Mark to market at 105: unrealized = 4 * (105 - 100) = 20 ---
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin mark: %v", err)
	}
	if err := proc.MarkToMarket(ctx, tx, instID, dec(t, "105"), fillAt.Add(time.Minute)); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("MarkToMarket: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit mark: %v", err)
	}
	if err := pool.QueryRow(ctx, `
		SELECT realized_pnl::text, unrealized_pnl::text
		FROM account_daily_stats WHERE account_id = $1::uuid AND trade_date = $2::date
	`, user.AccountID.String(), out.TradeDate).Scan(&stRealized, &stUnrealized); err != nil {
		t.Fatalf("stats after mark: %v", err)
	}
	assertDec(t, "stats unrealized after mark", dec(t, stUnrealized), "20.0000")

	// --- Close remaining 4 @ 95: realized -20 (cumulative 40), margin 0 ---
	closeOrder := insertOrder(t, pool, user.UserID, user.AccountID, instID, "SELL", "MIS", 4)
	out = applyFill(t, pool, proc, accounting.FillRequest{
		OrderID: closeOrder, AccountID: user.AccountID, InstrumentID: instID,
		BrokerFillID: "F-3", Side: accounting.SideSell, Quantity: 4,
		Price: dec(t, "95"), Charges: accounting.Charges{}, FilledAt: fillAt.Add(2 * time.Minute),
	})
	if out.NetQuantity != 0 {
		t.Fatalf("net after close = %d", out.NetQuantity)
	}
	assertAvg(t, "flat avg", out.AvgPrice, "")
	assertDec(t, "closing realized", out.RealizedPnL, "-20.0000")
	assertDec(t, "closed margin", out.MarginBlocked, "0")
	if out.UnrealizedPnL.IsZero() == false {
		t.Fatalf("flat unrealized = %s", out.UnrealizedPnL)
	}
	assertDec(t, "final cash", *out.PaperCashBalance, "100031.0000")
	assertDec(t, "final blocked", *out.PaperBlocked, "0")

	var netQty int64
	var avg any
	var posMargin, posRealized, posUnrealized string
	if err := pool.QueryRow(ctx, `
		SELECT net_quantity, avg_price, margin_blocked::text, realized_pnl::text, unrealized_pnl::text
		FROM positions WHERE account_id = $1::uuid AND instrument_id = $2
		  AND product_type = 'MIS' AND trade_date = $3::date
	`, user.AccountID.String(), instID, out.TradeDate).Scan(&netQty, &avg, &posMargin, &posRealized, &posUnrealized); err != nil {
		t.Fatalf("load closed position: %v", err)
	}
	if netQty != 0 || avg != nil {
		t.Fatalf("closed position shape = qty %d avg %v", netQty, avg)
	}
	assertDec(t, "position margin", dec(t, posMargin), "0")
	assertDec(t, "position realized", dec(t, posRealized), "40.0000")
	assertDec(t, "position unrealized", dec(t, posUnrealized), "0")

	if err := pool.QueryRow(ctx, `
		SELECT realized_pnl::text, charges_paid::text, open_positions
		FROM account_daily_stats WHERE account_id = $1::uuid AND trade_date = $2::date
	`, user.AccountID.String(), out.TradeDate).Scan(&stRealized, &stCharges, &stOpen); err != nil {
		t.Fatalf("final stats: %v", err)
	}
	assertDec(t, "final stats realized", dec(t, stRealized), "40.0000")
	if stOpen != 0 {
		t.Fatalf("final open positions = %d", stOpen)
	}
}

func TestApplyFillInsufficientFundsLeavesNoPartialState(t *testing.T) {
	pool := testutil.Pool(t)
	ctx := context.Background()
	proc := accounting.NewProcessor(pool)
	user := testutil.NewUser(t, pool, "1000")
	instID := testutil.SeedInstrument(t, pool, testutil.InstrumentSpec{Exchange: "NSE", Type: "EQ"})
	orderID := insertOrder(t, pool, user.UserID, user.AccountID, instID, "BUY", "CNC", 10)

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	_, err = proc.ApplyFill(ctx, tx, accounting.FillRequest{
		OrderID: orderID, AccountID: user.AccountID, InstrumentID: instID,
		BrokerFillID: "POOR-1", Side: accounting.SideBuy, Quantity: 10,
		Price: dec(t, "200"), Charges: accounting.Charges{Brokerage: dec(t, "5")},
		FilledAt: time.Date(2026, 12, 17, 4, 0, 0, 0, time.UTC),
	})
	if !errors.Is(err, accounting.ErrInsufficientFunds) {
		_ = tx.Rollback(ctx)
		t.Fatalf("err = %v, want ErrInsufficientFunds", err)
	}
	_ = tx.Rollback(ctx)

	var fills, positions, ledger int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM fills WHERE account_id = $1::uuid`, user.AccountID.String()).Scan(&fills); err != nil {
		t.Fatalf("count fills: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM positions WHERE account_id = $1::uuid`, user.AccountID.String()).Scan(&positions); err != nil {
		t.Fatalf("count positions: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM paper_ledger_entries WHERE account_id = $1::uuid`, user.AccountID.String()).Scan(&ledger); err != nil {
		t.Fatalf("count ledger: %v", err)
	}
	if fills != 0 || positions != 0 || ledger != 1 {
		t.Fatalf("partial state after insufficient funds: fills=%d positions=%d ledger=%d", fills, positions, ledger)
	}

	// Mismatched side must be rejected before any write.
	tx, _ = pool.Begin(ctx)
	_, err = proc.ApplyFill(ctx, tx, accounting.FillRequest{
		OrderID: orderID, AccountID: user.AccountID, InstrumentID: instID,
		BrokerFillID: "MISMATCH-1", Side: accounting.SideSell, Quantity: 1,
		Price: dec(t, "100"), Charges: accounting.Charges{},
	})
	_ = tx.Rollback(ctx)
	if !errors.Is(err, accounting.ErrInvalidFill) {
		t.Fatalf("mismatched side err = %v, want ErrInvalidFill", err)
	}
}

func TestIncrementOrdersPlacedCreatesAndUpdatesDailyStats(t *testing.T) {
	pool := testutil.Pool(t)
	ctx := context.Background()
	proc := accounting.NewProcessor(pool)
	user := testutil.NewUser(t, pool, "50000")
	at := time.Date(2026, 12, 17, 4, 0, 0, 0, time.UTC)

	if err := proc.IncrementOrdersPlaced(ctx, pool, user.AccountID, at); err != nil {
		t.Fatalf("first increment: %v", err)
	}
	if err := proc.IncrementOrdersPlaced(ctx, pool, user.AccountID, at); err != nil {
		t.Fatalf("second increment: %v", err)
	}
	var placed int
	var equity string
	if err := pool.QueryRow(ctx, `
		SELECT orders_placed, day_start_equity::text FROM account_daily_stats
		WHERE account_id = $1::uuid AND trade_date = $2::date
	`, user.AccountID.String(), "2026-12-17").Scan(&placed, &equity); err != nil {
		t.Fatalf("load daily stats: %v", err)
	}
	if placed != 2 {
		t.Fatalf("orders_placed = %d, want 2", placed)
	}
	assertDec(t, "day start equity", dec(t, equity), "50000.0000")
}
