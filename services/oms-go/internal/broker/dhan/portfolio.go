package dhan

import (
	"context"
	"net/http"

	"github.com/shopspring/decimal"
)

// FundLimitDetails is the GET /fundlimit payload. Note Dhan's own field-name
// typo "availabelBalance" — the JSON tag must match the wire exactly.
type FundLimitDetails struct {
	DhanClientID        string          `json:"dhanClientId"`
	AvailabelBalance    decimal.Decimal `json:"availabelBalance"`
	SodLimit            decimal.Decimal `json:"sodLimit"`
	CollateralAmount    decimal.Decimal `json:"collateralAmount"`
	ReceiveableAmount   decimal.Decimal `json:"receiveableAmount"`
	UtilizedAmount      decimal.Decimal `json:"utilizedAmount"`
	BlockedPayoutAmount decimal.Decimal `json:"blockedPayoutAmount"`
	WithdrawableBalance decimal.Decimal `json:"withdrawableBalance"`
}

// PositionDetail is one entry of GET /positions.
type PositionDetail struct {
	DhanClientID        string          `json:"dhanClientId"`
	TradingSymbol       string          `json:"tradingSymbol"`
	SecurityID          FlexString      `json:"securityId"`
	PositionType        string          `json:"positionType"` // LONG | SHORT | CLOSED
	ExchangeSegment     string          `json:"exchangeSegment"`
	ProductType         string          `json:"productType"`
	BuyAvg              decimal.Decimal `json:"buyAvg"`
	BuyQty              int64           `json:"buyQty"`
	SellAvg             decimal.Decimal `json:"sellAvg"`
	SellQty             int64           `json:"sellQty"`
	NetQty              int64           `json:"netQty"`
	RealizedProfit      decimal.Decimal `json:"realizedProfit"`
	UnrealizedProfit    decimal.Decimal `json:"unrealizedProfit"`
	Multiplier          int64           `json:"multiplier"`
	CarryForwardBuyQty  int64           `json:"carryForwardBuyQty"`
	CarryForwardSellQty int64           `json:"carryForwardSellQty"`
	DayBuyQty           int64           `json:"dayBuyQty"`
	DaySellQty          int64           `json:"daySellQty"`
}

// HoldingsDetail is one entry of GET /holdings.
type HoldingsDetail struct {
	Exchange      string          `json:"exchange"`
	TradingSymbol string          `json:"tradingSymbol"`
	SecurityID    FlexString      `json:"securityId"`
	ISIN          string          `json:"isin"`
	TotalQty      int64           `json:"totalQty"`
	DpQty         int64           `json:"dpQty"`
	T1Qty         int64           `json:"t1Qty"`
	AvailableQty  int64           `json:"availableQty"`
	CollateralQty int64           `json:"collateralQty"`
	AvgCostPrice  decimal.Decimal `json:"avgCostPrice"`
}

// GetFundLimits fetches account balance and margin utilisation (GET /fundlimit).
func (c *Client) GetFundLimits(ctx context.Context) (FundLimitDetails, error) {
	var f FundLimitDetails
	if err := c.do(ctx, http.MethodGet, "/fundlimit", nil, &f); err != nil {
		return FundLimitDetails{}, err
	}
	return f, nil
}

// GetPositions fetches all open positions for the day, including F&O
// carry-forward (GET /positions).
func (c *Client) GetPositions(ctx context.Context) ([]PositionDetail, error) {
	var ps []PositionDetail
	if err := c.do(ctx, http.MethodGet, "/positions", nil, &ps); err != nil {
		return nil, err
	}
	return ps, nil
}

// GetHoldings fetches demat holdings (GET /holdings).
func (c *Client) GetHoldings(ctx context.Context) ([]HoldingsDetail, error) {
	var hs []HoldingsDetail
	if err := c.do(ctx, http.MethodGet, "/holdings", nil, &hs); err != nil {
		return nil, err
	}
	return hs, nil
}
