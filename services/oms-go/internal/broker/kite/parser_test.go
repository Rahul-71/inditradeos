package kite

import (
	"encoding/binary"
	"errors"
	"testing"
	"time"
)

// frame assembles a Kite binary WebSocket message: int16 BE packet count
// followed by per-packet int16 BE length + payload.
func frame(packets ...[]byte) []byte {
	out := make([]byte, 2, 2)
	binary.BigEndian.PutUint16(out, uint16(len(packets)))
	for _, p := range packets {
		var hdr [2]byte
		binary.BigEndian.PutUint16(hdr[:], uint16(len(p)))
		out = append(out, hdr[:]...)
		out = append(out, p...)
	}
	return out
}

func ltpPayload(token int32, ltp int32) []byte {
	b := make([]byte, sizeLTP)
	binary.BigEndian.PutUint32(b[0:4], uint32(token))
	binary.BigEndian.PutUint32(b[4:8], uint32(ltp))
	return b
}

func quotePayload(token int32, ltp int32, lastQty uint32, avgPrice int32, volume uint32,
	buyQty, sellQty uint32, open, high, low, close int32) []byte {
	b := make([]byte, sizeQuote)
	binary.BigEndian.PutUint32(b[0:4], uint32(token))
	binary.BigEndian.PutUint32(b[4:8], uint32(ltp))
	binary.BigEndian.PutUint32(b[8:12], lastQty)
	binary.BigEndian.PutUint32(b[12:16], uint32(avgPrice))
	binary.BigEndian.PutUint32(b[16:20], volume)
	binary.BigEndian.PutUint32(b[20:24], buyQty)
	binary.BigEndian.PutUint32(b[24:28], sellQty)
	binary.BigEndian.PutUint32(b[28:32], uint32(open))
	binary.BigEndian.PutUint32(b[32:36], uint32(high))
	binary.BigEndian.PutUint32(b[36:40], uint32(low))
	binary.BigEndian.PutUint32(b[40:44], uint32(close))
	return b
}

func depthPayload(token int32, qty int32, price int32, orders int16) []byte {
	b := make([]byte, 12)
	binary.BigEndian.PutUint32(b[0:4], uint32(qty))
	binary.BigEndian.PutUint32(b[4:8], uint32(price))
	binary.BigEndian.PutUint16(b[8:10], uint16(orders))
	// 2 bytes padding remain zero.
	return b
}

func fullPayload(token int32, ltp int32, ltt, oi, oiHigh, oiLow, exTs uint32) []byte {
	b := make([]byte, sizeFull)
	copy(b[0:sizeQuote], quotePayload(token, ltp, 7, 10050, 90000, 40000, 50000, 10000, 10250, 9900, 10100))
	binary.BigEndian.PutUint32(b[44:48], ltt)
	binary.BigEndian.PutUint32(b[48:52], oi)
	binary.BigEndian.PutUint32(b[52:56], oiHigh)
	binary.BigEndian.PutUint32(b[56:60], oiLow)
	binary.BigEndian.PutUint32(b[60:64], exTs)
	for i := 0; i < 5; i++ {
		copy(b[64+i*12:76+i*12], depthPayload(token, int32(100+i), int32(10090-i*10), int16(3+i)))
	}
	for i := 0; i < 5; i++ {
		copy(b[124+i*12:136+i*12], depthPayload(token, int32(200+i), int32(10110+i*10), int16(5+i)))
	}
	return b
}

func indexPayload(token int32, ltp, high, low, open, close, change int32, exTs uint32) []byte {
	size := sizeIndex
	if exTs != 0 {
		size = sizeIndexFull
	}
	b := make([]byte, size)
	binary.BigEndian.PutUint32(b[0:4], uint32(token))
	binary.BigEndian.PutUint32(b[4:8], uint32(ltp))
	binary.BigEndian.PutUint32(b[8:12], uint32(high))
	binary.BigEndian.PutUint32(b[12:16], uint32(low))
	binary.BigEndian.PutUint32(b[16:20], uint32(open))
	binary.BigEndian.PutUint32(b[20:24], uint32(close))
	binary.BigEndian.PutUint32(b[24:28], uint32(change))
	if exTs != 0 {
		binary.BigEndian.PutUint32(b[28:32], exTs)
	}
	return b
}

func TestParseLTP(t *testing.T) {
	p := NewParser(nil)
	pkts, err := p.ParseMessage(frame(ltpPayload(738561, 12345)))
	if err != nil {
		t.Fatalf("ParseMessage: %v", err)
	}
	if len(pkts) != 1 {
		t.Fatalf("got %d packets, want 1", len(pkts))
	}
	got := pkts[0]
	if got.Type != PacketLTP || got.Token != 738561 {
		t.Errorf("packet = %+v", got)
	}
	if got.LTP.String() != "123.45" {
		t.Errorf("LTP = %s, want 123.45 (paise shift -2)", got.LTP)
	}
}

func TestParseQuote(t *testing.T) {
	p := NewParser(nil)
	payload := quotePayload(260105, 245675, 55, 246000, 1234567, 600000, 634567, 245000, 247500, 244250, 246000)
	pkts, err := p.ParseMessage(frame(payload))
	if err != nil {
		t.Fatalf("ParseMessage: %v", err)
	}
	got := pkts[0]
	if got.Type != PacketQuote || got.Token != 260105 {
		t.Fatalf("packet = %+v", got)
	}
	checks := []struct{ field, got, want string }{
		{"LTP", got.LTP.String(), "2456.75"},
		{"AvgPrice", got.AvgPrice.String(), "2460"},
		{"Open", got.Open.String(), "2450"},
		{"High", got.High.String(), "2475"},
		{"Low", got.Low.String(), "2442.5"},
		{"Close", got.Close.String(), "2460"},
	}
	for _, c := range checks {
		if c.got != c.want {
			t.Errorf("%s = %s, want %s", c.field, c.got, c.want)
		}
	}
	if got.LastQty != 55 || got.Volume != 1234567 || got.BuyQty != 600000 || got.SellQty != 634567 {
		t.Errorf("qty/volume fields wrong: %+v", got)
	}
}

func TestParseFullWithDepth(t *testing.T) {
	p := NewParser(nil)
	exTs := uint32(time.Date(2026, 12, 17, 9, 15, 30, 0, time.UTC).Unix())
	payload := fullPayload(442, 10100, uint32(exTs-60), 75000, 80000, 70000, exTs)
	pkts, err := p.ParseMessage(frame(payload))
	if err != nil {
		t.Fatalf("ParseMessage: %v", err)
	}
	got := pkts[0]
	if got.Type != PacketFull {
		t.Fatalf("type = %s, want full", got.Type)
	}
	if got.OpenInterest != 75000 || got.OIHigh != 80000 || got.OILow != 70000 {
		t.Errorf("OI fields = %d/%d/%d", got.OpenInterest, got.OIHigh, got.OILow)
	}
	if !got.ExchangeAt.Equal(time.Unix(int64(exTs), 0)) {
		t.Errorf("ExchangeAt = %s", got.ExchangeAt)
	}
	if !got.LTT.Equal(time.Unix(int64(exTs)-60, 0)) {
		t.Errorf("LTT = %s", got.LTT)
	}
	if len(got.Bids) != 5 || len(got.Asks) != 5 {
		t.Fatalf("depth sizes = %d/%d", len(got.Bids), len(got.Asks))
	}
	if got.Bids[0].Quantity != 100 || got.Bids[0].Price.String() != "100.9" || got.Bids[0].Orders != 3 {
		t.Errorf("bid0 = %+v", got.Bids[0])
	}
	if got.Asks[4].Quantity != 204 || got.Asks[4].Price.String() != "101.5" || got.Asks[4].Orders != 9 {
		t.Errorf("ask4 = %+v", got.Asks[4])
	}
}

func TestParseFullNegativeDepth(t *testing.T) {
	p := NewParser(nil)
	payload := fullPayload(442, 100, 0, 0, 0, 0, 0)
	// Bid level 1 occupies bytes [76,88) and carries negative qty/orders.
	copy(payload[76:88], depthPayload(442, -250, 10085, -7))
	pkts, err := p.ParseMessage(frame(payload))
	if err != nil {
		t.Fatalf("ParseMessage: %v", err)
	}
	b := pkts[0].Bids[1]
	if b.Quantity != -250 || b.Orders != -7 || b.Price.String() != "100.85" {
		t.Errorf("negative depth level decoded wrong: %+v", b)
	}
}

func TestParseIndexQuoteAndFullModes(t *testing.T) {
	p := NewParser(nil)
	// Quote mode: 28 bytes, no exchange timestamp.
	pkts, err := p.ParseMessage(frame(indexPayload(904602, 2456789, 2460000, 2450000, 2455000, 2458000, 3000, 0)))
	if err != nil {
		t.Fatalf("ParseMessage: %v", err)
	}
	got := pkts[0]
	if got.Type != PacketIndex || got.LTP.String() != "24567.89" ||
		got.High.String() != "24600" || got.Low.String() != "24500" ||
		got.Open.String() != "24550" || got.Close.String() != "24580" ||
		got.PriceChange.String() != "30" {
		t.Errorf("index quote = %+v", got)
	}
	if !got.ExchangeAt.IsZero() {
		t.Errorf("index quote ExchangeAt = %s, want zero", got.ExchangeAt)
	}
	// Full mode: 32 bytes with exchange timestamp.
	exTs := uint32(time.Date(2026, 12, 17, 4, 0, 0, 0, time.UTC).Unix())
	pkts, err = p.ParseMessage(frame(indexPayload(904602, 2456789, 2460000, 2450000, 2455000, 2458000, 3000, exTs)))
	if err != nil {
		t.Fatalf("ParseMessage full mode: %v", err)
	}
	if !pkts[0].ExchangeAt.Equal(time.Unix(int64(exTs), 0)) {
		t.Errorf("index full ExchangeAt = %s", pkts[0].ExchangeAt)
	}
}

func TestParseNegativeIndexChange(t *testing.T) {
	p := NewParser(nil)
	pkts, err := p.ParseMessage(frame(indexPayload(904602, 2456789, 2460000, 2450000, 2455000, 2458000, -1250, 0)))
	if err != nil {
		t.Fatalf("ParseMessage: %v", err)
	}
	if got := pkts[0].PriceChange.String(); got != "-12.5" {
		t.Errorf("PriceChange = %s, want -12.5", got)
	}
}

func TestParseMultiPacketFrame(t *testing.T) {
	p := NewParser(nil)
	msg := frame(
		ltpPayload(1, 100),
		ltpPayload(2, 200),
		quotePayload(3, 300, 1, 300, 10, 5, 5, 300, 310, 290, 305),
	)
	pkts, err := p.ParseMessage(msg)
	if err != nil {
		t.Fatalf("ParseMessage: %v", err)
	}
	if len(pkts) != 3 {
		t.Fatalf("got %d packets, want 3", len(pkts))
	}
	if pkts[0].Token != 1 || pkts[1].Token != 2 || pkts[2].Token != 3 {
		t.Errorf("tokens out of order: %d %d %d", pkts[0].Token, pkts[1].Token, pkts[2].Token)
	}
}

func TestParseHeartbeatIgnored(t *testing.T) {
	p := NewParser(nil)
	pkts, err := p.ParseMessage([]byte{1})
	if err != nil || len(pkts) != 0 {
		t.Errorf("heartbeat = %v / %d packets, want nil error / 0 packets", err, len(pkts))
	}
}

func TestParseBadFrames(t *testing.T) {
	p := NewParser(nil)
	cases := map[string][]byte{
		"empty":          {},
		"missing count":  {0x00, 0x01, 0x00},
		"truncated body": frame(ltpPayload(1, 100)[:6]),
		"bad length":     {0x00, 0x01, 0x00, 0x20}, // claims 32-byte packet, sends 2
		"unknown size":   frame(make([]byte, 16)),
		"trailing":       append(frame(ltpPayload(1, 100)), 0xFF),
	}
	for name, data := range cases {
		if _, err := p.ParseMessage(data); !errors.Is(err, ErrBadFrame) {
			t.Errorf("%s: err = %v, want ErrBadFrame", name, err)
		}
	}
}

func TestParseCurrencyScale(t *testing.T) {
	// Currency-segment tokens are priced at 1e-7, not paise.
	scale := func(token int32) int {
		if token == 734721 {
			return 7
		}
		return 2
	}
	p := NewParser(scale)
	pkts, err := p.ParseMessage(frame(ltpPayload(734721, 8652345)))
	if err != nil {
		t.Fatalf("ParseMessage: %v", err)
	}
	if got := pkts[0].LTP.String(); got != "0.8652345" {
		t.Errorf("currency LTP = %s, want 0.8652345 (shift -7)", got)
	}
	// A paise token in the same frame keeps scale 2.
	pkts, err = p.ParseMessage(frame(ltpPayload(260105, 12345)))
	if err != nil {
		t.Fatalf("ParseMessage: %v", err)
	}
	if got := pkts[0].LTP.String(); got != "123.45" {
		t.Errorf("equity LTP = %s, want 123.45", got)
	}
}
