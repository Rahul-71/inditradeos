package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"inditradeos/oms-go/internal/vault"
)

// --- strategies -------------------------------------------------------------

func (s *Server) handleStrategies(w http.ResponseWriter, r *http.Request) {
	userID := strings.TrimSpace(r.URL.Query().Get("user_id"))
	accountID := strings.TrimSpace(r.URL.Query().Get("account_id"))
	rows, err := s.pool.Query(r.Context(), `
		SELECT id::text, user_id::text, account_id::text, name, status::text,
		       engine::text, COALESCE(paused_reason, ''), definition::text,
		       created_at, updated_at
		FROM strategies
		WHERE ($1 = '' OR user_id::text = $1)
		  AND ($2 = '' OR account_id::text = $2)
		ORDER BY created_at DESC
	`, userID, accountID)
	if err != nil {
		serverError(w, s, err)
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var (
			id, uid, aid, name, status, engine, pausedReason, definition string
			createdAt, updatedAt                                         time.Time
		)
		if err := rows.Scan(&id, &uid, &aid, &name, &status, &engine, &pausedReason,
			&definition, &createdAt, &updatedAt); err != nil {
			serverError(w, s, err)
			return
		}
		out = append(out, map[string]any{
			"id": id, "user_id": uid, "account_id": aid, "name": name,
			"status": status, "engine": engine, "paused_reason": pausedReason,
			"definition": json.RawMessage(definition), "created_at": createdAt,
			"updated_at": updatedAt,
		})
	}
	if err := rows.Err(); err != nil {
		serverError(w, s, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"strategies": out})
}

type strategyPatch struct {
	Status string `json:"status"`
}

func (s *Server) handlePatchStrategy(w http.ResponseWriter, r *http.Request) {
	id, err := parseUUIDParam(r.PathValue("id"), "id")
	if err != nil {
		badRequest(w, err.Error())
		return
	}
	var req strategyPatch
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		badRequest(w, "invalid JSON body")
		return
	}
	status := strings.ToUpper(strings.TrimSpace(req.Status))
	switch status {
	case "ACTIVE", "PAUSED", "DRAFT", "ARCHIVED":
	default:
		badRequest(w, "status must be ACTIVE, PAUSED, DRAFT or ARCHIVED")
		return
	}
	var activatedAt any
	if status == "ACTIVE" {
		activatedAt = time.Now().UTC()
	}
	tag, err := s.pool.Exec(r.Context(), `
		UPDATE strategies
		SET status = $2::strategy_status,
		    paused_reason = CASE WHEN $2::strategy_status = 'PAUSED' THEN 'MANUAL' ELSE NULL END,
		    paused_at = CASE WHEN $2::strategy_status = 'PAUSED' THEN now() ELSE NULL END,
		    activated_at = COALESCE($3, activated_at)
		WHERE id = $1::uuid
	`, id, status, activatedAt)
	if err != nil {
		serverError(w, s, err)
		return
	}
	if tag.RowsAffected() == 0 {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "strategy not found"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": id.String(), "status": status})
}

// --- broker connections -----------------------------------------------------

func (s *Server) handleBrokerConnections(w http.ResponseWriter, r *http.Request) {
	userID := strings.TrimSpace(r.URL.Query().Get("user_id"))
	rows, err := s.pool.Query(r.Context(), `
		SELECT id::text, user_id::text, broker::text, label, auth_status::text,
		       token_issued_at, token_expires_at, created_at
		FROM broker_connections
		WHERE ($1 = '' OR user_id::text = $1)
		ORDER BY created_at DESC
	`, userID)
	if err != nil {
		serverError(w, s, err)
		return
	}
	defer rows.Close()
	now := s.now()
	out := []map[string]any{}
	for rows.Next() {
		var (
			id, uid, brokerName, label, authStatus string
			issuedAt, expiresAt, createdAt         *time.Time
		)
		if err := rows.Scan(&id, &uid, &brokerName, &label, &authStatus,
			&issuedAt, &expiresAt, &createdAt); err != nil {
			serverError(w, s, err)
			return
		}
		status := "NEEDS_LOGIN"
		if expiresAt != nil && expiresAt.After(now) {
			status = "VALID"
		} else if authStatus == "EXPIRED" {
			status = "EXPIRED"
		}
		out = append(out, map[string]any{
			"id": id, "user_id": uid, "broker": brokerName, "label": label,
			"auth_status": authStatus, "token_status": status,
			"token_issued_at": issuedAt, "token_expires_at": expiresAt, "created_at": createdAt,
		})
	}
	if err := rows.Err(); err != nil {
		serverError(w, s, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"connections": out})
}

type brokerConnectionRequest struct {
	UserID         string `json:"user_id"`
	Broker         string `json:"broker"` // ZERODHA | DHAN
	Label          string `json:"label"`
	APIKey         string `json:"api_key"`
	APISecret      string `json:"api_secret"`
	AccessToken    string `json:"access_token"`
	TokenExpiresAt string `json:"token_expires_at"`
}

// handleCreateBrokerConnection stores broker credentials encrypted with the
// vault (AAD bound to connection, user, broker and field). Plaintext secrets
// are never persisted or returned.
func (s *Server) handleCreateBrokerConnection(w http.ResponseWriter, r *http.Request) {
	if s.vault == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "credential vault unavailable"})
		return
	}
	var req brokerConnectionRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		badRequest(w, "invalid JSON body")
		return
	}
	userID, err := parseUUIDParam(req.UserID, "user_id")
	if err != nil {
		badRequest(w, err.Error())
		return
	}
	brokerName := strings.ToUpper(strings.TrimSpace(req.Broker))
	if brokerName != "ZERODHA" && brokerName != "DHAN" {
		badRequest(w, "broker must be ZERODHA or DHAN")
		return
	}
	if strings.TrimSpace(req.APIKey) == "" || strings.TrimSpace(req.AccessToken) == "" {
		badRequest(w, "api_key and access_token are required")
		return
	}
	label := strings.TrimSpace(req.Label)
	if label == "" {
		label = brokerName + " connection"
	}
	connID := uuid.New()
	encrypt := func(field, plain string) (vault.Envelope, error) {
		aad, aadErr := vault.BrokerCredentialAAD(connID, userID, brokerName, field)
		if aadErr != nil {
			return vault.Envelope{}, aadErr
		}
		return s.vault.Encrypt([]byte(plain), aad)
	}
	keyEnv, err := encrypt("api_key", strings.TrimSpace(req.APIKey))
	if err != nil {
		serverError(w, s, err)
		return
	}
	secEnv, err := encrypt("api_secret", strings.TrimSpace(req.APISecret))
	if err != nil {
		serverError(w, s, err)
		return
	}
	tokEnv, err := encrypt("access_token", strings.TrimSpace(req.AccessToken))
	if err != nil {
		serverError(w, s, err)
		return
	}
	var expiresAt any
	if strings.TrimSpace(req.TokenExpiresAt) != "" {
		parsed, parseErr := time.Parse(time.RFC3339, strings.TrimSpace(req.TokenExpiresAt))
		if parseErr != nil {
			badRequest(w, "token_expires_at must be RFC3339")
			return
		}
		expiresAt = parsed
	}
	_, err = s.pool.Exec(r.Context(), `
		INSERT INTO broker_connections (
			id, user_id, broker, label,
			api_key_ciphertext, api_key_nonce, api_key_key_version,
			api_secret_ciphertext, api_secret_nonce, api_secret_key_version,
			access_token_ciphertext, access_token_nonce, access_token_key_version,
			auth_status, token_issued_at, token_expires_at
		) VALUES (
			$1::uuid, $2::uuid, $3::broker_name, $4,
			$5, $6, $7::smallint,
			$8, $9, $10::smallint,
			$11, $12, $13::smallint,
			'COMPLETED', now(), $14
		)
	`, connID, userID, brokerName, label,
		keyEnv.Ciphertext, keyEnv.Nonce, keyEnv.KeyVersion,
		secEnv.Ciphertext, secEnv.Nonce, secEnv.KeyVersion,
		tokEnv.Ciphertext, tokEnv.Nonce, tokEnv.KeyVersion, expiresAt)
	if err != nil {
		serverError(w, s, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"id": connID.String(), "broker": brokerName, "label": label})
}

// handleSyncBrokerConnection performs the "Morning Sync" check: it validates
// token expiry and flips EXPIRED connections to the EXPIRED auth status.
func (s *Server) handleSyncBrokerConnection(w http.ResponseWriter, r *http.Request) {
	id, err := parseUUIDParam(r.PathValue("id"), "id")
	if err != nil {
		badRequest(w, err.Error())
		return
	}
	var expiresAt *time.Time
	var authStatus string
	err = s.pool.QueryRow(r.Context(), `
		SELECT token_expires_at, auth_status::text FROM broker_connections WHERE id = $1::uuid
	`, id).Scan(&expiresAt, &authStatus)
	if errors.Is(err, pgx.ErrNoRows) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "connection not found"})
		return
	}
	if err != nil {
		serverError(w, s, err)
		return
	}
	now := s.now()
	status := "SYNCED"
	if expiresAt == nil || !expiresAt.After(now) {
		status = "EXPIRED"
		_, _ = s.pool.Exec(r.Context(), `
			UPDATE broker_connections SET auth_status = 'EXPIRED' WHERE id = $1::uuid
		`, id)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"id": id.String(), "status": status, "token_expires_at": expiresAt,
		"auth_status": authStatus, "checked_at": now.UTC(),
	})
}
