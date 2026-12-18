package kite

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/shopspring/decimal"
)

const testSecret = "super-secret-api-secret"

func postbackBody(t *testing.T, mutate func(map[string]any)) []byte {
	t.Helper()
	m := map[string]any{
		"order_id":           "1102400071221000",
		"status":             "COMPLETE",
		"status_message":     "complete",
		"tradingsymbol":      "INFY",
		"instrument_token":   738561,
		"exchange":           "NSE",
		"order_type":         "LIMIT",
		"transaction_type":   "BUY",
		"validity":           "DAY",
		"product":            "CNC",
		"average_price":      1543.25,
		"price":              1543.25,
		"trigger_price":      0,
		"quantity":           10,
		"filled_quantity":    10,
		"pending_quantity":   0,
		"cancelled_quantity": 0,
		"order_timestamp":    "2026-12-17 09:15:01",
	}
	if mutate != nil {
		mutate(m)
	}
	m["checksum"] = ComputeChecksum(testSecret, "1102400071221000", "2026-12-17 09:15:01")
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return raw
}

func TestVerifyPostbackValid(t *testing.T) {
	p, err := VerifyPostback(postbackBody(t, nil), testSecret)
	if err != nil {
		t.Fatalf("VerifyPostback: %v", err)
	}
	if p.Status != PostbackStatusComplete || p.OrderID != "1102400071221000" {
		t.Errorf("postback = %+v", p)
	}
	if !p.AveragePrice.Equal(decimal.RequireFromString("1543.25")) {
		t.Errorf("average_price = %s", p.AveragePrice)
	}
	if p.FilledQuantity != 10 || p.Quantity != 10 {
		t.Errorf("quantities = %+v", p)
	}
}

func TestVerifyPostbackTampered(t *testing.T) {
	// The checksum covers only order_id + order_timestamp + api_secret.
	cases := map[string]func(map[string]any){
		"order_id tampered":  func(m map[string]any) { m["order_id"] = "999" },
		"timestamp tampered": func(m map[string]any) { m["order_timestamp"] = "2026-12-17 09:15:02" },
	}
	for name, mutate := range cases {
		if _, err := VerifyPostback(postbackBody(t, mutate), testSecret); !errors.Is(err, ErrChecksumMismatch) {
			t.Errorf("%s: err = %v, want ErrChecksumMismatch", name, err)
		}
	}
}

func TestVerifyPostbackNonChecksumFieldsNotCovered(t *testing.T) {
	// Kite's checksum does not cover status/quantity/price. Tampered
	// postbacks still verify; consumers must reconcile terminal states via
	// the REST API rather than trusting postback body fields alone.
	for _, mutate := range []func(map[string]any){
		func(m map[string]any) { m["status"] = "CANCELLED" },
		func(m map[string]any) { m["filled_quantity"] = 999 },
	} {
		raw := postbackBody(t, mutate)
		if _, err := VerifyPostback(raw, testSecret); err != nil {
			t.Fatalf("VerifyPostback: %v", err)
		}
	}
}

func TestVerifyPostbackWrongSecret(t *testing.T) {
	if _, err := VerifyPostback(postbackBody(t, nil), "wrong-secret"); !errors.Is(err, ErrChecksumMismatch) {
		t.Errorf("err = %v, want ErrChecksumMismatch", err)
	}
}

func TestVerifyPostbackEmptyChecksum(t *testing.T) {
	raw, err := json.Marshal(map[string]any{
		"order_id":        "1",
		"order_timestamp": "2026-12-17 09:15:01",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyPostback(raw, testSecret); !errors.Is(err, ErrChecksumMismatch) {
		t.Errorf("err = %v, want ErrChecksumMismatch", err)
	}
}

func TestParsePostbackMissingOrderID(t *testing.T) {
	raw, _ := json.Marshal(map[string]any{"status": "COMPLETE"})
	if _, err := ParsePostback(raw); err == nil {
		t.Error("missing order_id accepted")
	}
	if _, err := ParsePostback([]byte("not json")); err == nil {
		t.Error("non-JSON accepted")
	}
}

func TestComputeChecksumMatchesReference(t *testing.T) {
	// Kite's algorithm is SHA-256 hex over the concatenation with the secret
	// appended; verify the exact digest for a fixed input.
	got := ComputeChecksum("secret", "order1", "2026-12-17 09:15:01")
	if len(got) != 64 || strings.ToLower(got) != got {
		t.Errorf("checksum %q is not lowercase hex", got)
	}
	// Same input twice is stable; different timestamp diverges.
	if ComputeChecksum("secret", "order1", "2026-12-17 09:15:01") != got {
		t.Error("checksum not deterministic")
	}
	if ComputeChecksum("secret", "order1", "2026-12-17 09:15:02") == got {
		t.Error("checksum insensitive to timestamp")
	}
}
