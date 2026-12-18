package dhan

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"

	"github.com/shopspring/decimal"
)

// Order types on the Dhan v2 wire (verified against the SDK types).
const (
	OrderTypeLimit          = "LIMIT"
	OrderTypeMarket         = "MARKET"
	OrderTypeStopLoss       = "STOP_LOSS"
	OrderTypeStopLossMarket = "STOP_LOSS_MARKET"
)

// Product types on the Dhan v2 wire. Note these differ from Kite: Dhan uses
// INTRADAY/MARGIN where Kite uses MIS/NRML.
const (
	ProductCNC      = "CNC"
	ProductIntraday = "INTRADAY"
	ProductMargin   = "MARGIN"
	ProductCO       = "CO"
	ProductBO       = "BO"
	ProductMTF      = "MTF"
)

// OrderRequest is the canonical order placement payload for POST /orders.
// Price/TriggerPrice are decimal and serialised as JSON numbers exactly;
// nil means unset and is sent as 0 (matching the official SDK).
type OrderRequest struct {
	SecurityID       string
	ExchangeSegment  string // NSE_EQ | NSE_FNO | NSE_CURRENCY | BSE_EQ | MCX_COMM | IDX_I
	TransactionType  string // BUY | SELL
	ProductType      string // CNC | INTRADAY | MARGIN | CO | BO | MTF
	OrderType        string // LIMIT | MARKET | STOP_LOSS | STOP_LOSS_MARKET
	Validity         string // DAY | IOC
	Quantity         int64
	DisclosedQty     int64
	Price            *decimal.Decimal
	TriggerPrice     *decimal.Decimal
	AfterMarketOrder bool
	AmoTime          string // OPEN | OPEN_30 | OPEN_60 (only when AfterMarketOrder)
	CorrelationID    string // our client_order_id; echoed back in postbacks
}

// OrderResponse is the place-order reply: POST /orders returns a compact
// status object, not the full orderbook entry.
type OrderResponse struct {
	OrderID              string `json:"orderId"`
	OrderStatus          string `json:"orderStatus"`
	ErrorCode            string `json:"errorCode"`
	HttpStatus           string `json:"httpStatus"`
	InternalErrorCode    string `json:"internalErrorCode"`
	InternalErrorMessage string `json:"internalErrorMessage"`
}

// OrderDetail is the full orderbook entry (GET /orders, GET /orders/{id},
// and the postback payload share this shape). Note filled_qty is snake_case.
type OrderDetail struct {
	DhanClientID        string          `json:"dhanClientId"`
	OrderID             FlexString      `json:"orderId"`
	ExchangeOrderID     FlexString      `json:"exchangeOrderId"`
	CorrelationID       string          `json:"correlationId"`
	OrderStatus         string          `json:"orderStatus"`
	TransactionType     string          `json:"transactionType"`
	ExchangeSegment     string          `json:"exchangeSegment"`
	ProductType         string          `json:"productType"`
	OrderType           string          `json:"orderType"`
	Validity            string          `json:"validity"`
	TradingSymbol       string          `json:"tradingSymbol"`
	SecurityID          FlexString      `json:"securityId"`
	Quantity            int64           `json:"quantity"`
	DisclosedQuantity   int64           `json:"disclosedQuantity"`
	Price               decimal.Decimal `json:"price"`
	TriggerPrice        decimal.Decimal `json:"triggerPrice"`
	AfterMarketOrder    bool            `json:"afterMarketOrder"`
	FilledQty           int64           `json:"filled_qty"`
	TradedQuantity      int64           `json:"tradedQuantity"`
	TradedPrice         decimal.Decimal `json:"tradedPrice"`
	CreateTime          string          `json:"createTime"`
	UpdateTime          string          `json:"updateTime"`
	ExchangeTime        string          `json:"exchangeTime"`
	OmsErrorCode        string          `json:"omsErrorCode"`
	OmsErrorDescription string          `json:"omsErrorDescription"`
}

// PlaceOrder submits a new order (POST /orders).
func (c *Client) PlaceOrder(ctx context.Context, req OrderRequest) (OrderResponse, error) {
	payload := map[string]any{
		"transactionType":   req.TransactionType,
		"exchangeSegment":   req.ExchangeSegment,
		"productType":       req.ProductType,
		"orderType":         req.OrderType,
		"validity":          req.Validity,
		"securityId":        req.SecurityID,
		"quantity":          req.Quantity,
		"disclosedQuantity": req.DisclosedQty,
		"price":             decimalJSON(decimalOrZero(req.Price)),
		"triggerPrice":      decimalJSON(decimalOrZero(req.TriggerPrice)),
		"afterMarketOrder":  req.AfterMarketOrder,
	}
	if req.CorrelationID != "" {
		payload["correlationId"] = req.CorrelationID
	}
	if req.AfterMarketOrder && req.AmoTime != "" {
		payload["amoTime"] = req.AmoTime
	}
	var resp OrderResponse
	if err := c.do(ctx, http.MethodPost, "/orders", payload, &resp); err != nil {
		return OrderResponse{}, err
	}
	return resp, nil
}

// ModifyOrderRequest carries the mutable fields of PUT /orders/{id}. Only
// non-nil fields are sent; Dhan treats absent fields as "no change".
type ModifyOrderRequest struct {
	OrderID      string
	OrderType    string // may be empty to leave unchanged
	LegName      string // BO/CO legs only; may be empty
	Quantity     *int64
	Price        *decimal.Decimal
	TriggerPrice *decimal.Decimal
	DisclosedQty *int64
	Validity     string // may be empty to leave unchanged
}

// ModifyOrder amends a pending order (PUT /orders/{orderId}).
func (c *Client) ModifyOrder(ctx context.Context, req ModifyOrderRequest) (OrderResponse, error) {
	payload := map[string]any{
		"orderId": req.OrderID,
	}
	if req.OrderType != "" {
		payload["orderType"] = req.OrderType
	}
	if req.LegName != "" {
		payload["legName"] = req.LegName
	}
	if req.Quantity != nil {
		payload["quantity"] = *req.Quantity
	}
	if req.Price != nil {
		payload["price"] = decimalJSON(*req.Price)
	}
	if req.TriggerPrice != nil {
		payload["triggerPrice"] = decimalJSON(*req.TriggerPrice)
	}
	if req.DisclosedQty != nil {
		payload["disclosedQuantity"] = *req.DisclosedQty
	}
	if req.Validity != "" {
		payload["validity"] = req.Validity
	}
	var resp OrderResponse
	if err := c.do(ctx, http.MethodPut, "/orders/"+url.PathEscape(req.OrderID), payload, &resp); err != nil {
		return OrderResponse{}, err
	}
	return resp, nil
}

// CancelOrder cancels a pending order (DELETE /orders/{orderId}). Dhan
// returns 202 Accepted with no body; out is left empty.
func (c *Client) CancelOrder(ctx context.Context, orderID string) error {
	return c.do(ctx, http.MethodDelete, "/orders/"+url.PathEscape(orderID), nil, nil)
}

// GetOrder fetches one orderbook entry by id.
func (c *Client) GetOrder(ctx context.Context, orderID string) (OrderDetail, error) {
	var od OrderDetail
	if err := c.do(ctx, http.MethodGet, "/orders/"+url.PathEscape(orderID), nil, &od); err != nil {
		return OrderDetail{}, err
	}
	return od, nil
}

// GetOrders fetches all orders of the day.
func (c *Client) GetOrders(ctx context.Context) ([]OrderDetail, error) {
	var ods []OrderDetail
	if err := c.do(ctx, http.MethodGet, "/orders", nil, &ods); err != nil {
		return nil, err
	}
	return ods, nil
}

// GetOrderByCorrelationID fetches an order by the correlationId (our
// client_order_id) supplied at placement.
func (c *Client) GetOrderByCorrelationID(ctx context.Context, correlationID string) (OrderDetail, error) {
	var od OrderDetail
	path := "/orders/external/" + url.PathEscape(correlationID)
	if err := c.do(ctx, http.MethodGet, path, nil, &od); err != nil {
		return OrderDetail{}, err
	}
	return od, nil
}

// decimalOrZero returns the decimal value or decimal.Zero when nil.
func decimalOrZero(d *decimal.Decimal) decimal.Decimal {
	if d == nil {
		return decimal.Zero
	}
	return *d
}

// decimalJSON converts a decimal to a json.Number so it serialises as a bare
// JSON number (Dhan expects numbers, not the quoted strings that
// shopspring/decimal emits by default) while preserving exact decimal
// precision — no binary float is ever introduced.
func decimalJSON(d decimal.Decimal) json.Number {
	return json.Number(d.String())
}
