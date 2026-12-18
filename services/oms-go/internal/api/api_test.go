package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func newTestMux(t *testing.T, cfg Config) *http.ServeMux {
	t.Helper()
	s := NewServer(nil, cfg, nil, nil, nil, nil)
	mux := http.NewServeMux()
	s.Register(mux)
	return mux
}

func TestCORSPreflightAllowedOrigin(t *testing.T) {
	mux := newTestMux(t, Config{AllowedOrigins: []string{"http://localhost:3000"}})
	req := httptest.NewRequest(http.MethodOptions, "/v1/accounts", nil)
	req.Header.Set("Origin", "http://localhost:3000")
	req.Header.Set("Access-Control-Request-Method", "GET")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusNoContent {
		t.Fatalf("preflight status = %d, want 204", rec.Code)
	}
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "http://localhost:3000" {
		t.Fatalf("allow-origin = %q", got)
	}
	if got := rec.Header().Get("Access-Control-Allow-Headers"); got == "" {
		t.Fatal("missing allow-headers")
	}
}

func TestCORSDisallowedOriginNotEchoed(t *testing.T) {
	mux := newTestMux(t, Config{AllowedOrigins: []string{"http://localhost:3000"}})
	req := httptest.NewRequest(http.MethodOptions, "/v1/accounts", nil)
	req.Header.Set("Origin", "http://evil.example")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("disallowed origin echoed: %q", got)
	}
}

func TestAuthRejectsMissingAndWrongToken(t *testing.T) {
	mux := newTestMux(t, Config{AllowedOrigins: []string{"http://localhost:3000"}, APIToken: "secret-token"})

	for _, header := range []map[string]string{
		{},
		{"Authorization": "Bearer wrong"},
		{"X-API-Token": "wrong"},
	} {
		req := httptest.NewRequest(http.MethodGet, "/v1/unknown", nil)
		for k, v := range header {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("headers %v: status = %d, want 401", header, rec.Code)
		}
	}
}

func TestAuthAcceptsHeaderAndQueryToken(t *testing.T) {
	mux := newTestMux(t, Config{AllowedOrigins: []string{"http://localhost:3000"}, APIToken: "secret-token"})

	for _, target := range []string{"/v1/unknown", "/v1/unknown?token=secret-token"} {
		req := httptest.NewRequest(http.MethodGet, target, nil)
		if target == "/v1/unknown" {
			req.Header.Set("Authorization", "Bearer secret-token")
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		// Reaches the catch-all handler (404), not the auth gate (401).
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s: status = %d, want 404", target, rec.Code)
		}
	}
}

func TestDevModeWithoutTokenAllowsRequests(t *testing.T) {
	mux := newTestMux(t, Config{AllowedOrigins: []string{"http://localhost:3000"}})
	req := httptest.NewRequest(http.MethodGet, "/v1/unknown", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404 (allowed through auth)", rec.Code)
	}
}
