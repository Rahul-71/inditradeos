package kite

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

// feedHarness runs an in-process Kite WS server and a Feed bound to it.
type feedHarness struct {
	t        *testing.T
	srv      *httptest.Server
	upgrader websocket.Upgrader

	mu       sync.Mutex
	controls []map[string]any // control messages received
	connSeq  int
	onConn   func(seq int, conn *websocket.Conn) // server hook per connection
}

func newFeedHarness(t *testing.T) *feedHarness {
	t.Helper()
	h := &feedHarness{t: t, upgrader: websocket.Upgrader{}}
	h.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("api_key") != "test-key" || r.URL.Query().Get("access_token") != "test-token" {
			t.Errorf("dial query missing credentials")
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

func TestFeedReplaysSubscriptionAndModes(t *testing.T) {
	h := newFeedHarness(t)

	tickCh := make(chan Packet, 4)
	f, _ := newTestFeed(t, h, FeedConfig{
		APIKey:      "test-key",
		AccessToken: "test-token",
		OnTick:      func(p Packet) { tickCh <- p },
	})
	// Subscribe before Run connects; the connection must replay it.
	f.Subscribe([]int32{738561, 260105})
	f.SetMode("full", []int32{738561})

	controls := h.waitControls(2, 2*time.Second) // subscribe + mode
	// Expect: subscribe with both tokens, mode full with 738561.
	var sawSubscribe, sawMode bool
	for _, c := range controls {
		if c["a"] == "subscribe" {
			sawSubscribe = true
			v, _ := c["v"].([]any)
			if len(v) != 2 {
				t.Errorf("subscribe tokens = %v, want 2", v)
			}
		}
		if c["a"] == "mode" {
			sawMode = true
			v, _ := c["v"].([]any)
			if len(v) != 2 || v[0] != "full" {
				t.Errorf("mode = %v, want [full tokens]", v)
			}
		}
	}
	if !sawSubscribe || !sawMode {
		t.Errorf("controls = %+v, want subscribe + mode", controls)
	}
	if !f.IsTokenSubscribed(738561) || !f.IsTokenSubscribed(260105) {
		t.Error("token tracking lost")
	}
}

func TestFeedDeliversBinaryTicks(t *testing.T) {
	h := newFeedHarness(t)
	h.onConn = func(seq int, conn *websocket.Conn) {
		// Heartbeat first: must be ignored silently.
		if err := conn.WriteMessage(websocket.BinaryMessage, []byte{1}); err != nil {
			return
		}
		// Then a real LTP frame for token 738561 at 12345 paise.
		msg := frame(ltpPayload(738561, 12345))
		_ = conn.WriteMessage(websocket.BinaryMessage, msg)
		// And an order text event (data is a nested object, not a string).
		text, _ := json.Marshal(map[string]any{
			"type": "order",
			"data": map[string]any{
				"order_id": "1102400071221000", "status": "COMPLETE", "filled_quantity": 10,
			},
		})
		_ = conn.WriteMessage(websocket.TextMessage, text)
	}

	tickCh := make(chan Packet, 8)
	orderCh := make(chan OrderEvent, 8)
	f, _ := newTestFeed(t, h, FeedConfig{
		APIKey:      "test-key",
		AccessToken: "test-token",
		OnTick:      func(p Packet) { tickCh <- p },
		OnOrder:     func(e OrderEvent) { orderCh <- e },
	})
	f.Subscribe([]int32{738561})

	select {
	case p := <-tickCh:
		if p.Token != 738561 || p.LTP.String() != "123.45" {
			t.Errorf("tick = %+v", p)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for tick")
	}
	select {
	case e := <-orderCh:
		if e.Type != "order" {
			t.Errorf("event type = %s", e.Type)
		}
		o, err := e.Order()
		if err != nil || o.OrderID != "1102400071221000" || o.Status != "COMPLETE" {
			t.Errorf("order decode = %+v err %v", o, err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for order event")
	}
}

func TestFeedReconnectsAndResubscribes(t *testing.T) {
	h := newFeedHarness(t)
	h.onConn = func(seq int, conn *websocket.Conn) {
		if seq == 1 {
			// First connection: send one tick then drop the client.
			_ = conn.WriteMessage(websocket.BinaryMessage, frame(ltpPayload(1, 100)))
			_ = conn.Close()
		}
	}
	tickCh := make(chan Packet, 8)
	f, _ := newTestFeed(t, h, FeedConfig{
		APIKey:      "test-key",
		AccessToken: "test-token",
		OnTick:      func(p Packet) { tickCh <- p },
	})
	f.Subscribe([]int32{1})

	select {
	case p := <-tickCh:
		if p.Token != 1 {
			t.Errorf("first tick = %+v", p)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for first tick")
	}
	// Wait for the reconnect: a second subscribe control message arrives.
	h.waitControls(2, 3*time.Second)
	if !f.IsTokenSubscribed(1) {
		t.Error("subscription lost across reconnect")
	}
}

func TestFeedSanitizeURLForLog(t *testing.T) {
	got := sanitizeURLForLog("wss://ws.kite.trade?api_key=secretkey&access_token=secrettoken")
	if strings.Contains(got, "secretkey") || strings.Contains(got, "secrettoken") {
		t.Errorf("sanitized URL leaks credentials: %s", got)
	}
	if !strings.Contains(got, "***") {
		t.Errorf("sanitized URL = %s", got)
	}
}
