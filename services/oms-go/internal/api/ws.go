package api

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gorilla/websocket"
	"github.com/redis/go-redis/v9"

	"inditradeos/oms-go/internal/markets"
)

var upgrader = websocket.Upgrader{
	ReadBufferSize:  1024,
	WriteBufferSize: 4096,
	// Origin is enforced by the CORS/auth guard on the route; allow same-host
	// and configured origins.
	CheckOrigin: func(r *http.Request) bool {
		origin := strings.TrimSpace(r.Header.Get("Origin"))
		if origin == "" {
			return true // non-browser client (curl, tests)
		}
		host := r.Host
		return strings.Contains(origin, host) || strings.HasPrefix(origin, "http://localhost") ||
			strings.HasPrefix(origin, "http://127.0.0.1")
	},
}

// handleMarketWS streams ticks and candles from Redis Pub/Sub to the browser.
// Optional ?instruments=1,2,3 filters messages by instrument id.
func (s *Server) handleMarketWS(w http.ResponseWriter, r *http.Request) {
	if s.rdb == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "market feed unavailable"})
		return
	}
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return // Upgrade already wrote the error response.
	}
	defer conn.Close()

	instrumentFilter := map[int64]struct{}{}
	for _, part := range strings.Split(strings.TrimSpace(r.URL.Query().Get("instruments")), ",") {
		if part == "" {
			continue
		}
		if id, err := strconv.ParseInt(part, 10, 64); err == nil {
			instrumentFilter[id] = struct{}{}
		}
	}

	pubsub := s.rdb.Subscribe(r.Context(), markets.DefaultTickChannel, markets.DefaultCandleChannel)
	defer pubsub.Close()
	messages := pubsub.Channel(redis.WithChannelSize(256))

	// Detect client disconnect.
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}()

	ping := time.NewTicker(30 * time.Second)
	defer ping.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-closed:
			return
		case <-ping.C:
			_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if err := conn.WriteMessage(websocket.PingMessage, nil); err != nil {
				return
			}
		case msg, ok := <-messages:
			if !ok {
				return
			}
			if len(instrumentFilter) > 0 {
				var probe struct {
					InstrumentID int64 `json:"instrument_id"`
				}
				if err := json.Unmarshal([]byte(msg.Payload), &probe); err == nil {
					if _, keep := instrumentFilter[probe.InstrumentID]; !keep {
						continue
					}
				}
			}
			_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if err := conn.WriteMessage(websocket.TextMessage, []byte(msg.Payload)); err != nil {
				return
			}
		}
	}
}
