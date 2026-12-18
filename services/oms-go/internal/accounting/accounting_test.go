package accounting_test

import (
	"testing"

	"github.com/shopspring/decimal"

	"inditradeos/oms-go/internal/accounting"
)

func dec(t *testing.T, s string) decimal.Decimal {
	t.Helper()
	d, err := decimal.NewFromString(s)
	if err != nil {
		t.Fatalf("decimal %q: %v", s, err)
	}
	return d
}

func assertDec(t *testing.T, name string, got decimal.Decimal, want string) {
	t.Helper()
	w := dec(t, want)
	if !got.Equal(w) {
		t.Fatalf("%s = %s, want %s", name, got.StringFixed(4), want)
	}
}

func assertAvg(t *testing.T, name string, got *decimal.Decimal, want string) {
	t.Helper()
	if want == "" {
		if got != nil {
			t.Fatalf("%s = %s, want nil", name, got.StringFixed(4))
		}
		return
	}
	if got == nil {
		t.Fatalf("%s = nil, want %s", name, want)
	}
	assertDec(t, name, *got, want)
}

func TestApplyPositionMathWeightedAverageAndRealizedPnl(t *testing.T) {
	// Open long 10 @ 100.
	pos, delta := accounting.ApplyPositionMath(accounting.PositionState{}, accounting.SideBuy, 10, dec(t, "100"))
	if pos.NetQty != 10 {
		t.Fatalf("net = %d", pos.NetQty)
	}
	assertAvg(t, "avg", pos.AvgPrice, "100.0000")
	assertDec(t, "initial realized", delta, "0")
	assertDec(t, "cumulative realized", pos.RealizedPnL, "0")

	// Scale in long 5 @ 103 -> weighted avg (1000 + 515) / 15 = 101.0000.
	pos, delta = accounting.ApplyPositionMath(pos, accounting.SideBuy, 5, dec(t, "103"))
	if pos.NetQty != 15 {
		t.Fatalf("net = %d", pos.NetQty)
	}
	assertAvg(t, "avg", pos.AvgPrice, "101.0000")
	assertDec(t, "scale-in realized", delta, "0")

	// Partial sell 6 @ 110 -> realized 6 * (110 - 101) = 54; avg unchanged 101.
	pos, delta = accounting.ApplyPositionMath(pos, accounting.SideSell, 6, dec(t, "110"))
	if pos.NetQty != 9 {
		t.Fatalf("net = %d", pos.NetQty)
	}
	assertAvg(t, "avg", pos.AvgPrice, "101.0000")
	assertDec(t, "partial sell realized", delta, "54.0000")
	assertDec(t, "cumulative realized", pos.RealizedPnL, "54.0000")

	// Sell 5 @ 99 -> realized 5 * (99 - 101) = -10; cumulative 44.
	pos, delta = accounting.ApplyPositionMath(pos, accounting.SideSell, 5, dec(t, "99"))
	assertDec(t, "losing sell realized", delta, "-10.0000")
	assertDec(t, "cumulative realized", pos.RealizedPnL, "44.0000")
	if pos.NetQty != 4 {
		t.Fatalf("net = %d", pos.NetQty)
	}

	// Close remaining 4 @ 102 -> realized 4; flat shape clears avg.
	pos, delta = accounting.ApplyPositionMath(pos, accounting.SideSell, 4, dec(t, "102"))
	if pos.NetQty != 0 {
		t.Fatalf("net = %d, want flat", pos.NetQty)
	}
	assertAvg(t, "flat avg", pos.AvgPrice, "")
	assertDec(t, "closing realized", delta, "4.0000")
	assertDec(t, "final cumulative realized", pos.RealizedPnL, "48.0000")

	// Reopen short 4 @ 200 from flat.
	pos, delta = accounting.ApplyPositionMath(pos, accounting.SideSell, 4, dec(t, "200"))
	if pos.NetQty != -4 {
		t.Fatalf("short net = %d", pos.NetQty)
	}
	assertAvg(t, "short avg", pos.AvgPrice, "200.0000")
	assertDec(t, "short open realized", delta, "0")
}

func TestApplyPositionMathShortCoverAndFlip(t *testing.T) {
	pos, _ := accounting.ApplyPositionMath(accounting.PositionState{}, accounting.SideSell, 10, dec(t, "150"))
	assertAvg(t, "short avg", pos.AvgPrice, "150.0000")

	// Cover 4 at 140 -> profit 4 * (150 - 140) = 40.
	pos, delta := accounting.ApplyPositionMath(pos, accounting.SideBuy, 4, dec(t, "140"))
	assertDec(t, "cover profit", delta, "40.0000")
	assertAvg(t, "short avg after cover", pos.AvgPrice, "150.0000")
	if pos.NetQty != -6 {
		t.Fatalf("net = %d", pos.NetQty)
	}

	// Buy 10 at 160 -> covers 6 (loss 6 * (150 - 160) = -60) and flips long 4 @ 160.
	pos, delta = accounting.ApplyPositionMath(pos, accounting.SideBuy, 10, dec(t, "160"))
	assertDec(t, "cover loss on flip", delta, "-60.0000")
	if pos.NetQty != 4 {
		t.Fatalf("net after flip = %d", pos.NetQty)
	}
	assertAvg(t, "flipped long avg", pos.AvgPrice, "160.0000")
}

func TestRequiredMarginAndUnrealized(t *testing.T) {
	avg100 := dec(t, "100")
	avgShort := dec(t, "100.125")
	assertDec(t, "MIS margin", accounting.RequiredMargin(accounting.ProductMIS, 10, &avg100), "200.0000")
	assertDec(t, "CNC margin", accounting.RequiredMargin(accounting.ProductCNC, 10, &avg100), "1000.0000")
	assertDec(t, "NRML margin", accounting.RequiredMargin(accounting.ProductNRML, 3, &avgShort), "300.3750")
	assertDec(t, "short MIS margin", accounting.RequiredMargin(accounting.ProductMIS, -5, &avgShort), "100.1250")
	assertDec(t, "flat margin", accounting.RequiredMargin(accounting.ProductCNC, 0, &avg100), "0")

	assertDec(t, "long unrealized profit", accounting.UnrealizedPnL(10, avg100, dec(t, "105.5")), "55.0000")
	assertDec(t, "long unrealized loss", accounting.UnrealizedPnL(10, avg100, dec(t, "95")), "-50.0000")
	assertDec(t, "short unrealized profit", accounting.UnrealizedPnL(-5, avg100, dec(t, "90")), "50.0000")
	assertDec(t, "short unrealized loss", accounting.UnrealizedPnL(-5, avg100, dec(t, "110")), "-50.0000")
	assertDec(t, "flat unrealized", accounting.UnrealizedPnL(0, avg100, dec(t, "120")), "0")
}

func TestChargesNormalize(t *testing.T) {
	c := accounting.Charges{
		Brokerage:   dec(t, "1.0000"),
		STTCTT:      dec(t, "2.0000"),
		ExchangeTxn: dec(t, "0.5000"),
		SEBIFee:     dec(t, "0.1000"),
		GST:         dec(t, "0.2700"),
		StampDuty:   dec(t, "0.1300"),
	}
	if err := c.Normalize(); err != nil {
		t.Fatalf("Normalize: %v", err)
	}
	assertDec(t, "total computed", c.TotalCharges, "4.0000")

	bad := accounting.Charges{Brokerage: dec(t, "1"), TotalCharges: dec(t, "2")}
	if err := bad.Normalize(); err == nil {
		t.Fatal("expected mismatch error")
	}
	neg := accounting.Charges{Brokerage: dec(t, "-1")}
	if err := neg.Normalize(); err == nil {
		t.Fatal("expected negative component error")
	}
}
