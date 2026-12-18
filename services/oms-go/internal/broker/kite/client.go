package kite

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/shopspring/decimal"
)

// DefaultBaseURL is the Kite Connect v3 REST endpoint.
const DefaultBaseURL = "https://api.kite.trade"

// Kite protocol constants verified against the v3 documentation.
const (
	HeaderVersion  = "3"
	HeaderVersionK = "X-Kite-Version"
	HeaderAuthK    = "Authorization"
	HeaderAuthVPre = "token "

	OrderStatusOpen      = "OPEN"
	OrderStatusComplete  = "COMPLETE"
	OrderStatusCancelled = "CANCELLED"
	OrderStatusRejected  = "REJECTED"
	OrderStatusPending   = "PENDING"
)

// APIError is a non-2xx Kite REST response.
type APIError struct {
	StatusCode int
	ErrorType  string
	Code       int
	Message    string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("kite api error: status=%d type=%s code=%d message=%s",
		e.StatusCode, e.ErrorType, e.Code, e.Message)
}

// IsRejected reports whether the error is the documented OrderReject type.
func (e *APIError) IsRejected() bool { return e.ErrorType == "OrderReject" }

type envelope struct {
	Status    string          `json:"status"`
	Data      json.RawMessage `json:"data"`
	Message   string          `json:"message"`
	ErrorType string          `json:"error_type"`
	Code      int             `json:"code"`
}

// OrderRequest is the canonical order placement payload for POST /orders/regular.
// Price/TriggerPrice are decimal and serialized exactly; nil means unset.
type OrderRequest struct {
	Exchange         string
	Tradingsymbol    string
	TransactionType  string // BUY | SELL
	Quantity         int32
	Product          string // MIS | CNC | NRML
	OrderType        string // MARKET | LIMIT | SL | SL-M
	Validity         string // DAY | IOC
	Price            *decimal.Decimal
	TriggerPrice     *decimal.Decimal
	DisclosedQty     int32
	MarketProtection *decimal.Decimal // optional passthrough; MARKET/SL-M only
	ParentOrderID    string
	Tag              string
}

// ModifyOrderRequest carries the mutable fields of PUT /orders/regular/{id}.
type ModifyOrderRequest struct {
	Quantity      int32
	Price         *decimal.Decimal
	TriggerPrice  *decimal.Decimal
	Validity      string
	ParentOrderID string
}

// Order is the Kite order object returned by the REST API.
type Order struct {
	OrderID           string          `json:"order_id"`
	ExchangeToken     int64           `json:"exchange_token"`
	InstrumentToken   int64           `json:"instrument_token"`
	Tradingsymbol     string          `json:"tradingsymbol"`
	Name              string          `json:"name"`
	Exchange          string          `json:"exchange"`
	Segment           string          `json:"segment"`
	OrderType         string          `json:"order_type"`
	TransactionType   string          `json:"transaction_type"`
	Validity          string          `json:"validity"`
	Product           string          `json:"product"`
	Quantity          int32           `json:"quantity"`
	DisclosedQty      int32           `json:"disclosed_quantity"`
	Price             decimal.Decimal `json:"price"`
	TriggerPrice      decimal.Decimal `json:"trigger_price"`
	AveragePrice      decimal.Decimal `json:"average_price"`
	FilledQuantity    int32           `json:"filled_quantity"`
	PendingQuantity   int32           `json:"pending_quantity"`
	CancelledQuantity int32           `json:"cancelled_quantity"`
	Status            string          `json:"status"`
	StatusMessage     string          `json:"status_message"`
	OrderTimestamp    string          `json:"order_timestamp"`
	ExchangeTimestamp string          `json:"exchange_timestamp"`
	Tag               string          `json:"tag"`
	ParentOrderID     string          `json:"parent_order_id"`
}

// MarginSegment is one segment (equity/commodity) of GET /user/margins.
type MarginSegment struct {
	Enabled   bool `json:"enabled"`
	Available struct {
		Cash           decimal.Decimal `json:"cash"`
		LedgerBalance  decimal.Decimal `json:"ledger_balance"`
		LiveBalance    decimal.Decimal `json:"live_balance"`
		Span           decimal.Decimal `json:"span"`
		Hedge          decimal.Decimal `json:"hedge"`
		OptionsPremium decimal.Decimal `json:"options_premium"`
	} `json:"available"`
	Utilised struct {
		Debits        decimal.Decimal `json:"debits"`
		M2MRealised   decimal.Decimal `json:"m2m_realised"`
		M2MUnrealised decimal.Decimal `json:"m2m_unrealised"`
		Pledged       decimal.Decimal `json:"pledged"`
	} `json:"utilised"`
}

// Margins is the GET /user/margins payload.
type Margins struct {
	Equity    MarginSegment `json:"equity"`
	Commodity MarginSegment `json:"commodity"`
}

// Position is one entry of GET /portfolio/positions data.net.
type Position struct {
	Tradingsymbol   string          `json:"tradingsymbol"`
	Symbol          string          `json:"symbol"`
	Exchange        string          `json:"exchange"`
	InstrumentToken int64           `json:"instrument_token"`
	Product         string          `json:"product"`
	Quantity        int32           `json:"quantity"`
	BuyQuantity     int32           `json:"buy_quantity"`
	SellQuantity    int32           `json:"sell_quantity"`
	BuyPrice        decimal.Decimal `json:"buy_price"`
	SellPrice       decimal.Decimal `json:"sell_price"`
	AveragePrice    decimal.Decimal `json:"average_price"`
	LastPrice       decimal.Decimal `json:"last_price"`
	Realised        decimal.Decimal `json:"realised"`
	Unrealised      decimal.Decimal `json:"unrealised"`
	DayBuyQuantity  int32           `json:"day_buy_quantity"`
	DaySellQuantity int32           `json:"day_sell_quantity"`
	Multiplier      int32           `json:"multiplier"`
	Expiry          string          `json:"expiry"`
}

// Positions is the GET /portfolio/positions payload.
type Positions struct {
	Net []Position `json:"net"`
	Day []Position `json:"day"`
}

// Client is a Kite Connect v3 REST client.
type Client struct {
	http        *http.Client
	baseURL     string
	apiKey      string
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

// NewClient builds an authenticated Kite REST client. Credentials are used
// only in request headers and are never logged.
func NewClient(apiKey, accessToken string, opts ...Option) *Client {
	c := &Client{
		http:        &http.Client{Timeout: 15 * time.Second},
		baseURL:     DefaultBaseURL,
		apiKey:      apiKey,
		accessToken: accessToken,
	}
	for _, opt := range opts {
		opt(c)
	}
	return c
}

func (c *Client) do(ctx context.Context, method, path string, form url.Values, out any) error {
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, body)
	if err != nil {
		return fmt.Errorf("kite: build request: %w", err)
	}
	req.Header.Set(HeaderVersionK, HeaderVersion)
	req.Header.Set(HeaderAuthK, HeaderAuthVPre+c.apiKey+":"+c.accessToken)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("kite: %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("kite: read response: %w", err)
	}
	var env envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return fmt.Errorf("kite: decode response (http %d): %w", resp.StatusCode, err)
	}
	if resp.StatusCode >= 400 || env.Status == "error" {
		return &APIError{
			StatusCode: resp.StatusCode,
			ErrorType:  env.ErrorType,
			Code:       env.Code,
			Message:    firstNonEmpty(env.Message, http.StatusText(resp.StatusCode)),
		}
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(env.Data, out); err != nil {
		return fmt.Errorf("kite: decode payload: %w", err)
	}
	return nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// PlaceOrder submits a regular order (POST /orders/regular).
func (c *Client) PlaceOrder(ctx context.Context, req OrderRequest) (Order, error) {
	form := url.Values{}
	form.Set("exchange", req.Exchange)
	form.Set("tradingsymbol", req.Tradingsymbol)
	form.Set("transaction_type", req.TransactionType)
	form.Set("quantity", strconv.Itoa(int(req.Quantity)))
	form.Set("product", req.Product)
	form.Set("order_type", req.OrderType)
	form.Set("validity", req.Validity)
	if req.Price != nil {
		form.Set("price", req.Price.String())
	}
	if req.TriggerPrice != nil {
		form.Set("trigger_price", req.TriggerPrice.String())
	}
	if req.DisclosedQty > 0 {
		form.Set("disclosed_quantity", strconv.Itoa(int(req.DisclosedQty)))
	}
	if req.MarketProtection != nil {
		// Optional passthrough only; the canonical MPP mapping never sets it.
		form.Set("market_protection", req.MarketProtection.String())
	}
	if req.ParentOrderID != "" {
		form.Set("parent_order_id", req.ParentOrderID)
	}
	if req.Tag != "" {
		form.Set("tag", req.Tag)
	}
	var order Order
	if err := c.do(ctx, http.MethodPost, "/orders/regular", form, &order); err != nil {
		return Order{}, err
	}
	return order, nil
}

// ModifyOrder amends quantity/price/trigger/validity of a regular order.
func (c *Client) ModifyOrder(ctx context.Context, orderID string, req ModifyOrderRequest) (Order, error) {
	form := url.Values{}
	form.Set("order_id", orderID)
	if req.Quantity > 0 {
		form.Set("quantity", strconv.Itoa(int(req.Quantity)))
	}
	if req.Price != nil {
		form.Set("price", req.Price.String())
	}
	if req.TriggerPrice != nil {
		form.Set("trigger_price", req.TriggerPrice.String())
	}
	if req.Validity != "" {
		form.Set("validity", req.Validity)
	}
	if req.ParentOrderID != "" {
		form.Set("parent_order_id", req.ParentOrderID)
	}
	var order Order
	if err := c.do(ctx, http.MethodPut, "/orders/regular/"+url.PathEscape(orderID), form, &order); err != nil {
		return Order{}, err
	}
	return order, nil
}

// CancelOrder cancels a regular order.
func (c *Client) CancelOrder(ctx context.Context, orderID string) (Order, error) {
	form := url.Values{}
	form.Set("order_id", orderID)
	var order Order
	if err := c.do(ctx, http.MethodDelete, "/orders/regular/"+url.PathEscape(orderID), form, &order); err != nil {
		return Order{}, err
	}
	return order, nil
}

// GetOrder fetches one order by id.
func (c *Client) GetOrder(ctx context.Context, orderID string) (Order, error) {
	var order Order
	if err := c.do(ctx, http.MethodGet, "/orders/"+url.PathEscape(orderID), nil, &order); err != nil {
		return Order{}, err
	}
	return order, nil
}

// GetOrders fetches all orders of the day.
func (c *Client) GetOrders(ctx context.Context) ([]Order, error) {
	var orders []Order
	if err := c.do(ctx, http.MethodGet, "/orders", nil, &orders); err != nil {
		return nil, err
	}
	return orders, nil
}

// GetMargins fetches margins for a segment ("equity" or "commodity").
func (c *Client) GetMargins(ctx context.Context, segment string) (Margins, error) {
	if segment == "" {
		segment = "equity"
	}
	var margins Margins
	path := "/user/margins/" + url.PathEscape(segment)
	if err := c.do(ctx, http.MethodGet, path, nil, &margins); err != nil {
		return Margins{}, err
	}
	return margins, nil
}

// GetPositions fetches net and day positions.
func (c *Client) GetPositions(ctx context.Context) (Positions, error) {
	var pos Positions
	if err := c.do(ctx, http.MethodGet, "/portfolio/positions", nil, &pos); err != nil {
		return Positions{}, err
	}
	return pos, nil
}

// ErrUnauthorized signals missing/invalid API credentials.
var ErrUnauthorized = errors.New("kite: unauthorized")
