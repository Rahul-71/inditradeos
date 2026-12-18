package markets

import (
	"context"
	"encoding/json"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/shopspring/decimal"
)

// Default Pub/Sub channel names for live market data.
const (
	DefaultTickChannel   = "inditrade:ticks"
	DefaultCandleChannel = "inditrade:candles"
)

// Broadcaster publishes live ticks and candles. *RedisBroadcaster implements
// it; tests may substitute a fake.
type Broadcaster interface {
	PublishTick(ctx context.Context, t Tick) error
	PublishCandle(ctx context.Context, c Candle) error
}

// tickPayload is the wire shape on DefaultTickChannel. Prices are JSON strings
// so consumers never lose decimal precision.
type tickPayload struct {
	Source       Source    `json:"source"`
	BrokerToken  string    `json:"broker_token"`
	InstrumentID int64     `json:"instrument_id"`
	Price        string    `json:"price"`
	LastQty      int64     `json:"last_qty"`
	CumVolume    *string   `json:"cum_volume,omitempty"`
	OpenInterest *string   `json:"open_interest,omitempty"`
	BidPrice     *string   `json:"bid_price,omitempty"`
	AskPrice     *string   `json:"ask_price,omitempty"`
	At           time.Time `json:"at"`
}

// candlePayload is the wire shape on DefaultCandleChannel. Closed=false marks
// a forming candle; Closed=true a final one.
type candlePayload struct {
	InstrumentID int64     `json:"instrument_id"`
	Timeframe    Timeframe `json:"timeframe"`
	BucketStart  time.Time `json:"bucket_start"`
	Open         string    `json:"open"`
	High         string    `json:"high"`
	Low          string    `json:"low"`
	Close        string    `json:"close"`
	Volume       string    `json:"volume"`
	Turnover     string    `json:"turnover"`
	OpenInterest *string   `json:"open_interest,omitempty"`
	TickCount    int64     `json:"tick_count"`
	Closed       bool      `json:"closed"`
}

// RedisBroadcaster publishes ticks and candles on Redis Pub/Sub.
type RedisBroadcaster struct {
	client        *redis.Client
	tickChannel   string
	candleChannel string
}

// NewRedisBroadcaster builds a broadcaster on the default channels.
func NewRedisBroadcaster(client *redis.Client) *RedisBroadcaster {
	return &RedisBroadcaster{
		client:        client,
		tickChannel:   DefaultTickChannel,
		candleChannel: DefaultCandleChannel,
	}
}

// NewRedisBroadcasterWithChannels builds a broadcaster on custom channels
// (useful for per-user or per-strategy fan-out in later milestones).
func NewRedisBroadcasterWithChannels(client *redis.Client, tickChannel, candleChannel string) *RedisBroadcaster {
	return &RedisBroadcaster{client: client, tickChannel: tickChannel, candleChannel: candleChannel}
}

var _ Broadcaster = (*RedisBroadcaster)(nil)

func (r *RedisBroadcaster) PublishTick(ctx context.Context, t Tick) error {
	p := tickPayload{
		Source:       t.Source,
		BrokerToken:  t.BrokerToken,
		InstrumentID: t.InstrumentID,
		Price:        t.Price.String(),
		LastQty:      t.LastQty,
		CumVolume:    decPtr(t.CumVolume),
		OpenInterest: decPtr(t.OpenInterest),
		BidPrice:     decPtr(t.BidPrice),
		AskPrice:     decPtr(t.AskPrice),
		At:           t.At(),
	}
	return r.publish(ctx, r.tickChannel, p)
}

func (r *RedisBroadcaster) PublishCandle(ctx context.Context, c Candle) error {
	p := candlePayload{
		InstrumentID: c.InstrumentID,
		Timeframe:    c.Timeframe,
		BucketStart:  c.BucketStart,
		Open:         c.Open.String(),
		High:         c.High.String(),
		Low:          c.Low.String(),
		Close:        c.Close.String(),
		Volume:       c.Volume.String(),
		Turnover:     c.Turnover.String(),
		TickCount:    c.TickCount,
		Closed:       c.Closed,
	}
	if c.HasOpenInterest {
		s := c.OpenInterest.String()
		p.OpenInterest = &s
	}
	return r.publish(ctx, r.candleChannel, p)
}

func (r *RedisBroadcaster) publish(ctx context.Context, channel string, payload any) error {
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	return r.client.Publish(ctx, channel, data).Err()
}

func decPtr(d *decimal.Decimal) *string {
	if d == nil {
		return nil
	}
	s := d.String()
	return &s
}
