package dhan

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/shopspring/decimal"

	"inditradeos/oms-go/internal/broker"
	"inditradeos/oms-go/internal/broker/live"
	"inditradeos/oms-go/internal/vault"
)

// Adapter routes broker-neutral orders to DhanHQ v2 for LIVE trading
// accounts. It shares the order lifecycle with the Zerodha adapter via the
// live package: validate account → decrypt credentials (vault, AAD-bound) →
// resolve the instrument securityId → persist PENDING_SUBMIT → REST call →
// mark OPEN or REJECTED.
//
// Transport and 5xx failures leave the order in PENDING_SUBMIT: the status is
// unknown, and the reconciliation layer (Step 4) resolves it from the broker
// orderbook (GET /orders/external/{correlationId}) rather than guessing.
//
// GetOrder reads from the local orders table: Dhan postbacks (order-update
// feed, MsgCode 42, deferred to Step 4) and reconciliation keep it fresh.
type Adapter struct {
	loader    *live.Loader
	newClient func(clientID, accessToken string, opts ...Option) *Client
}

var _ broker.Adapter = (*Adapter)(nil)

// NewAdapter builds the DhanHQ live adapter. The master key ring inside the
// vault comes exclusively from the environment (see internal/config).
func NewAdapter(pool *pgxpool.Pool, v *vault.Vault) *Adapter {
	return &Adapter{
		loader:    &live.Loader{Pool: pool, Vault: v},
		newClient: NewClient,
	}
}

// Broker identifies this adapter.
func (a *Adapter) Broker() broker.Broker { return broker.BrokerDhan }

// PlaceOrder submits a canonical order to DhanHQ v2.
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
	wire := MapDhanOrderRequest(req, inst)
	resp, err := client.PlaceOrder(ctx, wire)
	if err != nil {
		var apiErr *APIError
		if errors.As(err, &apiErr) && apiErr.IsRejected() {
			// Definitive client-side rejection: record it and surface the error.
			if markErr := live.MarkRejected(ctx, a.loader.Pool, acct.AccountID, orderID, apiErr.Message); markErr != nil {
				err = errors.Join(err, markErr)
			}
		}
		// Otherwise (transport/5xx/unknown) the order stays PENDING_SUBMIT.
		return broker.Order{}, fmt.Errorf("dhan: place order %s: %w", req.ClientOrderID, err)
	}
	if resp.OrderID == "" {
		// HTTP success but no order id: Dhan signalled a business rejection.
		reason := firstNonEmpty(resp.InternalErrorMessage, resp.ErrorCode, resp.OrderStatus)
		if reason == "" {
			reason = "rejected by broker"
		}
		if markErr := live.MarkRejected(ctx, a.loader.Pool, acct.AccountID, orderID, reason); markErr != nil {
			return broker.Order{}, errors.Join(err, markErr)
		}
		return broker.Order{}, fmt.Errorf("%w: dhan rejected order %s: %s", broker.ErrInvalidOrder, req.ClientOrderID, reason)
	}
	if err := live.MarkSubmitted(ctx, a.loader.Pool, acct.AccountID, orderID, resp.OrderID); err != nil {
		return broker.Order{}, err
	}
	return live.LoadOrder(ctx, a.loader.Pool, acct.AccountID, orderID)
}

// ModifyOrder amends quantity/price/trigger of an open order at the broker.
// Dhan treats absent PUT fields as "no change", so only supplied fields are
// sent.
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

	modReq := ModifyOrderRequest{
		OrderID:      order.BrokerOrderID,
		Quantity:     req.Quantity,
		Price:        req.Price,
		TriggerPrice: req.TriggerPrice,
	}
	client := a.newClient(creds.APIKey, creds.AccessToken)
	if _, err := client.ModifyOrder(ctx, modReq); err != nil {
		return broker.Order{}, fmt.Errorf("dhan: modify order %s: %w", order.BrokerOrderID, err)
	}
	if err := live.ApplyModification(ctx, a.loader.Pool, req.AccountID, req.OrderID,
		req.Quantity, req.Price, req.TriggerPrice); err != nil {
		return broker.Order{}, err
	}
	return live.LoadOrder(ctx, a.loader.Pool, req.AccountID, req.OrderID)
}

// CancelOrder cancels an open order at the broker and records the outcome.
// Dhan returns 202 with an empty body on success.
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
	if err := client.CancelOrder(ctx, order.BrokerOrderID); err != nil {
		return broker.Order{}, fmt.Errorf("dhan: cancel order %s: %w", order.BrokerOrderID, err)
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

// GetFunds fetches the Dhan fund-limit snapshot and maps it to the canonical
// Funds view.
//
// Mapping notes (field names verified against the SDK; exact semantics to be
// confirmed against live account data during Step 4 onboarding):
//
//	CashBalance   = availabelBalance   (Dhan's own field-name typo)
//	BlockedMargin = utilizedAmount
//	AvailableCash = max(0, availabelBalance - utilizedAmount)   // conservative
//	RealizedPnL   = 0                        // not reported by /fundlimit
//
// sodLimit and collateralAmount are additional buying power, not cash, and
// are intentionally not folded into CashBalance.
func (a *Adapter) GetFunds(ctx context.Context, accountID uuid.UUID) (broker.Funds, error) {
	_, creds, _, err := a.prepare(ctx, accountID, uuid.Nil, 0)
	if err != nil {
		return broker.Funds{}, err
	}
	client := a.newClient(creds.APIKey, creds.AccessToken)
	funds, err := client.GetFundLimits(ctx)
	if err != nil {
		return broker.Funds{}, fmt.Errorf("dhan: get fund limits: %w", err)
	}
	available := funds.AvailabelBalance.Sub(funds.UtilizedAmount)
	if available.IsNegative() {
		available = decimal.Zero
	}
	return broker.Funds{
		AccountID:     accountID,
		Currency:      "INR",
		CashBalance:   funds.AvailabelBalance,
		BlockedMargin: funds.UtilizedAmount,
		AvailableCash: available,
		// RealizedPnL and TotalChargesPaid are not part of the /fundlimit
		// payload; position-level realized P&L comes from GetPositions.
	}, nil
}

// GetPositions maps Dhan positions to the canonical view. Positions whose
// securityId is missing from the local master are reported as errors rather
// than silently dropped.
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
		return nil, fmt.Errorf("dhan: get positions: %w", err)
	}
	var out []broker.Position
	for _, p := range positions {
		if p.NetQty == 0 {
			continue // squared-off intraday position
		}
		instID, err := live.ResolveInstrumentByToken(ctx, a.loader.Pool, live.BrokerDhan,
			p.SecurityID.String())
		if err != nil {
			return nil, err
		}
		pos := broker.Position{
			AccountID:     accountID,
			InstrumentID:  instID,
			ProductType:   MapDhanProductToCanonical(p.ProductType),
			TradeDate:     tradeDate,
			NetQuantity:   p.NetQty,
			RealizedPnL:   p.RealizedProfit,
			UnrealizedPnL: p.UnrealizedProfit,
		}
		if avg := dhanAvgPrice(p); !avg.IsZero() {
			v := avg
			pos.AvgPrice = &v
		}
		out = append(out, pos)
	}
	return out, nil
}

// prepare validates the account, decrypts credentials and loads the
// instrument. instrumentID <= 0 skips instrument loading (funds/positions).
func (a *Adapter) prepare(ctx context.Context, accountID, userID uuid.UUID, instrumentID int64) (
	live.Account, live.Credentials, live.Instrument, error) {
	acct, err := a.loader.LoadAccount(ctx, a.loader.Pool, accountID, live.BrokerDhan)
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
		inst, err = a.loader.LoadInstrument(ctx, a.loader.Pool, instrumentID, live.BrokerDhan)
		if err != nil {
			return live.Account{}, live.Credentials{}, live.Instrument{}, err
		}
	}
	return acct, creds, inst, nil
}

// MapDhanOrderRequest converts a canonical request to a Dhan OrderRequest,
// applying the same Market Price Protection semantics as the Kite adapter:
//
//	MARKET + protection price   → LIMIT at the protection price
//	SL-M   + protection price   → STOP_LOSS: trigger + price = protection
//	SL-M   (no protection)      → STOP_LOSS_MARKET with trigger only
//	SL                          → STOP_LOSS: trigger + limit price
//	LIMIT                       → LIMIT: price
//	MARKET (no protection)      → MARKET
//
// The orders row keeps the canonical intent (MARKET/SL-M + protection_price);
// only the wire request is translated. correlationId is set to the canonical
// client_order_id so postbacks and GET /orders/external/{id} can correlate.
func MapDhanOrderRequest(req broker.PlaceOrderRequest, inst live.Instrument) OrderRequest {
	out := OrderRequest{
		SecurityID:      inst.BrokerToken,
		ExchangeSegment: MapDhanSegment(inst.Exchange, inst.InstrumentType, inst.ExchangeSegment),
		TransactionType: string(req.Side),
		ProductType:     MapDhanProduct(req.ProductType),
		Validity:        string(req.Validity),
		Quantity:        req.Quantity,
		CorrelationID:   req.ClientOrderID,
	}
	switch req.OrderType {
	case broker.OrderTypeMarket:
		if req.ProtectionPrice != nil {
			out.OrderType = OrderTypeLimit
			out.Price = req.ProtectionPrice
		} else {
			out.OrderType = OrderTypeMarket
		}
	case broker.OrderTypeLimit:
		out.OrderType = OrderTypeLimit
		out.Price = req.Price
	case broker.OrderTypeSL:
		out.OrderType = OrderTypeStopLoss
		out.TriggerPrice = req.TriggerPrice
		out.Price = req.Price
	case broker.OrderTypeSLM:
		if req.ProtectionPrice != nil {
			out.OrderType = OrderTypeStopLoss
			out.TriggerPrice = req.TriggerPrice
			out.Price = req.ProtectionPrice
		} else {
			out.OrderType = OrderTypeStopLossMarket
			out.TriggerPrice = req.TriggerPrice
		}
	}
	return out
}

// MapDhanSegment resolves the Dhan exchange segment for an instrument. The
// synced segment from instrument_broker_tokens wins; otherwise it is derived
// from the canonical exchange and instrument type.
func MapDhanSegment(exchange, instType, stored string) string {
	if stored != "" {
		return stored
	}
	switch exchange {
	case "NSE":
		switch instType {
		case "EQ":
			return "NSE_EQ"
		case "IDX":
			return "IDX_I"
		case "FUT", "CE", "PE":
			return "NSE_FNO"
		}
		return ""
	case "NFO":
		return "NSE_FNO"
	case "BSE":
		if instType == "EQ" {
			return "BSE_EQ"
		}
		return ""
	case "MCX":
		return "MCX_COMM"
	default:
		return ""
	}
}

// MapDhanProduct converts the canonical product to the Dhan wire product.
// MIS → INTRADAY, NRML → MARGIN, CNC → CNC.
func MapDhanProduct(p broker.ProductType) string {
	switch p {
	case broker.ProductMIS:
		return ProductIntraday
	case broker.ProductNRML:
		return ProductMargin
	default:
		return ProductCNC
	}
}

// MapDhanProductToCanonical converts a Dhan wire product back to the
// canonical product. Unknown values fall through as CNC.
func MapDhanProductToCanonical(p string) broker.ProductType {
	switch p {
	case ProductIntraday:
		return broker.ProductMIS
	case ProductMargin:
		return broker.ProductNRML
	default:
		return broker.ProductCNC
	}
}

// MapDhanStatus translates a Dhan order status to the canonical order
// status. Dhan reports PENDING for live exchange orders and TRANSIT while an
// order is being transmitted; both map to OPEN.
func MapDhanStatus(status string) broker.OrderStatus {
	switch status {
	case OrderStatusTraded:
		return broker.StatusFilled
	case OrderStatusPartTraded:
		return broker.StatusPartiallyFilled
	case OrderStatusPending, OrderStatusTransit:
		return broker.StatusOpen
	case OrderStatusCancelled:
		return broker.StatusCancelled
	case OrderStatusRejected:
		return broker.StatusRejected
	case OrderStatusExpired:
		return broker.StatusExpired
	default:
		return broker.StatusOpen
	}
}

// dhanAvgPrice picks the side-consistent average price for a net position:
// buyAvg for net long, sellAvg for net short.
func dhanAvgPrice(p PositionDetail) decimal.Decimal {
	if p.NetQty > 0 {
		return p.BuyAvg
	}
	return p.SellAvg
}
