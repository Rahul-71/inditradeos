// Package kite implements the Zerodha Kite Connect v3 integration: binary
// WebSocket market-feed parser, REST client, order postback verification and
// the live broker.Adapter.
//
// Wire formats here were verified against the official Kite Connect v3
// documentation. All prices arrive as 32-bit integers (paise, or 1e-7 units
// for currency-segment instruments) and are converted to decimal at parse
// time; no binary float is ever used for money.
package kite

import (
	"encoding/binary"
	"errors"
	"fmt"
	"time"

	"github.com/shopspring/decimal"
)

// Packet payload sizes (bytes), verified against Kite Connect v3 docs.
const (
	sizeLTP       = 8   // last traded price
	sizeIndex     = 28  // index packet, quote mode
	sizeIndexFull = 32  // index packet, full mode (adds exchange timestamp)
	sizeQuote     = 44  // quote
	sizeFull      = 184 // quote + OI + 5x5 market depth
)

// PacketType classifies a decoded binary packet.
type PacketType int

const (
	PacketLTP PacketType = iota + 1
	PacketQuote
	PacketFull
	PacketIndex
)

func (t PacketType) String() string {
	switch t {
	case PacketLTP:
		return "ltp"
	case PacketQuote:
		return "quote"
	case PacketFull:
		return "full"
	case PacketIndex:
		return "index"
	default:
		return fmt.Sprintf("PacketType(%d)", int(t))
	}
}

// DepthLevel is one market-depth level from a Full packet. Kite sends 5 bids
// then 5 offers; quantity and orders are signed integers on the wire.
type DepthLevel struct {
	Quantity int32
	Price    decimal.Decimal
	Orders   int32
}

// Packet is one decoded binary market packet. Fields not carried by a packet
// type keep their zero values. LTT and ExchangeAt are UTC (zero when absent).
type Packet struct {
	Type     PacketType
	Token    int32
	LTP      decimal.Decimal
	LastQty  uint32
	AvgPrice decimal.Decimal
	Volume   uint32
	BuyQty   uint32
	SellQty  uint32
	Open     decimal.Decimal
	High     decimal.Decimal
	Low      decimal.Decimal
	Close    decimal.Decimal

	// PriceChange is set for index packets only (signed i32, scaled).
	PriceChange decimal.Decimal

	// Full-packet fields.
	LTT          time.Time
	OpenInterest uint32
	OIHigh       uint32
	OILow        uint32
	ExchangeAt   time.Time
	Bids         []DepthLevel
	Asks         []DepthLevel
}

// ScaleExponent returns the decimal scale of wire prices for a token: 2 for
// equity/F&O paise, 7 for currency-segment instruments.
type ScaleExponent func(token int32) int

// DefaultScaleExponent assumes paise pricing for every token.
func DefaultScaleExponent(int32) int { return 2 }

// ErrBadFrame is returned for malformed binary messages.
var ErrBadFrame = errors.New("kite: malformed binary frame")

// Parser decodes Kite binary WebSocket messages. The message framing is:
// int16 BE packet count, then per packet: int16 BE payload length + payload.
// Packet types are inferred from payload length; the 1-byte heartbeat frame
// carries no data and yields no packets.
type Parser struct {
	scale ScaleExponent
}

// NewParser builds a parser. scale defaults to DefaultScaleExponent when nil.
func NewParser(scale ScaleExponent) *Parser {
	if scale == nil {
		scale = DefaultScaleExponent
	}
	return &Parser{scale: scale}
}

// ParseMessage decodes one binary WebSocket message into packets. Heartbeats
// return no packets and no error.
func (p *Parser) ParseMessage(data []byte) ([]Packet, error) {
	if len(data) == 1 {
		return nil, nil // heartbeat
	}
	if len(data) < 3 {
		return nil, fmt.Errorf("%w: %d bytes", ErrBadFrame, len(data))
	}
	count := int(int16(binary.BigEndian.Uint16(data[:2])))
	if count <= 0 {
		return nil, nil
	}
	packets := make([]Packet, 0, count)
	off := 2
	for i := 0; i < count; i++ {
		if off+2 > len(data) {
			return nil, fmt.Errorf("%w: truncated packet header %d", ErrBadFrame, i)
		}
		n := int(int16(binary.BigEndian.Uint16(data[off : off+2])))
		off += 2
		if n <= 0 || off+n > len(data) {
			return nil, fmt.Errorf("%w: truncated packet %d", ErrBadFrame, i)
		}
		pkt, err := p.parsePacket(data[off : off+n])
		if err != nil {
			return nil, err
		}
		packets = append(packets, pkt)
		off += n
	}
	if off != len(data) {
		return nil, fmt.Errorf("%w: %d trailing bytes", ErrBadFrame, len(data)-off)
	}
	return packets, nil
}

func (p *Parser) parsePacket(b []byte) (Packet, error) {
	switch len(b) {
	case sizeLTP:
		return Packet{
			Type:  PacketLTP,
			Token: int32(binary.BigEndian.Uint32(b[0:4])),
			LTP:   p.price(int32(binary.BigEndian.Uint32(b[0:4])), int32(binary.BigEndian.Uint32(b[4:8]))),
		}, nil
	case sizeIndex:
		tok := int32(binary.BigEndian.Uint32(b[0:4]))
		return Packet{
			Type:        PacketIndex,
			Token:       tok,
			LTP:         p.price(tok, i32(b, 4)),
			High:        p.price(tok, i32(b, 8)),
			Low:         p.price(tok, i32(b, 12)),
			Open:        p.price(tok, i32(b, 16)),
			Close:       p.price(tok, i32(b, 20)),
			PriceChange: p.price(tok, i32(b, 24)),
		}, nil
	case sizeIndexFull:
		tok := int32(binary.BigEndian.Uint32(b[0:4]))
		return Packet{
			Type:        PacketIndex,
			Token:       tok,
			LTP:         p.price(tok, i32(b, 4)),
			High:        p.price(tok, i32(b, 8)),
			Low:         p.price(tok, i32(b, 12)),
			Open:        p.price(tok, i32(b, 16)),
			Close:       p.price(tok, i32(b, 20)),
			PriceChange: p.price(tok, i32(b, 24)),
			ExchangeAt:  unix(b, 28),
		}, nil
	case sizeQuote:
		tok := int32(binary.BigEndian.Uint32(b[0:4]))
		return Packet{
			Type:     PacketQuote,
			Token:    tok,
			LTP:      p.price(tok, i32(b, 4)),
			LastQty:  binary.BigEndian.Uint32(b[8:12]),
			AvgPrice: p.price(tok, i32(b, 12)),
			Volume:   binary.BigEndian.Uint32(b[16:20]),
			BuyQty:   binary.BigEndian.Uint32(b[20:24]),
			SellQty:  binary.BigEndian.Uint32(b[24:28]),
			Open:     p.price(tok, i32(b, 28)),
			High:     p.price(tok, i32(b, 32)),
			Low:      p.price(tok, i32(b, 36)),
			Close:    p.price(tok, i32(b, 40)),
		}, nil
	case sizeFull:
		tok := int32(binary.BigEndian.Uint32(b[0:4]))
		pkt := Packet{
			Type:         PacketFull,
			Token:        tok,
			LTP:          p.price(tok, i32(b, 4)),
			LastQty:      binary.BigEndian.Uint32(b[8:12]),
			AvgPrice:     p.price(tok, i32(b, 12)),
			Volume:       binary.BigEndian.Uint32(b[16:20]),
			BuyQty:       binary.BigEndian.Uint32(b[20:24]),
			SellQty:      binary.BigEndian.Uint32(b[24:28]),
			Open:         p.price(tok, i32(b, 28)),
			High:         p.price(tok, i32(b, 32)),
			Low:          p.price(tok, i32(b, 36)),
			Close:        p.price(tok, i32(b, 40)),
			LTT:          unix(b, 44),
			OpenInterest: binary.BigEndian.Uint32(b[48:52]),
			OIHigh:       binary.BigEndian.Uint32(b[52:56]),
			OILow:        binary.BigEndian.Uint32(b[56:60]),
			ExchangeAt:   unix(b, 60),
		}
		pkt.Bids = make([]DepthLevel, 5)
		pkt.Asks = make([]DepthLevel, 5)
		for i := 0; i < 5; i++ {
			pkt.Bids[i] = p.depth(tok, b[64+i*12:76+i*12])
		}
		for i := 0; i < 5; i++ {
			pkt.Asks[i] = p.depth(tok, b[124+i*12:136+i*12])
		}
		return pkt, nil
	default:
		return Packet{}, fmt.Errorf("%w: unknown packet size %d", ErrBadFrame, len(b))
	}
}

func (p *Parser) depth(token int32, b []byte) DepthLevel {
	return DepthLevel{
		Quantity: int32(binary.BigEndian.Uint32(b[0:4])),
		Price:    p.price(token, int32(binary.BigEndian.Uint32(b[4:8]))),
		Orders:   int32(int16(binary.BigEndian.Uint16(b[8:10]))),
	}
}

// price converts a wire integer to decimal using the token's scale exponent.
func (p *Parser) price(token int32, v int32) decimal.Decimal {
	return decimal.NewFromInt(int64(v)).Shift(-int32(p.scale(token)))
}

func i32(b []byte, off int) int32 {
	return int32(binary.BigEndian.Uint32(b[off : off+4]))
}

func unix(b []byte, off int) time.Time {
	v := binary.BigEndian.Uint32(b[off : off+4])
	if v == 0 {
		return time.Time{}
	}
	return time.Unix(int64(v), 0).UTC()
}
