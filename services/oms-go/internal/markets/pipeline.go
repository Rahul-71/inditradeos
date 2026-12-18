package markets

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Pipeline wires the tick stream to aggregation, TimescaleDB persistence and
// Redis broadcasting:
//
//	feed → OnTick → Aggregator → {Redis ticks, Redis forming/closed candles,
//	                              market_ticks audit, candles persistence}
//
// Only closed candles are persisted (per milestone spec); forming candles are
// broadcast live. Persist failures are returned; publish failures are joined
// into the same error so the feed loop can log and continue.
type Pipeline struct {
	agg       *Aggregator
	store     CandleStore
	tickStore TickStore
	bc        Broadcaster
}

// PipelineOption configures a Pipeline.
type PipelineOption func(*Pipeline)

// WithStore sets the closed-candle persistence sink.
func WithStore(s CandleStore) PipelineOption {
	return func(p *Pipeline) { p.store = s }
}

// WithTickStore enables raw tick audit persistence to market_ticks.
func WithTickStore(s TickStore) PipelineOption {
	return func(p *Pipeline) { p.tickStore = s }
}

// WithBroadcaster enables Redis (or fake) broadcasting.
func WithBroadcaster(b Broadcaster) PipelineOption {
	return func(p *Pipeline) { p.bc = b }
}

// NewPipeline builds a pipeline around an aggregator.
func NewPipeline(agg *Aggregator, opts ...PipelineOption) *Pipeline {
	p := &Pipeline{agg: agg}
	for _, opt := range opts {
		opt(p)
	}
	return p
}

// OnTick folds one tick through the pipeline. It returns the candle events
// produced (forming plus any newly closed bucket) alongside any errors.
func (p *Pipeline) OnTick(ctx context.Context, t Tick) ([]Candle, error) {
	events, err := p.agg.Update(t)
	if err != nil {
		return nil, err
	}
	var errs []error
	if p.bc != nil {
		if err := p.bc.PublishTick(ctx, t); err != nil {
			errs = append(errs, fmt.Errorf("markets: publish tick: %w", err))
		}
		for i := range events {
			if err := p.bc.PublishCandle(ctx, events[i]); err != nil {
				errs = append(errs, fmt.Errorf("markets: publish candle %s/%s: %w",
					events[i].Timeframe, events[i].BucketStart.Format(time.RFC3339), err))
			}
		}
	}
	if p.tickStore != nil {
		if err := p.tickStore.InsertTicks(ctx, []Tick{t}); err != nil {
			errs = append(errs, fmt.Errorf("markets: insert tick: %w", err))
		}
	}
	if p.store != nil {
		if closed := closedCandles(events); len(closed) > 0 {
			if err := p.store.UpsertCandles(ctx, closed); err != nil {
				errs = append(errs, fmt.Errorf("markets: persist candles: %w", err))
			}
		}
	}
	return events, errors.Join(errs...)
}

// Flush closes and publishes/persists every bucket whose session end is at or
// before at. Call at 15:30 IST and during shutdown.
func (p *Pipeline) Flush(ctx context.Context, at time.Time) error {
	closed := p.agg.Flush(at)
	var errs []error
	if p.bc != nil {
		for i := range closed {
			if err := p.bc.PublishCandle(ctx, closed[i]); err != nil {
				errs = append(errs, fmt.Errorf("markets: publish flush candle: %w", err))
			}
		}
	}
	if p.store != nil && len(closed) > 0 {
		if err := p.store.UpsertCandles(ctx, closed); err != nil {
			errs = append(errs, fmt.Errorf("markets: persist flush candles: %w", err))
		}
	}
	return errors.Join(errs...)
}

func closedCandles(events []Candle) []Candle {
	var out []Candle
	for _, ev := range events {
		if ev.Closed {
			out = append(out, ev)
		}
	}
	return out
}
