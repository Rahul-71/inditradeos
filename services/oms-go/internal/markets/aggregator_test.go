package markets

import (
	"testing"
	"time"

	"github.com/shopspring/decimal"
)

func istDay(day, hour, min, sec int) time.Time {
	return time.Date(2026, 12, day, hour, min, sec, 0, ist)
}

func dec(s string) decimal.Decimal { return decimal.RequireFromString(s) }

func newTestAggregator(t *testing.T, tfs ...Timeframe) *Aggregator {
	t.Helper()
	a, err := NewAggregator(tfs, func() time.Time { return istDay(17, 9, 15, 0) })
	if err != nil {
		t.Fatalf("NewAggregator: %v", err)
	}
	return a
}

func tickAt(at time.Time, price string) Tick {
	return Tick{
		Source:       SourceZerodha,
		BrokerToken:  "738561",
		InstrumentID: 42,
		Price:        dec(price),
		ReceivedAt:   at,
	}
}

func TestBucketStartSessionAnchor(t *testing.T) {
	cases := []struct {
		tf   Timeframe
		at   time.Time
		want time.Time
	}{
		// Intraday buckets anchor at 09:15 IST, not UTC/wall-clock hours.
		{TF1m, istDay(17, 9, 15, 0), istDay(17, 9, 15, 0)},
		{TF1m, istDay(17, 9, 15, 59), istDay(17, 9, 15, 0)},
		{TF1m, istDay(17, 9, 16, 0), istDay(17, 9, 16, 0)},
		{TF3m, istDay(17, 9, 17, 59), istDay(17, 9, 15, 0)},
		{TF3m, istDay(17, 9, 18, 0), istDay(17, 9, 18, 0)},
		{TF5m, istDay(17, 9, 19, 59), istDay(17, 9, 15, 0)},
		{TF15m, istDay(17, 9, 29, 59), istDay(17, 9, 15, 0)},
		{TF15m, istDay(17, 9, 30, 0), istDay(17, 9, 30, 0)},
		{TF1h, istDay(17, 9, 15, 0), istDay(17, 9, 15, 0)},
		{TF1h, istDay(17, 10, 14, 59), istDay(17, 9, 15, 0)},
		{TF1h, istDay(17, 10, 15, 0), istDay(17, 10, 15, 0)},
		{TF1h, istDay(17, 15, 15, 0), istDay(17, 15, 15, 0)}, // shortened last hour
		// Closing tick joins the session's last bucket.
		{TF1m, istDay(17, 15, 30, 0), istDay(17, 15, 29, 0)},
		{TF15m, istDay(17, 15, 30, 0), istDay(17, 15, 15, 0)},
		{TF1h, istDay(17, 15, 30, 0), istDay(17, 15, 15, 0)},
		// Daily bucket starts at 09:15 IST of the trading day.
		{TF1d, istDay(17, 9, 15, 0), istDay(17, 9, 15, 0)},
		{TF1d, istDay(17, 15, 30, 0), istDay(17, 9, 15, 0)},
	}
	for _, c := range cases {
		got, err := BucketStart(c.tf, c.at)
		if err != nil {
			t.Errorf("BucketStart(%s, %s): %v", c.tf, c.at, err)
			continue
		}
		if !got.Equal(c.want) {
			t.Errorf("BucketStart(%s, %s) = %s, want %s", c.tf, c.at, got, c.want)
		}
	}
}

func TestBucketStartOutsideSession(t *testing.T) {
	for _, at := range []time.Time{
		istDay(17, 9, 14, 59),  // pre-open
		istDay(17, 15, 30, 1),  // post-close
		istDay(17, 8, 0, 0),    // early morning
		istDay(17, 23, 59, 59), // night
	} {
		for _, tf := range AllTimeframes {
			if _, err := BucketStart(tf, at); err == nil {
				t.Errorf("BucketStart(%s, %s) = nil error, want ErrOutsideSession", tf, at)
			}
		}
	}
}

func TestBucketEnd(t *testing.T) {
	cases := []struct {
		tf    Timeframe
		start time.Time
		want  time.Time
	}{
		{TF1m, istDay(17, 9, 15, 0), istDay(17, 9, 16, 0)},
		{TF1h, istDay(17, 9, 15, 0), istDay(17, 10, 15, 0)},
		{TF1h, istDay(17, 15, 15, 0), istDay(17, 15, 30, 0)}, // capped at close
		{TF1d, istDay(17, 9, 15, 0), istDay(17, 15, 30, 0)},
	}
	for _, c := range cases {
		got, err := BucketEnd(c.tf, c.start)
		if err != nil {
			t.Errorf("BucketEnd(%s): %v", c.tf, err)
			continue
		}
		if !got.Equal(c.want) {
			t.Errorf("BucketEnd(%s, %s) = %s, want %s", c.tf, c.start, got, c.want)
		}
	}
}

func TestAggregatorOpenAtSessionStart(t *testing.T) {
	a := newTestAggregator(t, TF1m)
	events, err := a.Update(tickAt(istDay(17, 9, 15, 0), "100.05"))
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("got %d events, want 1", len(events))
	}
	c := events[0]
	if !c.BucketStart.Equal(istDay(17, 9, 15, 0)) {
		t.Errorf("BucketStart = %s, want 09:15:00 IST", c.BucketStart)
	}
	if c.Open.String() != "100.05" || c.Closed {
		t.Errorf("candle = %+v, want open 100.05 forming", c)
	}
}

func TestAggregatorRolloverClosesPrevious(t *testing.T) {
	a := newTestAggregator(t, TF1m)
	if _, err := a.Update(tickAt(istDay(17, 9, 15, 30), "100")); err != nil {
		t.Fatal(err)
	}
	events, err := a.Update(tickAt(istDay(17, 9, 16, 0), "101"))
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 {
		t.Fatalf("got %d events, want 2 (closed + forming)", len(events))
	}
	closed, forming := events[0], events[1]
	if !closed.Closed || !closed.BucketStart.Equal(istDay(17, 9, 15, 0)) {
		t.Errorf("first event = %+v, want closed 09:15 bucket", closed)
	}
	if closed.Open.String() != "100" || closed.Close.String() != "100" || closed.TickCount != 1 {
		t.Errorf("closed candle = %+v", closed)
	}
	if forming.Closed || !forming.BucketStart.Equal(istDay(17, 9, 16, 0)) {
		t.Errorf("second event = %+v, want forming 09:16 bucket", forming)
	}
}

func TestAggregatorCloseTickJoinsLastBucket(t *testing.T) {
	// 15:29:59 forms the last 1m bucket; the 15:30:00 print must join it,
	// not open a [15:30,15:31) bucket outside the session.
	a := newTestAggregator(t, TF1m)
	events, err := a.Update(tickAt(istDay(17, 15, 29, 59), "250.10"))
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || !events[0].BucketStart.Equal(istDay(17, 15, 29, 0)) {
		t.Fatalf("events = %+v, want single 15:29 bucket", events)
	}
	events, err = a.Update(tickAt(istDay(17, 15, 30, 0), "250.20"))
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 {
		t.Fatalf("got %d events, want 1 (same bucket updated)", len(events))
	}
	if !events[0].BucketStart.Equal(istDay(17, 15, 29, 0)) {
		t.Errorf("closing tick opened bucket %s, want join of 15:29", events[0].BucketStart)
	}
	if events[0].Close.String() != "250.2" || events[0].TickCount != 2 {
		t.Errorf("candle = %+v", events[0])
	}
}

func TestAggregatorRejectsOutsideSession(t *testing.T) {
	a := newTestAggregator(t, TF1m, TF1h)
	events, err := a.Update(tickAt(istDay(17, 9, 10, 0), "100"))
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 0 {
		t.Errorf("pre-open tick produced %d events, want 0", len(events))
	}
	if s := a.SnapshotStats(); s.TicksRejected != 1 {
		t.Errorf("TicksRejected = %d, want 1", s.TicksRejected)
	}
}

func TestAggregatorOHLCAndDecimalPrecision(t *testing.T) {
	a := newTestAggregator(t, TF5m)
	prices := []string{"100.25", "105.10", "95.05", "102.30", "100.25"}
	times := []time.Time{
		istDay(17, 9, 15, 0), istDay(17, 9, 16, 0), istDay(17, 9, 17, 0),
		istDay(17, 9, 18, 0), istDay(17, 9, 19, 0),
	}
	var last Candle
	for i := range prices {
		events, err := a.Update(tickAt(times[i], prices[i]))
		if err != nil {
			t.Fatal(err)
		}
		last = events[len(events)-1]
	}
	if last.Open.String() != "100.25" || last.High.String() != "105.1" ||
		last.Low.String() != "95.05" || last.Close.String() != "100.25" {
		t.Errorf("OHLC = %s/%s/%s/%s, want 100.25/105.1/95.05/100.25",
			last.Open, last.High, last.Low, last.Close)
	}
	if last.TickCount != 5 {
		t.Errorf("TickCount = %d, want 5", last.TickCount)
	}
}

func TestAggregatorVolumeDeltas(t *testing.T) {
	a := newTestAggregator(t, TF1m)
	mk := func(at time.Time, price string, cum string) Tick {
		tk := tickAt(at, price)
		v := dec(cum)
		tk.CumVolume = &v
		return tk
	}
	// First tick of the day seeds the baseline: zero volume.
	events, err := a.Update(mk(istDay(17, 9, 15, 0), "100", "1000"))
	if err != nil {
		t.Fatal(err)
	}
	if got := events[0].Volume.String(); got != "0" {
		t.Errorf("seed volume = %s, want 0", got)
	}
	// +200 cumulative.
	events, err = a.Update(mk(istDay(17, 9, 15, 30), "101", "1200"))
	if err != nil {
		t.Fatal(err)
	}
	if got := events[0].Volume.String(); got != "200" {
		t.Errorf("volume = %s, want 200", got)
	}
	if got := events[0].Turnover.String(); got != "20200" { // 101 * 200
		t.Errorf("turnover = %s, want 20200", got)
	}
	// Decreasing cumulative reseeds: zero delta.
	events, err = a.Update(mk(istDay(17, 9, 15, 45), "102", "50"))
	if err != nil {
		t.Fatal(err)
	}
	if got := events[0].Volume.String(); got != "200" {
		t.Errorf("volume after reseed = %s, want 200", got)
	}
	// Next-day tick seeds a fresh baseline.
	events, err = a.Update(mk(istDay(18, 9, 15, 0), "103", "10"))
	if err != nil {
		t.Fatal(err)
	}
	if got := events[len(events)-1].Volume.String(); got != "0" {
		t.Errorf("next-day seed volume = %s, want 0", got)
	}
}

func TestAggregatorOpenInterestLastWins(t *testing.T) {
	a := newTestAggregator(t, TF1m)
	oi1 := dec("55000")
	tk := tickAt(istDay(17, 9, 15, 0), "100")
	tk.OpenInterest = &oi1
	if _, err := a.Update(tk); err != nil {
		t.Fatal(err)
	}
	oi2 := dec("56250")
	tk2 := tickAt(istDay(17, 9, 15, 30), "101")
	tk2.OpenInterest = &oi2
	events, err := a.Update(tk2)
	if err != nil {
		t.Fatal(err)
	}
	c := events[0]
	if !c.HasOpenInterest || c.OpenInterest.String() != "56250" {
		t.Errorf("OI = %v/%s, want 56250", c.HasOpenInterest, c.OpenInterest)
	}
}

func TestAggregatorStaleTickIgnored(t *testing.T) {
	a := newTestAggregator(t, TF1m)
	if _, err := a.Update(tickAt(istDay(17, 9, 15, 0), "100")); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Update(tickAt(istDay(17, 9, 16, 0), "101")); err != nil {
		t.Fatal(err)
	}
	// Late tick for the already-rolled-over 09:15 bucket.
	events, err := a.Update(tickAt(istDay(17, 9, 15, 45), "999"))
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 0 {
		t.Errorf("stale tick produced %d events, want 0", len(events))
	}
	if s := a.SnapshotStats(); s.StaleTicks != 1 {
		t.Errorf("StaleTicks = %d, want 1", s.StaleTicks)
	}
}

func TestAggregatorFlushClosesBucketsAtSessionEnd(t *testing.T) {
	a := newTestAggregator(t, TF1m, TF1h, TF1d)
	// Tick at 14:05 opens: 1m [14:05,14:06), 1h [13:15,14:15), 1d [09:15,15:30).
	if _, err := a.Update(tickAt(istDay(17, 14, 5, 0), "100")); err != nil {
		t.Fatal(err)
	}
	// A flush before 15:30 closes finished buckets but not the daily one.
	closed := a.Flush(istDay(17, 15, 29, 59))
	if len(closed) != 2 { // 1m and 1h ended before 15:29:59
		t.Fatalf("early flush closed %d candles, want 2", len(closed))
	}
	for _, c := range closed {
		if !c.Closed {
			t.Errorf("flushed candle %+v not marked closed", c)
		}
	}
	// The 15:30 flush closes the daily bucket; total across flushes is 3.
	closed = a.Flush(istDay(17, 15, 30, 0))
	if len(closed) != 1 || closed[0].Timeframe != TF1d {
		t.Fatalf("close flush = %+v, want single 1d candle", closed)
	}
	// Idempotent: repeating the flush closes nothing.
	if closed := a.Flush(istDay(17, 15, 30, 0)); len(closed) != 0 {
		t.Errorf("second flush closed %d candles, want 0", len(closed))
	}
}

func TestAggregatorLateTickAfterFlushRejected(t *testing.T) {
	// A flush must not let a late tick reopen (and thus truncate) a final
	// bucket on the next persistence pass.
	a := newTestAggregator(t, TF1m)
	if _, err := a.Update(tickAt(istDay(17, 14, 5, 0), "100")); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Update(tickAt(istDay(17, 14, 5, 30), "101")); err != nil {
		t.Fatal(err)
	}
	a.Flush(istDay(17, 15, 30, 0))
	events, err := a.Update(tickAt(istDay(17, 14, 5, 45), "999"))
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 0 {
		t.Errorf("late tick reopened a flushed bucket: %+v", events)
	}
	if s := a.SnapshotStats(); s.StaleTicks != 1 {
		t.Errorf("StaleTicks = %d, want 1", s.StaleTicks)
	}
}

func TestAggregatorDailyBucketsPerDay(t *testing.T) {
	a := newTestAggregator(t, TF1d)
	events, err := a.Update(tickAt(istDay(17, 9, 15, 0), "100"))
	if err != nil {
		t.Fatal(err)
	}
	if !events[0].BucketStart.Equal(istDay(17, 9, 15, 0)) {
		t.Errorf("daily bucket = %s, want day-17 09:15 IST", events[0].BucketStart)
	}
	events, err = a.Update(tickAt(istDay(17, 15, 0, 0), "105"))
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || !events[0].BucketStart.Equal(istDay(17, 9, 15, 0)) {
		t.Fatalf("same-day tick = %+v, want same daily bucket", events)
	}
	events, err = a.Update(tickAt(istDay(18, 9, 20, 0), "110"))
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 {
		t.Fatalf("got %d events, want 2 (closed day-17 + forming day-18)", len(events))
	}
	if !events[0].Closed || !events[0].BucketStart.Equal(istDay(17, 9, 15, 0)) {
		t.Errorf("closed candle = %+v, want day-17", events[0])
	}
	if !events[1].BucketStart.Equal(istDay(18, 9, 15, 0)) {
		t.Errorf("forming candle = %+v, want day-18 09:15", events[1])
	}
}

func TestAggregatorInvalidTickRejected(t *testing.T) {
	a := newTestAggregator(t, TF1m)
	if _, err := a.Update(Tick{InstrumentID: 0, Price: dec("100"), ReceivedAt: istDay(17, 9, 15, 0)}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Update(Tick{InstrumentID: 1, Price: decimal.Zero, ReceivedAt: istDay(17, 9, 15, 0)}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Update(Tick{InstrumentID: 1, Price: decimal.NewFromInt(-5), ReceivedAt: istDay(17, 9, 15, 0)}); err != nil {
		t.Fatal(err)
	}
	if s := a.SnapshotStats(); s.TicksRejected != 3 {
		t.Errorf("TicksRejected = %d, want 3", s.TicksRejected)
	}
}

func TestNewAggregatorRejectsBadTimeframe(t *testing.T) {
	if _, err := NewAggregator([]Timeframe{"2m"}, nil); err == nil {
		t.Fatal("NewAggregator accepted invalid timeframe 2m")
	}
}
