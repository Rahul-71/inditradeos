package instruments_test

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/shopspring/decimal"

	"inditradeos/oms-go/internal/instruments"
)

// Integration tests expect a dedicated, freshly migrated database in
// OMS_TEST_DATABASE_URL. A session advisory lock serialises snapshot sync
// tests with the broker integration tests in the same database.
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

func TestSyncSnapshotAndResolveOption(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	store := instruments.NewStore(pool)

	records, err := instruments.LoadCSV(strings.NewReader(
		"exchange,tradingsymbol,name,instrument_type,underlying,expiry_date,strike_price,option_type,lot_size,tick_size,freeze_quantity\n" +
			"NSE,TSTEQ,Test Equity,EQ,,,,,1,0.05,1000\n" +
			"NFO,TSTFUT,Test Future,FUT,TST,2026-01-29,,,50,0.05,1800\n" +
			"NFO,TSTJAN08CE25000,Jan08 25000 CE,CE,TST,2026-01-08,25000,CE,50,0.05,1800\n" +
			"NFO,TSTJAN08CE25050,Jan08 25050 CE,CE,TST,2026-01-08,25050,CE,50,0.05,1800\n" +
			"NFO,TSTJAN15CE25000,Jan15 25000 CE,CE,TST,2026-01-15,25000,CE,50,0.05,1800\n" +
			"NFO,TSTJAN08PE25000,Jan08 25000 PE,PE,TST,2026-01-08,25000,PE,50,0.05,1800\n",
	))
	if err != nil {
		t.Fatalf("LoadCSV: %v", err)
	}
	syncedAt := time.Date(2026, 1, 5, 3, 0, 0, 0, time.UTC) // 08:30 IST
	res, err := instruments.SyncSnapshot(ctx, pool, records, syncedAt)
	if err != nil {
		t.Fatalf("SyncSnapshot: %v", err)
	}
	if res.Upserted != int64(len(records)) {
		t.Fatalf("upserted = %d, want %d", res.Upserted, len(records))
	}
	if len(res.Exchanges) != 2 || res.Exchanges[0] != instruments.ExchangeNFO || res.Exchanges[1] != instruments.ExchangeNSE {
		t.Fatalf("exchanges = %v, want sorted [NFO NSE]", res.Exchanges)
	}

	eq, err := store.GetByExchangeSymbol(ctx, instruments.ExchangeNSE, "TSTEQ")
	if err != nil {
		t.Fatalf("GetByExchangeSymbol: %v", err)
	}
	if eq.ID <= 0 || !eq.IsActive || eq.InstrumentType != instruments.TypeEQ || eq.FreezeQuantity != 1000 ||
		!eq.LastSyncedAt.Equal(syncedAt) {
		t.Fatalf("unexpected EQ row: %+v", eq)
	}
	byID, err := store.GetByID(ctx, eq.ID)
	if err != nil || byID.TradingSymbol != "TSTEQ" {
		t.Fatalf("GetByID = %+v, %v", byID, err)
	}
	if _, err := store.GetByExchangeSymbol(ctx, instruments.ExchangeNSE, "MISSING"); !errors.Is(err, instruments.ErrInstrumentNotFound) {
		t.Fatalf("missing symbol err = %v, want ErrInstrumentNotFound", err)
	}

	asOf := time.Date(2026, 1, 5, 4, 0, 0, 0, time.UTC)
	// ATM resolution: spot 25025 is equidistant from 25000 and 25050; lower
	// strike wins and the nearest expiry (Jan 08) is chosen.
	atm, err := store.ResolveOption(ctx, instruments.OptionQuery{
		Underlying: "tst", OptionType: instruments.OptionCE,
		SpotPrice: decimalFromString(t, "25025"), AsOf: asOf,
	})
	if err != nil {
		t.Fatalf("ResolveOption ATM: %v", err)
	}
	if atm.TradingSymbol != "TSTJAN08CE25000" || atm.ExpiryDate == nil || atm.ExpiryDate.Format(instruments.DateLayout) != "2026-01-08" {
		t.Fatalf("ATM = %+v, want TSTJAN08CE25000", atm)
	}

	nearest, err := store.ResolveOption(ctx, instruments.OptionQuery{
		Underlying: "TST", OptionType: instruments.OptionCE,
		SpotPrice: decimalFromString(t, "25040"), AsOf: asOf,
	})
	if err != nil {
		t.Fatalf("ResolveOption nearest: %v", err)
	}
	if nearest.TradingSymbol != "TSTJAN08CE25050" {
		t.Fatalf("nearest = %s, want TSTJAN08CE25050", nearest.TradingSymbol)
	}

	fixedExpiry := time.Date(2026, 1, 15, 0, 0, 0, 0, time.UTC)
	next, err := store.ResolveOption(ctx, instruments.OptionQuery{
		Underlying: "TST", OptionType: instruments.OptionCE,
		SpotPrice: decimalFromString(t, "25000"), Expiry: &fixedExpiry, AsOf: asOf,
	})
	if err != nil || next.TradingSymbol != "TSTJAN15CE25000" {
		t.Fatalf("fixed expiry = %+v, %v", next, err)
	}

	pe, err := store.ResolveOption(ctx, instruments.OptionQuery{
		Underlying: "TST", OptionType: instruments.OptionPE,
		SpotPrice: decimalFromString(t, "25000"), AsOf: asOf,
	})
	if err != nil || pe.TradingSymbol != "TSTJAN08PE25000" {
		t.Fatalf("PE = %+v, %v", pe, err)
	}
	// Expired contract is skipped when no expiry is pinned.
	afterExpiry := time.Date(2026, 1, 9, 4, 0, 0, 0, time.UTC)
	nextCE, err := store.ResolveOption(ctx, instruments.OptionQuery{
		Underlying: "TST", OptionType: instruments.OptionCE,
		SpotPrice: decimalFromString(t, "25000"), AsOf: afterExpiry,
	})
	if err != nil || nextCE.TradingSymbol != "TSTJAN15CE25000" {
		t.Fatalf("rolled expiry = %+v, %v", nextCE, err)
	}

	// Second snapshot removes Jan08 CE/PE, Jan08 25050 and the future. The
	// missing rows become inactive and ATM resolution skips them.
	second := []instruments.Record{}
	for _, rec := range records {
		if rec.TradingSymbol == "TSTEQ" || rec.TradingSymbol == "TSTJAN15CE25000" {
			second = append(second, rec)
		}
	}
	syncedAt2 := syncedAt.Add(24 * time.Hour)
	res2, err := instruments.SyncSnapshot(ctx, pool, second, syncedAt2)
	if err != nil {
		t.Fatalf("SyncSnapshot second: %v", err)
	}
	if res2.Upserted != 2 || res2.Deactivated < 4 {
		t.Fatalf("second sync result = %+v, want 2 upserted and >=4 deactivated", res2)
	}
	removed, err := store.GetByExchangeSymbol(ctx, instruments.ExchangeNFO, "TSTJAN08CE25000")
	if err != nil {
		t.Fatalf("load deactivated: %v", err)
	}
	if removed.IsActive {
		t.Fatal("removed contract still active")
	}
	// Resolving CE Jan08 now falls forward to the Jan15 contract.
	nextCE, err = store.ResolveOption(ctx, instruments.OptionQuery{
		Underlying: "TST", OptionType: instruments.OptionCE,
		SpotPrice: decimalFromString(t, "25000"), AsOf: asOf,
	})
	if err != nil || nextCE.TradingSymbol != "TSTJAN15CE25000" {
		t.Fatalf("post-sync resolve = %+v, %v", nextCE, err)
	}

	if _, err := instruments.SyncSnapshot(ctx, pool, nil, syncedAt); !errors.Is(err, instruments.ErrInvalidRecord) {
		t.Fatalf("empty sync err = %v, want ErrInvalidRecord", err)
	}
	dup := []instruments.Record{records[0], records[0]}
	if _, err := instruments.SyncSnapshot(ctx, pool, dup, syncedAt); !errors.Is(err, instruments.ErrDuplicateInstrument) {
		t.Fatalf("duplicate sync err = %v, want ErrDuplicateInstrument", err)
	}
	if _, err := store.ResolveOption(ctx, instruments.OptionQuery{
		Underlying: "TST", OptionType: "XX", SpotPrice: decimalFromString(t, "25000"), AsOf: asOf,
	}); !errors.Is(err, instruments.ErrInvalidRecord) {
		t.Fatalf("bad option type err = %v, want ErrInvalidRecord", err)
	}
}

func decimalFromString(t *testing.T, s string) decimal.Decimal {
	t.Helper()
	d, err := decimal.NewFromString(s)
	if err != nil {
		t.Fatalf("decimal %q: %v", s, err)
	}
	return d
}
