package kite

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/shopspring/decimal"
)

// newTestClient spins an httptest server and returns a client bound to it.
func newTestClient(t *testing.T, handler http.HandlerFunc) (*Client, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return NewClient("test-key", "test-token", WithBaseURL(srv.URL)), srv
}

func requireAuth(t *testing.T, r *http.Request) {
	t.Helper()
	if got := r.Header.Get(HeaderVersionK); got != "3" {
		t.Errorf("X-Kite-Version = %q, want 3", got)
	}
	want := "token test-key:test-token"
	if got := r.Header.Get(HeaderAuthK); got != want {
		t.Errorf("Authorization = %q, want %q", got, want)
	}
}

func respondJSON(t *testing.T, w http.ResponseWriter, status int, v any) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		t.Fatalf("encode response: %v", err)
	}
}

func TestPlaceOrderRequestAndResponse(t *testing.T) {
	var gotForm url.Values
	var gotMethod, gotPath string
	client, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		requireAuth(t, r)
		gotMethod, gotPath = r.Method, r.URL.Path
		if err := r.ParseForm(); err != nil {
			t.Errorf("ParseForm: %v", err)
		}
		gotForm = r.PostForm
		respondJSON(t, w, 200, map[string]any{
			"status": "success",
			"data": map[string]any{
				"order_id":         "1102400071221000",
				"exchange_token":   5633.0,
				"instrument_token": 738561.0,
				"tradingsymbol":    "INFY",
				"exchange":         "NSE",
				"order_type":       "LIMIT",
				"transaction_type": "BUY",
				"validity":         "DAY",
				"product":          "CNC",
				"quantity":         10.0,
				"price":            1543.25,
				"trigger_price":    0.0,
				"average_price":    0.0,
				"filled_quantity":  0.0,
				"pending_quantity": 10.0,
				"status":           "PENDING",
				"status_message":   "pending",
				"order_timestamp":  "2026-12-17 09:15:01",
				"tag":              "s1-entry",
			},
		})
	})

	price := decimal.RequireFromString("1543.25")
	order, err := client.PlaceOrder(context.Background(), OrderRequest{
		Exchange:        "NSE",
		Tradingsymbol:   "INFY",
		TransactionType: "BUY",
		Quantity:        10,
		Product:         "CNC",
		OrderType:       "LIMIT",
		Validity:        "DAY",
		Price:           &price,
		Tag:             "s1-entry",
	})
	if err != nil {
		t.Fatalf("PlaceOrder: %v", err)
	}
	if gotMethod != http.MethodPost || gotPath != "/orders/regular" {
		t.Errorf("request = %s %s, want POST /orders/regular", gotMethod, gotPath)
	}
	formChecks := map[string]string{
		"exchange":         "NSE",
		"tradingsymbol":    "INFY",
		"transaction_type": "BUY",
		"quantity":         "10",
		"product":          "CNC",
		"order_type":       "LIMIT",
		"validity":         "DAY",
		"price":            "1543.25",
		"tag":              "s1-entry",
	}
	for k, want := range formChecks {
		if got := gotForm.Get(k); got != want {
			t.Errorf("form %s = %q, want %q", k, got, want)
		}
	}
	if _, ok := gotForm["trigger_price"]; ok {
		t.Error("unset trigger_price leaked into form")
	}
	if _, ok := gotForm["market_protection"]; ok {
		t.Error("unset market_protection leaked into form")
	}
	if order.OrderID != "1102400071221000" || order.Status != "PENDING" {
		t.Errorf("order = %+v", order)
	}
	if !order.Price.Equal(decimal.RequireFromString("1543.25")) {
		t.Errorf("price = %s", order.Price)
	}
}

func TestPlaceOrderMarketProtectionPassthrough(t *testing.T) {
	var gotForm url.Values
	client, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		gotForm = r.PostForm
		respondJSON(t, w, 200, map[string]any{"status": "success", "data": map[string]any{"order_id": "1"}})
	})
	mp := decimal.NewFromInt(50) // custom %
	_, err := client.PlaceOrder(context.Background(), OrderRequest{
		Exchange:         "NSE",
		Tradingsymbol:    "RELIANCE",
		TransactionType:  "BUY",
		Quantity:         5,
		Product:          "MIS",
		OrderType:        "MARKET",
		Validity:         "DAY",
		MarketProtection: &mp,
	})
	if err != nil {
		t.Fatalf("PlaceOrder: %v", err)
	}
	if got := gotForm.Get("market_protection"); got != "50" {
		t.Errorf("market_protection = %q, want 50", got)
	}
}

func TestModifyAndCancelOrder(t *testing.T) {
	type req struct{ method, path string }
	var reqs []req
	client, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		requireAuth(t, r)
		reqs = append(reqs, req{r.Method, r.URL.Path})
		respondJSON(t, w, 200, map[string]any{"status": "success", "data": map[string]any{"order_id": "99"}})
	})
	ctx := context.Background()
	modPrice := decimal.RequireFromString("100.5")
	if _, err := client.ModifyOrder(ctx, "99", ModifyOrderRequest{Quantity: 20, Price: &modPrice, Validity: "IOC"}); err != nil {
		t.Fatalf("ModifyOrder: %v", err)
	}
	if _, err := client.CancelOrder(ctx, "99"); err != nil {
		t.Fatalf("CancelOrder: %v", err)
	}
	want := []req{{http.MethodPut, "/orders/regular/99"}, {http.MethodDelete, "/orders/regular/99"}}
	if len(reqs) != 2 || reqs[0] != want[0] || reqs[1] != want[1] {
		t.Errorf("requests = %+v, want %+v", reqs, want)
	}
}

func TestGetOrdersAndPositionsAndMargins(t *testing.T) {
	client, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		requireAuth(t, r)
		switch {
		case r.URL.Path == "/orders/123":
			respondJSON(t, w, 200, map[string]any{"status": "success", "data": map[string]any{
				"order_id": "123", "status": "COMPLETE", "filled_quantity": 10.0,
				"average_price": 101.25,
			}})
		case r.URL.Path == "/orders":
			respondJSON(t, w, 200, map[string]any{"status": "success", "data": []any{
				map[string]any{"order_id": "1", "status": "COMPLETE"},
				map[string]any{"order_id": "2", "status": "OPEN"},
			}})
		case r.URL.Path == "/user/margins/equity":
			respondJSON(t, w, 200, map[string]any{
				"status": "success",
				"data": map[string]any{
					"equity": map[string]any{
						"enabled":   true,
						"available": map[string]any{"cash": 125000.50, "live_balance": 120000.25, "ledger_balance": 125000.50},
						"utilised":  map[string]any{"debits": 5000.00, "m2m_realised": -120.75, "m2m_unrealised": 340.10},
					},
					"commodity": map[string]any{"enabled": false},
				},
			})
		case r.URL.Path == "/portfolio/positions":
			respondJSON(t, w, 200, map[string]any{
				"status": "success",
				"data": map[string]any{
					"net": []any{map[string]any{
						"tradingsymbol": "NIFTY26DECFUT", "product": "MIS",
						"quantity": -50.0, "average_price": 24550.30, "last_price": 24560.10,
						"realised": 0.0, "unrealised": 490.00,
					}},
					"day": []any{},
				},
			})
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	})
	ctx := context.Background()

	order, err := client.GetOrder(ctx, "123")
	if err != nil || order.Status != "COMPLETE" || !order.AveragePrice.Equal(decimal.RequireFromString("101.25")) {
		t.Errorf("GetOrder = %+v err %v", order, err)
	}
	orders, err := client.GetOrders(ctx)
	if err != nil || len(orders) != 2 || orders[1].OrderID != "2" {
		t.Errorf("GetOrders = %+v err %v", orders, err)
	}
	margins, err := client.GetMargins(ctx, "equity")
	if err != nil {
		t.Fatalf("GetMargins: %v", err)
	}
	if !margins.Equity.Available.Cash.Equal(decimal.RequireFromString("125000.50")) ||
		!margins.Equity.Available.LiveBalance.Equal(decimal.RequireFromString("120000.25")) ||
		!margins.Equity.Utilised.Debits.Equal(decimal.RequireFromString("5000")) ||
		!margins.Equity.Utilised.M2MRealised.Equal(decimal.RequireFromString("-120.75")) {
		t.Errorf("margins = %+v", margins.Equity)
	}
	pos, err := client.GetPositions(ctx)
	if err != nil || len(pos.Net) != 1 {
		t.Fatalf("GetPositions = %+v err %v", pos, err)
	}
	net := pos.Net[0]
	if net.Quantity != -50 || !net.AveragePrice.Equal(decimal.RequireFromString("24550.30")) ||
		!net.Unrealised.Equal(decimal.RequireFromString("490")) {
		t.Errorf("position = %+v", net)
	}
}

func TestClientErrorEnvelope(t *testing.T) {
	client, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		respondJSON(t, w, 400, map[string]any{
			"status":     "error",
			"error_type": "OrderReject",
			"code":       407,
			"message":    "Order rejected: insufficient margins",
		})
	})
	_, err := client.PlaceOrder(context.Background(), OrderRequest{Exchange: "NSE"})
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("err = %v, want *APIError", err)
	}
	if apiErr.StatusCode != 400 || apiErr.Code != 407 || !apiErr.IsRejected() {
		t.Errorf("apiErr = %+v", apiErr)
	}
	if !strings.Contains(apiErr.Error(), "insufficient margins") {
		t.Errorf("error message missing detail: %s", apiErr)
	}
}
