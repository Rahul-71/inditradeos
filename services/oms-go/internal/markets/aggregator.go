package markets

import (
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/shopspring/decimal"
)

// Candle is one OHLCV aggregation result. BucketStart is always aligned as
// described by BucketStart (09:15 IST anchor for intraday, 09:15 IST of the
// trading day for 1d). Closed reports whether the bucket is final.
type Candle struct {
	InstrumentID    int64
	Timeframe       Timeframe
	BucketStart     time.Time
	Open            decimal.Decimal
	High            decimal.Decimal
	Low             decimal.Decimal
	Close           decimal.Decimal
	Volume          decimal.Decimal // sum of per-tick cumulative-volume deltas
	Turnover        decimal.Decimal // approximation: sum(price * volume delta)
	OpenInterest    decimal.Decimal // last seen value; valid only if HasOpenInterest
	HasOpenInterest bool
	TickCount       int64
	Closed          bool
}

// Stats counts aggregator activity for observability.
type Stats struct {
	TicksIn        uint64
	TicksRejected  uint64 // invalid tick or outside the session window
	StaleTicks     uint64 // tick for an already-closed bucket
	CandlesFormed  uint64
	CandlesClosed  uint64
	FlushedCandles uint64
}

// Aggregator converts a tick stream into IST-aligned OHLCV candles for the
// configured timeframes. It is not safe for concurrent use; the pipeline
// serialises ticks per aggregator.
//
// Volume semantics: brokers report cumulative session volume. The first tick
// of an instrument-day seeds the baseline and contributes zero volume; later
// ticks contribute max(0, current - baseline) and update the baseline. A
// decreasing cumulative value reseeds the baseline (session reset). Turnover
// is approximated as price * volume delta because feeds do not carry trade
// value. Open interest, when present, takes the latest value (not a sum).
type Aggregator struct {
	timeframes []Timeframe
	now        func() time.Time

	latest  map[openKey]time.Time
	buckets map[bucketKey]*bucketState
	vol     map[volKey]*volState

	stats Stats
}

type openKey struct {
	instrumentID int64
	tf           Timeframe
}

type bucketKey struct {
	instrumentID int64
	tf           Timeframe
	start        time.Time
}

type volKey struct {
	instrumentID int64
	day          time.Time // IST midnight
}

type volState struct{ last decimal.Decimal }

type bucketState struct {
	open, high, low, close decimal.Decimal
	volume, turnover       decimal.Decimal
	oi                     decimal.Decimal
	hasOI                  bool
	ticks                  int64
	closed                 bool // tombstone: late ticks for this bucket are stale
}

// NewAggregator builds an aggregator for the given timeframes. now supplies
// fallback timestamps for ticks without exchange or receive time; it defaults
// to time.Now when nil.
func NewAggregator(timeframes []Timeframe, now func() time.Time) (*Aggregator, error) {
	if len(timeframes) == 0 {
		timeframes = AllTimeframes
	}
	for _, tf := range timeframes {
		if err := ValidateTimeframe(tf); err != nil {
			return nil, err
		}
	}
	if now == nil {
		now = time.Now
	}
	a := &Aggregator{
		timeframes: append([]Timeframe(nil), timeframes...),
		now:        now,
		latest:     make(map[openKey]time.Time),
		buckets:    make(map[bucketKey]*bucketState),
		vol:        make(map[volKey]*volState),
	}
	return a, nil
}

// Update folds one tick into every configured timeframe and returns the
// resulting candle events: for each timeframe, the updated (forming) candle
// and, when the tick opened a new bucket, the just-closed previous candle.
// Ticks that are invalid or outside the session are counted and skipped.
func (a *Aggregator) Update(t Tick) ([]Candle, error) {
	a.stats.TicksIn++
	if t.InstrumentID <= 0 || !t.Price.IsPositive() {
		a.stats.TicksRejected++
		return nil, nil
	}
	at := t.At()
	if at.IsZero() {
		at = a.now()
	}
	// The session window [09:15, 15:30] IST is timeframe-independent, so an
	// outside-session tick is rejected once for the whole tick, not per bucket.
	in := at.In(ist)
	dayOpen, dayClose := sessionDay(in)
	if in.Before(dayOpen) || in.After(dayClose) {
		a.stats.TicksRejected++
		return nil, nil
	}
	var events []Candle
	for _, tf := range a.timeframes {
		start, err := BucketStart(tf, at)
		if err != nil {
			if errors.Is(err, ErrOutsideSession) {
				a.stats.TicksRejected++
				continue
			}
			return nil, fmt.Errorf("markets: bucket start: %w", err)
		}
		ik := openKey{t.InstrumentID, tf}
		if closed, ok := a.closePrevious(ik, start); ok {
			events = append(events, closed)
		}
		c, ok := a.apply(ik, t, start)
		if !ok {
			// Tick belongs to a bucket that is already final.
			a.stats.StaleTicks++
			continue
		}
		events = append(events, c)
	}
	return events, nil
}

// Flush closes every open bucket whose effective end is at or before at and
// returns the closed candles sorted by (instrument, timeframe, bucket start).
// The pipeline calls Flush at the 15:30 IST close and during shutdown. Closed
// buckets are kept as tombstones so late ticks for them are rejected as
// stale; tombstones whose session ended more than 24h before at are pruned.
func (a *Aggregator) Flush(at time.Time) []Candle {
	var out []Candle
	for ik, start := range a.latest {
		st, ok := a.buckets[bucketKey{ik.instrumentID, ik.tf, start}]
		if !ok || st.closed {
			continue
		}
		end, err := BucketEnd(ik.tf, start)
		if err != nil || end.After(at) {
			continue
		}
		st.closed = true
		a.stats.CandlesClosed++
		a.stats.FlushedCandles++
		out = append(out, st.candle(ik.tf, ik.instrumentID, start, true))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].InstrumentID != out[j].InstrumentID {
			return out[i].InstrumentID < out[j].InstrumentID
		}
		if out[i].Timeframe != out[j].Timeframe {
			return out[i].Timeframe < out[j].Timeframe
		}
		return out[i].BucketStart.Before(out[j].BucketStart)
	})
	a.prune(at.Add(-24 * time.Hour))
	return out
}

// prune deletes final buckets whose session end is before cutoff.
func (a *Aggregator) prune(cutoff time.Time) {
	for key, st := range a.buckets {
		if !st.closed {
			continue
		}
		end, err := BucketEnd(key.tf, key.start)
		if err == nil && end.Before(cutoff) {
			delete(a.buckets, key)
		}
	}
}

// SnapshotStats returns a copy of the aggregator counters.
func (a *Aggregator) SnapshotStats() Stats { return a.stats }

func (a *Aggregator) closePrevious(ik openKey, start time.Time) (Candle, bool) {
	cur, ok := a.latest[ik]
	if !ok || !cur.Before(start) {
		return Candle{}, false
	}
	st, ok := a.buckets[bucketKey{ik.instrumentID, ik.tf, cur}]
	if !ok || st.closed {
		return Candle{}, false
	}
	st.closed = true
	a.stats.CandlesClosed++
	return st.candle(ik.tf, ik.instrumentID, cur, true), true
}

func (a *Aggregator) apply(ik openKey, t Tick, start time.Time) (Candle, bool) {
	key := bucketKey{ik.instrumentID, ik.tf, start}
	st, exists := a.buckets[key]
	if exists && st.closed {
		return Candle{}, false // stale tick for a final bucket
	}
	if !exists {
		st = &bucketState{open: t.Price, high: t.Price, low: t.Price, close: t.Price}
		a.buckets[key] = st
		a.stats.CandlesFormed++
	}
	a.latest[ik] = start
	delta := a.volumeDelta(t, start)
	if delta.IsPositive() {
		st.volume = st.volume.Add(delta)
		st.turnover = st.turnover.Add(t.Price.Mul(delta))
	}
	if t.Price.GreaterThan(st.high) {
		st.high = t.Price
	}
	if t.Price.LessThan(st.low) {
		st.low = t.Price
	}
	st.close = t.Price
	if t.OpenInterest != nil && t.OpenInterest.IsPositive() {
		st.oi = *t.OpenInterest
		st.hasOI = true
	}
	st.ticks++
	return st.candle(ik.tf, ik.instrumentID, start, false), true
}

func (a *Aggregator) volumeDelta(t Tick, at time.Time) decimal.Decimal {
	if t.CumVolume == nil {
		return decimal.Zero
	}
	y, m, d := at.In(ist).Date()
	day := time.Date(y, m, d, 0, 0, 0, 0, ist)
	vk := volKey{t.InstrumentID, day}
	vs, ok := a.vol[vk]
	if !ok {
		a.vol[vk] = &volState{last: *t.CumVolume}
		return decimal.Zero
	}
	if t.CumVolume.LessThan(vs.last) {
		vs.last = *t.CumVolume
		return decimal.Zero
	}
	delta := t.CumVolume.Sub(vs.last)
	vs.last = *t.CumVolume
	return delta
}

func (s *bucketState) candle(tf Timeframe, instrumentID int64, start time.Time, closed bool) Candle {
	c := Candle{
		InstrumentID: instrumentID,
		Timeframe:    tf,
		BucketStart:  start,
		Open:         s.open,
		High:         s.high,
		Low:          s.low,
		Close:        s.close,
		Volume:       s.volume,
		Turnover:     s.turnover,
		TickCount:    s.ticks,
		Closed:       closed,
	}
	if s.hasOI {
		c.OpenInterest = s.oi
		c.HasOpenInterest = true
	}
	return c
}
