package instruments

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/shopspring/decimal"
)

var canonicalHeaders = []string{
	"exchange",
	"tradingsymbol",
	"name",
	"instrument_type",
	"underlying",
	"expiry_date",
	"strike_price",
	"option_type",
	"lot_size",
	"tick_size",
	"freeze_quantity",
}

// LoadCSV parses a canonical instrument-master CSV. Required headers are
// exchange, tradingsymbol and instrument_type; the rest may be omitted and
// take defaults (lot_size=1, tick_size=0.05, freeze_quantity=0, blank name).
// Extra unknown columns are ignored. Dates are YYYY-MM-DD.
func LoadCSV(r io.Reader) ([]Record, error) {
	cr := csv.NewReader(r)
	cr.TrimLeadingSpace = true
	cr.ReuseRecord = false

	header, err := cr.Read()
	if err != nil {
		if errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("%w: empty CSV", ErrInvalidRecord)
		}
		return nil, fmt.Errorf("instruments: read header: %w", err)
	}
	if len(header) > 0 {
		header[0] = strings.TrimPrefix(header[0], "\ufeff")
	}

	col := make(map[string]int, len(header))
	for i, h := range header {
		key := strings.ToLower(strings.TrimSpace(h))
		if key == "" {
			continue
		}
		if _, exists := col[key]; exists {
			return nil, fmt.Errorf("%w: duplicate header %q", ErrInvalidRecord, key)
		}
		col[key] = i
	}
	for _, required := range []string{"exchange", "tradingsymbol", "instrument_type"} {
		if _, ok := col[required]; !ok {
			return nil, fmt.Errorf("%w: missing required header %q", ErrInvalidRecord, required)
		}
	}
	// Reject files that accidentally use non-canonical columns for core data.
	for key := range col {
		if key != "exchange" && key != "tradingsymbol" && key != "name" &&
			key != "instrument_type" && key != "underlying" && key != "expiry_date" &&
			key != "strike_price" && key != "option_type" && key != "lot_size" &&
			key != "tick_size" && key != "freeze_quantity" {
			// Additional provider columns are allowed and ignored.
			continue
		}
	}

	var records []Record
	seen := make(map[string]struct{})
	for line := 2; ; line++ {
		row, err := cr.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("instruments: CSV line %d: %w", line, err)
		}
		rec, err := parseRow(row, col)
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", line, err)
		}
		if err := rec.Validate(); err != nil {
			return nil, fmt.Errorf("line %d: %w", line, err)
		}
		key := string(rec.Exchange) + "\x00" + rec.TradingSymbol
		if _, dup := seen[key]; dup {
			return nil, fmt.Errorf("line %d: %w: %s %s", line, ErrDuplicateInstrument, rec.Exchange, rec.TradingSymbol)
		}
		seen[key] = struct{}{}
		records = append(records, rec)
	}
	if len(records) == 0 {
		return nil, fmt.Errorf("%w: CSV contains no instrument rows", ErrInvalidRecord)
	}
	return records, nil
}

func parseRow(row []string, col map[string]int) (Record, error) {
	get := func(name string) string {
		idx, ok := col[name]
		if !ok || idx >= len(row) {
			return ""
		}
		return strings.TrimSpace(row[idx])
	}

	var rec Record
	rec.Exchange = Exchange(get("exchange"))
	rec.TradingSymbol = get("tradingsymbol")
	rec.Name = get("name")
	rec.InstrumentType = InstrumentType(get("instrument_type"))
	rec.Underlying = get("underlying")
	rec.OptionType = OptionType(get("option_type"))

	if raw := get("expiry_date"); raw != "" {
		t, err := time.Parse(DateLayout, raw)
		if err != nil {
			return Record{}, fmt.Errorf("%w: expiry_date %q must be YYYY-MM-DD", ErrInvalidRecord, raw)
		}
		rec.ExpiryDate = ptrTime(t)
	}
	if raw := get("strike_price"); raw != "" {
		d, err := decimal.NewFromString(raw)
		if err != nil {
			return Record{}, fmt.Errorf("%w: strike_price %q is not a decimal", ErrInvalidRecord, raw)
		}
		rec.StrikePrice = &d
	}
	if raw := get("lot_size"); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n <= 0 {
			return Record{}, fmt.Errorf("%w: lot_size %q must be a positive integer", ErrInvalidRecord, raw)
		}
		rec.LotSize = n
	}
	if raw := get("tick_size"); raw != "" {
		d, err := decimal.NewFromString(raw)
		if err != nil || !d.IsPositive() {
			return Record{}, fmt.Errorf("%w: tick_size %q must be a positive decimal", ErrInvalidRecord, raw)
		}
		rec.TickSize = d
	}
	if raw := get("freeze_quantity"); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return Record{}, fmt.Errorf("%w: freeze_quantity %q is not an integer", ErrInvalidRecord, raw)
		}
		rec.FreezeQuantity = n
	}
	return rec, nil
}
