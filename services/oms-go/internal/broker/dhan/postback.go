package dhan

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// DhanHQ v2 order-update postbacks are UNUNSIGNED JSON bodies POSTed to the
// configured callback URL. There is no checksum or HMAC to verify (unlike
// Kite), so authenticity must come from the static-IP allowlist configured on
// the Dhan portal plus correlationId matching against our own client_order_id.
//
// The payload shape matches the orderbook OrderDetail; Dhan may deliver a
// single object or an array of them. filled_qty is snake_case.
//
// ParsePostback accepts both shapes and never trusts the body for terminal
// state without a corroborating REST read — see the package guidance.

// PostbackEnvelope is the raw body of a Dhan order-update postback. It is a
// thin wrapper so callers can distinguish "no events" from a parse failure.
type PostbackEnvelope struct {
	// Orders is the decoded set of order-update events (1 or more).
	Orders []OrderDetail
}

// ParsePostback decodes a Dhan postback body. It accepts a single JSON object
// or a JSON array of objects. Returns an empty envelope (no error) for an
// empty body so the webhook layer can treat it as a no-op.
func ParsePostback(body []byte) (PostbackEnvelope, error) {
	var env PostbackEnvelope
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return env, nil
	}
	// Try array first.
	if trimmed[0] == '[' {
		var arr []OrderDetail
		if err := json.Unmarshal(trimmed, &arr); err != nil {
			return env, fmt.Errorf("dhan postback: decode array: %w", err)
		}
		env.Orders = arr
		return env, nil
	}
	// Single object.
	var od OrderDetail
	if err := json.Unmarshal(trimmed, &od); err != nil {
		return env, fmt.Errorf("dhan postback: decode object: %w", err)
	}
	env.Orders = []OrderDetail{od}
	return env, nil
}

// IsTerminal reports whether an order status is final (no further updates
// expected). Dhan v2 terminal statuses: TRADED, CANCELLED, REJECTED, EXPIRED.
func (od OrderDetail) IsTerminal() bool {
	switch od.OrderStatus {
	case OrderStatusTraded, OrderStatusCancelled, OrderStatusRejected, OrderStatusExpired:
		return true
	}
	return false
}
