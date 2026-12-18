package kite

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

func TestMapKiteOrderRequest(t *testing.T) {
	inst := live.Instrument{
		InstrumentID:   1,
		Exchange:       "NSE",
		InstrumentType: "EQ",
		Tradingsymbol:  "RELIANCE",
		BrokerToken:    "2885",
	}
	base := broker.PlaceOrderRequest{
		Side:        broker.SideBuy,
		Quantity:    10,
		ProductType: broker.ProductMIS,
		Validity:    broker.ValidityDAY,
	}

	t.Run("market without protection is MARKET", func(t *testing.T) {
		req := base
		req.OrderType = broker.OrderTypeMarket
		got := MapKiteOrderRequest(req, inst)
		if got.OrderType != "MARKET" || got.Price != nil || got.TriggerPrice != nil {
			t.Fatalf("got %+v", got)
		}
		if got.Exchange != "NSE" || got.Tradingsymbol != "RELIANCE" ||
			got.TransactionType != "BUY" || got.Quantity != 10 ||
			got.Product != "MIS" || got.Validity != "DAY" {
			t.Fatalf("identity fields wrong: %+v", got)
		}
	})

	t.Run("market with protection becomes LIMIT at protection", func(t *testing.T) {
		req := base
		req.OrderType = broker.OrderTypeMarket
		req.ProtectionPrice = dec("250.20")
		got := MapKiteOrderRequest(req, inst)
		if got.OrderType != "LIMIT" {
			t.Fatalf("order type = %s, want LIMIT", got.OrderType)
		}
		if got.Price == nil || !got.Price.Equal(decimal.RequireFromString("250.2")) {
			t.Fatalf("price = %v, want 250.2", got.Price)
		}
		if got.TriggerPrice != nil {
			t.Fatalf("trigger price must stay unset: %v", got.TriggerPrice)
		}
	})

	t.Run("SL-M without protection is SL-M with trigger only", func(t *testing.T) {
		req := base
		req.OrderType = broker.OrderTypeSLM
		req.TriggerPrice = dec("99.5")
		got := MapKiteOrderRequest(req, inst)
		if got.OrderType != "SL-M" {
			t.Fatalf("order type = %s, want SL-M", got.OrderType)
		}
		if got.TriggerPrice == nil || !got.TriggerPrice.Equal(decimal.RequireFromString("99.5")) {
			t.Fatalf("trigger = %v, want 99.5", got.TriggerPrice)
		}
		if got.Price != nil {
			t.Fatalf("price must stay unset: %v", got.Price)
		}
	})

	t.Run("SL-M with protection becomes SL at protection", func(t *testing.T) {
		req := base
		req.OrderType = broker.OrderTypeSLM
		req.TriggerPrice = dec("99.5")
		req.ProtectionPrice = dec("99")
		got := MapKiteOrderRequest(req, inst)
		if got.OrderType != "SL" {
			t.Fatalf("order type = %s, want SL", got.OrderType)
		}
		if got.TriggerPrice == nil || !got.TriggerPrice.Equal(decimal.RequireFromString("99.5")) {
			t.Fatalf("trigger = %v, want 99.5", got.TriggerPrice)
		}
		if got.Price == nil || !got.Price.Equal(decimal.RequireFromString("99")) {
			t.Fatalf("price = %v, want 99", got.Price)
		}
	})

	t.Run("SL keeps trigger and price", func(t *testing.T) {
		req := base
		req.OrderType = broker.OrderTypeSL
		req.TriggerPrice = dec("500")
		req.Price = dec("499")
		got := MapKiteOrderRequest(req, inst)
		if got.OrderType != "SL" {
			t.Fatalf("order type = %s, want SL", got.OrderType)
		}
		if got.TriggerPrice == nil || !got.TriggerPrice.Equal(decimal.RequireFromString("500")) ||
			got.Price == nil || !got.Price.Equal(decimal.RequireFromString("499")) {
			t.Fatalf("prices wrong: %+v", got)
		}
	})

	t.Run("limit keeps price", func(t *testing.T) {
		req := base
		req.OrderType = broker.OrderTypeLimit
		req.Price = dec("101.25")
		got := MapKiteOrderRequest(req, inst)
		if got.OrderType != "LIMIT" || got.Price == nil || !got.Price.Equal(decimal.RequireFromString("101.25")) {
			t.Fatalf("got %+v", got)
		}
	})

	t.Run("protection never leaks onto plain LIMIT or SL", func(t *testing.T) {
		req := base
		req.OrderType = broker.OrderTypeLimit
		req.Price = dec("100")
		req.ProtectionPrice = dec("90")
		got := MapKiteOrderRequest(req, inst)
		if got.OrderType != "LIMIT" || got.Price == nil || !got.Price.Equal(decimal.RequireFromString("100")) {
			t.Fatalf("limit request must ignore protection: %+v", got)
		}
	})
}

func TestMapKiteStatus(t *testing.T) {
	cases := []struct {
		status string
		filled int32
		qty    int32
		want   broker.OrderStatus
	}{
		{"COMPLETE", 10, 10, broker.StatusFilled},
		{"CANCELLED", 0, 10, broker.StatusCancelled},
		{"REJECTED", 0, 10, broker.StatusRejected},
		{"OPEN", 0, 10, broker.StatusOpen},
		{"PENDING", 0, 10, broker.StatusOpen},
		{"OPEN", 4, 10, broker.StatusPartiallyFilled},
		{"COMPLETE", 0, 0, broker.StatusFilled},
		{"UNKNOWN", 0, 10, broker.StatusOpen},
	}
	for _, c := range cases {
		if got := MapKiteStatus(c.status, c.filled, c.qty); got != c.want {
			t.Errorf("MapKiteStatus(%q, %d, %d) = %s, want %s", c.status, c.filled, c.qty, got, c.want)
		}
	}
}
