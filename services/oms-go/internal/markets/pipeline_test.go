package markets

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/shopspring/decimal"
)

type fakeStore struct {
	upserted []Candle
	err      error
}

func (f *fakeStore) UpsertCandles(_ context.Context, candles []Candle) error {
	f.upserted = append(f.upserted, candles...)
	return f.err
}

type fakeBroadcaster struct {
	ticks   []Tick
	candles []Candle
	err     error
}

func (f *fakeBroadcaster) PublishTick(_ context.Context, t Tick) error {
	f.ticks = append(f.ticks, t)
	return f.err
}

func (f *fakeBroadcaster) PublishCandle(_ context.Context, c Candle) error {
	f.candles = append(f.candles, c)
	return f.err
}

type fakeTickStore struct {
	inserted []Tick
}

func (f *fakeTickStore) InsertTicks(_ context.Context, ticks []Tick) error {
	f.inserted = append(f.inserted, ticks...)
	return nil
}

func pipelineTick(at time.Time, price string) Tick {
	return Tick{
		Source:       SourceDhan,
		BrokerToken:  "1333",
		InstrumentID: 7,
		Price:        decimal.RequireFromString(price),
		ReceivedAt:   at,
	}
}

func TestPipelineOnTickBroadcastsAndPersistsOnlyClosed(t *testing.T) {
	agg, err := NewAggregator([]Timeframe{TF1m}, nil)
	if err != nil {
		t.Fatal(err)
	}
	store := &fakeStore{}
	bc := &fakeBroadcaster{}
	ts := &fakeTickStore{}
	p := NewPipeline(agg, WithStore(store), WithBroadcaster(bc), WithTickStore(ts))

	ctx := context.Background()
	open := istDay(17, 9, 15, 30)
	if _, err := p.OnTick(ctx, pipelineTick(open, "100")); err != nil {
		t.Fatal(err)
	}
	if len(store.upserted) != 0 {
		t.Errorf("forming candle persisted: %+v", store.upserted)
	}
	// Next-minute tick closes the 09:15 bucket.
	roll := istDay(17, 9, 16, 0)
	events, err := p.OnTick(ctx, pipelineTick(roll, "101"))
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 {
		t.Fatalf("got %d events, want 2", len(events))
	}
	if len(bc.ticks) != 2 || len(bc.candles) != 3 {
		t.Errorf("broadcast: %d ticks, %d candles; want 2 and 3", len(bc.ticks), len(bc.candles))
	}
	if len(ts.inserted) != 2 {
		t.Errorf("tick store got %d rows, want 2", len(ts.inserted))
	}
	if len(store.upserted) != 1 || !store.upserted[0].Closed {
		t.Errorf("store upserted = %+v, want single closed candle", store.upserted)
	}
	closed := store.upserted[0]
	if !closed.BucketStart.Equal(istDay(17, 9, 15, 0)) {
		t.Errorf("closed bucket = %s, want 09:15 IST", closed.BucketStart)
	}
	if closed.Open.String() != "100" || closed.Close.String() != "100" {
		t.Errorf("closed candle = %+v", closed)
	}
}

func TestPipelineFlushPublishesAndPersists(t *testing.T) {
	agg, err := NewAggregator([]Timeframe{TF1m, TF1d}, nil)
	if err != nil {
		t.Fatal(err)
	}
	store := &fakeStore{}
	bc := &fakeBroadcaster{}
	p := NewPipeline(agg, WithStore(store), WithBroadcaster(bc))

	ctx := context.Background()
	if _, err := p.OnTick(ctx, pipelineTick(istDay(17, 14, 0, 0), "55.5")); err != nil {
		t.Fatal(err)
	}
	if err := p.Flush(ctx, istDay(17, 15, 30, 0)); err != nil {
		t.Fatal(err)
	}
	// 1m [14:00,14:01) and 1d buckets close at flush.
	if len(store.upserted) != 2 {
		t.Errorf("store got %d candles, want 2", len(store.upserted))
	}
	flushed := 0
	for _, c := range bc.candles {
		if c.Closed {
			flushed++
		}
	}
	if flushed != 2 {
		t.Errorf("broadcast closed candles = %d, want 2", flushed)
	}
}

func TestPipelineJoinErrorsButKeepsAggregating(t *testing.T) {
	agg, err := NewAggregator([]Timeframe{TF1m}, nil)
	if err != nil {
		t.Fatal(err)
	}
	storeErr := errors.New("db down")
	p := NewPipeline(agg,
		WithStore(&fakeStore{err: storeErr}),
		WithBroadcaster(&fakeBroadcaster{err: errors.New("redis down")}),
	)
	// First tick forms a bucket (no closed candles → store not called);
	// the publish failure is surfaced.
	if _, err := p.OnTick(context.Background(), pipelineTick(istDay(17, 9, 15, 0), "1")); err == nil {
		t.Error("publish error not surfaced")
	}
	// Second tick closes the first bucket → store error surfaces too.
	_, err = p.OnTick(context.Background(), pipelineTick(istDay(17, 9, 16, 0), "2"))
	if err == nil {
		t.Fatal("persist error not surfaced")
	}
	if !strings.Contains(err.Error(), "redis down") || !strings.Contains(err.Error(), "db down") {
		t.Errorf("joined error missing components: %v", err)
	}
	// Aggregation state survived the failures: both ticks formed their 1m
	// buckets; the second tick closed the first.
	if s := agg.SnapshotStats(); s.CandlesFormed != 2 || s.CandlesClosed != 1 {
		t.Errorf("stats = %+v, want 2 formed / 1 closed", s)
	}
}
