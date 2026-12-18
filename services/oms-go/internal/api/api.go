// Package api exposes the thin HTTP/WebSocket surface the Next.js trading
// terminal talks to: accounts, orders, positions, instruments search, RMS,
// kill switch, tradebook/ledger reads and a market-data fan-out socket.
//
// Every /v1 route is guarded by CORS (exact-origin allowlist) and bearer-token
// authentication. When OMS_API_TOKEN is unset the service runs in development
// mode and accepts unauthenticated requests; deploy with a token set.
package api

import (
	"context"
	"crypto/subtle"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"inditradeos/oms-go/internal/audit"
	"inditradeos/oms-go/internal/execution"
	"inditradeos/oms-go/internal/instruments"
	"inditradeos/oms-go/internal/killswitch"
	"inditradeos/oms-go/internal/vault"
)

// Executor is satisfied by *execution.Service.
type Executor interface {
	Place(ctx context.Context, req execution.PlaceRequest) (execution.PlaceResult, error)
}

// KillSwitcher is satisfied by *killswitch.Service.
type KillSwitcher interface {
	ActivateUser(ctx context.Context, userID, actorID uuid.UUID, reason string, correlation uuid.UUID) (killswitch.Outcome, error)
	ActivateAccount(ctx context.Context, accountID, userID, actorID uuid.UUID, reason string, correlation uuid.UUID) (killswitch.Outcome, error)
	DeactivateUser(ctx context.Context, userID, actorID uuid.UUID, reason string) error
	DeactivateAccount(ctx context.Context, accountID, userID, actorID uuid.UUID, reason string) error
}

// Config holds API policy.
type Config struct {
	AllowedOrigins []string
	APIToken       string
}

// Server mounts the terminal API on a http.ServeMux.
type Server struct {
	pool    *pgxpool.Pool
	cfg     Config
	exec    Executor
	kill    KillSwitcher
	rdb     *redis.Client
	auditor *audit.Writer
	inst    *instruments.Store
	vault   *vault.Vault
	logger  *slog.Logger
	now     func() time.Time
}

// Option customises Server.
type Option func(*Server)

// WithRedis enables the /ws/market fan-out from Redis Pub/Sub.
func WithRedis(rdb *redis.Client) Option {
	return func(s *Server) { s.rdb = rdb }
}

// WithLogger sets the structured logger.
func WithLogger(logger *slog.Logger) Option {
	return func(s *Server) {
		if logger != nil {
			s.logger = logger
		}
	}
}

// WithClock overrides the clock (tests).
func WithClock(clock func() time.Time) Option {
	return func(s *Server) {
		if clock != nil {
			s.now = clock
		}
	}
}

// WithVault enables broker-credential encryption for the connections API.
func WithVault(v *vault.Vault) Option {
	return func(s *Server) { s.vault = v }
}

// NewServer builds the API server.
func NewServer(pool *pgxpool.Pool, cfg Config, exec Executor, kill KillSwitcher,
	auditor *audit.Writer, inst *instruments.Store, opts ...Option) *Server {
	s := &Server{
		pool:    pool,
		cfg:     cfg,
		exec:    exec,
		kill:    kill,
		auditor: auditor,
		inst:    inst,
		logger:  slog.Default(),
		now:     time.Now,
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// Register mounts all /v1 and /ws routes on mux.
func (s *Server) Register(mux *http.ServeMux) {
	guard := func(h http.HandlerFunc) http.Handler {
		return s.cors(s.auth(h))
	}

	mux.Handle("GET /v1/accounts", guard(s.handleAccounts))
	mux.Handle("GET /v1/positions", guard(s.handlePositions))
	mux.Handle("GET /v1/orders", guard(s.handleOrders))
	mux.Handle("POST /v1/orders", guard(s.handlePlaceOrder))
	mux.Handle("GET /v1/trades", guard(s.handleTrades))
	mux.Handle("GET /v1/ledger", guard(s.handleLedger))
	mux.Handle("GET /v1/instruments/search", guard(s.handleInstrumentSearch))
	mux.Handle("GET /v1/rms", guard(s.handleGetRMS))
	mux.Handle("PUT /v1/rms", guard(s.handlePutRMS))
	mux.Handle("GET /v1/killswitch", guard(s.handleGetKillSwitch))
	mux.Handle("POST /v1/killswitch", guard(s.handlePostKillSwitch))
	mux.Handle("GET /v1/strategies", guard(s.handleStrategies))
	mux.Handle("PATCH /v1/strategies/{id}", guard(s.handlePatchStrategy))
	mux.Handle("GET /v1/broker-connections", guard(s.handleBrokerConnections))
	mux.Handle("POST /v1/broker-connections", guard(s.handleCreateBrokerConnection))
	mux.Handle("POST /v1/broker-connections/{id}/sync", guard(s.handleSyncBrokerConnection))
	mux.Handle("GET /ws/market", guard(s.handleMarketWS))

	// Catch-all so OPTIONS preflight and unknown /v1 paths still pass CORS.
	mux.Handle("/v1/", guard(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
	}))
}

// --- middleware ------------------------------------------------------------

func (s *Server) cors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := strings.TrimSpace(r.Header.Get("Origin"))
		if origin != "" && s.originAllowed(origin) {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Vary", "Origin")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, X-API-Token, X-Requested-With")
			w.Header().Set("Access-Control-Max-Age", "600")
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) originAllowed(origin string) bool {
	origin = strings.TrimRight(origin, "/")
	for _, allowed := range s.cfg.AllowedOrigins {
		if strings.EqualFold(strings.TrimRight(allowed, "/"), origin) {
			return true
		}
	}
	return false
}

func (s *Server) auth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.cfg.APIToken == "" {
			next.ServeHTTP(w, r)
			return
		}
		presented := ""
		if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
			presented = strings.TrimSpace(strings.TrimPrefix(h, "Bearer "))
		}
		if presented == "" {
			presented = strings.TrimSpace(r.Header.Get("X-API-Token"))
		}
		if presented == "" {
			presented = strings.TrimSpace(r.URL.Query().Get("token"))
		}
		if subtle.ConstantTimeCompare([]byte(presented), []byte(s.cfg.APIToken)) != 1 {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		next.ServeHTTP(w, r)
	})
}

// --- shared helpers ---------------------------------------------------------

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = jsonEncode(w, body)
}

func badRequest(w http.ResponseWriter, msg string) {
	writeJSON(w, http.StatusBadRequest, map[string]string{"error": msg})
}

func serverError(w http.ResponseWriter, s *Server, err error) {
	if s.logger != nil {
		s.logger.Error("api request failed", "error", err.Error())
	}
	writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
}

func parseUUIDParam(raw, name string) (uuid.UUID, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return uuid.Nil, fmt.Errorf("%s is required", name)
	}
	id, err := uuid.Parse(raw)
	if err != nil {
		return uuid.Nil, fmt.Errorf("%s must be a UUID", name)
	}
	return id, nil
}
