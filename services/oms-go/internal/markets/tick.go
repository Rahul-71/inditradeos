// Package markets implements the tick-to-candle pipeline: broker-neutral tick
// ingestion, IST-aligned OHLCV aggregation, TimescaleDB candle persistence and
// Redis Pub/Sub broadcasting of live ticks and forming/closed candles.
//
// All monetary and price arithmetic uses shopspring/decimal. Binary floats
// from broker wire formats are converted to decimal at parse time in the
// broker packages and never enter this package.
package markets

import (
	"time"

	"github.com/shopspring/decimal"
)

// Source identifies where a tick originated. Values match the
// market_ticks.source broker_name enum.
type Source string

const (
	SourceZerodha Source = "ZERODHA"
	SourceDhan    Source = "DHAN"
	SourcePaper   Source = "PAPER"
)

// Tick is the broker-neutral market tick consumed by the aggregator.
//
// Price must be strictly positive. CumVolume is the broker-reported cumulative
// session volume (Kite quote/Full packets, Dhan Quote/Full packets); the
// aggregator derives per-tick volume from its deltas. OpenInterest, BidPrice
// and AskPrice are optional. ExchangeAt is the exchange timestamp when the
// broker provides one; otherwise ReceivedAt is authoritative.
type Tick struct {
	Source       Source
	BrokerToken  string
	InstrumentID int64 // canonical instrument id; <= 0 means unresolved
	Price        decimal.Decimal
	LastQty      int64 // last traded quantity; 0 when unknown
	CumVolume    *decimal.Decimal
	OpenInterest *decimal.Decimal
	BidPrice     *decimal.Decimal
	AskPrice     *decimal.Decimal
	ExchangeAt   time.Time // zero when unknown
	ReceivedAt   time.Time
}

// At returns the best available event timestamp.
func (t Tick) At() time.Time {
	if !t.ExchangeAt.IsZero() {
		return t.ExchangeAt
	}
	return t.ReceivedAt
}
