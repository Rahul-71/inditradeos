package dhan

import (
	"testing"

	"github.com/shopspring/decimal"

	"inditradeos/oms-go/internal/broker"
	"inditradeos/oms-go/internal/broker/live"
)

func dec(s string) *decimal.Decimal {
	d, err := decimal.NewFromString(s)
	if err != nil {
		panic(err)
	}
	return &d
}

func TestMapDhanOrderRequest(t *testing.T) {
	inst := live.Instrument{
		InstrumentID:   1,
		Exchange:       "NSE",
		InstrumentType: "FUT",
		Tradingsymbol:  "RELIANCE26DEC FUT",
		BrokerToken:    "451237",
	}
	base := broker.PlaceOrderRequest{
		Side:          broker.SideSell,
		Quantity:      25,
		ProductType:   broker.ProductNRML,
		Validity:      broker.ValidityDAY,
		ClientOrderID: "cli-42",
	}

	t.Run("market without protection is MARKET", func(t *testing.T) {
		req := base
		req.OrderType = broker.OrderTypeMarket
		got := MapDhanOrderRequest(req, inst)
		if got.OrderType != OrderTypeMarket || got.Price != nil || got.TriggerPrice != nil {
			t.Fatalf("got %+v", got)
		}
		if got.SecurityID != "451237" || got.ExchangeSegment != "NSE_FNO" ||
			got.TransactionType != "SELL" || got.Quantity != 25 ||
			got.ProductType != ProductMargin || got.Validity != "DAY" ||
			got.CorrelationID != "cli-42" {
			t.Fatalf("identity fields wrong: %+v", got)
		}
	})

	t.Run("market with protection becomes LIMIT at protection", func(t *testing.T) {
		req := base
		req.OrderType = broker.OrderTypeMarket
		req.ProtectionPrice = dec("1234.5")
		got := MapDhanOrderRequest(req, inst)
		if got.OrderType != OrderTypeLimit {
			t.Fatalf("order type = %s, want LIMIT", got.OrderType)
		}
		if got.Price == nil || !got.Price.Equal(decimal.RequireFromString("1234.5")) {
			t.Fatalf("price = %v, want 1234.5", got.Price)
		}
		if got.TriggerPrice != nil {
			t.Fatalf("trigger must stay unset: %v", got.TriggerPrice)
		}
	})

	t.Run("SL-M without protection is STOP_LOSS_MARKET", func(t *testing.T) {
		req := base
		req.OrderType = broker.OrderTypeSLM
		req.TriggerPrice = dec("99.5")
		got := MapDhanOrderRequest(req, inst)
		if got.OrderType != OrderTypeStopLossMarket {
			t.Fatalf("order type = %s, want STOP_LOSS_MARKET", got.OrderType)
		}
		if got.TriggerPrice == nil || !got.TriggerPrice.Equal(decimal.RequireFromString("99.5")) {
			t.Fatalf("trigger = %v, want 99.5", got.TriggerPrice)
		}
		if got.Price != nil {
			t.Fatalf("price must stay unset: %v", got.Price)
		}
	})

	t.Run("SL-M with protection becomes STOP_LOSS at protection", func(t *testing.T) {
		req := base
		req.OrderType = broker.OrderTypeSLM
		req.TriggerPrice = dec("99.5")
		req.ProtectionPrice = dec("99")
		got := MapDhanOrderRequest(req, inst)
		if got.OrderType != OrderTypeStopLoss {
			t.Fatalf("order type = %s, want STOP_LOSS", got.OrderType)
		}
		if got.TriggerPrice == nil || !got.TriggerPrice.Equal(decimal.RequireFromString("99.5")) ||
			got.Price == nil || !got.Price.Equal(decimal.RequireFromString("99")) {
			t.Fatalf("prices wrong: %+v", got)
		}
	})

	t.Run("MIS maps to INTRADAY", func(t *testing.T) {
		req := base
		req.OrderType = broker.OrderTypeLimit
		req.Price = dec("100")
		req.ProductType = broker.ProductMIS
		got := MapDhanOrderRequest(req, inst)
		if got.ProductType != ProductIntraday {
			t.Fatalf("product = %s, want INTRADAY", got.ProductType)
		}
	})
}

func TestMapDhanSegment(t *testing.T) {
	cases := []struct {
		exchange, instType, stored, want string
	}{
		{"NSE", "EQ", "", "NSE_EQ"},
		{"NSE", "IDX", "", "IDX_I"},
		{"NSE", "FUT", "", "NSE_FNO"},
		{"NSE", "CE", "", "NSE_FNO"},
		{"NFO", "FUT", "", "NSE_FNO"},
		{"BSE", "EQ", "", "BSE_EQ"},
		{"MCX", "FUT", "", "MCX_COMM"},
		{"BSE", "FUT", "", ""},            // unsupported canonical shape
		{"XXX", "EQ", "", ""},             // unknown exchange
		{"NSE", "EQ", "NSE_CM", "NSE_CM"}, // synced token segment wins
	}
	for _, c := range cases {
		if got := MapDhanSegment(c.exchange, c.instType, c.stored); got != c.want {
			t.Errorf("MapDhanSegment(%q, %q, %q) = %q, want %q",
				c.exchange, c.instType, c.stored, got, c.want)
		}
	}
}

func TestMapDhanProductRoundTrip(t *testing.T) {
	cases := []struct {
		canonical broker.ProductType
		wire      string
	}{
		{broker.ProductMIS, ProductIntraday},
		{broker.ProductNRML, ProductMargin},
		{broker.ProductCNC, ProductCNC},
	}
	for _, c := range cases {
		if got := MapDhanProduct(c.canonical); got != c.wire {
			t.Errorf("MapDhanProduct(%s) = %s, want %s", c.canonical, got, c.wire)
		}
		if got := MapDhanProductToCanonical(c.wire); got != c.canonical {
			t.Errorf("MapDhanProductToCanonical(%s) = %s, want %s", c.wire, got, c.canonical)
		}
	}
	if got := MapDhanProductToCanonical("MTF"); got != broker.ProductCNC {
		t.Errorf("unknown wire product must fall back to CNC, got %s", got)
	}
}

func TestMapDhanStatus(t *testing.T) {
	cases := []struct {
		status string
		want   broker.OrderStatus
	}{
		{OrderStatusTraded, broker.StatusFilled},
		{OrderStatusPartTraded, broker.StatusPartiallyFilled},
		{OrderStatusPending, broker.StatusOpen},
		{OrderStatusTransit, broker.StatusOpen},
		{OrderStatusCancelled, broker.StatusCancelled},
		{OrderStatusRejected, broker.StatusRejected},
		{OrderStatusExpired, broker.StatusExpired},
		{"SOMETHING_NEW", broker.StatusOpen},
	}
	for _, c := range cases {
		if got := MapDhanStatus(c.status); got != c.want {
			t.Errorf("MapDhanStatus(%q) = %s, want %s", c.status, got, c.want)
		}
	}
}

func TestDhanAvgPrice(t *testing.T) {
	long := PositionDetail{NetQty: 10, BuyAvg: decimal.RequireFromString("100.5"), SellAvg: decimal.RequireFromString("99")}
	if got := dhanAvgPrice(long); !got.Equal(decimal.RequireFromString("100.5")) {
		t.Errorf("long avg = %s, want 100.5", got)
	}
	short := PositionDetail{NetQty: -5, BuyAvg: decimal.RequireFromString("100.5"), SellAvg: decimal.RequireFromString("99")}
	if got := dhanAvgPrice(short); !got.Equal(decimal.RequireFromString("99")) {
		t.Errorf("short avg = %s, want 99", got)
	}
}
