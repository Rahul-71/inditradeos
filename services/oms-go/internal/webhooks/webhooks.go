// Package webhooks ingests dual-mode TradingView webhooks.
//
// Two authentication modes are supported on the same endpoint row:
//
//   - Native mode: the per-strategy high-entropy URL token (path segment or
//     JSON body "token" field) is verified by SHA-256 against
//     webhook_endpoints.url_token_hash, and the caller's IP must match the
//     static egress allowlist (OMS_WEBHOOK_ALLOWED_IPS). X-Forwarded-For is
//     only honoured when the directly connected peer is a trusted proxy.
//   - HMAC-SHA256 mode: the caller sends X-Webhook-Timestamp and
//     X-Webhook-Signature = hex(HMAC_SHA256(secret, timestamp + "." + rawBody)).
//     The per-endpoint secret is decrypted from the vault using AAD bound to
//     (endpoint, user, strategy, "hmac_secret"), the timestamp must fall
//     inside hmac_window_seconds, and comparison is constant-time.
//
// Both modes share the Redis idempotency lock plus the webhook_deliveries
// unique (webhook_id, idempotency_key) constraint so a retried webhook can
// never execute twice.
package webhooks

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"github.com/shopspring/decimal"

	"inditradeos/oms-go/internal/audit"
	"inditradeos/oms-go/internal/broker"
	"inditradeos/oms-go/internal/execution"
	"inditradeos/oms-go/internal/instruments"
	"inditradeos/oms-go/internal/vault"
)

const (
	HeaderTimestamp   = "X-Webhook-Timestamp"
	HeaderSignature   = "X-Webhook-Signature"
	HeaderIdempotency = "X-Idempotency-Key"

	defaultMaxBodyBytes = 1 << 20
)

// Executor is satisfied by *execution.Service.
type Executor interface {
	Place(ctx context.Context, req execution.PlaceRequest) (execution.PlaceResult, error)
}

// Config holds handler-level policy.
type Config struct {
	AllowedIPs     []netip.Prefix
	TrustedProxies []netip.Prefix
	IdempotencyTTL time.Duration
	MaxBodyBytes   int64
}

// Handler serves POST /webhooks/tradingview/{token}.
type Handler struct {
	pool        *pgxpool.Pool
	rdb         redis.Cmdable
	vault       *vault.Vault
	instruments *instruments.Store
	auditor     *audit.Writer
	executor    Executor
	cfg         Config
	now         func() time.Time
	logger      *slog.Logger
}

// Option customises Handler.
type Option func(*Handler)

func WithClock(clock func() time.Time) Option {
	return func(h *Handler) {
		if clock != nil {
			h.now = clock
		}
	}
}

func WithLogger(logger *slog.Logger) Option {
	return func(h *Handler) {
		if logger != nil {
			h.logger = logger
		}
	}
}

// WithRedis sets the idempotency store. When nil the DB unique constraint is
// the only duplicate guard.
func WithRedis(rdb redis.Cmdable) Option {
	return func(h *Handler) { h.rdb = rdb }
}

func NewHandler(pool *pgxpool.Pool, v *vault.Vault, instStore *instruments.Store,
	auditor *audit.Writer, executor Executor, cfg Config, opts ...Option) *Handler {
	if cfg.IdempotencyTTL <= 0 {
		cfg.IdempotencyTTL = 24 * time.Hour
	}
	if cfg.MaxBodyBytes <= 0 {
		cfg.MaxBodyBytes = defaultMaxBodyBytes
	}
	h := &Handler{
		pool:        pool,
		vault:       v,
		instruments: instStore,
		auditor:     auditor,
		executor:    executor,
		cfg:         cfg,
		now:         time.Now,
		logger:      slog.Default(),
	}
	for _, opt := range opts {
		opt(h)
	}
	return h
}

// Sign returns the lowercase hex HMAC-SHA256 over timestamp + "." + body.
func Sign(secret, timestamp string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(timestamp))
	mac.Write([]byte("."))
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

// VerifySignature checks timestamp freshness and the HMAC in constant time.
func VerifySignature(secret, timestamp, signature string, body []byte, window time.Duration, now time.Time) error {
	if strings.TrimSpace(timestamp) == "" {
		return errors.New("missing timestamp")
	}
	ts, err := strconv.ParseInt(strings.TrimSpace(timestamp), 10, 64)
	if err != nil {
		return errors.New("invalid timestamp")
	}
	if window <= 0 {
		window = 300 * time.Second
	}
	skew := now.Sub(time.Unix(ts, 0))
	if skew < 0 {
		skew = -skew
	}
	if skew > window {
		return errors.New("timestamp outside allowed window")
	}
	sig := strings.ToLower(strings.TrimSpace(signature))
	sig = strings.TrimPrefix(sig, "sha256=")
	expected := Sign(secret, strings.TrimSpace(timestamp), body)
	if subtle.ConstantTimeCompare([]byte(expected), []byte(sig)) != 1 {
		return errors.New("signature mismatch")
	}
	return nil
}

type endpointRow struct {
	id            uuid.UUID
	userID        uuid.UUID
	strategyID    uuid.UUID
	accountID     uuid.UUID
	secretCipher  []byte
	secretNonce   []byte
	secretVersion uint16
	windowSeconds int
	isActive      bool
	revoked       bool
	strategyState string
	accountActive bool
}

func (h *Handler) loadEndpoint(ctx context.Context, token string) (*endpointRow, error) {
	if token == "" {
		return nil, nil
	}
	sum := sha256.Sum256([]byte(token))
	var (
		ep                    endpointRow
		id, user, strat, acct string
		revoked               *time.Time
		keyVer                int16
	)
	err := h.pool.QueryRow(ctx, `
		SELECT e.id::text, e.user_id::text, e.strategy_id::text, e.account_id::text,
		       e.hmac_secret_ciphertext, e.hmac_secret_nonce, e.hmac_key_version,
		       e.hmac_window_seconds, e.is_active, e.revoked_at,
		       s.status::text, ta.is_active
		FROM webhook_endpoints e
		JOIN strategies s ON s.id = e.strategy_id
		JOIN trading_accounts ta ON ta.id = e.account_id
		WHERE e.url_token_hash = $1
	`, sum[:]).Scan(&id, &user, &strat, &acct,
		&ep.secretCipher, &ep.secretNonce, &keyVer,
		&ep.windowSeconds, &ep.isActive, &revoked,
		&ep.strategyState, &ep.accountActive)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("webhooks: load endpoint: %w", err)
	}
	ep.id, err = uuid.Parse(id)
	if err != nil {
		return nil, err
	}
	ep.userID, _ = uuid.Parse(user)
	ep.strategyID, _ = uuid.Parse(strat)
	ep.accountID, _ = uuid.Parse(acct)
	ep.secretVersion = uint16(keyVer)
	ep.revoked = revoked != nil
	return &ep, nil
}

func (h *Handler) decryptHMACSecret(ep *endpointRow) (string, error) {
	if h.vault == nil {
		return "", errors.New("vault not configured")
	}
	aad, err := vault.WebhookSecretAAD(ep.id, ep.userID, ep.strategyID, "hmac_secret")
	if err != nil {
		return "", err
	}
	plain, err := h.vault.Decrypt(vault.Envelope{
		Ciphertext: ep.secretCipher,
		Nonce:      ep.secretNonce,
		KeyVersion: ep.secretVersion,
	}, aad)
	if err != nil {
		return "", errors.New("secret decryption failed")
	}
	return string(plain), nil
}

// ClientIP resolves the effective client address. X-Forwarded-For is only
// consulted when the direct peer is listed in trustedProxies; the rightmost
// non-trusted hop wins so spoofed left-hand entries are ignored.
func ClientIP(r *http.Request, trustedProxies []netip.Prefix) (netip.Addr, bool) {
	host := r.RemoteAddr
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	peer, err := netip.ParseAddr(strings.Trim(host, "[]"))
	if err != nil {
		return netip.Addr{}, false
	}
	peer = peer.Unmap()
	if !addrInPrefixes(peer, trustedProxies) {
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
		if i == 0 || !addrInPrefixes(addr, trustedProxies) {
			return addr, true
		}
	}
	return peer, true
}

func addrInPrefixes(addr netip.Addr, prefixes []netip.Prefix) bool {
	for _, p := range prefixes {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

type webhookResponse struct {
	Status        string `json:"status"`
	DeliveryID    string `json:"delivery_id,omitempty"`
	SignalID      string `json:"signal_id,omitempty"`
	CorrelationID string `json:"correlation_id,omitempty"`
	OrderCount    int    `json:"orders,omitempty"`
	RejectReason  string `json:"reject_reason,omitempty"`
	Code          string `json:"code,omitempty"`
}

func (h *Handler) writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func (h *Handler) reject(w http.ResponseWriter, status int, code, msg string) {
	h.writeJSON(w, status, webhookResponse{Status: "rejected", Code: code, RejectReason: msg})
}

// ServeHTTP handles POST /webhooks/tradingview/{token}. When mounted without a
// path token (POST /webhooks/tradingview), native mode reads the JSON token.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		h.reject(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "POST required")
		return
	}
	now := h.now().UTC()
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, h.cfg.MaxBodyBytes))
	if err != nil {
		h.reject(w, http.StatusRequestEntityTooLarge, "BODY_TOO_LARGE", "request body too large")
		return
	}
	bodyHash := sha256.Sum256(body)

	payload, parseErr := decodeObject(body)
	pathToken := strings.TrimSpace(r.PathValue("token"))
	token := pathToken
	if token == "" && parseErr == nil {
		if v, ok := payload["token"].(string); ok {
			token = strings.TrimSpace(v)
		}
	}
	idemKey := strings.TrimSpace(r.Header.Get(HeaderIdempotency))
	if idemKey == "" && parseErr == nil {
		if v, ok := payload["idempotency_key"].(string); ok {
			idemKey = strings.TrimSpace(v)
		}
	}
	if idemKey == "" {
		idemKey = hex.EncodeToString(bodyHash[:])
	}
	if len(idemKey) > 200 {
		h.reject(w, http.StatusBadRequest, "IDEMPOTENCY_KEY_INVALID", "idempotency key too long")
		return
	}

	ep, err := h.loadEndpoint(r.Context(), token)
	if err != nil {
		h.logger.Error("webhook endpoint lookup failed", "error", err.Error())
		h.reject(w, http.StatusInternalServerError, "INTERNAL_ERROR", "endpoint lookup failed")
		return
	}
	if ep == nil {
		// Unknown token: do not leak whether the endpoint exists.
		h.auditRejected(r.Context(), bodyHash[:], idemKey, clientIPString(r, h.cfg.TrustedProxies), "INVALID_TOKEN", now)
		h.reject(w, http.StatusUnauthorized, "INVALID_TOKEN", "invalid webhook token")
		return
	}

	// --- Authentication: HMAC when signature header present, else native ---
	signature := strings.TrimSpace(r.Header.Get(HeaderSignature))
	timestamp := strings.TrimSpace(r.Header.Get(HeaderTimestamp))
	verified := false
	if signature != "" || timestamp != "" {
		secret, decErr := h.decryptHMACSecret(ep)
		if decErr != nil {
			h.recordRejectedDelivery(r.Context(), ep, idemKey, bodyHash[:], clientIPString(r, h.cfg.TrustedProxies), "AUTH_CONFIG_ERROR", http.StatusInternalServerError, now)
			h.reject(w, http.StatusInternalServerError, "AUTH_CONFIG_ERROR", "webhook authentication unavailable")
			return
		}
		window := time.Duration(ep.windowSeconds) * time.Second
		if verifyErr := VerifySignature(secret, timestamp, signature, body, window, now); verifyErr != nil {
			h.recordRejectedDelivery(r.Context(), ep, idemKey, bodyHash[:], clientIPString(r, h.cfg.TrustedProxies), "INVALID_SIGNATURE", http.StatusUnauthorized, now)
			h.reject(w, http.StatusUnauthorized, "INVALID_SIGNATURE", "invalid webhook signature")
			return
		}
		verified = true
	} else {
		if len(h.cfg.AllowedIPs) == 0 {
			h.recordRejectedDelivery(r.Context(), ep, idemKey, bodyHash[:], clientIPString(r, h.cfg.TrustedProxies), "NATIVE_IP_ALLOWLIST_UNSET", http.StatusForbidden, now)
			h.reject(w, http.StatusForbidden, "IP_NOT_ALLOWED", "native webhook IP allowlist is not configured")
			return
		}
		clientIP, ok := ClientIP(r, h.cfg.TrustedProxies)
		if !ok || !addrInPrefixes(clientIP, h.cfg.AllowedIPs) {
			h.recordRejectedDelivery(r.Context(), ep, idemKey, bodyHash[:], clientIPString(r, h.cfg.TrustedProxies), "IP_NOT_ALLOWED", http.StatusForbidden, now)
			h.reject(w, http.StatusForbidden, "IP_NOT_ALLOWED", "source IP is not allowed")
			return
		}
		verified = true
	}
	if !ep.isActive || ep.revoked {
		h.recordRejectedDelivery(r.Context(), ep, idemKey, bodyHash[:], clientIPString(r, h.cfg.TrustedProxies), "ENDPOINT_INACTIVE", http.StatusForbidden, now)
		h.reject(w, http.StatusForbidden, "ENDPOINT_INACTIVE", "webhook endpoint is inactive")
		return
	}
	if !ep.accountActive {
		h.recordRejectedDelivery(r.Context(), ep, idemKey, bodyHash[:], clientIPString(r, h.cfg.TrustedProxies), "ACCOUNT_INACTIVE", http.StatusForbidden, now)
		h.reject(w, http.StatusForbidden, "ACCOUNT_INACTIVE", "trading account is inactive")
		return
	}
	if ep.strategyState != "ACTIVE" {
		h.recordRejectedDelivery(r.Context(), ep, idemKey, bodyHash[:], clientIPString(r, h.cfg.TrustedProxies), "STRATEGY_NOT_ACTIVE", http.StatusConflict, now)
		h.reject(w, http.StatusConflict, "STRATEGY_NOT_ACTIVE", "strategy is not active")
		return
	}
	if !verified || parseErr != nil {
		h.recordRejectedDelivery(r.Context(), ep, idemKey, bodyHash[:], clientIPString(r, h.cfg.TrustedProxies), "INVALID_PAYLOAD", http.StatusBadRequest, now)
		h.reject(w, http.StatusBadRequest, "INVALID_PAYLOAD", "payload must be a JSON object")
		return
	}
	sanitizedObj := map[string]any{}
	if s, ok := audit.Sanitize(payload).(map[string]any); ok {
		sanitizedObj = s
	}
	sanitizedPayload, err := json.Marshal(sanitizedObj)
	if err != nil {
		h.reject(w, http.StatusBadRequest, "INVALID_PAYLOAD", "payload encoding failed")
		return
	}

	// --- Redis idempotency lock ---
	idemRedisKey := "oms:webhook:idem:" + ep.id.String() + ":" + hex.EncodeToString(sha256Bytes(idemKey))
	if h.rdb != nil {
		ok, redisErr := h.rdb.SetNX(r.Context(), idemRedisKey, "1", h.cfg.IdempotencyTTL).Result()
		if redisErr != nil {
			h.logger.Error("webhook idempotency store failed", "error", redisErr.Error())
			h.reject(w, http.StatusServiceUnavailable, "IDEMPOTENCY_UNAVAILABLE", "idempotency store unavailable")
			return
		}
		if !ok {
			deliveryID, _ := h.recordDuplicateDelivery(r.Context(), ep, idemKey, bodyHash[:], sanitizedPayload, r, now)
			h.recordWebhookAudit(r.Context(), ep, nil, &deliveryID, nil, audit.EventWebhookDuplicate, audit.SeverityInfo,
				"duplicate webhook suppressed", now, map[string]any{"idempotency_key": idemKey})
			h.writeJSON(w, http.StatusOK, webhookResponse{Status: "duplicate", DeliveryID: deliveryID.String()})
			return
		}
	}

	sourceIP := clientIPString(r, h.cfg.TrustedProxies)
	deliveryID := uuid.New()
	var deliveredID string
	err = h.pool.QueryRow(r.Context(), `
		INSERT INTO webhook_deliveries (
			id, webhook_id, idempotency_key, body_sha256, signature_verified,
			status, source_ip, payload, received_at
		) VALUES (
			$1::uuid, $2::uuid, $3, $4, TRUE, 'PROCESSING', $5::inet, $6::jsonb, $7
		)
		ON CONFLICT (webhook_id, idempotency_key) DO NOTHING
		RETURNING id::text
	`, deliveryID.String(), ep.id.String(), idemKey, bodyHash[:], nullableIP(sourceIP), string(sanitizedPayload), now).Scan(&deliveredID)
	if errors.Is(err, pgx.ErrNoRows) {
		// Lost a race with an identical delivery: report duplicate.
		existing := deliveryID
		if qErr := h.pool.QueryRow(r.Context(), `
			SELECT id::text FROM webhook_deliveries WHERE webhook_id = $1::uuid AND idempotency_key = $2
		`, ep.id.String(), idemKey).Scan(&deliveredID); qErr == nil {
			existing, _ = uuid.Parse(deliveredID)
		}
		h.recordWebhookAudit(r.Context(), ep, nil, &existing, nil, audit.EventWebhookDuplicate, audit.SeverityInfo,
			"duplicate webhook suppressed", now, map[string]any{"idempotency_key": idemKey})
		h.writeJSON(w, http.StatusOK, webhookResponse{Status: "duplicate", DeliveryID: existing.String()})
		return
	}
	if err != nil {
		h.logger.Error("webhook delivery insert failed", "error", err.Error())
		h.reject(w, http.StatusInternalServerError, "INTERNAL_ERROR", "could not record delivery")
		return
	}
	_, _ = h.pool.Exec(r.Context(), `
		UPDATE webhook_endpoints
		SET last_used_at = $2, last_source_ip = $3::inet
		WHERE id = $1::uuid
	`, ep.id.String(), now, nullableIP(sourceIP))

	h.handleVerified(r.Context(), w, r, ep, deliveryID, idemKey, payload, sanitizedPayload, sourceIP, now)
}

func sha256Bytes(s string) []byte {
	sum := sha256.Sum256([]byte(s))
	return sum[:]
}

func decodeObject(body []byte) (map[string]any, error) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return nil, errors.New("empty body")
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var obj map[string]any
	if err := dec.Decode(&obj); err != nil {
		return nil, err
	}
	if obj == nil {
		return nil, errors.New("body is not a JSON object")
	}
	// Reject trailing garbage.
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, errors.New("unexpected trailing data")
	}
	return obj, nil
}

func clientIPString(r *http.Request, trusted []netip.Prefix) string {
	if ip, ok := ClientIP(r, trusted); ok {
		return ip.String()
	}
	return ""
}

func nullableIP(s string) any {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	return s
}

func (h *Handler) recordRejectedDelivery(ctx context.Context, ep *endpointRow, idemKey string, bodyHash []byte, sourceIP, code string, status int, now time.Time) {
	key := idemKey
	if key == "" {
		key = hex.EncodeToString(bodyHash)
	}
	if len(key) > 200 {
		key = hex.EncodeToString(sha256Bytes(key))
	}
	var deliveryID string
	err := h.pool.QueryRow(ctx, `
		INSERT INTO webhook_deliveries (
			webhook_id, idempotency_key, body_sha256, signature_verified,
			status, http_status, source_ip, error_code, error_message,
			received_at, completed_at
		) VALUES (
			$1::uuid, $2, $3, FALSE, 'REJECTED', $4, $5::inet, $6, $7, $8, $8
		)
		ON CONFLICT (webhook_id, idempotency_key) DO NOTHING
		RETURNING id::text
	`, ep.id.String(), key, bodyHash, status, nullableIP(sourceIP), code, code, now).Scan(&deliveryID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		h.logger.Warn("failed to record rejected webhook delivery", "error", err.Error())
	}
	delID, _ := uuid.Parse(deliveryID)
	h.recordWebhookAudit(ctx, ep, nil, nilIfNilUUID(&delID), nil, audit.EventWebhookRejected, audit.SeverityWarning,
		"webhook rejected: "+code, now, map[string]any{
			"code": code, "http_status": status, "source_ip": sourceIP,
		})
}

func (h *Handler) auditRejected(ctx context.Context, bodyHash []byte, idemKey, sourceIP, code string, now time.Time) {
	ev := audit.Event{
		EventType:  audit.EventWebhookRejected,
		ActorType:  audit.ActorWebhook,
		Severity:   audit.SeverityWarning,
		Summary:    "webhook rejected: " + code,
		OccurredAt: now,
		Payload: map[string]any{
			"code": code, "source_ip": sourceIP,
			"body_sha256": hex.EncodeToString(bodyHash),
		},
	}
	if h.auditor != nil && h.pool != nil {
		if _, err := h.auditor.Record(ctx, h.pool, ev); err != nil && h.logger != nil {
			h.logger.Warn("audit write failed", "event", ev.EventType, "error", err.Error())
		}
	}
}

func (h *Handler) recordDuplicateDelivery(ctx context.Context, ep *endpointRow, idemKey string, bodyHash, sanitizedPayload []byte, r *http.Request, now time.Time) (uuid.UUID, error) {
	var idText string
	deliveryID := uuid.New()
	sourceIP := clientIPString(r, h.cfg.TrustedProxies)
	err := h.pool.QueryRow(ctx, `
		INSERT INTO webhook_deliveries (
			id, webhook_id, idempotency_key, body_sha256, signature_verified,
			status, http_status, source_ip, payload, received_at, completed_at
		) VALUES (
			$1::uuid, $2::uuid, $3, $4, TRUE, 'DUPLICATE', 200, $5::inet, $6::jsonb, $7, $7
		)
		ON CONFLICT (webhook_id, idempotency_key) DO NOTHING
		RETURNING id::text
	`, deliveryID.String(), ep.id.String(), idemKey, bodyHash, nullableIP(sourceIP), string(sanitizedPayload), now).Scan(&idText)
	if errors.Is(err, pgx.ErrNoRows) {
		if qErr := h.pool.QueryRow(ctx, `
			SELECT id::text FROM webhook_deliveries WHERE webhook_id = $1::uuid AND idempotency_key = $2
		`, ep.id.String(), idemKey).Scan(&idText); qErr != nil {
			return uuid.Nil, qErr
		}
		return uuid.Parse(idText)
	}
	if err != nil {
		return uuid.Nil, err
	}
	return uuid.Parse(idText)
}

func (h *Handler) recordWebhookAudit(ctx context.Context, ep *endpointRow, signalID *uuid.UUID, deliveryID *uuid.UUID,
	orderID *uuid.UUID, eventType string, severity audit.Severity, summary string, now time.Time, payload map[string]any) {
	if h.auditor == nil {
		return
	}
	ev := audit.Event{
		CorrelationID:   uuid.New(),
		EventType:       eventType,
		ActorType:       audit.ActorWebhook,
		Severity:        severity,
		Summary:         summary,
		Payload:         payload,
		SignalID:        signalID,
		WebhookDelivery: deliveryID,
		OrderID:         orderID,
		OccurredAt:      now,
	}
	if ep != nil {
		uid, aid, sid := ep.userID, ep.accountID, ep.strategyID
		ev.UserID, ev.AccountID, ev.StrategyID = &uid, &aid, &sid
	}
	if _, err := h.auditor.Record(ctx, h.pool, ev); err != nil && h.logger != nil {
		h.logger.Warn("audit write failed", "event", eventType, "error", err.Error())
	}
}

func nilIfNilUUID(id *uuid.UUID) *uuid.UUID {
	if id == nil || *id == uuid.Nil {
		return nil
	}
	return id
}

func (h *Handler) finishDelivery(ctx context.Context, w http.ResponseWriter, deliveryID uuid.UUID, status, code, msg string, httpStatus int, now time.Time, body webhookResponse) {
	var errCode, errMsg any
	if code != "" {
		errCode = code
		errMsg = msg
	}
	_, err := h.pool.Exec(ctx, `
		UPDATE webhook_deliveries
		SET status = $2::webhook_delivery_status, http_status = $3,
		    error_code = $4, error_message = $5, completed_at = $6
		WHERE id = $1::uuid
	`, deliveryID.String(), status, httpStatus, errCode, errMsg, now)
	if err != nil && h.logger != nil {
		h.logger.Warn("failed to finalise webhook delivery", "error", err.Error())
	}
	h.writeJSON(w, httpStatus, body)
}

func (h *Handler) handleVerified(ctx context.Context, w http.ResponseWriter, r *http.Request, ep *endpointRow,
	deliveryID uuid.UUID, idemKey string, payload map[string]any, sanitizedPayload []byte, sourceIP string, now time.Time) {

	fail := func(code, msg, errCode string, httpStatus int, severity audit.Severity) {
		delID := deliveryID
		h.recordWebhookAudit(ctx, ep, nil, &delID, nil, audit.EventWebhookRejected, severity,
			"webhook rejected: "+errCode, now, map[string]any{"code": errCode, "reason": msg, "source_ip": sourceIP})
		h.finishDelivery(ctx, w, deliveryID, "REJECTED", errCode, msg, httpStatus, now,
			webhookResponse{Status: "rejected", DeliveryID: deliveryID.String(), Code: errCode, RejectReason: msg})
	}

	parsed, err := h.parseSignal(ctx, ep, payload, now)
	if err != nil {
		msg := err.Error()
		if len(msg) > 300 {
			msg = msg[:300]
		}
		fail("SIGNAL_INVALID", msg, "INVALID_SIGNAL", http.StatusBadRequest, audit.SeverityWarning)
		return
	}
	correlation := uuid.New()
	signalID := uuid.New()

	if _, err := h.pool.Exec(ctx, `
		INSERT INTO signals (
			id, user_id, account_id, strategy_id, webhook_delivery_id,
			instrument_id, symbol, action, quantity, order_type, product_type,
			price, trigger_price, payload, status, correlation_id, received_at, created_at
		) VALUES (
			$1::uuid, $2::uuid, $3::uuid, $4::uuid, $5::uuid,
			$6, $7, $8::signal_action, $9, $10::order_type, $11::product_type,
			$12::numeric, $13::numeric, $14::jsonb, 'VALIDATED', $15::uuid, $16, $16
		)
	`, signalID.String(), ep.userID.String(), ep.accountID.String(), ep.strategyID.String(),
		deliveryID.String(), parsed.instrument.ID, parsed.symbol, string(parsed.action),
		parsed.quantity, string(parsed.orderType), string(parsed.productType),
		nullableDecimal(parsed.price), nullableDecimal(parsed.triggerPrice),
		string(sanitizedPayload), correlation.String(), now); err != nil {
		h.logger.Error("signal insert failed", "error", err.Error())
		fail("SIGNAL_INVALID", "could not persist signal", "PERSISTENCE_ERROR", http.StatusInternalServerError, audit.SeverityError)
		return
	}

	h.recordWebhookAudit(ctx, ep, &signalID, &deliveryID, nil, audit.EventSignalReceived, audit.SeverityInfo,
		"TradingView signal received: "+string(parsed.action)+" "+parsed.symbol, now, map[string]any{
			"correlation_id": correlation.String(),
			"action":         string(parsed.action),
			"symbol":         parsed.symbol,
			"instrument_id":  parsed.instrument.ID,
			"quantity":       parsed.quantity,
			"order_type":     string(parsed.orderType),
			"product_type":   string(parsed.productType),
			"price":          parsed.price,
			"trigger_price":  parsed.triggerPrice,
			"idempotency":    true,
		})

	res, placeErr := h.executor.Place(ctx, execution.PlaceRequest{
		UserID:          ep.userID,
		AccountID:       ep.accountID,
		InstrumentID:    parsed.instrument.ID,
		ClientOrderID:   parsed.clientOrderID,
		Side:            parsed.side,
		OrderType:       parsed.orderType,
		ProductType:     parsed.productType,
		Validity:        broker.ValidityDAY,
		Quantity:        parsed.quantity,
		Price:           parsed.price,
		TriggerPrice:    parsed.triggerPrice,
		ProtectionPrice: parsed.protectionPrice,
		StrategyID:      &ep.strategyID,
		SignalID:        &signalID,
		Source:          broker.SourceWebhook,
		LTP:             parsed.ltp,
		CorrelationID:   correlation,
		Now:             now,
	})
	if placeErr != nil {
		msg := placeErr.Error()
		if len(msg) > 400 {
			msg = msg[:400]
		}
		_, _ = h.pool.Exec(ctx, `
			UPDATE signals SET status = 'REJECTED', reject_reason = $2, processed_at = $3
			WHERE id = $1::uuid
		`, signalID.String(), msg, now)
		h.recordWebhookAudit(ctx, ep, &signalID, &deliveryID, nil, audit.EventWebhookRejected, audit.SeverityError,
			"signal execution failed: "+msg, now, map[string]any{"code": "EXECUTION_FAILED", "reason": msg, "correlation_id": correlation.String()})
		h.finishDelivery(ctx, w, deliveryID, "FAILED", "EXECUTION_FAILED", msg, http.StatusUnprocessableEntity, now,
			webhookResponse{Status: "failed", DeliveryID: deliveryID.String(), SignalID: signalID.String(), CorrelationID: correlation.String(), Code: "EXECUTION_FAILED", RejectReason: msg})
		return
	}
	if res.Rejected {
		reason := res.RejectReason
		_, _ = h.pool.Exec(ctx, `
			UPDATE signals SET status = 'RISK_REJECTED', reject_reason = $2, processed_at = $3
			WHERE id = $1::uuid
		`, signalID.String(), reason, now)
		h.recordWebhookAudit(ctx, ep, &signalID, &deliveryID, nil, audit.EventWebhookAccepted, audit.SeverityWarning,
			"signal accepted but rejected by RMS: "+reason, now, map[string]any{
				"status": "RISK_REJECTED", "reason": reason, "correlation_id": correlation.String(),
			})
		h.finishDelivery(ctx, w, deliveryID, "ACCEPTED", "RISK_REJECTED", reason, http.StatusAccepted, now,
			webhookResponse{Status: "risk_rejected", DeliveryID: deliveryID.String(), SignalID: signalID.String(), CorrelationID: correlation.String(), Code: "RISK_REJECTED", RejectReason: reason})
		return
	}
	_, _ = h.pool.Exec(ctx, `
		UPDATE signals SET status = 'ORDER_CREATED', processed_at = $2 WHERE id = $1::uuid
	`, signalID.String(), now)
	h.recordWebhookAudit(ctx, ep, &signalID, &deliveryID, nil, audit.EventWebhookAccepted, audit.SeverityInfo,
		"webhook accepted and order dispatched", now, map[string]any{
			"status": "ACCEPTED", "orders": len(res.Orders), "correlation_id": correlation.String(),
		})
	h.finishDelivery(ctx, w, deliveryID, "ACCEPTED", "", "", http.StatusOK, now,
		webhookResponse{Status: "accepted", DeliveryID: deliveryID.String(), SignalID: signalID.String(), CorrelationID: correlation.String(), OrderCount: len(res.Orders)})
}

type parsedSignal struct {
	instrument      instruments.Instrument
	symbol          string
	action          signalAction
	side            broker.Side
	quantity        int64
	orderType       broker.OrderType
	productType     broker.ProductType
	price           *decimal.Decimal
	triggerPrice    *decimal.Decimal
	protectionPrice *decimal.Decimal
	ltp             decimal.Decimal
	clientOrderID   string
}

type signalAction string

const (
	actionBuy   signalAction = "BUY"
	actionSell  signalAction = "SELL"
	actionClose signalAction = "CLOSE"
)

func (h *Handler) parseSignal(ctx context.Context, ep *endpointRow, payload map[string]any, now time.Time) (parsedSignal, error) {
	var out parsedSignal
	rawSymbol, _ := payload["symbol"].(string)
	rawSymbol = strings.TrimSpace(rawSymbol)
	if rawSymbol == "" {
		return out, errors.New("symbol is required")
	}
	out.symbol = rawSymbol

	actionStr := strings.ToUpper(strings.TrimSpace(stringField(payload, "action")))
	switch actionStr {
	case "BUY":
		out.action, out.side = actionBuy, broker.SideBuy
	case "SELL":
		out.action, out.side = actionSell, broker.SideSell
	case "CLOSE":
		out.action = actionClose
	default:
		return out, fmt.Errorf("invalid action %q", actionStr)
	}

	orderTypeStr := strings.ToUpper(strings.TrimSpace(stringField(payload, "order_type")))
	if orderTypeStr == "" {
		orderTypeStr = "MARKET"
	}
	out.orderType = broker.OrderType(orderTypeStr)
	switch out.orderType {
	case broker.OrderTypeMarket, broker.OrderTypeLimit, broker.OrderTypeSL, broker.OrderTypeSLM:
	default:
		return out, fmt.Errorf("invalid order_type %q", orderTypeStr)
	}
	productStr := strings.ToUpper(strings.TrimSpace(stringField(payload, "product_type")))
	if productStr == "" {
		productStr = "MIS"
	}
	out.productType = broker.ProductType(productStr)
	switch out.productType {
	case broker.ProductMIS, broker.ProductNRML, broker.ProductCNC:
	default:
		return out, fmt.Errorf("invalid product_type %q", productStr)
	}

	if v, ok, err := optQuantity(payload, "quantity"); err != nil {
		return out, err
	} else if ok {
		out.quantity = v
	}
	var err error
	if out.price, err = optDecimal(payload, "price"); err != nil {
		return out, err
	}
	if out.triggerPrice, err = optDecimal(payload, "trigger_price"); err != nil {
		return out, err
	}
	if out.protectionPrice, err = optDecimal(payload, "protection_price"); err != nil {
		return out, err
	}

	// --- Instrument resolution (including dynamic strike like NIFTY ATM CE) ---
	inst, err := h.resolveInstrument(ctx, payload, rawSymbol, now)
	if err != nil {
		return out, err
	}
	out.instrument = inst

	// --- CLOSE derives side/quantity from the open position ---
	if out.action == actionClose {
		var netQty int64
		tradeDate := now.In(istZone).Format("2006-01-02")
		err := h.pool.QueryRow(ctx, `
			SELECT net_quantity FROM positions
			WHERE account_id = $1::uuid AND instrument_id = $2
			  AND product_type = $3::product_type AND trade_date = $4::date
		`, ep.accountID.String(), inst.ID, string(out.productType), tradeDate).Scan(&netQty)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && netQty == 0) {
			return out, errors.New("no open position to close")
		}
		if err != nil {
			return out, fmt.Errorf("load position for close: %w", err)
		}
		if netQty > 0 {
			out.side = broker.SideSell
		} else {
			out.side = broker.SideBuy
			netQty = -netQty
		}
		if out.quantity == 0 {
			out.quantity = netQty
		} else if out.quantity > netQty {
			return out, fmt.Errorf("close quantity %d exceeds open position %d", out.quantity, netQty)
		}
	}
	if out.quantity <= 0 {
		return out, errors.New("quantity must be a positive integer")
	}

	// --- LTP for RMS valuation ---
	if ltp, err := optDecimal(payload, "ltp"); err != nil {
		return out, err
	} else if ltp != nil {
		out.ltp = *ltp
	}
	if !out.ltp.IsPositive() {
		if spot, err := optDecimal(payload, "spot_price"); err == nil && spot != nil && isOption(inst.InstrumentType) {
			out.ltp = *spot
		}
	}
	if !out.ltp.IsPositive() {
		if closePrice, ok, err := h.latestClose(ctx, inst.ID); err == nil && ok {
			out.ltp = closePrice
		}
	}
	if !out.ltp.IsPositive() && out.price != nil {
		out.ltp = *out.price
	}
	if !out.ltp.IsPositive() {
		if v, _ := optDecimal(payload, "price"); v != nil {
			out.ltp = *v
		}
	}

	out.clientOrderID = strings.TrimSpace(stringField(payload, "client_order_id"))
	if out.clientOrderID == "" {
		out.clientOrderID = "WH-" + uuid.NewString()
	}
	return out, nil
}

func isOption(t instruments.InstrumentType) bool {
	return t == instruments.TypeCE || t == instruments.TypePE
}

func (h *Handler) resolveInstrument(ctx context.Context, payload map[string]any, rawSymbol string, now time.Time) (instruments.Instrument, error) {
	if h.instruments == nil {
		return instruments.Instrument{}, errors.New("instrument store unavailable")
	}
	upper := strings.ToUpper(rawSymbol)
	fields := strings.Fields(upper)
	// Dynamic strike: "<UNDERLYING> ATM CE" / "<UNDERLYING> ATM PE", with an
	// optional EXCHANGE: prefix or expiry token before ATM.
	if len(fields) >= 3 && fields[1] == "ATM" && (fields[2] == "CE" || fields[2] == "PE") {
		underlying := fields[0]
		if idx := strings.Index(underlying, ":"); idx >= 0 {
			underlying = underlying[idx+1:]
		}
		optionType := instruments.OptionType(fields[2])
		spot, err := optDecimal(payload, "spot_price")
		if err != nil {
			return instruments.Instrument{}, fmt.Errorf("spot_price: %w", err)
		}
		if spot == nil || !spot.IsPositive() {
			resolved, ok, err := h.latestUnderlyingClose(ctx, underlying)
			if err != nil {
				return instruments.Instrument{}, err
			}
			if !ok {
				return instruments.Instrument{}, fmt.Errorf("spot_price required for dynamic resolution of %s", rawSymbol)
			}
			spot = &resolved
		}
		query := instruments.OptionQuery{
			Underlying: underlying,
			OptionType: optionType,
			SpotPrice:  *spot,
			AsOf:       now,
		}
		if exchStr := strings.ToUpper(strings.TrimSpace(stringField(payload, "exchange"))); exchStr != "" {
			exch := instruments.Exchange(exchStr)
			query.Exchange = &exch
		}
		if expiryStr := strings.TrimSpace(stringField(payload, "expiry")); expiryStr != "" {
			parsed, err := time.ParseInLocation(instruments.DateLayout, expiryStr, istZone)
			if err != nil {
				return instruments.Instrument{}, fmt.Errorf("invalid expiry %q", expiryStr)
			}
			query.Expiry = &parsed
		}
		inst, err := h.instruments.ResolveOption(ctx, query)
		if err != nil {
			return instruments.Instrument{}, fmt.Errorf("resolve %s: %w", rawSymbol, err)
		}
		return inst, nil
	}

	// Explicit EXCHANGE:SYMBOL or exchange field.
	explicitExchange := strings.ToUpper(strings.TrimSpace(stringField(payload, "exchange")))
	symbol := rawSymbol
	if idx := strings.Index(symbol, ":"); idx > 0 {
		prefix := strings.ToUpper(strings.TrimSpace(symbol[:idx]))
		switch instruments.Exchange(prefix) {
		case instruments.ExchangeNSE, instruments.ExchangeBSE, instruments.ExchangeNFO, instruments.ExchangeMCX:
			explicitExchange = prefix
			symbol = strings.TrimSpace(symbol[idx+1:])
		}
	}
	if explicitExchange != "" {
		inst, err := h.instruments.GetByExchangeSymbol(ctx, instruments.Exchange(explicitExchange), symbol)
		if err != nil {
			return instruments.Instrument{}, fmt.Errorf("resolve %s: %w", rawSymbol, err)
		}
		return inst, nil
	}
	var lastErr error
	for _, ex := range []instruments.Exchange{instruments.ExchangeNSE, instruments.ExchangeBSE, instruments.ExchangeNFO, instruments.ExchangeMCX} {
		inst, err := h.instruments.GetByExchangeSymbol(ctx, ex, symbol)
		if err == nil {
			return inst, nil
		}
		lastErr = err
	}
	return instruments.Instrument{}, fmt.Errorf("resolve %s: %w", rawSymbol, lastErr)
}

func (h *Handler) latestClose(ctx context.Context, instrumentID int64) (decimal.Decimal, bool, error) {
	var closeText string
	err := h.pool.QueryRow(ctx, `
		SELECT close::text FROM candles
		WHERE instrument_id = $1
		ORDER BY bucket_start DESC
		LIMIT 1
	`, instrumentID).Scan(&closeText)
	if errors.Is(err, pgx.ErrNoRows) {
		return decimal.Zero, false, nil
	}
	if err != nil {
		return decimal.Zero, false, fmt.Errorf("latest candle close: %w", err)
	}
	d, err := decimal.NewFromString(closeText)
	if err != nil {
		return decimal.Zero, false, err
	}
	return d, true, nil
}

func (h *Handler) latestUnderlyingClose(ctx context.Context, underlying string) (decimal.Decimal, bool, error) {
	var closeText string
	err := h.pool.QueryRow(ctx, `
		SELECT c.close::text
		FROM candles c
		JOIN instruments i ON i.id = c.instrument_id
		WHERE i.instrument_type = 'IDX' AND upper(i.tradingsymbol) = upper($1)
		ORDER BY c.bucket_start DESC
		LIMIT 1
	`, underlying).Scan(&closeText)
	if errors.Is(err, pgx.ErrNoRows) {
		return decimal.Zero, false, nil
	}
	if err != nil {
		return decimal.Zero, false, fmt.Errorf("latest underlying close: %w", err)
	}
	d, err := decimal.NewFromString(closeText)
	if err != nil {
		return decimal.Zero, false, err
	}
	return d, true, nil
}

func stringField(payload map[string]any, key string) string {
	if v, ok := payload[key].(string); ok {
		return v
	}
	return ""
}

func parseJSONDecimal(v any) (decimal.Decimal, error) {
	switch val := v.(type) {
	case string:
		trimmed := strings.TrimSpace(val)
		if trimmed == "" {
			return decimal.Zero, errors.New("empty decimal")
		}
		return decimal.NewFromString(trimmed)
	case json.Number:
		return decimal.NewFromString(val.String())
	default:
		return decimal.Zero, fmt.Errorf("must be a decimal string or number, got %T", v)
	}
}

func optDecimal(payload map[string]any, key string) (*decimal.Decimal, error) {
	raw, ok := payload[key]
	if !ok || raw == nil {
		return nil, nil
	}
	if s, ok := raw.(string); ok && strings.TrimSpace(s) == "" {
		return nil, nil
	}
	d, err := parseJSONDecimal(raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", key, err)
	}
	if !d.IsPositive() {
		return nil, fmt.Errorf("%s must be positive", key)
	}
	return &d, nil
}

func optQuantity(payload map[string]any, key string) (int64, bool, error) {
	raw, ok := payload[key]
	if !ok || raw == nil {
		return 0, false, nil
	}
	switch val := raw.(type) {
	case string:
		n, err := strconv.ParseInt(strings.TrimSpace(val), 10, 64)
		if err != nil || n <= 0 {
			return 0, false, fmt.Errorf("%s must be a positive integer", key)
		}
		return n, true, nil
	case json.Number:
		n, err := strconv.ParseInt(val.String(), 10, 64)
		if err != nil || n <= 0 {
			return 0, false, fmt.Errorf("%s must be a positive integer", key)
		}
		return n, true, nil
	default:
		return 0, false, fmt.Errorf("%s must be a positive integer", key)
	}
}

func nullableDecimal(v *decimal.Decimal) any {
	if v == nil {
		return nil
	}
	return v.StringFixed(4)
}

var istZone = time.FixedZone("IST", 5*60*60+30*60)
