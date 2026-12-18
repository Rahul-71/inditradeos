package broker_test

import (
	"errors"
	"testing"

	"github.com/shopspring/decimal"

	"inditradeos/oms-go/internal/broker"
	"inditradeos/oms-go/internal/instruments"
)

func mustDec(t *testing.T, s string) decimal.Decimal {
	t.Helper()
	d, err := decimal.NewFromString(s)
	if err != nil {
		t.Fatalf("decimal %q: %v", s, err)
	}
	return d
}

func assertDec(t *testing.T, field string, got decimal.Decimal, want string) {
	t.Helper()
	w := mustDec(t, want)
	if !got.Equal(w) {
		t.Fatalf("%s = %s, want %s", field, got.String(), w.String())
	}
}

func TestDefaultScheduleEquityDelivery(t *testing.T) {
	s := broker.DefaultIndianFeeSchedule()
	buy, err := s.Calculate(instruments.ExchangeNSE, instruments.TypeEQ, broker.ProductCNC, broker.SideBuy, decimal.NewFromInt(1000), 100)
	if err != nil {
		t.Fatalf("Calculate buy: %v", err)
	}
	assertDec(t, "buy brokerage", buy.Brokerage, "0")
	assertDec(t, "buy stt", buy.STTCTT, "100")
	assertDec(t, "buy txn", buy.ExchangeTxn, "2.97")
	assertDec(t, "buy sebi", buy.SEBIFee, "0.1")
	assertDec(t, "buy gst", buy.GST, "0.5526")
	assertDec(t, "buy stamp", buy.StampDuty, "15")
	assertDec(t, "buy total", buy.TotalCharges, "118.6226")

	sell, err := s.Calculate(instruments.ExchangeNSE, instruments.TypeEQ, broker.ProductCNC, broker.SideSell, decimal.NewFromInt(1000), 100)
	if err != nil {
		t.Fatalf("Calculate sell: %v", err)
	}
	assertDec(t, "sell brokerage", sell.Brokerage, "0")
	assertDec(t, "sell stt", sell.STTCTT, "100")
	assertDec(t, "sell txn", sell.ExchangeTxn, "2.97")
	assertDec(t, "sell sebi", sell.SEBIFee, "0.1")
	assertDec(t, "sell gst", sell.GST, "0.5526")
	assertDec(t, "sell stamp", sell.StampDuty, "0")
	assertDec(t, "sell total", sell.TotalCharges, "103.6226")
}

func TestDefaultScheduleEquityIntradayAndBSE(t *testing.T) {
	s := broker.DefaultIndianFeeSchedule()
	buy, err := s.Calculate(instruments.ExchangeNSE, instruments.TypeEQ, broker.ProductMIS, broker.SideBuy, decimal.NewFromInt(1000), 100)
	if err != nil {
		t.Fatalf("Calculate: %v", err)
	}
	assertDec(t, "buy brokerage", buy.Brokerage, "20")
	assertDec(t, "buy stt", buy.STTCTT, "0")
	assertDec(t, "buy txn", buy.ExchangeTxn, "2.97")
	assertDec(t, "buy sebi", buy.SEBIFee, "0.1")
	assertDec(t, "buy gst", buy.GST, "4.1526")
	assertDec(t, "buy stamp", buy.StampDuty, "3")
	assertDec(t, "buy total", buy.TotalCharges, "30.2226")

	sell, err := s.Calculate(instruments.ExchangeNSE, instruments.TypeEQ, broker.ProductMIS, broker.SideSell, decimal.NewFromInt(1000), 100)
	if err != nil {
		t.Fatalf("Calculate sell: %v", err)
	}
	assertDec(t, "sell brokerage", sell.Brokerage, "20")
	assertDec(t, "sell stt", sell.STTCTT, "25")
	assertDec(t, "sell txn", sell.ExchangeTxn, "2.97")
	assertDec(t, "sell gst", sell.GST, "4.1526")
	assertDec(t, "sell stamp", sell.StampDuty, "0")
	assertDec(t, "sell total", sell.TotalCharges, "52.2226")

	// BSE intraday charges a slightly higher exchange transaction fee.
	bseSell, err := s.Calculate(instruments.ExchangeBSE, instruments.TypeEQ, broker.ProductMIS, broker.SideSell, decimal.NewFromInt(1000), 100)
	if err != nil {
		t.Fatalf("Calculate BSE: %v", err)
	}
	assertDec(t, "bse txn", bseSell.ExchangeTxn, "3.75")
	assertDec(t, "bse gst", bseSell.GST, "4.293")
	assertDec(t, "bse total", bseSell.TotalCharges, "53.143")

	// Small intraday turnover uses the 0.03% percentage brokerage when below ₹20.
	small, err := s.Calculate(instruments.ExchangeNSE, instruments.TypeEQ, broker.ProductMIS, broker.SideBuy, decimal.NewFromInt(100), 100)
	if err != nil {
		t.Fatalf("Calculate small: %v", err)
	}
	// turnover 10,000 -> 0.03% = 3.00; txn 0.297; sebi 0.01; GST 18% of 3.307 = 0.59526 -> 0.5953; stamp 0.30
	assertDec(t, "small brokerage", small.Brokerage, "3")
	assertDec(t, "small total", small.TotalCharges, "4.2023")
}

func TestDefaultScheduleNSEFO(t *testing.T) {
	s := broker.DefaultIndianFeeSchedule()
	futBuy, err := s.Calculate(instruments.ExchangeNFO, instruments.TypeFUT, broker.ProductNRML, broker.SideBuy, decimal.NewFromInt(100), 50)
	if err != nil {
		t.Fatalf("FUT buy: %v", err)
	}
	// turnover 5000: brokerage 20; txn 0.0865; sebi 0.005; GST 18% of 20.0915 = 3.61647 -> 3.6165; stamp 0.10
	assertDec(t, "fut buy brokerage", futBuy.Brokerage, "20")
	assertDec(t, "fut buy stt", futBuy.STTCTT, "0")
	assertDec(t, "fut buy txn", futBuy.ExchangeTxn, "0.0865")
	assertDec(t, "fut buy sebi", futBuy.SEBIFee, "0.005")
	assertDec(t, "fut buy gst", futBuy.GST, "3.6165")
	assertDec(t, "fut buy stamp", futBuy.StampDuty, "0.1")
	assertDec(t, "fut buy total", futBuy.TotalCharges, "23.808")

	futSell, err := s.Calculate(instruments.ExchangeNFO, instruments.TypeFUT, broker.ProductNRML, broker.SideSell, decimal.NewFromInt(100), 50)
	if err != nil {
		t.Fatalf("FUT sell: %v", err)
	}
	assertDec(t, "fut sell stt", futSell.STTCTT, "1")
	assertDec(t, "fut sell stamp", futSell.StampDuty, "0")
	assertDec(t, "fut sell total", futSell.TotalCharges, "24.708")

	optBuy, err := s.Calculate(instruments.ExchangeNFO, instruments.TypeCE, broker.ProductMIS, broker.SideBuy, decimal.NewFromInt(100), 50)
	if err != nil {
		t.Fatalf("OPT buy: %v", err)
	}
	assertDec(t, "opt buy brokerage", optBuy.Brokerage, "20")
	assertDec(t, "opt buy stt", optBuy.STTCTT, "0")
	assertDec(t, "opt buy txn", optBuy.ExchangeTxn, "1.7515")
	assertDec(t, "opt buy sebi", optBuy.SEBIFee, "0.005")
	assertDec(t, "opt buy gst", optBuy.GST, "3.9162")
	assertDec(t, "opt buy stamp", optBuy.StampDuty, "0.15")
	assertDec(t, "opt buy total", optBuy.TotalCharges, "25.8227")

	optSell, err := s.Calculate(instruments.ExchangeNFO, instruments.TypePE, broker.ProductMIS, broker.SideSell, decimal.NewFromInt(100), 50)
	if err != nil {
		t.Fatalf("OPT sell: %v", err)
	}
	assertDec(t, "opt sell stt", optSell.STTCTT, "5")
	assertDec(t, "opt sell stamp", optSell.StampDuty, "0")
	assertDec(t, "opt sell total", optSell.TotalCharges, "30.6727")
}

func TestDefaultScheduleMCXAndComponentsSum(t *testing.T) {
	s := broker.DefaultIndianFeeSchedule()
	cases := []struct {
		exchange instruments.Exchange
		instType instruments.InstrumentType
		product  broker.ProductType
		side     broker.Side
		price    int64
		qty      int64
	}{
		{instruments.ExchangeMCX, instruments.TypeFUT, broker.ProductNRML, broker.SideBuy, 50000, 1},
		{instruments.ExchangeMCX, instruments.TypeFUT, broker.ProductNRML, broker.SideSell, 50000, 1},
		{instruments.ExchangeMCX, instruments.TypeCE, broker.ProductNRML, broker.SideSell, 500, 10},
		{instruments.ExchangeNFO, instruments.TypePE, broker.ProductMIS, broker.SideSell, 7, 75},
		{instruments.ExchangeNSE, instruments.TypeEQ, broker.ProductCNC, broker.SideBuy, 1, 1},
	}
	for i, tc := range cases {
		ch, err := s.Calculate(tc.exchange, tc.instType, tc.product, tc.side, decimal.NewFromInt(tc.price), tc.qty)
		if err != nil {
			t.Fatalf("case %d: %v", i, err)
		}
		sum := ch.Brokerage.Add(ch.STTCTT).Add(ch.ExchangeTxn).Add(ch.SEBIFee).Add(ch.GST).Add(ch.StampDuty)
		if !sum.Equal(ch.TotalCharges) {
			t.Fatalf("case %d: components %s != total %s", i, sum, ch.TotalCharges)
		}
		for name, v := range map[string]decimal.Decimal{
			"brokerage": ch.Brokerage, "stt": ch.STTCTT, "txn": ch.ExchangeTxn,
			"sebi": ch.SEBIFee, "gst": ch.GST, "stamp": ch.StampDuty, "total": ch.TotalCharges,
		} {
			if v.IsNegative() || !v.Equal(v.Round(4)) {
				t.Fatalf("case %d %s invalid: %s", i, name, v)
			}
		}
	}
}

func TestScheduleRejectsUnsupportedAndInvalid(t *testing.T) {
	s := broker.DefaultIndianFeeSchedule()
	if _, err := s.Calculate(instruments.ExchangeNFO, instruments.TypeEQ, broker.ProductMIS, broker.SideBuy, decimal.NewFromInt(100), 1); !errors.Is(err, broker.ErrUnsupported) {
		t.Fatalf("NFO EQ err = %v, want ErrUnsupported", err)
	}
	if _, err := s.Calculate(instruments.ExchangeBSE, instruments.TypeFUT, broker.ProductNRML, broker.SideBuy, decimal.NewFromInt(100), 1); !errors.Is(err, broker.ErrUnsupported) {
		t.Fatalf("BSE FUT err = %v, want ErrUnsupported", err)
	}
	if _, err := s.Calculate(instruments.ExchangeNSE, instruments.TypeIDX, broker.ProductMIS, broker.SideBuy, decimal.NewFromInt(100), 1); !errors.Is(err, broker.ErrUnsupported) {
		t.Fatalf("NSE IDX err = %v, want ErrUnsupported", err)
	}
	if _, err := s.Calculate(instruments.ExchangeNSE, instruments.TypeEQ, broker.ProductMIS, broker.Side("HOLD"), decimal.NewFromInt(100), 1); !errors.Is(err, broker.ErrInvalidOrder) {
		t.Fatalf("bad side err = %v, want ErrInvalidOrder", err)
	}
	if _, err := s.Calculate(instruments.ExchangeNSE, instruments.TypeEQ, broker.ProductMIS, broker.SideBuy, decimal.Zero, 1); !errors.Is(err, broker.ErrInvalidOrder) {
		t.Fatalf("zero price err = %v, want ErrInvalidOrder", err)
	}
	if _, err := s.Calculate(instruments.ExchangeNSE, instruments.TypeEQ, broker.ProductMIS, broker.SideBuy, decimal.NewFromInt(100), 0); !errors.Is(err, broker.ErrInvalidOrder) {
		t.Fatalf("zero qty err = %v, want ErrInvalidOrder", err)
	}
}
