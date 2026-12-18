package dhan

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/shopspring/decimal"
)

func newTestServer(t *testing.T, handler http.HandlerFunc) (*Client, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	c := NewClient("test-client", "test-token", WithBaseURL(srv.URL))
	return c, srv
}

func TestPlaceOrderRequest(t *testing.T) {
	var gotMethod, gotPath, gotContentType string
	var gotHeaders http.Header
	var gotBody map[string]any

	c, _ := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotContentType = r.Header.Get("Content-Type")
		gotHeaders = r.Header.Clone()
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &gotBody)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"orderId":"250717000123","orderStatus":"PENDING"}`))
	})

	price := decimal.RequireFromString("100.50")
	resp, err := c.PlaceOrder(context.Background(), OrderRequest{
		SecurityID:      "1333",
		ExchangeSegment: SegmentName(SegmentNSEEquities),
		TransactionType: "BUY",
		ProductType:     ProductIntraday,
		OrderType:       OrderTypeLimit,
		Validity:        "DAY",
		Quantity:        10,
		Price:           &price,
		CorrelationID:   "cli-order-1",
	})
	if err != nil {
		t.Fatalf("PlaceOrder: %v", err)
	}
	if resp.OrderID != "250717000123" || resp.OrderStatus != "PENDING" {
		t.Errorf("resp = %+v", resp)
	}
	if gotMethod != http.MethodPost || gotPath != "/orders" {
		t.Errorf("method/path = %s %s", gotMethod, gotPath)
	}
	if gotContentType != "application/json" {
		t.Errorf("content-type = %s", gotContentType)
	}
	if gotHeaders.Get("access-token") != "test-token" {
		t.Errorf("access-token header = %q", gotHeaders.Get("access-token"))
	}
	if gotHeaders.Get("client-id") != "test-client" {
		t.Errorf("client-id header = %q", gotHeaders.Get("client-id"))
	}
	// Verify payload fields.
	if gotBody["securityId"] != "1333" {
		t.Errorf("securityId = %v", gotBody["securityId"])
	}
	if gotBody["exchangeSegment"] != "NSE_EQ" {
		t.Errorf("exchangeSegment = %v", gotBody["exchangeSegment"])
	}
	if gotBody["transactionType"] != "BUY" {
		t.Errorf("transactionType = %v", gotBody["transactionType"])
	}
	if gotBody["productType"] != "INTRADAY" {
		t.Errorf("productType = %v", gotBody["productType"])
	}
	if gotBody["orderType"] != "LIMIT" {
		t.Errorf("orderType = %v", gotBody["orderType"])
	}
	if gotBody["quantity"].(float64) != 10 {
		t.Errorf("quantity = %v", gotBody["quantity"])
	}
	if gotBody["price"].(float64) != 100.5 {
		t.Errorf("price = %v", gotBody["price"])
	}
	if gotBody["triggerPrice"].(float64) != 0 {
		t.Errorf("triggerPrice = %v, want 0 default", gotBody["triggerPrice"])
	}
	if gotBody["correlationId"] != "cli-order-1" {
		t.Errorf("correlationId = %v", gotBody["correlationId"])
	}
	// dhanClientId is auto-injected by the client (matches official SDK).
	if gotBody["dhanClientId"] != "test-client" {
		t.Errorf("dhanClientId = %v, want auto-injected test-client", gotBody["dhanClientId"])
	}
}

func TestPlaceOrderMarketNoPrice(t *testing.T) {
	var gotBody map[string]any
	c, _ := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &gotBody)
		_, _ = w.Write([]byte(`{"orderId":"1","orderStatus":"PENDING"}`))
	})
	_, err := c.PlaceOrder(context.Background(), OrderRequest{
		SecurityID: "1333", ExchangeSegment: "NSE_EQ", TransactionType: "BUY",
		ProductType: ProductIntraday, OrderType: OrderTypeMarket, Validity: "DAY", Quantity: 5,
	})
	if err != nil {
		t.Fatalf("PlaceOrder: %v", err)
	}
	if gotBody["price"].(float64) != 0 {
		t.Errorf("market price = %v, want 0", gotBody["price"])
	}
	if _, ok := gotBody["correlationId"]; ok {
		t.Errorf("correlationId should be absent when unset: %v", gotBody["correlationId"])
	}
}

func TestModifyOrderOmitsUnsetFields(t *testing.T) {
	var gotBody map[string]any
	c, _ := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut {
			t.Errorf("method = %s, want PUT", r.Method)
		}
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &gotBody)
		_, _ = w.Write([]byte(`{"orderId":"999","orderStatus":"PENDING"}`))
	})
	qty := int64(20)
	newPrice := decimal.RequireFromString("101.25")
	_, err := c.ModifyOrder(context.Background(), ModifyOrderRequest{
		OrderID: "999", Quantity: &qty, Price: &newPrice,
	})
	if err != nil {
		t.Fatalf("ModifyOrder: %v", err)
	}
	if gotBody["orderId"] != "999" {
		t.Errorf("orderId = %v", gotBody["orderId"])
	}
	if gotBody["quantity"].(float64) != 20 {
		t.Errorf("quantity = %v", gotBody["quantity"])
	}
	if gotBody["price"].(float64) != 101.25 {
		t.Errorf("price = %v", gotBody["price"])
	}
	// Unset fields must be absent so Dhan treats them as "no change".
	for _, k := range []string{"triggerPrice", "disclosedQuantity", "orderType", "validity", "legName"} {
		if _, ok := gotBody[k]; ok {
			t.Errorf("field %q should be omitted when unset: %v", k, gotBody[k])
		}
	}
}

func TestCancelOrder(t *testing.T) {
	var gotMethod, gotPath string
	c, _ := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		w.WriteHeader(http.StatusAccepted) // 202, no body
	})
	if err := c.CancelOrder(context.Background(), "999"); err != nil {
		t.Fatalf("CancelOrder: %v", err)
	}
	if gotMethod != http.MethodDelete || gotPath != "/orders/999" {
		t.Errorf("method/path = %s %s", gotMethod, gotPath)
	}
}

func TestGetOrderDecodesFlexStringAndFilledQty(t *testing.T) {
	c, _ := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		// orderId arrives as a JSON number here (orderbook shape).
		_, _ = w.Write([]byte(`{
			"dhanClientId":"test-client",
			"orderId":250717000123,
			"exchangeOrderId":1102400071221000,
			"correlationId":"cli-order-1",
			"orderStatus":"TRADED",
			"transactionType":"BUY",
			"exchangeSegment":"NSE_EQ",
			"productType":"INTRADAY",
			"orderType":"LIMIT",
			"validity":"DAY",
			"tradingSymbol":"RELANCE",
			"securityId":"1333",
			"quantity":10,
			"disclosedQuantity":0,
			"price":100.5,
			"triggerPrice":0,
			"filled_qty":10,
			"tradedQuantity":10,
			"tradedPrice":100.45
		}`))
	})
	od, err := c.GetOrder(context.Background(), "250717000123")
	if err != nil {
		t.Fatalf("GetOrder: %v", err)
	}
	if od.OrderID.String() != "250717000123" {
		t.Errorf("OrderID = %q", od.OrderID)
	}
	if od.OrderStatus != "TRADED" {
		t.Errorf("OrderStatus = %q", od.OrderStatus)
	}
	if od.FilledQty != 10 {
		t.Errorf("FilledQty = %d (snake_case filled_qty)", od.FilledQty)
	}
	if od.TradedPrice.String() != "100.45" {
		t.Errorf("TradedPrice = %s", od.TradedPrice)
	}
	if od.CorrelationID != "cli-order-1" {
		t.Errorf("CorrelationID = %q", od.CorrelationID)
	}
}

func TestAPIErrorRejected(t *testing.T) {
	c, _ := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"errorCode":"DH-403","errorMessage":"Invalid security id"}`))
	})
	_, err := c.PlaceOrder(context.Background(), OrderRequest{SecurityID: "bad"})
	if err == nil {
		t.Fatal("expected error")
	}
	apiErr, ok := err.(*APIError)
	if !ok {
		t.Fatalf("err type = %T, want *APIError", err)
	}
	if !apiErr.IsRejected() {
		t.Errorf("IsRejected = false for 400")
	}
	if apiErr.ErrorCode != "DH-403" {
		t.Errorf("ErrorCode = %q", apiErr.ErrorCode)
	}
	if apiErr.Message == "" {
		t.Errorf("Message should be populated")
	}
}

func TestAPIErrorServer(t *testing.T) {
	c, _ := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"title":"Internal Server Error","detail":"db down"}`))
	})
	_, err := c.GetOrders(context.Background())
	if err == nil {
		t.Fatal("expected error")
	}
	apiErr := err.(*APIError)
	if apiErr.IsRejected() {
		t.Errorf("500 should not be IsRejected")
	}
	if apiErr.Message == "" {
		t.Errorf("Message should be populated from detail")
	}
}

func TestGetFundLimits(t *testing.T) {
	c, _ := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/fundlimit" {
			t.Errorf("path = %s", r.URL.Path)
		}
		// Note Dhan's typo "availabelBalance".
		_, _ = w.Write([]byte(`{
			"dhanClientId":"test-client",
			"availabelBalance":50000.50,
			"sodLimit":100000,
			"collateralAmount":0,
			"receiveableAmount":2500.25,
			"utilizedAmount":15000.75,
			"blockedPayoutAmount":0,
			"withdrawableBalance":35000.00
		}`))
	})
	f, err := c.GetFundLimits(context.Background())
	if err != nil {
		t.Fatalf("GetFundLimits: %v", err)
	}
	if f.AvailabelBalance.String() != "50000.5" {
		t.Errorf("AvailabelBalance = %s", f.AvailabelBalance)
	}
	if f.UtilizedAmount.String() != "15000.75" {
		t.Errorf("UtilizedAmount = %s", f.UtilizedAmount)
	}
	if f.SodLimit.String() != "100000" {
		t.Errorf("SodLimit = %s", f.SodLimit)
	}
}

func TestGetPositions(t *testing.T) {
	c, _ := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/positions" {
			t.Errorf("path = %s", r.URL.Path)
		}
		_, _ = w.Write([]byte(`[{
			"dhanClientId":"test-client",
			"tradingSymbol":"NIFTY26DEC25000CE",
			"securityId":49111,
			"positionType":"LONG",
			"exchangeSegment":"NSE_FNO",
			"productType":"MARGIN",
			"buyAvg":120.5,
			"buyQty":50,
			"sellAvg":0,
			"sellQty":0,
			"netQty":50,
			"realizedProfit":0,
			"unrealizedProfit":250.75,
			"multiplier":25
		}]`))
	})
	ps, err := c.GetPositions(context.Background())
	if err != nil {
		t.Fatalf("GetPositions: %v", err)
	}
	if len(ps) != 1 {
		t.Fatalf("len = %d, want 1", len(ps))
	}
	p := ps[0]
	if p.NetQty != 50 {
		t.Errorf("NetQty = %d", p.NetQty)
	}
	if p.UnrealizedProfit.String() != "250.75" {
		t.Errorf("UnrealizedProfit = %s", p.UnrealizedProfit)
	}
	if p.SecurityID.String() != "49111" {
		t.Errorf("SecurityID = %q", p.SecurityID)
	}
	if p.ProductType != "MARGIN" {
		t.Errorf("ProductType = %q", p.ProductType)
	}
}

func TestCredentialsNotInURL(t *testing.T) {
	// Credentials must travel in headers, never the path/query.
	var gotQuery, gotPath string
	c, _ := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.RawQuery
		gotPath = r.URL.Path
		_, _ = w.Write([]byte(`{}`))
	})
	_, _ = c.GetFundLimits(context.Background())
	if gotQuery != "" {
		t.Errorf("query = %q, must be empty", gotQuery)
	}
	if gotPath == "" {
		t.Errorf("path empty")
	}
}
