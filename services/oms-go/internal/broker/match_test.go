package broker_test

import (
	"testing"

	"github.com/shopspring/decimal"

	"inditradeos/oms-go/internal/broker"
)

func decPtr(t *testing.T, s string) *decimal.Decimal {
	t.Helper()
	d := mustDec(t, s)
	return &d
}

func TestEvaluateMarketWithSlippageAndProtection(t *testing.T) {
	base := broker.MatchInput{
		Side:        broker.SideBuy,
		OrderType:   broker.OrderTypeMarket,
		Quote:       decimal.NewFromInt(100),
		TickSize:    mustDec(t, "0.05"),
		SlippageBps: decimal.NewFromInt(5),
	}
	got, err := broker.EvaluateOrder(base)
	if err != nil {
		t.Fatalf("market buy: %v", err)
	}
	if !got.Filled || !got.Price.Equal(mustDec(t, "100.05")) {
		t.Fatalf("market buy = %+v, want filled @100.05", got)
	}

	sell := base
	sell.Side = broker.SideSell
	got, err = broker.EvaluateOrder(sell)
	if err != nil {
		t.Fatalf("market sell: %v", err)
	}
	if !got.Filled || !got.Price.Equal(mustDec(t, "99.95")) {
		t.Fatalf("market sell = %+v, want filled @99.95", got)
	}

	// Adverse tick rounding: 123.45 * 1.0005 = 123.511725 -> ceil to 123.55.
	roundUp := base
	roundUp.Quote = mustDec(t, "123.45")
	got, _ = broker.EvaluateOrder(roundUp)
	if !got.Filled || !got.Price.Equal(mustDec(t, "123.55")) {
		t.Fatalf("tick rounding buy = %+v, want 123.55", got)
	}
	roundDown := sell
	roundDown.Quote = mustDec(t, "123.45")
	got, _ = broker.EvaluateOrder(roundDown)
	// 123.45 * 0.9995 = 123.388275 -> floor to 123.35.
	if !got.Filled || !got.Price.Equal(mustDec(t, "123.35")) {
		t.Fatalf("tick rounding sell = %+v, want 123.35", got)
	}

	// MPP caps a market buy at protection.
	protected := base
	protected.ProtectionPrice = decPtr(t, "100.00")
	got, _ = broker.EvaluateOrder(protected)
	if !got.Filled || !got.Price.Equal(mustDec(t, "100.00")) {
		t.Fatalf("protected buy = %+v, want 100.00", got)
	}
	// Quote already above protection: protected limit must not fill.
	protected.Quote = mustDec(t, "100.10")
	got, _ = broker.EvaluateOrder(protected)
	if got.Filled {
		t.Fatalf("protected buy above cap filled: %+v", got)
	}

	protectedSell := sell
	protectedSell.ProtectionPrice = decPtr(t, "100.00")
	got, _ = broker.EvaluateOrder(protectedSell)
	if !got.Filled || !got.Price.Equal(mustDec(t, "100.00")) {
		t.Fatalf("protected sell = %+v, want 100.00", got)
	}
	protectedSell.Quote = mustDec(t, "99.90")
	got, _ = broker.EvaluateOrder(protectedSell)
	if got.Filled {
		t.Fatalf("protected sell below floor filled: %+v", got)
	}
}

func TestEvaluateLimitOrders(t *testing.T) {
	in := broker.MatchInput{
		Side:      broker.SideBuy,
		OrderType: broker.OrderTypeLimit,
		Price:     decPtr(t, "100.00"),
		TickSize:  mustDec(t, "0.05"),
	}
	in.Quote = mustDec(t, "100.10")
	if got, _ := broker.EvaluateOrder(in); got.Filled {
		t.Fatalf("buy limit filled above limit: %+v", got)
	}
	in.Quote = mustDec(t, "99.97")
	got, _ := broker.EvaluateOrder(in)
	if !got.Filled || !got.Price.Equal(mustDec(t, "99.95")) {
		t.Fatalf("buy limit = %+v, want fill @99.95", got)
	}
	in.Quote = mustDec(t, "100.00")
	got, _ = broker.EvaluateOrder(in)
	if !got.Filled || !got.Price.Equal(mustDec(t, "100.00")) {
		t.Fatalf("buy limit at limit = %+v, want 100.00", got)
	}

	sell := in
	sell.Side = broker.SideSell
	sell.Price = decPtr(t, "101.00")
	sell.Quote = mustDec(t, "100.95")
	if got, _ := broker.EvaluateOrder(sell); got.Filled {
		t.Fatalf("sell limit filled below limit: %+v", got)
	}
	sell.Quote = mustDec(t, "101.03")
	got, _ = broker.EvaluateOrder(sell)
	if !got.Filled || !got.Price.Equal(mustDec(t, "101.05")) {
		t.Fatalf("sell limit = %+v, want fill @101.05", got)
	}
	sell.Quote = mustDec(t, "101.00")
	got, _ = broker.EvaluateOrder(sell)
	if !got.Filled || !got.Price.Equal(mustDec(t, "101.00")) {
		t.Fatalf("sell limit at limit = %+v, want 101.00", got)
	}
}

func TestEvaluateStopLossAndStopMarket(t *testing.T) {
	slBuy := broker.MatchInput{
		Side:         broker.SideBuy,
		OrderType:    broker.OrderTypeSL,
		Price:        decPtr(t, "106.00"),
		TriggerPrice: decPtr(t, "105.00"),
		TickSize:     mustDec(t, "0.05"),
		Quote:        mustDec(t, "104.95"),
	}
	got, _ := broker.EvaluateOrder(slBuy)
	if got.Triggered || got.Filled {
		t.Fatalf("SL buy triggered before trigger: %+v", got)
	}
	slBuy.Quote = mustDec(t, "105.50")
	got, _ = broker.EvaluateOrder(slBuy)
	if !got.Triggered || !got.Filled || !got.Price.Equal(mustDec(t, "105.50")) {
		t.Fatalf("SL buy after trigger = %+v, want fill @105.50", got)
	}
	// Triggered SL remains a limit even if later quotes fall below trigger.
	slBuy.Triggered = true
	slBuy.Quote = mustDec(t, "106.50")
	got, _ = broker.EvaluateOrder(slBuy)
	if !got.Triggered || got.Filled {
		t.Fatalf("triggered SL buy above limit = %+v, want triggered only", got)
	}
	slBuy.Quote = mustDec(t, "104.25")
	got, _ = broker.EvaluateOrder(slBuy)
	if !got.Triggered || !got.Filled || !got.Price.Equal(mustDec(t, "104.25")) {
		t.Fatalf("already-triggered SL buy below trigger = %+v, want fill", got)
	}

	slSell := broker.MatchInput{
		Side:         broker.SideSell,
		OrderType:    broker.OrderTypeSL,
		Price:        decPtr(t, "94.00"),
		TriggerPrice: decPtr(t, "95.00"),
		TickSize:     mustDec(t, "0.05"),
		Quote:        mustDec(t, "94.95"),
	}
	got, _ = broker.EvaluateOrder(slSell)
	if !got.Triggered || !got.Filled || !got.Price.Equal(mustDec(t, "94.95")) {
		t.Fatalf("SL sell trigger/fill = %+v", got)
	}
	// Gap below trigger and below limit: triggers but does not fill.
	slSell.Quote = mustDec(t, "93.00")
	got, _ = broker.EvaluateOrder(slSell)
	if !got.Triggered || got.Filled {
		t.Fatalf("gapped SL sell = %+v, want triggered only", got)
	}
	slSell.Triggered = true
	slSell.Quote = mustDec(t, "94.00")
	got, _ = broker.EvaluateOrder(slSell)
	if !got.Filled || !got.Price.Equal(mustDec(t, "94.00")) {
		t.Fatalf("triggered SL sell later = %+v", got)
	}

	slm := broker.MatchInput{
		Side:            broker.SideSell,
		OrderType:       broker.OrderTypeSLM,
		TriggerPrice:    decPtr(t, "90.50"),
		ProtectionPrice: decPtr(t, "89.50"),
		TickSize:        mustDec(t, "0.05"),
		SlippageBps:     decimal.NewFromInt(5),
		Quote:           mustDec(t, "90.20"),
	}
	got, _ = broker.EvaluateOrder(slm)
	// 90.20 * 0.9995 = 90.1549 -> floor 90.15, above protection floor.
	if !got.Triggered || !got.Filled || !got.Price.Equal(mustDec(t, "90.15")) {
		t.Fatalf("SL-M sell = %+v, want 90.15", got)
	}
	slm.Triggered = false
	slm.Quote = mustDec(t, "89.40")
	got, _ = broker.EvaluateOrder(slm)
	if !got.Triggered || got.Filled {
		t.Fatalf("protected SL-M sell below protection: %+v", got)
	}
	slm.Triggered = true
	slm.Quote = mustDec(t, "89.50")
	got, _ = broker.EvaluateOrder(slm)
	if !got.Filled || !got.Price.Equal(mustDec(t, "89.50")) {
		t.Fatalf("protected SL-M sell at protection = %+v, want 89.50", got)
	}
}

func TestEvaluateValidation(t *testing.T) {
	good := broker.MatchInput{
		Side: broker.SideBuy, OrderType: broker.OrderTypeMarket,
		Quote: decimal.NewFromInt(100), TickSize: mustDec(t, "0.05"),
	}
	bad := good
	bad.Quote = decimal.Zero
	if _, err := broker.EvaluateOrder(bad); err == nil {
		t.Fatal("expected error for zero quote")
	}
	bad = good
	bad.TickSize = decimal.Zero
	if _, err := broker.EvaluateOrder(bad); err == nil {
		t.Fatal("expected error for zero tick")
	}
	bad = good
	bad.SlippageBps = decimal.NewFromInt(10000)
	if _, err := broker.EvaluateOrder(bad); err == nil {
		t.Fatal("expected error for 10000 bps slippage")
	}
	bad = good
	bad.OrderType = broker.OrderTypeLimit
	if _, err := broker.EvaluateOrder(bad); err == nil {
		t.Fatal("expected error for limit without price")
	}
	bad = good
	bad.OrderType = broker.OrderTypeSLM
	if _, err := broker.EvaluateOrder(bad); err == nil {
		t.Fatal("expected error for SL-M without trigger")
	}
}
