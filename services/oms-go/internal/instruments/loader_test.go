package instruments_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/shopspring/decimal"

	"inditradeos/oms-go/internal/instruments"
)

func TestLoadCSVCanonical(t *testing.T) {
	csv := "\ufeffexchange,tradingsymbol,name,instrument_type,underlying,expiry_date,strike_price,option_type,lot_size,tick_size,freeze_quantity,last_price\n" +
		"NSE,RELIANCE,Reliance Industries,EQ,,,,,,,100,2850.50\n" +
		"nfo,NIFTY26JANFUT,NIFTY Fut,FUT,NIFTY,2026-01-29,,,25,0.05,1800,0\n" +
		"NFO,NIFTY2612925000CE,NIFTY CE,CE,nifty,2026-01-29,25000,ce,75,,,0\n"
	records, err := instruments.LoadCSV(strings.NewReader(csv))
	if err != nil {
		t.Fatalf("LoadCSV: %v", err)
	}
	if len(records) != 3 {
		t.Fatalf("len = %d, want 3", len(records))
	}
	eq := records[0]
	if eq.Exchange != instruments.ExchangeNSE || eq.InstrumentType != instruments.TypeEQ {
		t.Fatalf("eq parsed wrong: %+v", eq)
	}
	if !eq.TickSize.Equal(decimal.RequireFromString("0.05")) || eq.LotSize != 1 {
		t.Fatalf("defaults not applied: tick=%s lot=%d", eq.TickSize, eq.LotSize)
	}
	if eq.FreezeQuantity != 100 {
		t.Fatalf("freeze = %d, want 100", eq.FreezeQuantity)
	}
	fut := records[1]
	if fut.Exchange != instruments.ExchangeNFO || fut.InstrumentType != instruments.TypeFUT ||
		fut.Underlying != "NIFTY" || fut.ExpiryDate == nil || fut.ExpiryDate.Format(instruments.DateLayout) != "2026-01-29" {
		t.Fatalf("fut parsed wrong: %+v", fut)
	}
	ce := records[2]
	if ce.OptionType != instruments.OptionCE || ce.StrikePrice == nil ||
		!ce.StrikePrice.Equal(decimal.NewFromInt(25000)) || ce.LotSize != 75 || ce.TickSize.String() != "0.05" {
		t.Fatalf("ce parsed wrong: %+v", ce)
	}
}

func TestLoadCSVRejectsBadInput(t *testing.T) {
	cases := []struct {
		name string
		csv  string
		want error
	}{
		{
			"empty",
			"",
			instruments.ErrInvalidRecord,
		},
		{
			"missing required header",
			"exchange,tradingsymbol\nNSE,INFY\n",
			instruments.ErrInvalidRecord,
		},
		{
			"duplicate header",
			"exchange,tradingsymbol,instrument_type,exchange\nNSE,INFY,EQ,NSE\n",
			instruments.ErrInvalidRecord,
		},
		{
			"bad exchange",
			"exchange,tradingsymbol,instrument_type\nNYSE,INFY,EQ\n",
			instruments.ErrInvalidRecord,
		},
		{
			"bad type",
			"exchange,tradingsymbol,instrument_type\nNSE,INFY,STOCK\n",
			instruments.ErrInvalidRecord,
		},
		{
			"eq with strike",
			"exchange,tradingsymbol,instrument_type,strike_price\nNSE,INFY,EQ,100\n",
			instruments.ErrInvalidRecord,
		},
		{
			"future missing expiry",
			"exchange,tradingsymbol,instrument_type,underlying\nNFO,NIFTYFUT,FUT,NIFTY\n",
			instruments.ErrInvalidRecord,
		},
		{
			"option missing strike",
			"exchange,tradingsymbol,instrument_type,underlying,expiry_date\nNFO,NIFTYCE,CE,NIFTY,2026-01-29\n",
			instruments.ErrInvalidRecord,
		},
		{
			"option type mismatch",
			"exchange,tradingsymbol,instrument_type,underlying,expiry_date,strike_price,option_type\nNFO,NIFTYCE,CE,NIFTY,2026-01-29,25000,PE\n",
			instruments.ErrInvalidRecord,
		},
		{
			"bad expiry",
			"exchange,tradingsymbol,instrument_type,underlying,expiry_date\nNFO,NIFTYFUT,FUT,NIFTY,29-01-2026\n",
			instruments.ErrInvalidRecord,
		},
		{
			"bad lot",
			"exchange,tradingsymbol,instrument_type,lot_size\nNSE,INFY,EQ,0\n",
			instruments.ErrInvalidRecord,
		},
		{
			"too many decimals",
			"exchange,tradingsymbol,instrument_type,tick_size\nNSE,INFY,EQ,0.00001\n",
			instruments.ErrInvalidRecord,
		},
		{
			"duplicate symbol",
			"exchange,tradingsymbol,instrument_type\nNSE,INFY,EQ\nNSE,INFY,EQ\n",
			instruments.ErrDuplicateInstrument,
		},
		{
			"no rows",
			"exchange,tradingsymbol,instrument_type\n",
			instruments.ErrInvalidRecord,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := instruments.LoadCSV(strings.NewReader(tc.csv))
			if err == nil {
				t.Fatal("expected error")
			}
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestRecordValidateNormalises(t *testing.T) {
	var r instruments.Record
	r.Exchange = " nse "
	r.TradingSymbol = "  INFY "
	r.InstrumentType = " eq "
	if err := r.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if r.Exchange != instruments.ExchangeNSE || r.TradingSymbol != "INFY" || r.LotSize != 1 || r.TickSize.String() != "0.05" {
		t.Fatalf("record not normalised: %+v", r)
	}
}
