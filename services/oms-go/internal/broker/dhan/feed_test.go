package dhan

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// feedHarness runs an in-process Dhan v2 WS server and a Feed bound to it.
type feedHarness struct {
	t        *testing.T
	srv      *httptest.Server
	upgrader websocket.Upgrader

	mu       sync.Mutex
	controls []map[string]any // JSON control messages received
	connSeq  int
	onConn   func(seq int, conn *websocket.Conn) // server hook per connection
}

func newFeedHarness(t *testing.T) *feedHarness {
	t.Helper()
	h := &feedHarness{t: t, upgrader: websocket.Upgrader{}}
	h.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// v2 authenticates via query parameters.
		q := r.URL.Query()
		if q.Get("token") != "test-token" || q.Get("clientId") != "test-client" {
			t.Errorf("dial query missing credentials: %q", q)
		}
		if q.Get("version") != "2" {
			t.Errorf("version = %q, want 2", q.Get("version"))
		}
		conn, err := h.upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Errorf("upgrade: %v", err)
			return
		}
		h.mu.Lock()
		h.connSeq++
		seq := h.connSeq
		hook := h.onConn
		h.mu.Unlock()
		go func() {
			defer conn.Close()
			if hook != nil {
				hook(seq, conn)
			}
			// Record control messages until the client hangs up. This is the
			// only reader on this connection.
			for {
				_, data, err := conn.ReadMessage()
				if err != nil {
					return
				}
				var v map[string]any
				if err := json.Unmarshal(data, &v); err != nil {
					continue
				}
				h.mu.Lock()
				h.controls = append(h.controls, v)
				h.mu.Unlock()
			}
		}()
	}))
	t.Cleanup(h.srv.Close)
	return h
}

func (h *feedHarness) wsURL() string {
	return "ws://" + strings.TrimPrefix(h.srv.URL, "http://")
}

func (h *feedHarness) waitControls(n int, timeout time.Duration) []map[string]any {
	h.t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		h.mu.Lock()
		got := len(h.controls)
		h.mu.Unlock()
		if got >= n {
			h.mu.Lock()
			defer h.mu.Unlock()
			out := make([]map[string]any, len(h.controls))
			copy(out, h.controls)
			return out
		}
		time.Sleep(5 * time.Millisecond)
	}
	h.t.Fatalf("timeout waiting for %d control messages (got %d)", n, h.controlCount())
	return nil
}

func (h *feedHarness) controlCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.controls)
}

func newTestFeed(t *testing.T, h *feedHarness, cfg FeedConfig) (*Feed, context.CancelFunc) {
	t.Helper()
	cfg.WSURL = h.wsURL()
	cfg.MinBackoff = 10 * time.Millisecond
	cfg.MaxBackoff = 20 * time.Millisecond
	cfg.ReadIdle = 2 * time.Second
	if cfg.Dialer == nil {
		cfg.Dialer = func(ctx context.Context, u string) (*websocket.Conn, *http.Response, error) {
			return websocket.DefaultDialer.DialContext(ctx, u, nil)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	f := NewFeed(cfg)
	go f.Run(ctx)
	return f, cancel
}

func TestFeedReplaysSubscription(t *testing.T) {
	h := newFeedHarness(t)

	pktCh := make(chan Packet, 4)
	f, _ := newTestFeed(t, h, FeedConfig{
		ClientID:    "test-client",
		AccessToken: "test-token",
		OnPacket:    func(p Packet) { pktCh <- p },
	})
	// Subscribe before Run connects; the connection must replay it.
	f.Subscribe([]Instrument{
		{Segment: SegmentNSEEquities, SecurityID: 1333, RequestCode: RequestCodeSubscribeLTP},
		{Segment: SegmentNSEFNO, SecurityID: 32000, RequestCode: RequestCodeSubscribeLTP},
	})

	controls := h.waitControls(1, 2*time.Second)
	c := controls[0]
	if code, _ := c["RequestCode"].(float64); int(code) != RequestCodeSubscribeLTP {
		t.Errorf("RequestCode = %v, want %d", c["RequestCode"], RequestCodeSubscribeLTP)
	}
	if n, _ := c["InstrumentCount"].(float64); int(n) != 2 {
		t.Errorf("InstrumentCount = %v, want 2", c["InstrumentCount"])
	}
	list, _ := c["InstrumentList"].([]any)
	if len(list) != 2 {
		t.Fatalf("InstrumentList = %v, want 2 entries", list)
	}
	first, _ := list[0].(map[string]any)
	// SecurityId decodes as a JSON number (float64 in map[string]any).
	if first["ExchangeSegment"] != "NSE_EQ" || first["SecurityId"] != float64(1333) {
		t.Errorf("instrument[0] = %v", first)
	}
	if !f.IsSubscribed(SegmentNSEEquities, 1333, RequestCodeSubscribeLTP) {
		t.Error("subscription tracking lost")
	}
}

func TestFeedChunksSubscriptionsAt100(t *testing.T) {
	h := newFeedHarness(t)
	f, _ := newTestFeed(t, h, FeedConfig{
		ClientID:    "test-client",
		AccessToken: "test-token",
	})
	// 150 instruments on the same request code → 100 + 50 batches.
	ins := make([]Instrument, 0, 150)
	for i := int32(1); i <= 150; i++ {
		ins = append(ins, Instrument{Segment: SegmentNSEEquities, SecurityID: i, RequestCode: RequestCodeSubscribeQTE})
	}
	f.Subscribe(ins)

	controls := h.waitControls(2, 2*time.Second)
	var total int
	for _, c := range controls {
		if code, _ := c["RequestCode"].(float64); int(code) == RequestCodeSubscribeQTE {
			total += len(c["InstrumentList"].([]any))
		}
	}
	if total != 150 {
		t.Errorf("total instruments across batches = %d, want 150", total)
	}
}

func TestFeedDeliversBinaryPackets(t *testing.T) {
	h := newFeedHarness(t)
	h.onConn = func(seq int, conn *websocket.Conn) {
		// Code 1 (index) is ignored leniently by the parser: must not panic.
		_ = conn.WriteMessage(websocket.BinaryMessage, appendBytes(header(1, SegmentIndex, 0), f32(1)))
		// A real ticker frame: LTP 123.45 for security 1333.
		ltt := uint32(time.Date(2026, 12, 17, 5, 0, 0, 0, time.UTC).Unix())
		ticker := appendBytes(header(CodeTicker, SegmentNSEEquities, 1333), f32(123.45), u32(ltt))
		_ = conn.WriteMessage(websocket.BinaryMessage, ticker)
		// Unknown code: logged and skipped, no callback.
		_ = conn.WriteMessage(websocket.BinaryMessage, header(99, SegmentNSEEquities, 1))
		// Text messages are ignored by the v2 feed.
		_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"ignored":true}`))
	}

	pktCh := make(chan Packet, 8)
	f, _ := newTestFeed(t, h, FeedConfig{
		ClientID:    "test-client",
		AccessToken: "test-token",
		OnPacket:    func(p Packet) { pktCh <- p },
	})
	f.Subscribe([]Instrument{{Segment: SegmentNSEEquities, SecurityID: 1333, RequestCode: RequestCodeSubscribeLTP}})

	select {
	case p := <-pktCh:
		if p.Type != PacketTicker {
			t.Errorf("packet type = %s, want ticker", p.Type)
		}
		if p.SecurityID != 1333 {
			t.Errorf("SecurityID = %d", p.SecurityID)
		}
		if p.LTP.String() != "123.45" {
			t.Errorf("LTP = %s, want 123.45", p.LTP)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for ticker packet")
	}
	// Give the feed time to process the remaining frames; no extra packets
	// must arrive (unknown code + index + text are all dropped).
	time.Sleep(100 * time.Millisecond)
	if n := len(pktCh); n != 0 {
		t.Errorf("unexpected extra packets: %d", n)
	}
}

func TestFeedDisconnectCallback(t *testing.T) {
	h := newFeedHarness(t)
	h.onConn = func(seq int, conn *websocket.Conn) {
		disc := appendBytes(header(CodeDisconnect, SegmentNSEEquities, 1), u16(DisconnectTokenExpired))
		_ = conn.WriteMessage(websocket.BinaryMessage, disc)
	}
	discCh := make(chan uint16, 4)
	_, _ = newTestFeed(t, h, FeedConfig{
		ClientID:     "test-client",
		AccessToken:  "test-token",
		OnDisconnect: func(code uint16) { discCh <- code },
	})
	select {
	case code := <-discCh:
		if code != DisconnectTokenExpired {
			t.Errorf("disconnect code = %d, want %d", code, DisconnectTokenExpired)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for disconnect callback")
	}
}

func TestFeedReconnectsAndResubscribes(t *testing.T) {
	h := newFeedHarness(t)
	h.onConn = func(seq int, conn *websocket.Conn) {
		if seq == 1 {
			// First connection: send one ticker then drop the client.
			ticker := appendBytes(header(CodeTicker, SegmentNSEEquities, 7), f32(10.5), u32(1))
			_ = conn.WriteMessage(websocket.BinaryMessage, ticker)
			_ = conn.Close()
		}
	}
	pktCh := make(chan Packet, 8)
	f, _ := newTestFeed(t, h, FeedConfig{
		ClientID:    "test-client",
		AccessToken: "test-token",
		OnPacket:    func(p Packet) { pktCh <- p },
	})
	f.Subscribe([]Instrument{{Segment: SegmentNSEEquities, SecurityID: 7, RequestCode: RequestCodeSubscribeLTP}})

	select {
	case p := <-pktCh:
		if p.SecurityID != 7 {
			t.Errorf("first packet = %+v", p)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for first packet")
	}
	// Wait for the reconnect: a second subscribe control message arrives.
	h.waitControls(2, 3*time.Second)
	if !f.IsSubscribed(SegmentNSEEquities, 7, RequestCodeSubscribeLTP) {
		t.Error("subscription lost across reconnect")
	}
}

func TestFeedSanitizeURLForLog(t *testing.T) {
	got := sanitizeURLForLog("wss://api-feed.dhan.co?version=2&token=secrettoken&clientId=secretclient&authType=2")
	if strings.Contains(got, "secrettoken") || strings.Contains(got, "secretclient") {
		t.Errorf("sanitized URL leaks credentials: %s", got)
	}
	if !strings.Contains(got, "***") {
		t.Errorf("sanitized URL = %s", got)
	}
}
