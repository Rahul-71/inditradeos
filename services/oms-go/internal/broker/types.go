// Package broker defines the broker-neutral order model, adapter contract and
// the in-process PaperBroker implementation.
package broker

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

type Broker string

const (
	BrokerPaper   Broker = "PAPER"
	BrokerZerodha Broker = "ZERODHA"
	BrokerDhan    Broker = "DHAN"
)

type Side string

const (
	SideBuy  Side = "BUY"
	SideSell Side = "SELL"
)

type OrderType string

const (
	OrderTypeMarket OrderType = "MARKET"
	OrderTypeLimit  OrderType = "LIMIT"
	OrderTypeSL     OrderType = "SL"
	OrderTypeSLM    OrderType = "SL-M"
)

type ProductType string

const (
	ProductMIS  ProductType = "MIS"
	ProductNRML ProductType = "NRML"
	ProductCNC  ProductType = "CNC"
)

type Validity string

const (
	ValidityDAY Validity = "DAY"
	ValidityIOC Validity = "IOC"
)

type OrderStatus string

const (
	StatusCreated         OrderStatus = "CREATED"
	StatusRiskRejected    OrderStatus = "RISK_REJECTED"
	StatusPendingSubmit   OrderStatus = "PENDING_SUBMIT"
	StatusOpen            OrderStatus = "OPEN"
	StatusPartiallyFilled OrderStatus = "PARTIALLY_FILLED"
	StatusFilled          OrderStatus = "FILLED"
	StatusPendingCancel   OrderStatus = "PENDING_CANCEL"
	StatusCancelled       OrderStatus = "CANCELLED"
	StatusRejected        OrderStatus = "REJECTED"
	StatusExpired         OrderStatus = "EXPIRED"
)

type OrderSource string

const (
	SourceTerminal    OrderSource = "TERMINAL"
	SourceWebhook     OrderSource = "WEBHOOK"
	SourceStrategy    OrderSource = "STRATEGY"
	SourceForwardTest OrderSource = "FORWARD_TEST"
	SourceSquareOff   OrderSource = "SQUARE_OFF"
	SourceKillSwitch  OrderSource = "KILL_SWITCH"
	SourceSystem      OrderSource = "SYSTEM"
)

var (
	ErrInvalidOrder       = errors.New("broker: invalid order")
	ErrDuplicateOrder     = errors.New("broker: duplicate client_order_id")
	ErrUnsupported        = errors.New("broker: unsupported feature")
	ErrOrderNotFound      = errors.New("broker: order not found")
	ErrOrderNotOpen       = errors.New("broker: order is not open")
	ErrNotPaperAccount    = errors.New("broker: account is not a PAPER account")
	ErrAccountNotFound    = errors.New("broker: account not found")
	ErrInstrumentNotFound = errors.New("broker: instrument not found")
	ErrInstrumentInactive = errors.New("broker: instrument is inactive")
	ErrInsufficientFunds  = errors.New("broker: insufficient paper wallet funds")
	ErrNoQuote            = errors.New("broker: no valid quote")
)

// Order is the broker-neutral view of orders plus paper trigger state.
type Order struct {
	ID                uuid.UUID
	UserID            uuid.UUID
	AccountID         uuid.UUID
	BrokerOrderID     string
	InstrumentID      int64
	ClientOrderID     string
	Side              Side
	OrderType         OrderType
	ProductType       ProductType
	Validity          Validity
	Quantity          int64
	FilledQuantity    int64
	CancelledQuantity int64
	Price             *decimal.Decimal
	TriggerPrice      *decimal.Decimal
	ProtectionPrice   *decimal.Decimal
	AverageFillPrice  *decimal.Decimal
	Status            OrderStatus
	RejectReason      string
	TriggeredAt       *time.Time
	AckedAt           *time.Time
	CompletedAt       *time.Time
	CreatedAt         time.Time
	UpdatedAt         time.Time
}

// Request to place a paper order. Market Price Protection is represented by
// ProtectionPrice on MARKET and SL-M orders only. All monetary values are
// decimal.Decimal; binary floats are never accepted.
type PlaceOrderRequest struct {
	UserID          uuid.UUID
	AccountID       uuid.UUID
	InstrumentID    int64
	ClientOrderID   string
	StrategyID      *uuid.UUID
	ForwardTestID   *uuid.UUID
	SignalID        *uuid.UUID
	Side            Side
	OrderType       OrderType
	ProductType     ProductType
	Validity        Validity
	Quantity        int64
	Price           *decimal.Decimal
	TriggerPrice    *decimal.Decimal
	ProtectionPrice *decimal.Decimal
	Source          OrderSource
}

// ModifyOrderRequest carries only fields being changed. Price applies to
// LIMIT/SL limit prices; TriggerPrice applies to SL/SL-M.
type ModifyOrderRequest struct {
	UserID       uuid.UUID
	AccountID    uuid.UUID
	OrderID      uuid.UUID
	Price        *decimal.Decimal
	TriggerPrice *decimal.Decimal
	Quantity     *int64
}

type CancelOrderRequest struct {
	UserID    uuid.UUID
	AccountID uuid.UUID
	OrderID   uuid.UUID
}

// Adapter is the single broker contract used by the OMS/egress layer. Live
// implementations (Zerodha, Dhan) are added in later milestones and must be
// invoked through the 8 OPS token-bucket egress service.
type Adapter interface {
	Broker() Broker
	PlaceOrder(ctx context.Context, req PlaceOrderRequest) (Order, error)
	ModifyOrder(ctx context.Context, req ModifyOrderRequest) (Order, error)
	CancelOrder(ctx context.Context, req CancelOrderRequest) (Order, error)
	GetOrder(ctx context.Context, accountID, orderID uuid.UUID) (Order, error)
	GetFunds(ctx context.Context, accountID uuid.UUID) (Funds, error)
	GetPositions(ctx context.Context, accountID uuid.UUID, tradeDate time.Time) ([]Position, error)
}

// Quote is a top-of-book/last-traded trigger for paper matching.
type Quote struct {
	InstrumentID int64
	LastPrice    decimal.Decimal
	At           time.Time
}

// Charges is the full Indian statutory charge breakdown for one paper fill.
type Charges struct {
	Brokerage    decimal.Decimal
	STTCTT       decimal.Decimal
	ExchangeTxn  decimal.Decimal
	SEBIFee      decimal.Decimal
	GST          decimal.Decimal
	StampDuty    decimal.Decimal
	TotalCharges decimal.Decimal
}

// FillResult is emitted when a paper order fills.
type FillResult struct {
	FillID       uuid.UUID
	OrderID      uuid.UUID
	AccountID    uuid.UUID
	InstrumentID int64
	Side         Side
	Quantity     int64
	Price        decimal.Decimal
	GrossValue   decimal.Decimal
	Charges      Charges
	NetCashFlow  decimal.Decimal
	FilledAt     time.Time
}

// MatchResult is one order's outcome while processing a quote.
type MatchResult struct {
	OrderID   uuid.UUID
	AccountID uuid.UUID
	Status    OrderStatus
	Fill      *FillResult
	Triggered bool
	Reason    string
}

// Funds is the paper wallet snapshot.
type Funds struct {
	AccountID        uuid.UUID
	Currency         string
	CashBalance      decimal.Decimal
	BlockedMargin    decimal.Decimal
	AvailableCash    decimal.Decimal
	RealizedPnL      decimal.Decimal
	TotalChargesPaid decimal.Decimal
}

// Position is a broker-neutral position snapshot.
type Position struct {
	AccountID     uuid.UUID
	InstrumentID  int64
	ProductType   ProductType
	TradeDate     time.Time
	NetQuantity   int64
	AvgPrice      *decimal.Decimal
	RealizedPnL   decimal.Decimal
	UnrealizedPnL decimal.Decimal
	LastPrice     *decimal.Decimal
	MarginBlocked decimal.Decimal
}
