package markets

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/shopspring/decimal"
)

const candleUpsertBatch = 500

// CandleStore persists closed candles. *Store implements it; tests may
// substitute a fake.
type CandleStore interface {
	UpsertCandles(ctx context.Context, candles []Candle) error
}

// TickStore persists raw ticks for audit/replay (market_ticks hypertable).
type TickStore interface {
	InsertTicks(ctx context.Context, ticks []Tick) error
}

// Store writes aggregator output to TimescaleDB. Recent candles chunks stay
// uncompressed, so upserts from the live aggregator are cheap; market_ticks
// carries a 7-day retention policy and exists only for audit/replay.
type Store struct {
	pool *pgxpool.Pool
}

// NewStore builds a markets Store on top of a pgx pool.
func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool}
}

var _ CandleStore = (*Store)(nil)
var _ TickStore = (*Store)(nil)

// UpsertCandles inserts or updates candles, keyed by
// (instrument_id, timeframe, bucket_start). The aggregator is the authoritative
// writer: close/tick_count/volume/turnover are overwritten with the emitted
// values while high/low are guarded with GREATEST/LEAST so replayed or
// out-of-order events can never corrupt the envelope.
func (s *Store) UpsertCandles(ctx context.Context, candles []Candle) error {
	if len(candles) == 0 {
		return nil
	}
	for _, c := range candles {
		if c.InstrumentID <= 0 {
			return fmt.Errorf("markets: candle with invalid instrument id %d", c.InstrumentID)
		}
		if err := ValidateTimeframe(c.Timeframe); err != nil {
			return err
		}
		if c.BucketStart.IsZero() {
			return errors.New("markets: candle with zero bucket_start")
		}
	}
	for start := 0; start < len(candles); start += candleUpsertBatch {
		end := min(start+candleUpsertBatch, len(candles))
		if err := s.upsertBatch(ctx, candles[start:end]); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) upsertBatch(ctx context.Context, candles []Candle) error {
	var sb strings.Builder
	sb.WriteString(`INSERT INTO candles (
		instrument_id, timeframe, bucket_start, open, high, low, close,
		volume, turnover, open_interest, tick_count, source, updated_at
	) VALUES `)
	args := make([]any, 0, len(candles)*12)
	for i, c := range candles {
		if i > 0 {
			sb.WriteByte(',')
		}
		base := i * 12
		fmt.Fprintf(&sb, "($%d, $%d::candle_timeframe, $%d, $%d::numeric, $%d::numeric, $%d::numeric, $%d::numeric, $%d::numeric, $%d::numeric, $%d::numeric, $%d, $%d, now())",
			base+1, base+2, base+3, base+4, base+5, base+6,
			base+7, base+8, base+9, base+10, base+11, base+12)
		args = append(args,
			c.InstrumentID, string(c.Timeframe), c.BucketStart,
			c.Open.String(), c.High.String(), c.Low.String(), c.Close.String(),
			c.Volume.String(), c.Turnover.String(), oiArg(c), c.TickCount, candleSource,
		)
	}
	sb.WriteString(`
ON CONFLICT (instrument_id, timeframe, bucket_start) DO UPDATE SET
	high = GREATEST(candles.high, EXCLUDED.high),
	low = LEAST(candles.low, EXCLUDED.low),
	close = EXCLUDED.close,
	volume = EXCLUDED.volume,
	turnover = EXCLUDED.turnover,
	open_interest = COALESCE(EXCLUDED.open_interest, candles.open_interest),
	tick_count = EXCLUDED.tick_count,
	source = EXCLUDED.source,
	updated_at = now()`)
	_, err := s.pool.Exec(ctx, sb.String(), args...)
	return err
}

const candleSource = "oms-go"

func oiArg(c Candle) any {
	if c.HasOpenInterest {
		return c.OpenInterest.String()
	}
	return nil
}

// InsertTicks writes raw ticks. Rows that would violate market_ticks CHECKs
// (unknown instrument or non-positive price) are skipped silently; the
// aggregator already rejects them.
func (s *Store) InsertTicks(ctx context.Context, ticks []Tick) error {
	valid := ticks[:0:0]
	for _, t := range ticks {
		if t.InstrumentID > 0 && t.Price.IsPositive() {
			valid = append(valid, t)
		}
	}
	const batch = 500
	for start := 0; start < len(valid); start += batch {
		end := min(start+batch, len(valid))
		if err := s.insertTickBatch(ctx, valid[start:end]); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) insertTickBatch(ctx context.Context, ticks []Tick) error {
	var sb strings.Builder
	sb.WriteString(`INSERT INTO market_ticks (
		instrument_id, ts, last_price, last_quantity, volume, open_interest,
		bid_price, ask_price, source
	) VALUES `)
	args := make([]any, 0, len(ticks)*9)
	for i, t := range ticks {
		if i > 0 {
			sb.WriteByte(',')
		}
		base := i * 9
		fmt.Fprintf(&sb, "($%d, $%d, $%d::numeric, $%d, $%d::numeric, $%d::numeric, $%d::numeric, $%d::numeric, $%d::broker_name)",
			base+1, base+2, base+3, base+4, base+5, base+6, base+7, base+8, base+9)
		args = append(args,
			t.InstrumentID, t.At(), t.Price.String(), t.LastQty,
			decArg(t.CumVolume), decArg(t.OpenInterest),
			decArg(t.BidPrice), decArg(t.AskPrice), string(t.Source),
		)
	}
	_, err := s.pool.Exec(ctx, sb.String(), args...)
	return err
}

func decArg(d *decimal.Decimal) any {
	if d == nil {
		return nil
	}
	return d.String()
}
