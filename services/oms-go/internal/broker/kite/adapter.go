package kite

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/shopspring/decimal"

	"inditradeos/oms-go/internal/broker"
	"inditradeos/oms-go/internal/broker/live"
	"inditradeos/oms-go/internal/vault"
)

// Adapter routes broker-neutral orders to Zerodha Kite Connect for LIVE
// trading accounts. It shares the order lifecycle with the Dhan adapter via
// the live package:
//
//  1. validate the account is an active LIVE ZERODHA account,
//  2. decrypt credentials from broker_connections with the vault (AAD-bound),
//  3. resolve the canonical instrument to a Kite instrument token,
//  4. persist the order as PENDING_SUBMIT (duplicate client_order_id is
//     rejected here, before any broker side effect),
//  5. call the Kite REST API,
//  6. mark the order OPEN (submitted) or REJECTED (definitive 4xx).
//
// Transport and 5xx failures leave the order in PENDING_SUBMIT: the status is
// unknown, and the reconciliation layer (Step 4) resolves it from the broker
// orderbook rather than guessing.
//
// GetOrder reads from the local orders table: postbacks and reconciliation
// keep it fresh. Broker-side drift is resolved there, not on every read.
type Adapter struct {
	loader    *live.Loader
	newClient func(apiKey, accessToken string, opts ...Option) *Client
}

var _ broker.Adapter = (*Adapter)(nil)

// NewAdapter builds the Zerodha live adapter. The master key ring inside the
// vault comes exclusively from the environment (see internal/config).
func NewAdapter(pool *pgxpool.Pool, v *vault.Vault) *Adapter {
	return &Adapter{
		loader:    &live.Loader{Pool: pool, Vault: v},
		newClient: NewClient,
	}
}

// Broker identifies this adapter.
func (a *Adapter) Broker() broker.Broker { return broker.BrokerZerodha }

// PlaceOrder submits a canonical order to Kite Connect.
func (a *Adapter) PlaceOrder(ctx context.Context, req broker.PlaceOrderRequest) (broker.Order, error) {
	if err := broker.ValidatePlaceRequest(&req); err != nil {
		return broker.Order{}, err
	}
	acct, creds, inst, err := a.prepare(ctx, req.AccountID, req.UserID, req.InstrumentID)
	if err != nil {
		return broker.Order{}, err
	}
	if err := live.ValidateInstrumentConstraints(&req, inst); err != nil {
		return broker.Order{}, err
	}

	orderID, err := live.InsertPending(ctx, a.loader.Pool, req, acct)
	if err != nil {
		return broker.Order{}, err
	}

	client := a.newClient(creds.APIKey, creds.AccessToken)
	resp, err := client.PlaceOrder(ctx, MapKiteOrderRequest(req, inst))
	if err != nil {
		var apiErr *APIError
		if errors.As(err, &apiErr) && apiErr.IsRejected() {
			// Definitive client-side rejection: record it and surface the error.
			if markErr := live.MarkRejected(ctx, a.loader.Pool, acct.AccountID, orderID, apiErr.Message); markErr != nil {
				err = errors.Join(err, markErr)
			}
		}
		// Otherwise (transport/5xx/unknown) the order stays PENDING_SUBMIT.
		return broker.Order{}, fmt.Errorf("kite: place order %s: %w", req.ClientOrderID, err)
	}
	if err := live.MarkSubmitted(ctx, a.loader.Pool, acct.AccountID, orderID, resp.OrderID); err != nil {
		return broker.Order{}, err
	}
	return live.LoadOrder(ctx, a.loader.Pool, acct.AccountID, orderID)
}

// ModifyOrder amends quantity/price/trigger of an open order at the broker.
func (a *Adapter) ModifyOrder(ctx context.Context, req broker.ModifyOrderRequest) (broker.Order, error) {
	if req.AccountID == uuid.Nil || req.OrderID == uuid.Nil {
		return broker.Order{}, fmt.Errorf("%w: account and order ids are required", broker.ErrInvalidOrder)
	}
	order, err := live.LoadOrder(ctx, a.loader.Pool, req.AccountID, req.OrderID)
	if err != nil {
		return broker.Order{}, err
	}
	if req.UserID != uuid.Nil && order.UserID != req.UserID {
		return broker.Order{}, broker.ErrOrderNotFound
	}
	if order.Status != broker.StatusOpen && order.Status != broker.StatusPartiallyFilled {
		return broker.Order{}, broker.ErrOrderNotOpen
	}
	if order.BrokerOrderID == "" {
		return broker.Order{}, fmt.Errorf("%w: order %s has no broker order id yet",
			broker.ErrInvalidOrder, req.OrderID)
	}
	_, creds, _, err := a.prepare(ctx, req.AccountID, order.UserID, order.InstrumentID)
	if err != nil {
		return broker.Order{}, err
	}

	modReq := ModifyOrderRequest{Price: req.Price, TriggerPrice: req.TriggerPrice}
	if req.Quantity != nil {
		modReq.Quantity = int32(*req.Quantity)
	}
	client := a.newClient(creds.APIKey, creds.AccessToken)
	if _, err := client.ModifyOrder(ctx, order.BrokerOrderID, modReq); err != nil {
		return broker.Order{}, fmt.Errorf("kite: modify order %s: %w", order.BrokerOrderID, err)
	}
	if err := live.ApplyModification(ctx, a.loader.Pool, req.AccountID, req.OrderID,
		req.Quantity, req.Price, req.TriggerPrice); err != nil {
		return broker.Order{}, err
	}
	return live.LoadOrder(ctx, a.loader.Pool, req.AccountID, req.OrderID)
}

// CancelOrder cancels an open order at the broker and records the outcome.
func (a *Adapter) CancelOrder(ctx context.Context, req broker.CancelOrderRequest) (broker.Order, error) {
	if req.AccountID == uuid.Nil || req.OrderID == uuid.Nil {
		return broker.Order{}, fmt.Errorf("%w: account and order ids are required", broker.ErrInvalidOrder)
	}
	order, err := live.LoadOrder(ctx, a.loader.Pool, req.AccountID, req.OrderID)
	if err != nil {
		return broker.Order{}, err
	}
	if req.UserID != uuid.Nil && order.UserID != req.UserID {
		return broker.Order{}, broker.ErrOrderNotFound
	}
	if order.Status != broker.StatusOpen && order.Status != broker.StatusPartiallyFilled {
		return broker.Order{}, broker.ErrOrderNotOpen
	}
	if order.BrokerOrderID == "" {
		return broker.Order{}, fmt.Errorf("%w: order %s has no broker order id yet",
			broker.ErrInvalidOrder, req.OrderID)
	}
	_, creds, _, err := a.prepare(ctx, req.AccountID, order.UserID, order.InstrumentID)
	if err != nil {
		return broker.Order{}, err
	}

	client := a.newClient(creds.APIKey, creds.AccessToken)
	if _, err := client.CancelOrder(ctx, order.BrokerOrderID); err != nil {
		return broker.Order{}, fmt.Errorf("kite: cancel order %s: %w", order.BrokerOrderID, err)
	}
	cancelled := order.Quantity - order.FilledQuantity
	if err := live.MarkCancelled(ctx, a.loader.Pool, req.AccountID, req.OrderID, cancelled); err != nil {
		return broker.Order{}, err
	}
	return live.LoadOrder(ctx, a.loader.Pool, req.AccountID, req.OrderID)
}

// GetOrder reads the local order row. See the Adapter doc comment: freshness
// comes from postbacks and reconciliation, not from a broker round-trip.
func (a *Adapter) GetOrder(ctx context.Context, accountID, orderID uuid.UUID) (broker.Order, error) {
	return live.LoadOrder(ctx, a.loader.Pool, accountID, orderID)
}

// GetFunds fetches the Kite equity margin snapshot and maps it to the
// canonical Funds view.
//
// Mapping assumptions (verified field names; exact semantics to be confirmed
// against live account data during Step 4 onboarding):
//
//	CashBalance   = equity.available.live_balance
//	BlockedMargin = equity.utilised.debits
//	AvailableCash = max(0, live_balance - debits)   // conservative
//	RealizedPnL   = equity.utilised.m2m_realised
//	TotalChargesPaid = 0                            // not reported by Kite
func (a *Adapter) GetFunds(ctx context.Context, accountID uuid.UUID) (broker.Funds, error) {
	_, creds, _, err := a.prepare(ctx, accountID, uuid.Nil, 0)
	if err != nil {
		return broker.Funds{}, err
	}
	client := a.newClient(creds.APIKey, creds.AccessToken)
	margins, err := client.GetMargins(ctx, "equity")
	if err != nil {
		return broker.Funds{}, fmt.Errorf("kite: get margins: %w", err)
	}
	available := margins.Equity.Available.LiveBalance.Sub(margins.Equity.Utilised.Debits)
	if available.IsNegative() {
		available = decimal.Zero
	}
	return broker.Funds{
		AccountID:     accountID,
		Currency:      "INR",
		CashBalance:   margins.Equity.Available.LiveBalance,
		BlockedMargin: margins.Equity.Utilised.Debits,
		AvailableCash: available,
		RealizedPnL:   margins.Equity.Utilised.M2MRealised,
		// TotalChargesPaid is not part of the Kite margins payload.
	}, nil
}

// GetPositions maps Kite net positions to the canonical view. Positions whose
// instrument token is missing from the local master are reported as errors
// rather than silently dropped.
func (a *Adapter) GetPositions(ctx context.Context, accountID uuid.UUID, tradeDate time.Time) ([]broker.Position, error) {
	_, creds, _, err := a.prepare(ctx, accountID, uuid.Nil, 0)
	if err != nil {
		return nil, err
	}
	if tradeDate.IsZero() {
		tradeDate = time.Now().In(live.ISTZone())
	}
	client := a.newClient(creds.APIKey, creds.AccessToken)
	positions, err := client.GetPositions(ctx)
	if err != nil {
		return nil, fmt.Errorf("kite: get positions: %w", err)
	}
	var out []broker.Position
	for _, p := range positions.Net {
		if p.Quantity == 0 {
			continue // squared-off intraday position
		}
		instID, err := live.ResolveInstrumentByToken(ctx, a.loader.Pool, live.BrokerZerodha,
			strconv.FormatInt(p.InstrumentToken, 10))
		if err != nil {
			return nil, err
		}
		pos := broker.Position{
			AccountID:     accountID,
			InstrumentID:  instID,
			ProductType:   broker.ProductType(p.Product), // MIS | CNC | NRML pass through
			TradeDate:     tradeDate,
			NetQuantity:   int64(p.Quantity),
			RealizedPnL:   p.Realised,
			UnrealizedPnL: p.Unrealised,
		}
		if !p.AveragePrice.IsZero() {
			v := p.AveragePrice
			pos.AvgPrice = &v
		}
		if !p.LastPrice.IsZero() {
			v := p.LastPrice
			pos.LastPrice = &v
		}
		out = append(out, pos)
	}
	return out, nil
}

// prepare validates the account, decrypts credentials and loads the
// instrument. instrumentID <= 0 skips instrument loading (funds/positions).
func (a *Adapter) prepare(ctx context.Context, accountID, userID uuid.UUID, instrumentID int64) (
	live.Account, live.Credentials, live.Instrument, error) {
	acct, err := a.loader.LoadAccount(ctx, a.loader.Pool, accountID, live.BrokerZerodha)
	if err != nil {
		return live.Account{}, live.Credentials{}, live.Instrument{}, err
	}
	if userID != uuid.Nil && acct.UserID != userID {
		return live.Account{}, live.Credentials{}, live.Instrument{}, broker.ErrAccountNotFound
	}
	creds, err := a.loader.LoadCredentials(ctx, a.loader.Pool, acct)
	if err != nil {
		return live.Account{}, live.Credentials{}, live.Instrument{}, err
	}
	var inst live.Instrument
	if instrumentID > 0 {
		inst, err = a.loader.LoadInstrument(ctx, a.loader.Pool, instrumentID, live.BrokerZerodha)
		if err != nil {
			return live.Account{}, live.Credentials{}, live.Instrument{}, err
		}
	}
	return acct, creds, inst, nil
}

// MapKiteOrderRequest converts a canonical request to a Kite OrderRequest,
// applying the Market Price Protection rules:
//
//	MARKET + protection price  → LIMIT at the protection price
//	SL-M   + protection price  → SL (stop-loss limit): trigger + price = protection
//	SL-M   (no protection)     → SL-M with trigger only
//	SL                         → SL: trigger + limit price
//	LIMIT                      → LIMIT: price
//	MARKET (no protection)     → MARKET
//
// The orders row keeps the canonical intent (MARKET/SL-M + protection_price);
// only the wire request is translated. Kite's market_protection parameter is
// never set by this mapping (it is an optional passthrough on OrderRequest).
func MapKiteOrderRequest(req broker.PlaceOrderRequest, inst live.Instrument) OrderRequest {
	out := OrderRequest{
		Exchange:        inst.Exchange,
		Tradingsymbol:   inst.Tradingsymbol,
		TransactionType: string(req.Side),
		Quantity:        int32(req.Quantity),
		Product:         string(req.ProductType),
		Validity:        string(req.Validity),
		Tag:             KiteTag(req.ClientOrderID),
	}
	switch req.OrderType {
	case broker.OrderTypeMarket:
		if req.ProtectionPrice != nil {
			out.OrderType = "LIMIT"
			out.Price = req.ProtectionPrice
		} else {
			out.OrderType = "MARKET"
		}
	case broker.OrderTypeLimit:
		out.OrderType = "LIMIT"
		out.Price = req.Price
	case broker.OrderTypeSL:
		out.OrderType = "SL"
		out.TriggerPrice = req.TriggerPrice
		out.Price = req.Price
	case broker.OrderTypeSLM:
		if req.ProtectionPrice != nil {
			out.OrderType = "SL"
			out.TriggerPrice = req.TriggerPrice
			out.Price = req.ProtectionPrice
		} else {
			out.OrderType = "SL-M"
			out.TriggerPrice = req.TriggerPrice
		}
	}
	return out
}

// KiteTag derives the <=20 character Kite order tag from a canonical
// client_order_id so reconciliation can match PENDING_SUBMIT orders back to
// the broker orderbook when no broker_order_id was recorded yet.
func KiteTag(clientOrderID string) string {
	runes := []rune(strings.TrimSpace(clientOrderID))
	if len(runes) > 20 {
		runes = runes[:20]
	}
	return string(runes)
}

// MapKiteStatus translates a Kite REST status plus fill counts to the
// canonical order status. Kite reports COMPLETE/CANCELLED/REJECTED/OPEN/
// PENDING; partial fills show as OPEN with 0 < filled < quantity.
func MapKiteStatus(status string, filledQuantity, quantity int32) broker.OrderStatus {
	switch status {
	case "COMPLETE":
		return broker.StatusFilled
	case "CANCELLED":
		return broker.StatusCancelled
	case "REJECTED":
		return broker.StatusRejected
	case "OPEN", "PENDING":
		if filledQuantity > 0 && int64(filledQuantity) < int64(quantity) {
			return broker.StatusPartiallyFilled
		}
		return broker.StatusOpen
	default:
		return broker.StatusOpen
	}
}
