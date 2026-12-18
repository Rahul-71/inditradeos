package kite

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

// DefaultWebSocketURL is the Kite Connect v3 market feed endpoint.
const DefaultWebSocketURL = "wss://ws.kite.trade"

// subscribeBatch is the conservative chunk size for subscribe messages.
const subscribeBatch = 100

// ErrNotConnected is returned when sending before the feed is connected.
var ErrNotConnected = errors.New("kite: feed not connected")

// OrderEvent is a Kite text message: type is "order", "error" or "message".
type OrderEvent struct {
	Type string          `json:"type"`
	Data json.RawMessage `json:"data"`
}

// Order decodes an "order" event's data payload.
func (e OrderEvent) Order() (Order, error) {
	var o Order
	if err := json.Unmarshal(e.Data, &o); err != nil {
		return Order{}, err
	}
	return o, nil
}

// FeedConfig configures a Feed. Credentials are used only in the dial URL
// and are never logged.
type FeedConfig struct {
	APIKey      string
	AccessToken string

	// Scale maps a token to its price scale exponent (default: paise).
	Scale ScaleExponent

	// OnTick receives every decoded binary packet. Called on the feed's
	// read loop only; must not block.
	OnTick func(Packet)

	// OnOrder receives text-channel events (order updates, errors, messages).
	OnOrder func(OrderEvent)

	// Logger receives operational messages. MUST NOT log credentials.
	Logger func(format string, args ...any)

	// Dialer overrides websocket dialing (tests).
	Dialer func(ctx context.Context, url string) (*websocket.Conn, *http.Response, error)

	// WSURL overrides the feed endpoint (tests only).
	WSURL string

	MinBackoff time.Duration // default 1s
	MaxBackoff time.Duration // default 30s
	ResetAfter time.Duration // connection lifetime after which backoff resets; default 60s
	ReadIdle   time.Duration // read deadline between messages; default 60s
}

// Feed maintains a resilient connection to the Kite market feed: subscribe,
// mode selection, binary decoding and automatic reconnect with exponential
// backoff and full resubscription.
type Feed struct {
	cfg    FeedConfig
	parser *Parser

	mu      sync.Mutex
	conn    *websocket.Conn
	writeMu sync.Mutex
	tokens  map[int32]struct{}
	modes   map[int32]string
	order   []int32 // subscription order for deterministic resubscribe

	stopped bool
}

// NewFeed builds a feed. Call Run to connect; Subscribe/SetMode may be
// called before or while connected (subscriptions are replayed on reconnect).
func NewFeed(cfg FeedConfig) *Feed {
	if cfg.MinBackoff <= 0 {
		cfg.MinBackoff = time.Second
	}
	if cfg.MaxBackoff <= 0 {
		cfg.MaxBackoff = 30 * time.Second
	}
	if cfg.ResetAfter <= 0 {
		cfg.ResetAfter = 60 * time.Second
	}
	if cfg.ReadIdle <= 0 {
		cfg.ReadIdle = 60 * time.Second
	}
	if cfg.WSURL == "" {
		cfg.WSURL = DefaultWebSocketURL
	}
	if cfg.Logger == nil {
		cfg.Logger = func(string, ...any) {}
	}
	if cfg.Dialer == nil {
		cfg.Dialer = func(ctx context.Context, u string) (*websocket.Conn, *http.Response, error) {
			return websocket.DefaultDialer.DialContext(ctx, u, nil)
		}
	}
	return &Feed{
		cfg:    cfg,
		parser: NewParser(cfg.Scale),
		tokens: make(map[int32]struct{}),
		modes:  make(map[int32]string),
	}
}

// Subscribe adds instrument tokens to the subscription. Tokens are chunked
// into subscribe messages of at most 100 instruments each.
func (f *Feed) Subscribe(tokens []int32) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, tok := range tokens {
		if _, ok := f.tokens[tok]; !ok {
			f.order = append(f.order, tok)
		}
		f.tokens[tok] = struct{}{}
	}
	if f.conn != nil {
		_ = f.sendSubscribeLocked()
	}
}

// SetMode switches the listed tokens to a feed mode ("ltp", "quote" or
// "full") and records the mode for resubscription.
func (f *Feed) SetMode(mode string, tokens []int32) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, tok := range tokens {
		if _, ok := f.tokens[tok]; !ok {
			f.order = append(f.order, tok)
			f.tokens[tok] = struct{}{}
		}
		f.modes[tok] = mode
	}
	if f.conn != nil {
		_ = f.sendModeLocked(mode, tokens)
	}
}

func (f *Feed) snapshotSubs() (tokens []int32, modes map[string][]int32) {
	f.mu.Lock()
	defer f.mu.Unlock()
	tokens = make([]int32, len(f.order))
	copy(tokens, f.order)
	modes = make(map[string][]int32)
	for _, tok := range f.order {
		if m, ok := f.modes[tok]; ok {
			modes[m] = append(modes[m], tok)
		}
	}
	return tokens, modes
}

// Run connects and reads until ctx is cancelled, reconnecting with exponential
// backoff and replaying all subscriptions after each (re)connect.
func (f *Feed) Run(ctx context.Context) error {
	backoff := f.cfg.MinBackoff
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		start := time.Now()
		err := f.runOnce(ctx)
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if err != nil {
			f.cfg.Logger("kite feed: connection lost: %v", err)
		}
		if time.Since(start) >= f.cfg.ResetAfter {
			backoff = f.cfg.MinBackoff
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(backoff):
		}
		backoff *= 2
		if backoff > f.cfg.MaxBackoff {
			backoff = f.cfg.MaxBackoff
		}
	}
}

func (f *Feed) runOnce(ctx context.Context) error {
	dialURL := fmt.Sprintf("%s?api_key=%s&access_token=%s",
		f.cfg.WSURL,
		url.QueryEscape(f.cfg.APIKey),
		url.QueryEscape(f.cfg.AccessToken))
	conn, resp, err := f.cfg.Dialer(ctx, dialURL)
	if err != nil {
		if resp != nil {
			return fmt.Errorf("dial (http %d): %w", resp.StatusCode, err)
		}
		return fmt.Errorf("dial: %w", err)
	}
	f.mu.Lock()
	f.conn = conn
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		f.conn = nil
		f.mu.Unlock()
		_ = conn.Close()
	}()

	// Cancel reads when the context dies.
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()

	// Replay subscriptions.
	tokens, modes := f.snapshotSubs()
	if len(tokens) > 0 {
		if err := f.sendSubscribe(tokens); err != nil {
			return fmt.Errorf("subscribe: %w", err)
		}
		for mode, toks := range modes {
			if err := f.sendMode(mode, toks); err != nil {
				return fmt.Errorf("mode %s: %w", mode, err)
			}
		}
	}

	conn.SetReadLimit(1 << 20)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		_ = conn.SetReadDeadline(time.Now().Add(f.cfg.ReadIdle))
		msgType, data, err := conn.ReadMessage()
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("read: %w", err)
		}
		switch msgType {
		case websocket.BinaryMessage:
			packets, err := f.parser.ParseMessage(data)
			if err != nil {
				f.cfg.Logger("kite feed: %v", err)
				continue
			}
			if f.cfg.OnTick != nil {
				for _, pkt := range packets {
					f.cfg.OnTick(pkt)
				}
			}
		case websocket.TextMessage:
			var ev OrderEvent
			if err := json.Unmarshal(data, &ev); err != nil {
				f.cfg.Logger("kite feed: bad text message: %v", err)
				continue
			}
			if f.cfg.OnOrder != nil {
				f.cfg.OnOrder(ev)
			}
		}
	}
}

func (f *Feed) sendSubscribe(tokens []int32) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.conn == nil {
		return ErrNotConnected
	}
	return f.sendSubscribeLocked()
}

// sendSubscribeLocked must be called with f.mu held and a non-nil conn.
func (f *Feed) sendSubscribeLocked() error {
	tokens := make([]int32, 0, len(f.order))
	tokens = append(tokens, f.order...)
	for start := 0; start < len(tokens); start += subscribeBatch {
		end := min(start+subscribeBatch, len(tokens))
		if err := f.writeJSONLocked(map[string]any{"a": "subscribe", "v": tokens[start:end]}); err != nil {
			return err
		}
	}
	return nil
}

func (f *Feed) sendMode(mode string, tokens []int32) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.conn == nil {
		return ErrNotConnected
	}
	return f.sendModeLocked(mode, tokens)
}

// sendModeLocked must be called with f.mu held and a non-nil conn.
func (f *Feed) sendModeLocked(mode string, tokens []int32) error {
	for start := 0; start < len(tokens); start += subscribeBatch {
		end := min(start+subscribeBatch, len(tokens))
		if err := f.writeJSONLocked(map[string]any{"a": "mode", "v": []any{mode, tokens[start:end]}}); err != nil {
			return err
		}
	}
	return nil
}

// writeJSONLocked serialises one control message. The caller must hold f.mu
// and guarantee a non-nil conn. writeMu (not f.mu) serialises the actual
// websocket write, since gorilla allows only one concurrent writer.
func (f *Feed) writeJSONLocked(v any) error {
	if f.conn == nil {
		return ErrNotConnected
	}
	f.writeMu.Lock()
	defer f.writeMu.Unlock()
	if err := f.conn.WriteJSON(v); err != nil {
		return fmt.Errorf("write: %w", err)
	}
	return nil
}

// Close terminates the feed permanently; Run returns without reconnecting.
func (f *Feed) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stopped = true
	if f.conn == nil {
		return nil
	}
	return f.conn.Close()
}

// IsTokenSubscribed reports whether a token is in the subscription set.
func (f *Feed) IsTokenSubscribed(tok int32) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.tokens[tok]
	return ok
}

// sanitizeURLForLog strips credentials from a dial URL for logging. Kept
// unexported: the Feed never logs URLs, this exists so future callers have a
// safe helper.
func sanitizeURLForLog(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "<unparseable>"
	}
	q := u.Query()
	redacted := false
	for _, k := range []string{"api_key", "access_token"} {
		if q.Has(k) {
			q.Set(k, "***")
			redacted = true
		}
	}
	if !redacted {
		return u.Scheme + "://" + u.Host
	}
	// Build the query literally so no encoder can mangle the mask.
	return u.Scheme + "://" + u.Host + "?api_key=***&access_token=***"
}
