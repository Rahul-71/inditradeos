package reconcile

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"inditradeos/oms-go/internal/audit"
	"inditradeos/oms-go/internal/broker/dhan"
	"inditradeos/oms-go/internal/broker/kite"
	"inditradeos/oms-go/internal/broker/live"
)

// PostbackConfig holds broker postback ingress policy.
type PostbackConfig struct {
	AllowedIPs     []netip.Prefix
	TrustedProxies []netip.Prefix
	MaxBodyBytes   int64
}

// PostbackHandler serves /webhooks/broker/kite and /webhooks/broker/dhan.
type PostbackHandler struct {
	pool       *pgxpool.Pool
	loader     *live.Loader
	reconciler *Reconciler
	auditor    *audit.Writer
	cfg        PostbackConfig
	now        func() time.Time
	logger     *slog.Logger
}

type PostbackOption func(*PostbackHandler)

func WithPostbackClock(clock func() time.Time) PostbackOption {
	return func(h *PostbackHandler) {
		if clock != nil {
			h.now = clock
		}
	}
}

func WithPostbackLogger(logger *slog.Logger) PostbackOption {
	return func(h *PostbackHandler) {
		if logger != nil {
			h.logger = logger
		}
	}
}

func NewPostbackHandler(pool *pgxpool.Pool, loader *live.Loader, reconciler *Reconciler,
	auditor *audit.Writer, cfg PostbackConfig, opts ...PostbackOption) *PostbackHandler {
	if cfg.MaxBodyBytes <= 0 {
		cfg.MaxBodyBytes = 1 << 20
	}
	h := &PostbackHandler{
		pool: pool, loader: loader, reconciler: reconciler, auditor: auditor,
		cfg: cfg, now: time.Now, logger: slog.Default(),
	}
	for _, opt := range opts {
		opt(h)
	}
	return h
}

func (h *PostbackHandler) reject(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]any{"status": "rejected", "code": code, "reason": msg})
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// ServeKitePostback verifies the Kite checksum (account-bound api_secret from
// the vault) and then reconciles from the REST orderbook. The postback's own
// status/quantity fields are never trusted.
func (h *PostbackHandler) ServeKitePostback(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		h.reject(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "POST required")
		return
	}
	now := h.now().UTC()
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, h.cfg.MaxBodyBytes))
	if err != nil {
		h.reject(w, http.StatusRequestEntityTooLarge, "BODY_TOO_LARGE", "request body too large")
		return
	}
	pb, err := kite.ParsePostback(body)
	if err != nil {
		h.recordRejected(r.Context(), nil, nil, "", "INVALID_PAYLOAD", "kite postback payload invalid", now)
		h.reject(w, http.StatusBadRequest, "INVALID_PAYLOAD", "invalid Kite postback payload")
		return
	}
	type candidate struct {
		orderID   uuid.UUID
		accountID uuid.UUID
		userID    uuid.UUID
	}
	rows, err := h.pool.Query(r.Context(), `
		SELECT o.id::text, o.account_id::text, o.user_id::text
		FROM orders o
		JOIN trading_accounts ta ON ta.id = o.account_id
		WHERE ta.mode = 'LIVE' AND o.execution_broker = 'ZERODHA'
		  AND o.broker_order_id = $1
		ORDER BY o.created_at
	`, pb.OrderID)
	if err != nil {
		h.reject(w, http.StatusInternalServerError, "INTERNAL_ERROR", "order lookup failed")
		return
	}
	var candidates []candidate
	for rows.Next() {
		var idText, acctText, userText string
		if err := rows.Scan(&idText, &acctText, &userText); err != nil {
			rows.Close()
			h.reject(w, http.StatusInternalServerError, "INTERNAL_ERROR", "order scan failed")
			return
		}
		id, _ := uuid.Parse(idText)
		acct, _ := uuid.Parse(acctText)
		user, _ := uuid.Parse(userText)
		candidates = append(candidates, candidate{orderID: id, accountID: acct, userID: user})
	}
	rows.Close()
	if err := rows.Err(); err != nil || len(candidates) == 0 {
		h.recordRejected(r.Context(), nil, nil, pb.OrderID, "UNKNOWN_ORDER", "no live order matches postback order_id", now)
		h.reject(w, http.StatusNotFound, "UNKNOWN_ORDER", "unknown order")
		return
	}
	if h.loader == nil || h.loader.Vault == nil {
		h.reject(w, http.StatusInternalServerError, "AUTH_UNAVAILABLE", "credential vault unavailable")
		return
	}
	var matched *candidate
	for i := range candidates {
		c := candidates[i]
		acct, loadErr := h.loader.LoadAccount(r.Context(), h.pool, c.accountID, "ZERODHA")
		if loadErr != nil {
			continue
		}
		creds, credErr := h.loader.LoadCredentials(r.Context(), h.pool, acct)
		if credErr != nil {
			continue
		}
		if _, verifyErr := kite.VerifyPostback(body, creds.APISecret); verifyErr != nil {
			continue
		}
		matched = &c
		break
	}
	if matched == nil {
		uid, aid := candidates[0].userID, candidates[0].accountID
		h.recordRejected(r.Context(), &uid, &aid, pb.OrderID, "CHECKSUM_MISMATCH", "kite postback checksum verification failed", now)
		h.reject(w, http.StatusUnauthorized, "CHECKSUM_MISMATCH", "postback verification failed")
		return
	}
	if _, err := h.reconciler.ReconcileOrder(r.Context(), matched.accountID, matched.orderID); err != nil {
		if h.logger != nil {
			h.logger.Warn("kite postback reconciliation failed", "order_id", matched.orderID, "error", err.Error())
		}
		h.reject(w, http.StatusBadGateway, "RECONCILE_FAILED", "broker orderbook reconciliation failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "reconciled", "order_id": matched.orderID.String()})
}

// ServeDhanPostback accepts unsigned Dhan order updates only from the static
// allowlist and reconciles the matched live orders via the REST orderbook.
func (h *PostbackHandler) ServeDhanPostback(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		h.reject(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "POST required")
		return
	}
	now := h.now().UTC()
	if len(h.cfg.AllowedIPs) == 0 {
		h.recordRejected(r.Context(), nil, nil, "", "IP_ALLOWLIST_UNSET", "dhan postback IP allowlist is not configured", now)
		h.reject(w, http.StatusForbidden, "IP_NOT_ALLOWED", "postback IP allowlist is not configured")
		return
	}
	ip, ok := postbackClientIP(r, h.cfg.TrustedProxies)
	if !ok || !prefixContains(h.cfg.AllowedIPs, ip) {
		h.recordRejected(r.Context(), nil, nil, "", "IP_NOT_ALLOWED", "source IP not allowed", now)
		h.reject(w, http.StatusForbidden, "IP_NOT_ALLOWED", "source IP is not allowed")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, h.cfg.MaxBodyBytes))
	if err != nil {
		h.reject(w, http.StatusRequestEntityTooLarge, "BODY_TOO_LARGE", "request body too large")
		return
	}
	env, err := dhan.ParsePostback(body)
	if err != nil {
		h.recordRejected(r.Context(), nil, nil, "", "INVALID_PAYLOAD", "dhan postback payload invalid", now)
		h.reject(w, http.StatusBadRequest, "INVALID_PAYLOAD", "invalid Dhan postback payload")
		return
	}
	reconciled := 0
	for _, od := range env.Orders {
		orderID := string(od.OrderID)
		correlationID := strings.TrimSpace(od.CorrelationID)
		if orderID == "" && correlationID == "" {
			continue
		}
		rows, qErr := h.pool.Query(r.Context(), `
			SELECT o.id::text, o.account_id::text
			FROM orders o
			JOIN trading_accounts ta ON ta.id = o.account_id
			WHERE ta.mode = 'LIVE' AND o.execution_broker = 'DHAN'
			  AND (
			    ($1 <> '' AND o.broker_order_id = $1)
			    OR ($2 <> '' AND o.client_order_id = $2)
			  )
			ORDER BY o.created_at
		`, orderID, correlationID)
		if qErr != nil {
			continue
		}
		type ref struct{ id, acct uuid.UUID }
		var refs []ref
		for rows.Next() {
			var idText, acctText string
			if scanErr := rows.Scan(&idText, &acctText); scanErr == nil {
				id, _ := uuid.Parse(idText)
				acct, _ := uuid.Parse(acctText)
				refs = append(refs, ref{id: id, acct: acct})
			}
		}
		rows.Close()
		if len(refs) == 0 {
			h.recordRejected(r.Context(), nil, nil, orderID, "UNKNOWN_ORDER", "dhan postback does not match any live order", now)
			continue
		}
		for _, ref := range refs {
			if _, recErr := h.reconciler.ReconcileOrder(r.Context(), ref.acct, ref.id); recErr != nil {
				if h.logger != nil {
					h.logger.Warn("dhan postback reconciliation failed", "order_id", ref.id, "error", recErr.Error())
				}
				continue
			}
			reconciled++
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "reconciled", "reconciled": reconciled})
}

func (h *PostbackHandler) recordRejected(ctx context.Context, userID, accountID *uuid.UUID, brokerOrderID, code, msg string, now time.Time) {
	if h.auditor == nil || h.pool == nil {
		return
	}
	ev := audit.Event{
		CorrelationID: uuid.New(),
		UserID:        userID,
		AccountID:     accountID,
		EventType:     audit.EventPostbackRejected,
		ActorType:     audit.ActorBroker,
		Severity:      audit.SeverityWarning,
		Summary:       "postback rejected: " + code,
		OccurredAt:    now,
		Payload: map[string]any{
			"code": code, "reason": msg, "broker_order_id": brokerOrderID,
		},
	}
	if _, err := h.auditor.Record(ctx, h.pool, ev); err != nil && h.logger != nil {
		h.logger.Warn("audit write failed", "event", ev.EventType, "error", err.Error())
	}
}

func postbackClientIP(r *http.Request, trustedProxies []netip.Prefix) (netip.Addr, bool) {
	host := r.RemoteAddr
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	peer, err := netip.ParseAddr(strings.Trim(host, "[]"))
	if err != nil {
		return netip.Addr{}, false
	}
	peer = peer.Unmap()
	if !prefixContains(trustedProxies, peer) {
		return peer, true
	}
	xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For"))
	if xff == "" {
		return peer, true
	}
	parts := strings.Split(xff, ",")
	for i := len(parts) - 1; i >= 0; i-- {
		candidate := strings.TrimSpace(parts[i])
		if candidate == "" {
			continue
		}
		if h, _, err := net.SplitHostPort(candidate); err == nil {
			candidate = h
		}
		addr, err := netip.ParseAddr(candidate)
		if err != nil {
			return netip.Addr{}, false
		}
		addr = addr.Unmap()
		if i == 0 || !prefixContains(trustedProxies, addr) {
			return addr, true
		}
	}
	return peer, true
}

func prefixContains(prefixes []netip.Prefix, addr netip.Addr) bool {
	for _, p := range prefixes {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}
