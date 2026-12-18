package dhan

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

// DefaultBaseURL is the DhanHQ v2 REST endpoint.
const DefaultBaseURL = "https://api.dhan.co/v2"

// APIError is a non-2xx DhanHQ REST response. Dhan's error bodies are
// inconsistent across endpoints (RFC-7807 style, DH-xxx codes, or plain
// messages), so the message is extracted defensively.
type APIError struct {
	StatusCode int
	ErrorCode  string
	Message    string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("dhan api error: status=%d code=%s message=%s",
		e.StatusCode, e.ErrorCode, e.Message)
}

// IsRejected reports whether the response is a definitive client-side
// rejection (HTTP 4xx), as opposed to a transport/server error.
func (e *APIError) IsRejected() bool {
	return e.StatusCode >= 400 && e.StatusCode < 500
}

// errorBody captures the many shapes Dhan uses for error responses.
type errorBody struct {
	Type         string `json:"type"`
	Title        string `json:"title"`
	Detail       string `json:"detail"`
	ErrorCode    string `json:"errorCode"`
	ErrorMessage string `json:"errorMessage"`
	Message      string `json:"message"`
}

// FlexString unmarshals a JSON value that may arrive as either a string or a
// number. Dhan is inconsistent: orderId is a number in orderbook responses
// but a string in the place-order response; securityId varies by endpoint.
type FlexString string

func (f *FlexString) UnmarshalJSON(data []byte) error {
	var s string
	if err := json.Unmarshal(data, &s); err == nil {
		*f = FlexString(s)
		return nil
	}
	var n json.Number
	if err := json.Unmarshal(data, &n); err == nil {
		*f = FlexString(n.String())
		return nil
	}
	return fmt.Errorf("dhan: cannot unmarshal %s into FlexString", string(data))
}

func (f FlexString) String() string { return string(f) }

// Client is a DhanHQ v2 REST client. Credentials are used only in request
// headers and are never logged.
type Client struct {
	http        *http.Client
	baseURL     string
	clientID    string
	accessToken string
}

// Option customises a Client.
type Option func(*Client)

// WithHTTPClient sets the underlying HTTP client.
func WithHTTPClient(h *http.Client) Option {
	return func(c *Client) { c.http = h }
}

// WithBaseURL overrides the API base URL (tests only).
func WithBaseURL(u string) Option {
	return func(c *Client) { c.baseURL = u }
}

// NewClient builds an authenticated DhanHQ v2 REST client.
func NewClient(clientID, accessToken string, opts ...Option) *Client {
	c := &Client{
		http:        &http.Client{Timeout: 15 * time.Second},
		baseURL:     DefaultBaseURL,
		clientID:    clientID,
		accessToken: accessToken,
	}
	for _, opt := range opts {
		opt(c)
	}
	return c
}

func (c *Client) do(ctx context.Context, method, path string, payload any, out any) error {
	var body io.Reader
	if payload != nil {
		// Match the official SDK: every request with a body carries the
		// client id for correlation.
		if m, ok := payload.(map[string]any); ok {
			m["dhanClientId"] = c.clientID
		}
		raw, err := json.Marshal(payload)
		if err != nil {
			return fmt.Errorf("dhan: encode request: %w", err)
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, body)
	if err != nil {
		return fmt.Errorf("dhan: build request: %w", err)
	}
	req.Header.Set("access-token", c.accessToken)
	req.Header.Set("client-id", c.clientID)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("dhan: %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("dhan: read response: %w", err)
	}
	if resp.StatusCode >= 400 {
		eb := extractErrorBody(raw)
		return &APIError{StatusCode: resp.StatusCode, ErrorCode: eb.ErrorCode, Message: eb.Message}
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("dhan: decode response (http %d): %w", resp.StatusCode, err)
	}
	return nil
}

// extractErrorBody pulls the most descriptive message out of Dhan's
// inconsistent error shapes. Never logs credentials.
func extractErrorBody(raw []byte) errorBody {
	var eb errorBody
	if err := json.Unmarshal(raw, &eb); err == nil {
		msg := firstNonEmpty(eb.ErrorCode+": "+eb.ErrorMessage, eb.ErrorMessage,
			eb.Detail, eb.Message, eb.Title)
		if msg != "" {
			eb.Message = msg
			return eb
		}
	}
	// Fall back to a truncated slice of the raw body.
	const maxRaw = 256
	s := string(raw)
	if len(s) > maxRaw {
		s = s[:maxRaw]
	}
	return errorBody{Message: s}
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
