package dhan

import (
	"encoding/binary"
	"errors"
	"math"
	"testing"
	"time"
)

// header builds the 8-byte Dhan v2 feed header: code u8, msg_len u16 LE,
// segment u8, security_id i32 LE.
func header(code, segment uint8, securityID int32) []byte {
	b := make([]byte, 8)
	b[0] = code
	binary.LittleEndian.PutUint16(b[1:3], uint16(len(b))) // msg_len placeholder
	b[3] = segment
	binary.LittleEndian.PutUint32(b[4:8], uint32(securityID))
	return b
}

func f32(v float32) []byte {
	b := make([]byte, 4)
	binary.LittleEndian.PutUint32(b, math.Float32bits(v))
	return b
}

func u16(v uint16) []byte {
	b := make([]byte, 2)
	binary.LittleEndian.PutUint16(b, v)
	return b
}

func u32(v uint32) []byte {
	b := make([]byte, 4)
	binary.LittleEndian.PutUint32(b, v)
	return b
}

func appendBytes(dst []byte, parts ...[]byte) []byte {
	for _, p := range parts {
		dst = append(dst, p...)
	}
	return dst
}

func TestParseTicker(t *testing.T) {
	// <BHBIfI : code, msglen, segment, security_id, LTP f32, LTT u32
	ltt := uint32(time.Date(2026, 12, 17, 10, 30, 0, 0, time.UTC).Unix())
	msg := appendBytes(header(CodeTicker, SegmentNSEEquities, 1333),
		f32(100.25), u32(ltt))

	p, err := (&Parser{}).ParseMessage(msg)
	if err != nil {
		t.Fatalf("ParseMessage: %v", err)
	}
	if p.Type != PacketTicker {
		t.Errorf("Type = %v, want ticker", p.Type)
	}
	if p.Segment != SegmentNSEEquities {
		t.Errorf("Segment = %d, want %d", p.Segment, SegmentNSEEquities)
	}
	if p.SecurityID != 1333 {
		t.Errorf("SecurityID = %d, want 1333", p.SecurityID)
	}
	if p.LTP.String() != "100.25" {
		t.Errorf("LTP = %s, want 100.25", p.LTP)
	}
	if !p.LTT.Equal(time.Date(2026, 12, 17, 10, 30, 0, 0, time.UTC)) {
		t.Errorf("LTT = %v", p.LTT)
	}
}

func TestParseTickerZeroLTT(t *testing.T) {
	msg := appendBytes(header(CodeTicker, SegmentIndex, 999), f32(25000.5), u32(0))
	p, err := (&Parser{}).ParseMessage(msg)
	if err != nil {
		t.Fatalf("ParseMessage: %v", err)
	}
	if !p.LTT.IsZero() {
		t.Errorf("LTT = %v, want zero for LTT=0", p.LTT)
	}
}

func TestParseQuote(t *testing.T) {
	// <BHBIfHIfIIIffff : code,msglen,seg,sec,LTP,LTQ,LTT,avg,vol,sell,buy,open,close,high,low
	ltt := uint32(time.Date(2026, 12, 17, 10, 30, 0, 0, time.UTC).Unix())
	msg := appendBytes(header(CodeQuote, SegmentNSEFNO, 22),
		f32(150.5),  // LTP
		u16(10),     // LTQ
		u32(ltt),    // LTT
		f32(149.75), // avg
		u32(50000),  // volume
		u32(30000),  // total_sell
		u32(20000),  // total_buy
		f32(148.0),  // open
		f32(151.0),  // close
		f32(152.25), // high
		f32(147.5),  // low
	)
	if len(msg) != minQuoteSize {
		t.Fatalf("frame size = %d, want %d", len(msg), minQuoteSize)
	}

	p, err := (&Parser{}).ParseMessage(msg)
	if err != nil {
		t.Fatalf("ParseMessage: %v", err)
	}
	checks := []struct {
		name string
		got  string
		want string
	}{
		{"LTP", p.LTP.String(), "150.5"},
		{"Avg", p.AvgPrice.String(), "149.75"},
		{"Open", p.Open.String(), "148"},
		{"Close", p.Close.String(), "151"},
		{"High", p.High.String(), "152.25"},
		{"Low", p.Low.String(), "147.5"},
	}
	for _, c := range checks {
		if c.got != c.want {
			t.Errorf("%s = %s, want %s", c.name, c.got, c.want)
		}
	}
	if p.LastQty != 10 {
		t.Errorf("LastQty = %d, want 10", p.LastQty)
	}
	if p.Volume != 50000 {
		t.Errorf("Volume = %d, want 50000", p.Volume)
	}
	if p.SellQty != 30000 || p.BuyQty != 20000 {
		t.Errorf("sell/buy = %d/%d, want 30000/20000", p.SellQty, p.BuyQty)
	}
}

func TestParseOI(t *testing.T) {
	// <BHBII : code,msglen,seg,sec,OI
	msg := appendBytes(header(CodeOI, SegmentNSEFNO, 456), u32(1234567))
	if len(msg) != minOISize {
		t.Fatalf("frame size = %d, want %d", len(msg), minOISize)
	}
	p, err := (&Parser{}).ParseMessage(msg)
	if err != nil {
		t.Fatalf("ParseMessage: %v", err)
	}
	if p.Type != PacketOI {
		t.Errorf("Type = %v", p.Type)
	}
	if p.OpenInterest != 1234567 {
		t.Errorf("OpenInterest = %d, want 1234567", p.OpenInterest)
	}
}

func TestParsePrevClose(t *testing.T) {
	// <BHBIfI : code,msglen,seg,sec,prev_close f32,prev_OI u32
	msg := appendBytes(header(CodePrevClose, SegmentNSEFNO, 789),
		f32(200.125), u32(99999))
	if len(msg) != minPrevCSize {
		t.Fatalf("frame size = %d, want %d", len(msg), minPrevCSize)
	}
	p, err := (&Parser{}).ParseMessage(msg)
	if err != nil {
		t.Fatalf("ParseMessage: %v", err)
	}
	if p.PrevClose.String() != "200.125" {
		t.Errorf("PrevClose = %s, want 200.125", p.PrevClose)
	}
	if p.PrevOI != 99999 {
		t.Errorf("PrevOI = %d, want 99999", p.PrevOI)
	}
}

func TestParseDepth(t *testing.T) {
	// <BHBIf100s : header + LTP f32 + 100-byte depth blob (5 x <IIHHff)
	depth := make([]byte, 0, 100)
	for i := 0; i < 5; i++ {
		qty := uint32(100 * (i + 1))
		orders := uint16(5 * (i + 1))
		bid := float32(100 - float32(i))
		ask := float32(101 + float32(i))
		depth = appendBytes(depth, u32(qty), u32(qty), u16(orders), u16(orders), f32(bid), f32(ask))
	}
	msg := appendBytes(header(CodeMarketDepth, SegmentNSEEquities, 321), f32(99.5), depth)
	if len(msg) != minDepthSize {
		t.Fatalf("frame size = %d, want %d", len(msg), minDepthSize)
	}

	p, err := (&Parser{}).ParseMessage(msg)
	if err != nil {
		t.Fatalf("ParseMessage: %v", err)
	}
	if p.Type != PacketMarketDepth {
		t.Errorf("Type = %v", p.Type)
	}
	if p.LTP.String() != "99.5" {
		t.Errorf("LTP = %s", p.LTP)
	}
	if len(p.Depth) != 5 {
		t.Fatalf("depth levels = %d, want 5", len(p.Depth))
	}
	l0 := p.Depth[0]
	if l0.BidQuantity != 100 || l0.AskQuantity != 100 {
		t.Errorf("level0 qty = %d/%d, want 100/100", l0.BidQuantity, l0.AskQuantity)
	}
	if l0.BidOrders != 5 || l0.AskOrders != 5 {
		t.Errorf("level0 orders = %d/%d, want 5/5", l0.BidOrders, l0.AskOrders)
	}
	if l0.BidPrice.String() != "100" || l0.AskPrice.String() != "101" {
		t.Errorf("level0 prices = %s/%s, want 100/101", l0.BidPrice, l0.AskPrice)
	}
	l4 := p.Depth[4]
	if l4.BidPrice.String() != "96" || l4.AskPrice.String() != "105" {
		t.Errorf("level4 prices = %s/%s, want 96/105", l4.BidPrice, l4.AskPrice)
	}
}

func TestParseFull(t *testing.T) {
	// <BHBIfHIfIIIIIIffff100s
	ltt := uint32(time.Date(2026, 12, 17, 11, 0, 0, 0, time.UTC).Unix())
	depth := make([]byte, 0, 100)
	for i := 0; i < 5; i++ {
		depth = appendBytes(depth, u32(uint32(10*(i+1))), u32(uint32(20*(i+1))),
			u16(uint16(i+1)), u16(uint16(i+1)), f32(float32(50+i)), f32(float32(51+i)))
	}
	msg := appendBytes(header(CodeFull, SegmentNSEFNO, 654),
		f32(300.75),  // LTP
		u16(25),      // LTQ
		u32(ltt),     // LTT
		f32(300.0),   // avg
		u32(750000),  // volume
		u32(400000),  // sell
		u32(350000),  // buy
		u32(2500000), // OI
		u32(2600000), // oi_day_high
		u32(2400000), // oi_day_low
		f32(299.0),   // open
		f32(301.5),   // close
		f32(302.25),  // high
		f32(298.5),   // low
		depth,
	)
	if len(msg) != minFullSize {
		t.Fatalf("frame size = %d, want %d", len(msg), minFullSize)
	}

	p, err := (&Parser{}).ParseMessage(msg)
	if err != nil {
		t.Fatalf("ParseMessage: %v", err)
	}
	if p.Type != PacketFull {
		t.Errorf("Type = %v", p.Type)
	}
	if p.LTP.String() != "300.75" {
		t.Errorf("LTP = %s", p.LTP)
	}
	if p.OpenInterest != 2500000 || p.OIHigh != 2600000 || p.OILow != 2400000 {
		t.Errorf("OI fields = %d/%d/%d", p.OpenInterest, p.OIHigh, p.OILow)
	}
	if p.High.String() != "302.25" || p.Low.String() != "298.5" {
		t.Errorf("high/low = %s/%s", p.High, p.Low)
	}
	if len(p.Depth) != 5 {
		t.Fatalf("depth levels = %d, want 5", len(p.Depth))
	}
	if p.Depth[0].BidPrice.String() != "50" || p.Depth[0].AskPrice.String() != "51" {
		t.Errorf("depth0 = %s/%s", p.Depth[0].BidPrice, p.Depth[0].AskPrice)
	}
}

func TestParseDisconnect(t *testing.T) {
	// <BHBIH : code,msglen,seg,sec,disconnect_code u16
	msg := appendBytes(header(CodeDisconnect, SegmentNSEEquities, 1), u16(DisconnectTokenExpired))
	if len(msg) != minDiscSize {
		t.Fatalf("frame size = %d, want %d", len(msg), minDiscSize)
	}
	p, err := (&Parser{}).ParseMessage(msg)
	if err != nil {
		t.Fatalf("ParseMessage: %v", err)
	}
	if p.Type != PacketDisconnect {
		t.Errorf("Type = %v", p.Type)
	}
	if p.DisconnectCode != DisconnectTokenExpired {
		t.Errorf("DisconnectCode = %d, want %d", p.DisconnectCode, DisconnectTokenExpired)
	}
}

func TestParseMarketStatus(t *testing.T) {
	msg := header(CodeMarketStatus, SegmentNSEEquities, 0)
	p, err := (&Parser{}).ParseMessage(msg)
	if err != nil {
		t.Fatalf("ParseMessage: %v", err)
	}
	if p.Type != PacketMarketStatus {
		t.Errorf("Type = %v", p.Type)
	}
}

func TestParseIndexIgnored(t *testing.T) {
	// Code 1 (index) is not decoded; must return (nil, nil).
	msg := appendBytes(header(1, SegmentIndex, 25), f32(24000.0), u32(12345))
	p, err := (&Parser{}).ParseMessage(msg)
	if err != nil {
		t.Fatalf("ParseMessage: %v", err)
	}
	if p != nil {
		t.Errorf("index packet = %+v, want nil", p)
	}
}

func TestParseErrors(t *testing.T) {
	p := &Parser{}
	cases := []struct {
		name string
		msg  []byte
	}{
		{"too_short_header", []byte{2, 0}},
		{"truncated_ticker", appendBytes(header(CodeTicker, 1, 1), f32(1.0))}, // 12 bytes < 16
		{"truncated_quote", header(CodeQuote, 1, 1)},                          // 8 bytes < 50
		{"truncated_full", appendBytes(header(CodeFull, 1, 1), f32(1.0))},     // 12 < 162
		{"unknown_code", appendBytes(header(99, 1, 1), make([]byte, 200))},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := p.ParseMessage(c.msg)
			if !errors.Is(err, ErrBadFrame) {
				t.Errorf("err = %v, want ErrBadFrame", err)
			}
		})
	}
}

func TestSegmentName(t *testing.T) {
	cases := map[uint8]string{
		SegmentIndex:        "IDX_I",
		SegmentNSEEquities:  "NSE_EQ",
		SegmentNSEFNO:       "NSE_FNO",
		SegmentNSECurrency:  "NSE_CURRENCY",
		SegmentBSEEquities:  "BSE_EQ",
		SegmentMCXCommodity: "MCX_COMM",
		SegmentBSECurrency:  "BSE_CURRENCY",
		SegmentBSEFNO:       "BSE_FNO",
	}
	for code, want := range cases {
		if got := SegmentName(code); got != want {
			t.Errorf("SegmentName(%d) = %q, want %q", code, got, want)
		}
	}
	if got := SegmentName(99); got != "" {
		t.Errorf("SegmentName(99) = %q, want empty", got)
	}
}

func TestF32PriceRoundTrip(t *testing.T) {
	// Values exactly representable in f32 must produce their exact decimal
	// string (no binary-float drift), proving the shortest-round-trip path.
	cases := []struct {
		in   float32
		want string
	}{
		{0, "0"},
		{1, "1"},
		{100.25, "100.25"},
		{250.5, "250.5"},
		{0.125, "0.125"},
		{1.5, "1.5"},
		{-3.75, "-3.75"},
	}
	for _, c := range cases {
		got := f32Price(f32(c.in))
		if got.String() != c.want {
			t.Errorf("f32Price(%v) = %s, want %s", c.in, got, c.want)
		}
	}
}
