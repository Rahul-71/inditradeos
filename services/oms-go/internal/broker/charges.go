package broker

import (
	"fmt"

	"github.com/shopspring/decimal"

	"inditradeos/oms-go/internal/instruments"
)

// FeeRates describes one statutory schedule. Rates are fractional (0.001 is
// 0.1%), never floating point. BrokerageFlat and BrokerageRate may both be
// non-zero, in which case brokerage is min(flat, turnover * rate).
type FeeRates struct {
	BrokerageFlat decimal.Decimal
	BrokerageRate decimal.Decimal
	STTBuy        decimal.Decimal
	STTSell       decimal.Decimal
	ExchangeRate  decimal.Decimal
	SEBIRate      decimal.Decimal
	GSTRate       decimal.Decimal
	StampBuy      decimal.Decimal
}

// FeeSchedule groups Indian statutory schedules. Defaults are exposed as
// data so rates can be revised without touching matching/ledger code.
type FeeSchedule struct {
	EquityDeliveryNSE FeeRates
	EquityDeliveryBSE FeeRates
	EquityIntradayNSE FeeRates
	EquityIntradayBSE FeeRates
	NSEFutures        FeeRates
	NSEOptions        FeeRates
	MCXFutures        FeeRates
	MCXOptions        FeeRates
}

func d(s string) decimal.Decimal { return decimal.RequireFromString(s) }

// DefaultIndianFeeSchedule returns the discount-broker statutory schedule
// used by PaperBroker:
//
//   - Equity delivery: zero brokerage; STT 0.1% both sides; stamp 0.015% buy;
//     NSE txn 0.00297% / BSE txn 0.00375%.
//   - Equity intraday (MIS): brokerage min(₹20, 0.03%); STT 0.025% sell;
//     stamp 0.003% buy.
//   - NSE F&O: ₹20 brokerage per fill; futures STT 0.02% sell (0.00173% txn);
//     options STT 0.1% sell on premium (0.03503% txn); stamp 0.002%/0.003% buy.
//   - MCX: ₹20 brokerage per fill; futures CTT 0.01% sell, txn 0.0026%, stamp
//     0.002% buy; options CTT 0.05% sell on premium, txn 0.0418%, stamp 0.003%
//     buy.
//   - All segments: SEBI fee 0.0001% (₹10/crore) and 18% GST on brokerage +
//     exchange transaction fee + SEBI fee.
//
// Every component is rounded half-away-from-zero to 4 decimal places before
// summation, and GST is computed on the rounded brokerage + txn + SEBI base.
func DefaultIndianFeeSchedule() FeeSchedule {
	sebi := d("0.000001")
	gst := d("0.18")

	equity := func(exchangeTxn string, intraday bool) FeeRates {
		if intraday {
			return FeeRates{
				BrokerageFlat: d("20"),
				BrokerageRate: d("0.0003"),
				STTSell:       d("0.00025"),
				ExchangeRate:  d(exchangeTxn),
				SEBIRate:      sebi,
				GSTRate:       gst,
				StampBuy:      d("0.00003"),
			}
		}
		return FeeRates{
			STTBuy:       d("0.001"),
			STTSell:      d("0.001"),
			ExchangeRate: d(exchangeTxn),
			SEBIRate:     sebi,
			GSTRate:      gst,
			StampBuy:     d("0.00015"),
		}
	}

	return FeeSchedule{
		EquityDeliveryNSE: equity("0.0000297", false),
		EquityDeliveryBSE: equity("0.0000375", false),
		EquityIntradayNSE: equity("0.0000297", true),
		EquityIntradayBSE: equity("0.0000375", true),
		NSEFutures: FeeRates{
			BrokerageFlat: d("20"),
			STTSell:       d("0.0002"),
			ExchangeRate:  d("0.0000173"),
			SEBIRate:      sebi,
			GSTRate:       gst,
			StampBuy:      d("0.00002"),
		},
		NSEOptions: FeeRates{
			BrokerageFlat: d("20"),
			STTSell:       d("0.001"),
			ExchangeRate:  d("0.0003503"),
			SEBIRate:      sebi,
			GSTRate:       gst,
			StampBuy:      d("0.00003"),
		},
		MCXFutures: FeeRates{
			BrokerageFlat: d("20"),
			STTSell:       d("0.0001"),
			ExchangeRate:  d("0.000026"),
			SEBIRate:      sebi,
			GSTRate:       gst,
			StampBuy:      d("0.00002"),
		},
		MCXOptions: FeeRates{
			BrokerageFlat: d("20"),
			STTSell:       d("0.0005"),
			ExchangeRate:  d("0.000418"),
			SEBIRate:      sebi,
			GSTRate:       gst,
			StampBuy:      d("0.00003"),
		},
	}
}

func (s FeeSchedule) ratesFor(exchange instruments.Exchange, instType instruments.InstrumentType, product ProductType) (FeeRates, error) {
	switch exchange {
	case instruments.ExchangeNSE:
		if instType != instruments.TypeEQ {
			return FeeRates{}, fmt.Errorf("%w: NSE only supports EQ in PaperBroker (use NFO for derivatives)", ErrUnsupported)
		}
		if product == ProductMIS {
			return s.EquityIntradayNSE, nil
		}
		if product == ProductCNC || product == ProductNRML {
			return s.EquityDeliveryNSE, nil
		}
	case instruments.ExchangeBSE:
		if instType != instruments.TypeEQ {
			return FeeRates{}, fmt.Errorf("%w: BSE %s is not enabled in the default fee schedule", ErrUnsupported, instType)
		}
		if product == ProductMIS {
			return s.EquityIntradayBSE, nil
		}
		if product == ProductCNC || product == ProductNRML {
			return s.EquityDeliveryBSE, nil
		}
	case instruments.ExchangeNFO:
		switch instType {
		case instruments.TypeFUT:
			return s.NSEFutures, nil
		case instruments.TypeCE, instruments.TypePE:
			return s.NSEOptions, nil
		default:
			return FeeRates{}, fmt.Errorf("%w: NFO only supports FUT/CE/PE", ErrUnsupported)
		}
	case instruments.ExchangeMCX:
		switch instType {
		case instruments.TypeFUT:
			return s.MCXFutures, nil
		case instruments.TypeCE, instruments.TypePE:
			return s.MCXOptions, nil
		default:
			return FeeRates{}, fmt.Errorf("%w: MCX only supports FUT/CE/PE", ErrUnsupported)
		}
	}
	return FeeRates{}, fmt.Errorf("%w: exchange %s instrument %s product %s", ErrUnsupported, exchange, instType, product)
}

func roundMoney(v decimal.Decimal) decimal.Decimal {
	return v.Round(4)
}

// Calculate computes the statutory charge breakdown for a fill at price and
// quantity. Turnover is price * quantity (for options, the premium value).
func (s FeeSchedule) Calculate(
	exchange instruments.Exchange,
	instType instruments.InstrumentType,
	product ProductType,
	side Side,
	price decimal.Decimal,
	quantity int64,
) (Charges, error) {
	if side != SideBuy && side != SideSell {
		return Charges{}, fmt.Errorf("%w: invalid side %q", ErrInvalidOrder, side)
	}
	if !price.IsPositive() || quantity <= 0 {
		return Charges{}, fmt.Errorf("%w: price and quantity must be positive", ErrInvalidOrder)
	}
	rates, err := s.ratesFor(exchange, instType, product)
	if err != nil {
		return Charges{}, err
	}
	if err := validateRates(rates); err != nil {
		return Charges{}, err
	}

	turnover := price.Mul(decimal.NewFromInt(quantity))

	rawBrokerage := rates.BrokerageFlat
	if rates.BrokerageRate.IsPositive() {
		pct := turnover.Mul(rates.BrokerageRate)
		if rawBrokerage.IsZero() || pct.LessThan(rawBrokerage) {
			rawBrokerage = pct
		}
	}
	brokerage := roundMoney(rawBrokerage)

	sttRate := rates.STTBuy
	stampRate := rates.StampBuy
	if side == SideSell {
		sttRate = rates.STTSell
		stampRate = decimal.Zero
	}
	stt := roundMoney(turnover.Mul(sttRate))
	exchangeTxn := roundMoney(turnover.Mul(rates.ExchangeRate))
	sebi := roundMoney(turnover.Mul(rates.SEBIRate))
	gstBase := brokerage.Add(exchangeTxn).Add(sebi)
	gst := roundMoney(gstBase.Mul(rates.GSTRate))
	stamp := roundMoney(turnover.Mul(stampRate))

	total := brokerage.Add(stt).Add(exchangeTxn).Add(sebi).Add(gst).Add(stamp)
	return Charges{
		Brokerage:    brokerage,
		STTCTT:       stt,
		ExchangeTxn:  exchangeTxn,
		SEBIFee:      sebi,
		GST:          gst,
		StampDuty:    stamp,
		TotalCharges: total,
	}, nil
}

func validateRates(r FeeRates) error {
	values := []decimal.Decimal{
		r.BrokerageFlat, r.BrokerageRate, r.STTBuy, r.STTSell,
		r.ExchangeRate, r.SEBIRate, r.GSTRate, r.StampBuy,
	}
	for _, v := range values {
		if v.IsNegative() {
			return fmt.Errorf("%w: fee rates must be non-negative", ErrUnsupported)
		}
	}
	return nil
}
