package broker_test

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
	"inditradeos/oms-go/internal/broker"
	"inditradeos/oms-go/internal/instruments"
)

// Integration tests expect a dedicated, freshly migrated database in
// OMS_TEST_DATABASE_URL. They share an advisory lock with the instruments
// integration test so snapshot syncs cannot deactivate seeded symbols.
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

func md(t *testing.T, s string) decimal.Decimal {
	t.Helper()
	d, err := decimal.NewFromString(s)
	if err != nil {
		t.Fatalf("decimal %q: %v", s, err)
	}
	return d
}

func requireMoney(t *testing.T, field string, got decimal.Decimal, want string) {
	t.Helper()
	w := md(t, want)
	if !got.Equal(w) {
		t.Fatalf("%s = %s, want %s", field, got.String(), want)
	}
}

func newPaperUser(t *testing.T, pool *pgxpool.Pool, capital string) bootstrap.Result {
	t.Helper()
	input := bootstrap.Input{
		Email:        "paper-" + uuid.NewString() + "@example.test",
		PasswordHash: "$argon2id$v=19$test-hash",
		DisplayName:  "Paper Test",
	}
	if capital != "" {
		input.InitialCapital = md(t, capital)
	}
	res, err := bootstrap.BootstrapUser(context.Background(), pool, input)
	if err != nil {
		t.Fatalf("BootstrapUser: %v", err)
	}
	return res
}

func seedEQ(t *testing.T, pool *pgxpool.Pool, exchange instruments.Exchange, symbol string) int64 {
	t.Helper()
	var id int64
	err := pool.QueryRow(context.Background(), `
		INSERT INTO instruments (exchange, tradingsymbol, name, instrument_type, lot_size, tick_size)
		VALUES ($1::exchange_code, $2, 'Paper test equity', 'EQ', 1, 0.0500)
		RETURNING id
	`, string(exchange), symbol).Scan(&id)
	if err != nil {
		t.Fatalf("seed EQ: %v", err)
	}
	return id
}

func seedOption(t *testing.T, pool *pgxpool.Pool, symbol string) int64 {
	t.Helper()
	var id int64
	err := pool.QueryRow(context.Background(), `
		INSERT INTO instruments (
			exchange, tradingsymbol, name, instrument_type, underlying,
			expiry_date, strike_price, option_type, lot_size, tick_size
		) VALUES ('NFO', $1, 'Paper test option', 'CE', 'TST', DATE '2026-12-31', 25000, 'CE', 50, 0.0500)
		RETURNING id
	`, symbol).Scan(&id)
	if err != nil {
		t.Fatalf("seed option: %v", err)
	}
	return id
}

func chargesMatch(t *testing.T, prefix string, got broker.Charges, want broker.Charges) {
	t.Helper()
	if !got.Brokerage.Equal(want.Brokerage) || !got.STTCTT.Equal(want.STTCTT) ||
		!got.ExchangeTxn.Equal(want.ExchangeTxn) || !got.SEBIFee.Equal(want.SEBIFee) ||
		!got.GST.Equal(want.GST) || !got.StampDuty.Equal(want.StampDuty) ||
		!got.TotalCharges.Equal(want.TotalCharges) {
		t.Fatalf("%s charges = %+v, want %+v", prefix, got, want)
	}
}

func assertFillLedger(t *testing.T, pool *pgxpool.Pool, fill broker.FillResult) {
	t.Helper()
	ctx := context.Background()
	var (
		side, price, gross, brokerage, stt, txn, sebi, gst, stamp, total, net string
		qty                                                                   int64
	)
	err := pool.QueryRow(ctx, `
		SELECT side::text, quantity, price::text, gross_value::text,
		       brokerage::text, stt_ctt::text, exchange_txn_fee::text,
		       sebi_fee::text, gst::text, stamp_duty::text,
		       total_charges::text, net_cash_flow::text
		FROM fills WHERE id = $1::uuid
	`, fill.FillID.String()).Scan(
		&side, &qty, &price, &gross, &brokerage, &stt, &txn, &sebi, &gst, &stamp, &total, &net,
	)
	if err != nil {
		t.Fatalf("load fill %s: %v", fill.FillID, err)
	}
	if side != string(fill.Side) || qty != fill.Quantity {
		t.Fatalf("fill side/qty = %s/%d, want %s/%d", side, qty, fill.Side, fill.Quantity)
	}
	requireMoney(t, "fill price", md(t, price), fill.Price.StringFixed(4))
	requireMoney(t, "fill gross", md(t, gross), fill.GrossValue.StringFixed(4))
	requireMoney(t, "fill brokerage", md(t, brokerage), fill.Charges.Brokerage.StringFixed(4))
	requireMoney(t, "fill stt", md(t, stt), fill.Charges.STTCTT.StringFixed(4))
	requireMoney(t, "fill txn", md(t, txn), fill.Charges.ExchangeTxn.StringFixed(4))
	requireMoney(t, "fill sebi", md(t, sebi), fill.Charges.SEBIFee.StringFixed(4))
	requireMoney(t, "fill gst", md(t, gst), fill.Charges.GST.StringFixed(4))
	requireMoney(t, "fill stamp", md(t, stamp), fill.Charges.StampDuty.StringFixed(4))
	requireMoney(t, "fill charges", md(t, total), fill.Charges.TotalCharges.StringFixed(4))
	requireMoney(t, "fill net", md(t, net), fill.NetCashFlow.StringFixed(4))

	expectedNet := fill.GrossValue.Sub(fill.Charges.TotalCharges)
	if fill.Side == broker.SideBuy {
		expectedNet = fill.GrossValue.Add(fill.Charges.TotalCharges).Neg()
	}
	requireMoney(t, "net formula", fill.NetCashFlow, expectedNet.StringFixed(4))
	requireMoney(t, "fill charges sum", fill.Charges.TotalCharges,
		fill.Charges.Brokerage.Add(fill.Charges.STTCTT).Add(fill.Charges.ExchangeTxn).
			Add(fill.Charges.SEBIFee).Add(fill.Charges.GST).Add(fill.Charges.StampDuty).StringFixed(4))

	rows, err := pool.Query(ctx, `
		SELECT entry_type::text, amount::text, balance_after::text
		FROM paper_ledger_entries
		WHERE fill_id = $1::uuid
		ORDER BY id
	`, fill.FillID.String())
	if err != nil {
		t.Fatalf("load fill ledger: %v", err)
	}
	defer rows.Close()
	type entry struct {
		typ, amount, balance string
	}
	var entries []entry
	for rows.Next() {
		var e entry
		if err := rows.Scan(&e.typ, &e.amount, &e.balance); err != nil {
			t.Fatalf("scan fill ledger: %v", err)
		}
		entries = append(entries, e)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate fill ledger: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("fill %s ledger entries = %d, want 2: %+v", fill.FillID, len(entries), entries)
	}
	if entries[0].typ != "TRADE_SETTLEMENT" || entries[1].typ != "CHARGE" {
		t.Fatalf("ledger order/types = %+v", entries)
	}
	settlementWant := fill.GrossValue.StringFixed(4)
	if fill.Side == broker.SideBuy {
		settlementWant = fill.GrossValue.Neg().StringFixed(4)
	}
	requireMoney(t, "ledger settlement", md(t, entries[0].amount), settlementWant)
	requireMoney(t, "ledger charge", md(t, entries[1].amount), fill.Charges.TotalCharges.Neg().StringFixed(4))

	sum := md(t, entries[0].amount).Add(md(t, entries[1].amount))
	requireMoney(t, "ledger sum == fill net", sum, fill.NetCashFlow.StringFixed(4))
	firstBalance := md(t, entries[0].balance)
	secondBalance := md(t, entries[1].balance)
	requireMoney(t, "ledger continuity", firstBalance.Add(md(t, entries[1].amount)), secondBalance.StringFixed(4))
	if firstBalance.IsNegative() || secondBalance.IsNegative() {
		t.Fatalf("negative ledger balance: %s -> %s", firstBalance, secondBalance)
	}
}

func assertLedgerInvariant(t *testing.T, pool *pgxpool.Pool, accountID uuid.UUID) {
	t.Helper()
	var cash, ledgerSum, latest string
	err := pool.QueryRow(context.Background(), `
		SELECT pa.cash_balance::text,
		       (SELECT COALESCE(SUM(amount), 0)::text FROM paper_ledger_entries WHERE account_id = pa.account_id),
		       (SELECT balance_after::text FROM paper_ledger_entries WHERE account_id = pa.account_id ORDER BY id DESC LIMIT 1)
		FROM paper_accounts pa WHERE pa.account_id = $1::uuid
	`, accountID.String()).Scan(&cash, &ledgerSum, &latest)
	if err != nil {
		t.Fatalf("ledger invariant query: %v", err)
	}
	if md(t, cash).StringFixed(4) != md(t, ledgerSum).StringFixed(4) {
		t.Fatalf("cash %s != ledger sum %s", cash, ledgerSum)
	}
	if md(t, cash).StringFixed(4) != md(t, latest).StringFixed(4) {
		t.Fatalf("cash %s != latest balance_after %s", cash, latest)
	}
}

func TestPaperBrokerLifecycleWalletChargesAndLedger(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	pb, err := broker.NewPaperBroker(pool)
	if err != nil {
		t.Fatalf("NewPaperBroker: %v", err)
	}
	fees := broker.DefaultIndianFeeSchedule()

	user := newPaperUser(t, pool, "")
	suffix := strings.ReplaceAll(uuid.NewString(), "-", "")[:8]
	eqID := seedEQ(t, pool, instruments.ExchangeNSE, "EQ"+suffix)
	optID := seedOption(t, pool, "CE"+suffix)
	poorUser := newPaperUser(t, pool, "1000")
	poorEQ := seedEQ(t, pool, instruments.ExchangeNSE, "EQP"+suffix)

	quoteAt := time.Date(2026, 12, 17, 4, 15, 0, 0, time.UTC) // 09:45 IST
	process := func(instrumentID int64, price string) []broker.MatchResult {
		t.Helper()
		results, err := pb.ProcessQuote(ctx, broker.Quote{
			InstrumentID: instrumentID, LastPrice: md(t, price), At: quoteAt,
		})
		if err != nil {
			t.Fatalf("ProcessQuote(%d, %s): %v", instrumentID, price, err)
		}
		return results
	}
	place := func(req broker.PlaceOrderRequest) broker.Order {
		t.Helper()
		if req.UserID == uuid.Nil {
			req.UserID = user.UserID
		}
		if req.AccountID == uuid.Nil {
			req.AccountID = user.AccountID
		}
		order, err := pb.PlaceOrder(ctx, req)
		if err != nil {
			t.Fatalf("PlaceOrder %s: %v", req.ClientOrderID, err)
		}
		return order
	}
	ptr := func(s string) *decimal.Decimal { d := md(t, s); return &d }

	// --- MARKET BUY with paper slippage (5 bps adverse, tick rounded) ---
	market := place(broker.PlaceOrderRequest{
		InstrumentID: eqID, ClientOrderID: "market-buy", Side: broker.SideBuy,
		OrderType: broker.OrderTypeMarket, ProductType: broker.ProductCNC, Quantity: 10,
	})
	if market.Status != broker.StatusOpen || market.FilledQuantity != 0 || market.BrokerOrderID == "" ||
		market.AckedAt == nil || market.Price != nil || market.TriggerPrice != nil {
		t.Fatalf("market order not OPEN/acked properly: %+v", market)
	}
	res := process(eqID, "100.00")
	if len(res) != 1 || res[0].Status != broker.StatusFilled || res[0].Fill == nil {
		t.Fatalf("market results = %+v", res)
	}
	fill := *res[0].Fill
	requireMoney(t, "market fill price", fill.Price, "100.05")
	requireMoney(t, "market gross", fill.GrossValue, "1000.50")
	wantCharges, err := fees.Calculate(instruments.ExchangeNSE, instruments.TypeEQ, broker.ProductCNC, broker.SideBuy, md(t, "100.05"), 10)
	if err != nil {
		t.Fatalf("calculate expected charges: %v", err)
	}
	chargesMatch(t, "market buy", fill.Charges, wantCharges)
	requireMoney(t, "market net", fill.NetCashFlow,
		fill.GrossValue.Add(fill.Charges.TotalCharges).Neg().StringFixed(4))
	assertFillLedger(t, pool, fill)

	filled, err := pb.GetOrder(ctx, user.AccountID, market.ID)
	if err != nil {
		t.Fatalf("GetOrder: %v", err)
	}
	if filled.Status != broker.StatusFilled || filled.FilledQuantity != 10 ||
		filled.AverageFillPrice == nil || !filled.AverageFillPrice.Equal(fill.Price) ||
		filled.CompletedAt == nil || filled.TriggeredAt != nil {
		t.Fatalf("filled order = %+v", filled)
	}
	walletCash := decimal.NewFromInt(500000).Sub(fill.GrossValue).Sub(fill.Charges.TotalCharges)
	wallet, err := pb.GetFunds(ctx, user.AccountID)
	if err != nil {
		t.Fatalf("GetFunds: %v", err)
	}
	requireMoney(t, "cash after market buy", wallet.CashBalance, walletCash.StringFixed(4))
	requireMoney(t, "charges after market buy", wallet.TotalChargesPaid, fill.Charges.TotalCharges.StringFixed(4))
	// Delivery (CNC) positions block the full notional from available cash.
	requireMoney(t, "blocked after market buy", wallet.BlockedMargin, "1000.5000")
	requireMoney(t, "available cash", wallet.AvailableCash,
		wallet.CashBalance.Sub(wallet.BlockedMargin).StringFixed(4))
	if wallet.Currency != "INR" {
		t.Fatalf("currency = %q", wallet.Currency)
	}

	// Replaying the same quote must not duplicate fills or ledger entries.
	if got := process(eqID, "100.00"); len(got) != 0 {
		t.Fatalf("replayed quote produced %+v", got)
	}
	var fillCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM fills WHERE order_id = $1::uuid`, market.ID.String()).Scan(&fillCount); err != nil {
		t.Fatalf("count fills: %v", err)
	}
	if fillCount != 1 {
		t.Fatalf("fills for market order = %d, want 1", fillCount)
	}

	// Duplicate client_order_id is rejected by the unique constraint.
	_, err = pb.PlaceOrder(ctx, broker.PlaceOrderRequest{
		UserID: user.UserID, AccountID: user.AccountID, InstrumentID: eqID,
		ClientOrderID: "market-buy", Side: broker.SideBuy, OrderType: broker.OrderTypeMarket,
		ProductType: broker.ProductCNC, Quantity: 1,
	})
	if !errors.Is(err, broker.ErrDuplicateOrder) {
		t.Fatalf("duplicate client order err = %v, want ErrDuplicateOrder", err)
	}
	// Wrong owner / bad shape / bad quote are rejected.
	_, err = pb.PlaceOrder(ctx, broker.PlaceOrderRequest{
		UserID: uuid.New(), AccountID: user.AccountID, InstrumentID: eqID,
		ClientOrderID: "wrong-owner", Side: broker.SideBuy, OrderType: broker.OrderTypeMarket,
		ProductType: broker.ProductCNC, Quantity: 1,
	})
	if !errors.Is(err, broker.ErrNotPaperAccount) {
		t.Fatalf("wrong owner err = %v, want ErrNotPaperAccount", err)
	}
	_, err = pb.PlaceOrder(ctx, broker.PlaceOrderRequest{
		UserID: user.UserID, AccountID: user.AccountID, InstrumentID: eqID,
		ClientOrderID: "market-with-price", Side: broker.SideBuy, OrderType: broker.OrderTypeMarket,
		ProductType: broker.ProductCNC, Quantity: 1, Price: ptr("100.00"),
	})
	if !errors.Is(err, broker.ErrInvalidOrder) {
		t.Fatalf("market with price err = %v, want ErrInvalidOrder", err)
	}
	if _, err := pb.ProcessQuote(ctx, broker.Quote{InstrumentID: eqID, LastPrice: decimal.Zero}); !errors.Is(err, broker.ErrNoQuote) {
		t.Fatalf("zero quote err = %v, want ErrNoQuote", err)
	}

	// --- LIMIT BUY: price improvement and no fill above limit ---
	limitBuy := place(broker.PlaceOrderRequest{
		InstrumentID: eqID, ClientOrderID: "limit-buy", Side: broker.SideBuy,
		OrderType: broker.OrderTypeLimit, ProductType: broker.ProductCNC,
		Quantity: 5, Price: ptr("100.00"),
	})
	if got := process(eqID, "100.10"); len(got) != 0 {
		t.Fatalf("limit buy filled above limit: %+v", got)
	}
	stillOpen, _ := pb.GetOrder(ctx, user.AccountID, limitBuy.ID)
	if stillOpen.Status != broker.StatusOpen {
		t.Fatalf("limit order status = %s, want OPEN", stillOpen.Status)
	}
	res = process(eqID, "99.97")
	if len(res) != 1 || res[0].Fill == nil {
		t.Fatalf("limit buy results = %+v", res)
	}
	fill = *res[0].Fill
	requireMoney(t, "limit buy price", fill.Price, "99.95")
	requireMoney(t, "limit buy gross", fill.GrossValue, "499.75")
	wantCharges, _ = fees.Calculate(instruments.ExchangeNSE, instruments.TypeEQ, broker.ProductCNC, broker.SideBuy, md(t, "99.95"), 5)
	chargesMatch(t, "limit buy", fill.Charges, wantCharges)
	assertFillLedger(t, pool, fill)
	walletCash = walletCash.Add(fill.NetCashFlow)

	// --- LIMIT SELL: credits cash minus charges ---
	place(broker.PlaceOrderRequest{
		InstrumentID: eqID, ClientOrderID: "limit-sell", Side: broker.SideSell,
		OrderType: broker.OrderTypeLimit, ProductType: broker.ProductCNC,
		Quantity: 10, Price: ptr("101.00"),
	})
	if got := process(eqID, "100.95"); len(got) != 0 {
		t.Fatalf("limit sell filled below limit: %+v", got)
	}
	res = process(eqID, "101.03")
	if len(res) != 1 || res[0].Fill == nil {
		t.Fatalf("limit sell results = %+v", res)
	}
	fill = *res[0].Fill
	requireMoney(t, "limit sell price", fill.Price, "101.05")
	requireMoney(t, "limit sell gross", fill.GrossValue, "1010.50")
	wantCharges, _ = fees.Calculate(instruments.ExchangeNSE, instruments.TypeEQ, broker.ProductCNC, broker.SideSell, md(t, "101.05"), 10)
	chargesMatch(t, "limit sell", fill.Charges, wantCharges)
	requireMoney(t, "limit sell net", fill.NetCashFlow,
		fill.GrossValue.Sub(fill.Charges.TotalCharges).StringFixed(4))
	assertFillLedger(t, pool, fill)
	walletCash = walletCash.Add(fill.NetCashFlow)

	// --- SL BUY: trigger persisted, limit fill at quote ---
	slBuy := place(broker.PlaceOrderRequest{
		InstrumentID: eqID, ClientOrderID: "sl-buy", Side: broker.SideBuy,
		OrderType: broker.OrderTypeSL, ProductType: broker.ProductCNC,
		Quantity: 2, Price: ptr("106.00"), TriggerPrice: ptr("105.00"),
	})
	if got := process(eqID, "104.95"); len(got) != 0 {
		t.Fatalf("SL buy triggered early: %+v", got)
	}
	slState, _ := pb.GetOrder(ctx, user.AccountID, slBuy.ID)
	if slState.TriggeredAt != nil || slState.Status != broker.StatusOpen {
		t.Fatalf("untriggered SL state = %+v", slState)
	}
	res = process(eqID, "105.50")
	if len(res) != 1 || res[0].Fill == nil || !res[0].Triggered {
		t.Fatalf("SL buy results = %+v", res)
	}
	fill = *res[0].Fill
	requireMoney(t, "SL buy price", fill.Price, "105.50")
	wantCharges, _ = fees.Calculate(instruments.ExchangeNSE, instruments.TypeEQ, broker.ProductCNC, broker.SideBuy, md(t, "105.50"), 2)
	chargesMatch(t, "SL buy", fill.Charges, wantCharges)
	assertFillLedger(t, pool, fill)
	slState, _ = pb.GetOrder(ctx, user.AccountID, slBuy.ID)
	if slState.Status != broker.StatusFilled || slState.TriggeredAt == nil {
		t.Fatalf("filled SL state = %+v", slState)
	}
	walletCash = walletCash.Add(fill.NetCashFlow)

	// --- SL-M SELL with Market Price Protection ---
	slm := place(broker.PlaceOrderRequest{
		InstrumentID: eqID, ClientOrderID: "slm-sell", Side: broker.SideSell,
		OrderType: broker.OrderTypeSLM, ProductType: broker.ProductMIS,
		Quantity: 1, TriggerPrice: ptr("90.50"), ProtectionPrice: ptr("89.50"),
	})
	if got := process(eqID, "91.00"); len(got) != 0 {
		t.Fatalf("SL-M sell triggered early: %+v", got)
	}
	// Quote gaps below protection: stop triggers but no fill yet.
	res = process(eqID, "89.40")
	if len(res) != 1 || !res[0].Triggered || res[0].Fill != nil || res[0].Status != broker.StatusOpen {
		t.Fatalf("SL-M trigger-only result = %+v", res)
	}
	res = process(eqID, "89.50")
	if len(res) != 1 || res[0].Fill == nil || !res[0].Triggered {
		t.Fatalf("SL-M protected fill results = %+v", res)
	}
	fill = *res[0].Fill
	requireMoney(t, "SL-M protected price", fill.Price, "89.50")
	wantCharges, _ = fees.Calculate(instruments.ExchangeNSE, instruments.TypeEQ, broker.ProductMIS, broker.SideSell, md(t, "89.50"), 1)
	chargesMatch(t, "SL-M sell", fill.Charges, wantCharges)
	assertFillLedger(t, pool, fill)
	slmState, _ := pb.GetOrder(ctx, user.AccountID, slm.ID)
	if slmState.TriggeredAt == nil || slmState.Status != broker.StatusFilled {
		t.Fatalf("filled SL-M state = %+v", slmState)
	}
	walletCash = walletCash.Add(fill.NetCashFlow)

	// --- MARKET BUY protected by a hard cap ---
	place(broker.PlaceOrderRequest{
		InstrumentID: eqID, ClientOrderID: "mpp-buy", Side: broker.SideBuy,
		OrderType: broker.OrderTypeMarket, ProductType: broker.ProductCNC,
		Quantity: 1, ProtectionPrice: ptr("100.00"),
	})
	res = process(eqID, "100.00")
	if len(res) != 1 || res[0].Fill == nil {
		t.Fatalf("protected market results = %+v", res)
	}
	fill = *res[0].Fill
	requireMoney(t, "protected market price", fill.Price, "100.00")
	wantCharges, _ = fees.Calculate(instruments.ExchangeNSE, instruments.TypeEQ, broker.ProductCNC, broker.SideBuy, md(t, "100.00"), 1)
	chargesMatch(t, "protected market", fill.Charges, wantCharges)
	assertFillLedger(t, pool, fill)
	walletCash = walletCash.Add(fill.NetCashFlow)

	// --- NFO OPTION MARKET BUY with F&O charges and lot validation ---
	_, err = pb.PlaceOrder(ctx, broker.PlaceOrderRequest{
		UserID: user.UserID, AccountID: user.AccountID, InstrumentID: optID,
		ClientOrderID: "bad-lot", Side: broker.SideBuy, OrderType: broker.OrderTypeMarket,
		ProductType: broker.ProductNRML, Quantity: 25,
	})
	if !errors.Is(err, broker.ErrInvalidOrder) {
		t.Fatalf("odd lot err = %v, want ErrInvalidOrder", err)
	}
	place(broker.PlaceOrderRequest{
		InstrumentID: optID, ClientOrderID: "option-buy", Side: broker.SideBuy,
		OrderType: broker.OrderTypeMarket, ProductType: broker.ProductNRML, Quantity: 50,
	})
	res = process(optID, "100.00")
	if len(res) != 1 || res[0].Fill == nil {
		t.Fatalf("option buy results = %+v", res)
	}
	fill = *res[0].Fill
	requireMoney(t, "option fill price", fill.Price, "100.05")
	requireMoney(t, "option gross", fill.GrossValue, "5002.50")
	wantCharges, _ = fees.Calculate(instruments.ExchangeNFO, instruments.TypeCE, broker.ProductNRML, broker.SideBuy, md(t, "100.05"), 50)
	chargesMatch(t, "option buy", fill.Charges, wantCharges)
	assertFillLedger(t, pool, fill)
	walletCash = walletCash.Add(fill.NetCashFlow)

	// --- Modify and cancel open orders ---
	modOrder := place(broker.PlaceOrderRequest{
		InstrumentID: eqID, ClientOrderID: "modify-me", Side: broker.SideBuy,
		OrderType: broker.OrderTypeLimit, ProductType: broker.ProductCNC,
		Quantity: 1, Price: ptr("50.00"),
	})
	badPrice := ptr("60.03") // not a multiple of tick 0.05
	_, err = pb.ModifyOrder(ctx, broker.ModifyOrderRequest{
		UserID: user.UserID, AccountID: user.AccountID, OrderID: modOrder.ID, Price: badPrice,
	})
	if !errors.Is(err, broker.ErrInvalidOrder) {
		t.Fatalf("off-tick modify err = %v, want ErrInvalidOrder", err)
	}
	newQty := int64(2)
	modified, err := pb.ModifyOrder(ctx, broker.ModifyOrderRequest{
		UserID: user.UserID, AccountID: user.AccountID, OrderID: modOrder.ID,
		Price: ptr("60.00"), Quantity: &newQty,
	})
	if err != nil {
		t.Fatalf("ModifyOrder: %v", err)
	}
	if modified.Quantity != 2 || modified.Price == nil || !modified.Price.Equal(md(t, "60.00")) {
		t.Fatalf("modified order = %+v", modified)
	}
	cancelled, err := pb.CancelOrder(ctx, broker.CancelOrderRequest{
		UserID: user.UserID, AccountID: user.AccountID, OrderID: modOrder.ID,
	})
	if err != nil {
		t.Fatalf("CancelOrder: %v", err)
	}
	if cancelled.Status != broker.StatusCancelled || cancelled.CancelledQuantity != 2 || cancelled.CompletedAt == nil {
		t.Fatalf("cancelled order = %+v", cancelled)
	}
	if _, err := pb.CancelOrder(ctx, broker.CancelOrderRequest{
		UserID: user.UserID, AccountID: user.AccountID, OrderID: modOrder.ID,
	}); !errors.Is(err, broker.ErrOrderNotOpen) {
		t.Fatalf("cancel twice err = %v, want ErrOrderNotOpen", err)
	}
	if _, err := pb.ModifyOrder(ctx, broker.ModifyOrderRequest{
		UserID: user.UserID, AccountID: user.AccountID, OrderID: modOrder.ID, Price: ptr("61.00"),
	}); !errors.Is(err, broker.ErrOrderNotOpen) {
		t.Fatalf("modify cancelled err = %v, want ErrOrderNotOpen", err)
	}

	// Wallet reflects every fill; immutable ledger sums to cash and the latest
	// balance_after.
	wallet, err = pb.GetFunds(ctx, user.AccountID)
	if err != nil {
		t.Fatalf("GetFunds final: %v", err)
	}
	requireMoney(t, "final cash", wallet.CashBalance, walletCash.StringFixed(4))
	// Open positions (CNC, NRML and a short MIS leg) keep their margin blocked
	// until they are closed; every closed leg releases its margin.
	if !wallet.BlockedMargin.IsPositive() {
		t.Fatalf("expected margin blocked for open positions, got %s", wallet.BlockedMargin)
	}
	requireMoney(t, "final available", wallet.AvailableCash,
		wallet.CashBalance.Sub(wallet.BlockedMargin).StringFixed(4))
	var positionMarginSum string
	if err := pool.QueryRow(ctx, `
		SELECT COALESCE(SUM(margin_blocked), 0)::text FROM positions
		WHERE account_id = $1::uuid AND net_quantity <> 0
	`, user.AccountID.String()).Scan(&positionMarginSum); err != nil {
		t.Fatalf("sum position margin: %v", err)
	}
	requireMoney(t, "blocked equals open position margin", wallet.BlockedMargin, positionMarginSum)
	assertLedgerInvariant(t, pool, user.AccountID)
	positions, err := pb.GetPositions(ctx, user.AccountID, time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("GetPositions: %v", err)
	}
	type posKey struct {
		id      int64
		product broker.ProductType
	}
	openQty := map[posKey]int64{}
	for _, pos := range positions {
		openQty[posKey{pos.InstrumentID, pos.ProductType}] += pos.NetQuantity
	}
	if openQty[posKey{eqID, broker.ProductCNC}] != 8 {
		t.Fatalf("expected net 8 shares open in eq CNC, positions = %+v", positions)
	}
	if openQty[posKey{eqID, broker.ProductMIS}] != -1 {
		t.Fatalf("expected net -1 share open in eq MIS, positions = %+v", positions)
	}
	if openQty[posKey{optID, broker.ProductNRML}] != 50 {
		t.Fatalf("expected 50 option lots open in NRML, positions = %+v", positions)
	}
	var dailyRealized, dailyCharges string
	if err := pool.QueryRow(ctx, `
		SELECT realized_pnl::text, charges_paid::text
		FROM account_daily_stats WHERE account_id = $1::uuid
		ORDER BY trade_date DESC LIMIT 1
	`, user.AccountID.String()).Scan(&dailyRealized, &dailyCharges); err != nil {
		t.Fatalf("load account_daily_stats: %v", err)
	}
	if dailyCharges == "0.0000" {
		t.Fatalf("expected charges_paid to be recorded in account_daily_stats, got %s", dailyCharges)
	}

	// --- Insufficient paper funds rejects the order without ledger/fill ---
	_, err = pb.PlaceOrder(ctx, broker.PlaceOrderRequest{
		UserID: poorUser.UserID, AccountID: poorUser.AccountID, InstrumentID: poorEQ,
		ClientOrderID: "poor-buy", Side: broker.SideBuy, OrderType: broker.OrderTypeMarket,
		ProductType: broker.ProductCNC, Quantity: 1,
	})
	if err != nil {
		t.Fatalf("PlaceOrder poor: %v", err)
	}
	res = process(poorEQ, "2000.00")
	if len(res) != 1 || res[0].Status != broker.StatusRejected || res[0].Fill != nil ||
		!strings.Contains(res[0].Reason, "insufficient") {
		t.Fatalf("poor results = %+v", res)
	}
	poorWallet, err := pb.GetFunds(ctx, poorUser.AccountID)
	if err != nil {
		t.Fatalf("poor GetFunds: %v", err)
	}
	requireMoney(t, "poor wallet untouched", poorWallet.CashBalance, "1000.0000")
	requireMoney(t, "poor charges untouched", poorWallet.TotalChargesPaid, "0")
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM fills f
		JOIN orders o ON o.id = f.order_id
		WHERE o.account_id = $1::uuid
	`, poorUser.AccountID.String()).Scan(&fillCount); err != nil {
		t.Fatalf("count poor fills: %v", err)
	}
	if fillCount != 0 {
		t.Fatalf("poor account has %d fills", fillCount)
	}
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM paper_ledger_entries WHERE account_id = $1::uuid
	`, poorUser.AccountID.String()).Scan(&fillCount); err != nil {
		t.Fatalf("count poor ledger: %v", err)
	}
	if fillCount != 1 {
		t.Fatalf("poor ledger entries = %d, want opening only", fillCount)
	}
	poorOrder, err := pb.GetOrder(ctx, poorUser.AccountID, res[0].OrderID)
	if err != nil {
		t.Fatalf("GetOrder poor: %v", err)
	}
	if poorOrder.Status != broker.StatusRejected || poorOrder.RejectReason == "" || poorOrder.CompletedAt == nil {
		t.Fatalf("rejected order = %+v", poorOrder)
	}
	assertLedgerInvariant(t, pool, poorUser.AccountID)

	// Unknown account / order errors.
	if _, err := pb.GetFunds(ctx, uuid.New()); !errors.Is(err, broker.ErrAccountNotFound) {
		t.Fatalf("unknown account err = %v", err)
	}
	if _, err := pb.GetOrder(ctx, user.AccountID, uuid.New()); !errors.Is(err, broker.ErrOrderNotFound) {
		t.Fatalf("unknown order err = %v", err)
	}
}
