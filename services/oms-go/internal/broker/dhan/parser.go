package dhan

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"strconv"
	"time"

	"github.com/shopspring/decimal"
)

// Packet codes on the Dhan v2 feed (u8 at offset 0). Verified against the
// official SDK's process_data dispatch.
const (
	CodeTicker       uint8 = 2
	CodeMarketDepth  uint8 = 3
	CodeQuote        uint8 = 4
	CodeOI           uint8 = 5
	CodePrevClose    uint8 = 6
	CodeMarketStatus uint8 = 7
	CodeFull         uint8 = 8
	CodeDisconnect   uint8 = 50
)

// Minimum message sizes per code (header included).
const (
	minTickerSize = 16  // <BHBIfI
	minDepthSize  = 112 // <BHBIf100s
	minQuoteSize  = 50  // <BHBIfHIfIIIffff
	minOISize     = 12  // <BHBII
	minPrevCSize  = 16  // <BHBIfI
	minStatusSize = 8   // <BHBI
	minFullSize   = 162 // <BHBIfHIfIIIIIIffff100s
	minDiscSize   = 10  // <BHBIH
)

// PacketType classifies a decoded feed packet.
type PacketType int

const (
	PacketTicker PacketType = iota + 1
	PacketMarketDepth
	PacketQuote
	PacketOI
	PacketPrevClose
	PacketMarketStatus
	PacketFull
	PacketDisconnect
)

func (t PacketType) String() string {
	switch t {
	case PacketTicker:
		return "ticker"
	case PacketMarketDepth:
		return "depth"
	case PacketQuote:
		return "quote"
	case PacketOI:
		return "oi"
	case PacketPrevClose:
		return "prev_close"
	case PacketMarketStatus:
		return "market_status"
	case PacketFull:
		return "full"
	case PacketDisconnect:
		return "disconnect"
	default:
		return fmt.Sprintf("PacketType(%d)", int(t))
	}
}

// DepthLevel is one interleaved bid/ask level from depth packets:
// <IIHHff = bidQty u32, askQty u32, bidOrders u16, askOrders u16,
// bidPrice f32, askPrice f32.
type DepthLevel struct {
	BidQuantity uint32
	AskQuantity uint32
	BidOrders   uint16
	AskOrders   uint16
	BidPrice    decimal.Decimal
	AskPrice    decimal.Decimal
}

// Packet is one decoded Dhan feed message. Fields not carried by a packet
// type keep their zero values. LTT is UTC.
type Packet struct {
	Type       PacketType
	Segment    uint8
	SecurityID int32

	LTP     decimal.Decimal
	LastQty uint16
	LTT     time.Time

	AvgPrice decimal.Decimal
	Volume   uint32
	BuyQty   uint32
	SellQty  uint32

	Open  decimal.Decimal
	High  decimal.Decimal
	Low   decimal.Decimal
	Close decimal.Decimal

	OpenInterest uint32
	OIHigh       uint32
	OILow        uint32

	PrevClose decimal.Decimal
	PrevOI    uint32

	// DisconnectCode is set for code-50 packets (805..809).
	DisconnectCode uint16

	Depth []DepthLevel
}

// ErrBadFrame is returned for malformed binary messages.
var ErrBadFrame = errors.New("dhan: malformed binary frame")

// Parser decodes Dhan v2 binary feed messages. Each message is exactly one
// packet: 8-byte header (code u8, msg-len u16 LE, segment u8, securityId i32)
// followed by code-specific fields, all little-endian.
//
// The official SDK ignores code 1 (index) and decodes code 7 (market status)
// as a constant; both are handled leniently here.
type Parser struct{}

// minSizeFor returns the minimum message length for a packet code, or false
// if the code is unknown.
func minSizeFor(code uint8) (int, bool) {
	switch code {
	case CodeTicker:
		return minTickerSize, true
	case CodeMarketDepth:
		return minDepthSize, true
	case CodeQuote:
		return minQuoteSize, true
	case CodeOI:
		return minOISize, true
	case CodePrevClose:
		return minPrevCSize, true
	case CodeMarketStatus:
		return minStatusSize, true
	case CodeFull:
		return minFullSize, true
	case CodeDisconnect:
		return minDiscSize, true
	default:
		return 0, false
	}
}

// ParseMessage decodes one binary feed message.
func (p *Parser) ParseMessage(data []byte) (*Packet, error) {
	if len(data) < 8 {
		return nil, fmt.Errorf("%w: %d bytes", ErrBadFrame, len(data))
	}
	code := data[0]
	// Code 1 (index) is not decoded by the official SDK; ignore leniently.
	if code == 1 {
		return nil, nil
	}
	minLen, ok := minSizeFor(code)
	if !ok {
		return nil, fmt.Errorf("%w: unknown code %d", ErrBadFrame, code)
	}
	if len(data) < minLen {
		return nil, fmt.Errorf("%w: code %d needs %d bytes, got %d", ErrBadFrame, code, minLen, len(data))
	}

	seg := data[3]
	secID := int32(binary.LittleEndian.Uint32(data[4:8]))
	base := Packet{Type: packetTypeFor(code), Segment: seg, SecurityID: secID}

	switch code {
	case CodeTicker:
		base.LTP = f32Price(data[8:12])
		base.LTT = unix(data[12:16])
	case CodeMarketDepth:
		base.LTP = f32Price(data[8:12])
		base.Depth = parseDepth(data[12:112])
	case CodeQuote:
		base.LTP = f32Price(data[8:12])
		base.LastQty = binary.LittleEndian.Uint16(data[12:14])
		base.LTT = unix(data[14:18])
		base.AvgPrice = f32Price(data[18:22])
		base.Volume = binary.LittleEndian.Uint32(data[22:26])
		base.SellQty = binary.LittleEndian.Uint32(data[26:30])
		base.BuyQty = binary.LittleEndian.Uint32(data[30:34])
		base.Open = f32Price(data[34:38])
		base.Close = f32Price(data[38:42])
		base.High = f32Price(data[42:46])
		base.Low = f32Price(data[46:50])
	case CodeOI:
		base.OpenInterest = binary.LittleEndian.Uint32(data[8:12])
	case CodePrevClose:
		base.PrevClose = f32Price(data[8:12])
		base.PrevOI = binary.LittleEndian.Uint32(data[12:16])
	case CodeMarketStatus:
		// No payload fields decoded (the SDK treats this as a constant).
	case CodeFull:
		base.LTP = f32Price(data[8:12])
		base.LastQty = binary.LittleEndian.Uint16(data[12:14])
		base.LTT = unix(data[14:18])
		base.AvgPrice = f32Price(data[18:22])
		base.Volume = binary.LittleEndian.Uint32(data[22:26])
		base.SellQty = binary.LittleEndian.Uint32(data[26:30])
		base.BuyQty = binary.LittleEndian.Uint32(data[30:34])
		base.OpenInterest = binary.LittleEndian.Uint32(data[34:38])
		base.OIHigh = binary.LittleEndian.Uint32(data[38:42])
		base.OILow = binary.LittleEndian.Uint32(data[42:46])
		base.Open = f32Price(data[46:50])
		base.Close = f32Price(data[50:54])
		base.High = f32Price(data[54:58])
		base.Low = f32Price(data[58:62])
		base.Depth = parseDepth(data[62:162])
	case CodeDisconnect:
		base.DisconnectCode = binary.LittleEndian.Uint16(data[8:10])
	}
	return &base, nil
}

func packetTypeFor(code uint8) PacketType {
	switch code {
	case CodeTicker:
		return PacketTicker
	case CodeMarketDepth:
		return PacketMarketDepth
	case CodeQuote:
		return PacketQuote
	case CodeOI:
		return PacketOI
	case CodePrevClose:
		return PacketPrevClose
	case CodeMarketStatus:
		return PacketMarketStatus
	case CodeFull:
		return PacketFull
	case CodeDisconnect:
		return PacketDisconnect
	default:
		return 0
	}
}

// f32Price converts a wire float32 to decimal via its shortest round-trip
// representation, so 100.25 stays exactly "100.25" and no float error
// accumulates downstream.
func f32Price(b []byte) decimal.Decimal {
	v := binary.LittleEndian.Uint32(b)
	f := math.Float32frombits(v)
	return decimal.RequireFromString(strconv.FormatFloat(float64(f), 'f', -1, 32))
}

func parseDepth(b []byte) []DepthLevel {
	levels := make([]DepthLevel, 5)
	for i := 0; i < 5; i++ {
		off := i * 20
		levels[i] = DepthLevel{
			BidQuantity: binary.LittleEndian.Uint32(b[off : off+4]),
			AskQuantity: binary.LittleEndian.Uint32(b[off+4 : off+8]),
			BidOrders:   binary.LittleEndian.Uint16(b[off+8 : off+10]),
			AskOrders:   binary.LittleEndian.Uint16(b[off+10 : off+12]),
			BidPrice:    f32Price(b[off+12 : off+16]),
			AskPrice:    f32Price(b[off+16 : off+20]),
		}
	}
	return levels
}

func unix(b []byte) time.Time {
	v := binary.LittleEndian.Uint32(b)
	if v == 0 {
		return time.Time{}
	}
	return time.Unix(int64(v), 0).UTC()
}
