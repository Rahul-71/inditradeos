package dhan

import (
	"testing"
)

func TestParsePostbackSingleObject(t *testing.T) {
	body := []byte(`{
		"dhanClientId":"test-client",
		"orderId":"250717000123",
		"correlationId":"cli-order-1",
		"orderStatus":"TRADED",
		"transactionType":"BUY",
		"exchangeSegment":"NSE_EQ",
		"productType":"INTRADAY",
		"orderType":"LIMIT",
		"tradingSymbol":"RELANCE",
		"securityId":"1333",
		"quantity":10,
		"price":100.5,
		"filled_qty":10,
		"tradedQuantity":10,
		"tradedPrice":100.45
	}`)
	env, err := ParsePostback(body)
	if err != nil {
		t.Fatalf("ParsePostback: %v", err)
	}
	if len(env.Orders) != 1 {
		t.Fatalf("len = %d, want 1", len(env.Orders))
	}
	od := env.Orders[0]
	if od.CorrelationID != "cli-order-1" {
		t.Errorf("CorrelationID = %q", od.CorrelationID)
	}
	if od.OrderStatus != "TRADED" {
		t.Errorf("OrderStatus = %q", od.OrderStatus)
	}
	if od.FilledQty != 10 {
		t.Errorf("FilledQty = %d", od.FilledQty)
	}
	if !od.IsTerminal() {
		t.Errorf("TRADED should be terminal")
	}
	if od.TradedPrice.String() != "100.45" {
		t.Errorf("TradedPrice = %s", od.TradedPrice)
	}
}

func TestParsePostbackArray(t *testing.T) {
	body := []byte(`[
		{"correlationId":"a","orderStatus":"PENDING","filled_qty":0,"quantity":5},
		{"correlationId":"b","orderStatus":"TRADED","filled_qty":5,"quantity":5}
	]`)
	env, err := ParsePostback(body)
	if err != nil {
		t.Fatalf("ParsePostback: %v", err)
	}
	if len(env.Orders) != 2 {
		t.Fatalf("len = %d, want 2", len(env.Orders))
	}
	if env.Orders[0].OrderStatus != "PENDING" || env.Orders[0].IsTerminal() {
		t.Errorf("orders[0] = %+v", env.Orders[0])
	}
	if env.Orders[1].OrderStatus != "TRADED" || !env.Orders[1].IsTerminal() {
		t.Errorf("orders[1] = %+v", env.Orders[1])
	}
}

func TestParsePostbackEmpty(t *testing.T) {
	env, err := ParsePostback([]byte(""))
	if err != nil {
		t.Fatalf("ParsePostback(empty): %v", err)
	}
	if len(env.Orders) != 0 {
		t.Errorf("len = %d, want 0", len(env.Orders))
	}
}

func TestParsePostbackInvalid(t *testing.T) {
	if _, err := ParsePostback([]byte(`{not json`)); err == nil {
		t.Error("expected error for invalid JSON")
	}
	if _, err := ParsePostback([]byte(`[1,2,`)); err == nil {
		t.Error("expected error for truncated array")
	}
}

func TestOrderDetailIsTerminal(t *testing.T) {
	cases := map[string]bool{
		"TRADED":    true,
		"CANCELLED": true,
		"REJECTED":  true,
		"EXPIRED":   true,
		"PENDING":   false,
		"TRANSIT":   false,
		"":          false,
	}
	for status, want := range cases {
		od := OrderDetail{OrderStatus: status}
		if got := od.IsTerminal(); got != want {
			t.Errorf("IsTerminal(%q) = %v, want %v", status, got, want)
		}
	}
}
