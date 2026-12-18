package markets_test

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/shopspring/decimal"

	"inditradeos/oms-go/internal/markets"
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

func seedInstrument(t *testing.T, pool *pgxpool.Pool, symbol string) int64 {
	t.Helper()
	ctx := context.Background()
	var id int64
	err := pool.QueryRow(ctx, `
		INSERT INTO instruments (exchange, tradingsymbol, instrument_type)
		VALUES ('NSE', $1, 'EQ')
		RETURNING id
	`, symbol).Scan(&id)
	if err != nil {
		t.Fatalf("seed instrument: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(),
			`DELETE FROM market_ticks WHERE instrument_id = $1`, id)
		_, _ = pool.Exec(context.Background(),
			`DELETE FROM candles WHERE instrument_id = $1`, id)
		_, _ = pool.Exec(context.Background(),
			`DELETE FROM instruments WHERE id = $1`, id)
	})
	return id
}

func dec(s string) decimal.Decimal { return decimal.RequireFromString(s) }

func istDay(day, hour, min, sec int) time.Time {
	ist := time.FixedZone("IST", 5*60*60+30*60)
	return time.Date(2026, 12, day, hour, min, sec, 0, ist)
}

func TestStoreUpsertCandles(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	instID := seedInstrument(t, pool, "MKTUPD1")
	store := markets.NewStore(pool)

	bucket := istDay(17, 9, 15, 0)
	first := markets.Candle{
		InstrumentID: instID,
		Timeframe:    markets.TF1m,
		BucketStart:  bucket,
		Open:         dec("100.25"),
		High:         dec("105.10"),
		Low:          dec("99.80"),
		Close:        dec("104.00"),
		Volume:       dec("200"),
		Turnover:     dec("20800.50"),
		TickCount:    5,
	}
	if err := store.UpsertCandles(ctx, []markets.Candle{first}); err != nil {
		t.Fatalf("first upsert: %v", err)
	}

	// Re-upsert: higher high, lower low, new close, absolute tick_count.
	// open must stay at the first-written value (not in DO UPDATE SET).
	second := first
	second.High = dec("106.00")
	second.Low = dec("99.50")
	second.Close = dec("101.00")
	second.TickCount = 9
	if err := store.UpsertCandles(ctx, []markets.Candle{second}); err != nil {
		t.Fatalf("second upsert: %v", err)
	}

	var openText, highText, lowText, closeText, volumeText, turnoverText, oiText, tickCount string
	var source string
	err := pool.QueryRow(ctx, `
		SELECT open::text, high::text, low::text, close::text,
		       volume::text, turnover::text,
		       COALESCE(open_interest::text, ''), source, tick_count::text
		FROM candles
		WHERE instrument_id = $1 AND timeframe = '1m' AND bucket_start = $2
	`, instID, bucket).Scan(&openText, &highText, &lowText, &closeText,
		&volumeText, &turnoverText, &oiText, &source, &tickCount)
	if err != nil {
		t.Fatalf("read back candle: %v", err)
	}
	checks := []struct{ got, want, field string }{
		{openText, "100.25", "open"},
		{highText, "106.00", "high"},
		{lowText, "99.50", "low"},
		{closeText, "101.00", "close"},
		{volumeText, "200", "volume"},
		{turnoverText, "20800.50", "turnover"},
		{oiText, "", "open_interest"},
		{source, "oms-go", "source"},
		{tickCount, "9", "tick_count"},
	}
	for _, c := range checks {
		if c.field == "source" {
			if c.got != c.want {
				t.Errorf("%s = %s, want %s", c.field, c.got, c.want)
			}
			continue
		}
		if c.got == "" && c.want == "" {
			continue // NULL column read back as empty (open_interest)
		}
		gotD, errG := decimal.NewFromString(c.got)
		wantD, errW := decimal.NewFromString(c.want)
		if errG != nil || errW != nil {
			t.Errorf("%s = %q, want %q (parse error: got=%v want=%v)", c.field, c.got, c.want, errG, errW)
			continue
		}
		if !gotD.Equal(wantD) {
			t.Errorf("%s = %s, want %s", c.field, c.got, c.want)
		}
	}
}

func TestStoreUpsertOpenInterestCoalesce(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	instID := seedInstrument(t, pool, "MKTOI1")
	store := markets.NewStore(pool)
	bucket := istDay(17, 9, 15, 0)

	base := markets.Candle{
		InstrumentID: instID,
		Timeframe:    markets.TF5m,
		BucketStart:  bucket,
		Open:         dec("10"), High: dec("11"), Low: dec("9"), Close: dec("10.5"),
	}
	if err := store.UpsertCandles(ctx, []markets.Candle{base}); err != nil {
		t.Fatal(err)
	}
	withOI := base
	withOI.HasOpenInterest = true
	withOI.OpenInterest = dec("55000")
	if err := store.UpsertCandles(ctx, []markets.Candle{withOI}); err != nil {
		t.Fatal(err)
	}
	// Upsert without OI must not clear a previously stored value.
	if err := store.UpsertCandles(ctx, []markets.Candle{base}); err != nil {
		t.Fatal(err)
	}
	var oi string
	err := pool.QueryRow(ctx, `
		SELECT open_interest::text FROM candles
		WHERE instrument_id = $1 AND timeframe = '5m' AND bucket_start = $2
	`, instID, bucket).Scan(&oi)
	if err != nil {
		t.Fatal(err)
	}
	if !dec(oi).Equal(dec("55000")) {
		t.Errorf("open_interest = %s, want 55000", oi)
	}
}

func TestStoreUpsertRejectsInvalidCandles(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	instID := seedInstrument(t, pool, "MKTINV1")
	store := markets.NewStore(pool)
	bucket := istDay(17, 9, 15, 0)

	bad := []markets.Candle{
		{InstrumentID: 0, Timeframe: markets.TF1m, BucketStart: bucket,
			Open: dec("1"), High: dec("1"), Low: dec("1"), Close: dec("1")},
		{InstrumentID: instID, Timeframe: markets.Timeframe("2m"), BucketStart: bucket,
			Open: dec("1"), High: dec("1"), Low: dec("1"), Close: dec("1")},
		{InstrumentID: instID, Timeframe: markets.TF1m,
			Open: dec("1"), High: dec("1"), Low: dec("1"), Close: dec("1")},
	}
	for i, c := range bad {
		if err := store.UpsertCandles(ctx, []markets.Candle{c}); err == nil {
			t.Errorf("bad candle %d accepted", i)
		}
	}
}

func TestStoreInsertTicksSkipsInvalidRows(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	instID := seedInstrument(t, pool, "MKTICK1")
	store := markets.NewStore(pool)

	cum := dec("1200")
	oi := dec("5000")
	bid := dec("99.9")
	ask := dec("100.1")
	ticks := []markets.Tick{
		{
			Source: markets.SourceZerodha, BrokerToken: "738561", InstrumentID: instID,
			Price: dec("100.05"), LastQty: 25, CumVolume: &cum, OpenInterest: &oi,
			BidPrice: &bid, AskPrice: &ask, ReceivedAt: istDay(17, 9, 15, 0),
		},
		{Source: markets.SourceZerodha, InstrumentID: 0, Price: dec("1"), ReceivedAt: istDay(17, 9, 15, 0)},
		{Source: markets.SourceDhan, InstrumentID: instID, Price: decimal.Zero, ReceivedAt: istDay(17, 9, 15, 0)},
	}
	if err := store.InsertTicks(ctx, ticks); err != nil {
		t.Fatalf("InsertTicks: %v", err)
	}
	var count int
	err := pool.QueryRow(ctx, `
		SELECT count(*) FROM market_ticks WHERE instrument_id = $1
	`, instID).Scan(&count)
	if err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Errorf("market_ticks rows = %d, want 1 (invalid rows skipped)", count)
	}
	var lastPrice, volume, openInterest, bidPrice, askPrice, source string
	var lastQty int64
	err = pool.QueryRow(ctx, `
		SELECT last_price::text, last_quantity, COALESCE(volume::text,''),
		       COALESCE(open_interest::text,''), bid_price::text, ask_price::text, source::text
		FROM market_ticks WHERE instrument_id = $1
	`, instID).Scan(&lastPrice, &lastQty, &volume, &openInterest, &bidPrice, &askPrice, &source)
	if err != nil {
		t.Fatal(err)
	}
	if !dec(lastPrice).Equal(dec("100.05")) || lastQty != 25 {
		t.Errorf("tick = %s qty %d, want 100.05 qty 25", lastPrice, lastQty)
	}
	if !dec(volume).Equal(dec("1200")) || !dec(openInterest).Equal(dec("5000")) {
		t.Errorf("vol/OI = %s/%s", volume, openInterest)
	}
	if !dec(bidPrice).Equal(dec("99.9")) || !dec(askPrice).Equal(dec("100.1")) || source != "ZERODHA" {
		t.Errorf("bid/ask/source = %s/%s/%s", bidPrice, askPrice, source)
	}
}
