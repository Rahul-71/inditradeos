// Package instruments parses, validates, synchronises and resolves the
// canonical Indian instrument master (NSE / BSE / NFO / MCX).
package instruments

import (
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/shopspring/decimal"
)

type Exchange string

const (
	ExchangeNSE Exchange = "NSE"
	ExchangeBSE Exchange = "BSE"
	ExchangeNFO Exchange = "NFO"
	ExchangeMCX Exchange = "MCX"
)

type InstrumentType string

const (
	TypeEQ  InstrumentType = "EQ"
	TypeIDX InstrumentType = "IDX"
	TypeFUT InstrumentType = "FUT"
	TypeCE  InstrumentType = "CE"
	TypePE  InstrumentType = "PE"
)

type OptionType string

const (
	OptionCE OptionType = "CE"
	OptionPE OptionType = "PE"
)

var (
	ErrInvalidRecord       = errors.New("instruments: invalid record")
	ErrDuplicateInstrument = errors.New("instruments: duplicate exchange+symbol in snapshot")
	ErrInstrumentNotFound  = errors.New("instruments: not found")
)

const DateLayout = "2006-01-02"

// Record is one canonical instrument row. Derivative-specific fields are nil
// or empty for instruments where they do not apply.
type Record struct {
	Exchange       Exchange
	TradingSymbol  string
	Name           string
	InstrumentType InstrumentType
	Underlying     string
	ExpiryDate     *time.Time
	StrikePrice    *decimal.Decimal
	OptionType     OptionType
	LotSize        int64
	TickSize       decimal.Decimal
	FreezeQuantity int64
}

// Instrument is a persisted record including its database id.
type Instrument struct {
	ID int64
	Record
	IsActive     bool
	LastSyncedAt time.Time
}

func validExchange(e Exchange) bool {
	switch e {
	case ExchangeNSE, ExchangeBSE, ExchangeNFO, ExchangeMCX:
		return true
	}
	return false
}

func validInstrumentType(t InstrumentType) bool {
	switch t {
	case TypeEQ, TypeIDX, TypeFUT, TypeCE, TypePE:
		return true
	}
	return false
}

// Validate normalises and checks a record against the instrument table's
// domain rules before it reaches PostgreSQL.
func (r *Record) Validate() error {
	r.Exchange = Exchange(strings.ToUpper(strings.TrimSpace(string(r.Exchange))))
	if !validExchange(r.Exchange) {
		return fmt.Errorf("%w: unsupported exchange %q", ErrInvalidRecord, r.Exchange)
	}
	r.TradingSymbol = strings.TrimSpace(r.TradingSymbol)
	if r.TradingSymbol == "" || utf8.RuneCountInString(r.TradingSymbol) > 64 {
		return fmt.Errorf("%w: tradingsymbol must be 1-64 characters", ErrInvalidRecord)
	}
	r.Name = strings.TrimSpace(r.Name)
	r.InstrumentType = InstrumentType(strings.ToUpper(strings.TrimSpace(string(r.InstrumentType))))
	if !validInstrumentType(r.InstrumentType) {
		return fmt.Errorf("%w: %s: unsupported instrument_type %q", ErrInvalidRecord, r.TradingSymbol, r.InstrumentType)
	}
	r.Underlying = strings.ToUpper(strings.TrimSpace(r.Underlying))
	r.OptionType = OptionType(strings.ToUpper(strings.TrimSpace(string(r.OptionType))))

	if r.LotSize == 0 {
		r.LotSize = 1
	}
	if r.LotSize <= 0 || r.LotSize > 2147483647 {
		return fmt.Errorf("%w: %s: lot_size must be between 1 and 2147483647", ErrInvalidRecord, r.TradingSymbol)
	}
	if r.TickSize.IsZero() {
		r.TickSize = decimal.RequireFromString("0.0500")
	}
	if !r.TickSize.IsPositive() || r.TickSize.GreaterThanOrEqual(decimal.New(1, 14)) {
		return fmt.Errorf("%w: %s: tick_size must be positive and fit NUMERIC(18,4)", ErrInvalidRecord, r.TradingSymbol)
	}
	if !r.TickSize.Equal(r.TickSize.Round(4)) {
		return fmt.Errorf("%w: %s: tick_size supports at most 4 decimal places", ErrInvalidRecord, r.TradingSymbol)
	}
	if r.FreezeQuantity < 0 {
		return fmt.Errorf("%w: %s: freeze_quantity must be non-negative", ErrInvalidRecord, r.TradingSymbol)
	}
	if r.StrikePrice != nil {
		if !r.StrikePrice.IsPositive() || r.StrikePrice.GreaterThanOrEqual(decimal.New(1, 14)) {
			return fmt.Errorf("%w: %s: strike_price must be positive and fit NUMERIC(18,4)", ErrInvalidRecord, r.TradingSymbol)
		}
		if !r.StrikePrice.Equal(r.StrikePrice.Round(4)) {
			return fmt.Errorf("%w: %s: strike_price supports at most 4 decimal places", ErrInvalidRecord, r.TradingSymbol)
		}
	}
	if r.ExpiryDate != nil {
		y, m, d := r.ExpiryDate.Date()
		r.ExpiryDate = ptrTime(time.Date(y, m, d, 0, 0, 0, 0, time.UTC))
	}

	switch r.InstrumentType {
	case TypeEQ, TypeIDX:
		if r.Underlying != "" || r.ExpiryDate != nil || r.StrikePrice != nil || r.OptionType != "" {
			return fmt.Errorf("%w: %s: EQ/IDX must not carry derivative fields", ErrInvalidRecord, r.TradingSymbol)
		}
	case TypeFUT:
		if r.Underlying == "" || r.ExpiryDate == nil || r.StrikePrice != nil || r.OptionType != "" {
			return fmt.Errorf("%w: %s: FUT requires underlying and expiry and must not carry strike/option_type", ErrInvalidRecord, r.TradingSymbol)
		}
	case TypeCE, TypePE:
		if r.OptionType == "" {
			r.OptionType = OptionType(r.InstrumentType)
		}
		if r.OptionType != OptionType(r.InstrumentType) {
			return fmt.Errorf("%w: %s: option_type must match instrument_type", ErrInvalidRecord, r.TradingSymbol)
		}
		if r.Underlying == "" || r.ExpiryDate == nil || r.StrikePrice == nil {
			return fmt.Errorf("%w: %s: options require underlying, expiry_date and strike_price", ErrInvalidRecord, r.TradingSymbol)
		}
	}
	return nil
}

func ptrTime(t time.Time) *time.Time { return &t }
