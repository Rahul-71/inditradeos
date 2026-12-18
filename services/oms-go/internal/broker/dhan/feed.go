package dhan

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

// DefaultWebSocketURL is the DhanHQ v2 market feed endpoint.
const DefaultWebSocketURL = "wss://api-feed.dhan.co"

// subscribeBatch is the maximum instruments per Dhan subscribe message.
const subscribeBatch = 100

// ErrNotConnected is returned when sending before the feed is connected.
var ErrNotConnected = errors.New("dhan: feed not connected")

// Instrument is one Dhan feed subscription target. It is comparable so it can
// be used as a map key for de-duplication.
type Instrument struct {
	Segment     uint8 // exchange segment code (see segments.go)
	SecurityID  int32
	RequestCode int // 15 ticker | 17 quote | 21 full (v2)
}

// FeedConfig configures a Feed. Credentials are used only in the dial URL and
// are never logged.
type FeedConfig struct {
	ClientID    string
	AccessToken string

	// OnPacket receives every decoded binary market-data packet. Called on the
	// feed's read loop only; must not block.
	OnPacket func(Packet)

	// OnDisconnect receives the server-initiated disconnect code (packet 50).
	OnDisconnect func(code uint16)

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

// Feed maintains a resilient connection to the Dhan v2 market feed: JSON
// subscribe, binary decoding and automatic reconnect with exponential backoff
// and full resubscription.
type Feed struct {
	cfg    FeedConfig
	parser *Parser

	mu      sync.Mutex
	conn    *websocket.Conn
	writeMu sync.Mutex
	subs    []Instrument
	seen    map[Instrument]struct{}

	stopped bool
}

// NewFeed builds a feed. Call Run to connect; Subscribe may be called before
// or while connected (subscriptions are replayed on reconnect).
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
		parser: &Parser{},
		seen:   make(map[Instrument]struct{}),
	}
}

// Subscribe adds instruments to the subscription set. Duplicates are ignored.
// When already connected only the newly added instruments are sent; the full
// set is replayed on every (re)connect.
func (f *Feed) Subscribe(instruments []Instrument) {
	f.mu.Lock()
	var added []Instrument
	for _, ins := range instruments {
		if _, ok := f.seen[ins]; ok {
			continue
		}
		f.seen[ins] = struct{}{}
		f.subs = append(f.subs, ins)
		added = append(added, ins)
	}
	conn := f.conn
	f.mu.Unlock()

	if conn != nil && len(added) > 0 {
		if err := f.sendSubscriptions(added); err != nil {
			f.cfg.Logger("dhan feed: subscribe: %v", err)
		}
	}
}

func (f *Feed) snapshotSubs() []Instrument {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]Instrument, len(f.subs))
	copy(out, f.subs)
	return out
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
			f.cfg.Logger("dhan feed: connection lost: %v", err)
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
	// v2 authenticates via query parameters; no separate auth packet.
	dialURL := fmt.Sprintf("%s?version=2&token=%s&clientId=%s&authType=2",
		f.cfg.WSURL,
		url.QueryEscape(f.cfg.AccessToken),
		url.QueryEscape(f.cfg.ClientID))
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

	// Replay all subscriptions.
	if subs := f.snapshotSubs(); len(subs) > 0 {
		if err := f.sendSubscriptions(subs); err != nil {
			return fmt.Errorf("subscribe: %w", err)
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
		if msgType != websocket.BinaryMessage {
			// Dhan v2 delivers binary market data only; order updates arrive
			// via postback (HTTP), not this socket. Ignore anything else.
			continue
		}
		pkt, err := f.parser.ParseMessage(data)
		if err != nil {
			f.cfg.Logger("dhan feed: %v", err)
			continue
		}
		if pkt == nil {
			continue // leniently ignored code (e.g. index)
		}
		if pkt.Type == PacketDisconnect {
			f.cfg.Logger("dhan feed: server disconnect code=%d", pkt.DisconnectCode)
			if f.cfg.OnDisconnect != nil {
				f.cfg.OnDisconnect(pkt.DisconnectCode)
			}
			// Do not return here: the server closes the socket shortly after
			// and the next read error drives the reconnect.
			continue
		}
		if f.cfg.OnPacket != nil {
			f.cfg.OnPacket(*pkt)
		}
	}
}

func (f *Feed) sendSubscriptions(instruments []Instrument) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.conn == nil {
		return ErrNotConnected
	}
	return f.sendSubscriptionsLocked(instruments)
}

// sendSubscriptionsLocked groups instruments by RequestCode and sends them in
// batches of at most 100. The caller must hold f.mu with a non-nil conn.
func (f *Feed) sendSubscriptionsLocked(instruments []Instrument) error {
	groups := make(map[int][]Instrument)
	var codes []int
	for _, ins := range instruments {
		if _, ok := groups[ins.RequestCode]; !ok {
			codes = append(codes, ins.RequestCode)
		}
		groups[ins.RequestCode] = append(groups[ins.RequestCode], ins)
	}
	sort.Ints(codes) // deterministic resubscribe order
	for _, code := range codes {
		batch := groups[code]
		for start := 0; start < len(batch); start += subscribeBatch {
			end := min(start+subscribeBatch, len(batch))
			list := make([]map[string]any, 0, end-start)
			for _, ins := range batch[start:end] {
				list = append(list, map[string]any{
					"ExchangeSegment": SegmentName(ins.Segment),
					"SecurityId":      ins.SecurityID,
				})
			}
			msg := map[string]any{
				"RequestCode":     code,
				"InstrumentCount": len(list),
				"InstrumentList":  list,
			}
			if err := f.writeJSONLocked(msg); err != nil {
				return err
			}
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

// Close terminates the feed permanently; Run returns without reconnecting. It
// sends a best-effort graceful disconnect (v2 RequestCode 12) first.
func (f *Feed) Close() error {
	f.mu.Lock()
	f.stopped = true
	conn := f.conn
	f.mu.Unlock()
	if conn == nil {
		return nil
	}
	f.writeMu.Lock()
	_ = conn.WriteJSON(map[string]any{"RequestCode": RequestCodeDisconnect})
	f.writeMu.Unlock()
	return conn.Close()
}

// IsSubscribed reports whether an instrument is in the subscription set.
func (f *Feed) IsSubscribed(segment uint8, securityID int32, requestCode int) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.seen[Instrument{Segment: segment, SecurityID: securityID, RequestCode: requestCode}]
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
	for _, k := range []string{"token", "clientId"} {
		if q.Has(k) {
			q.Set(k, "***")
			redacted = true
		}
	}
	if !redacted {
		return u.Scheme + "://" + u.Host
	}
	return u.Scheme + "://" + u.Host + "?version=2&token=***&clientId=***&authType=2"
}
