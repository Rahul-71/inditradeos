package instruments

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/shopspring/decimal"
)

// Store reads the instrument master from PostgreSQL.
type Store struct {
	pool *pgxpool.Pool
}

func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool}
}

const instrumentSelect = `
	SELECT id, exchange::text, tradingsymbol, name, instrument_type::text,
	       COALESCE(underlying, ''), expiry_date::text, strike_price::text,
	       COALESCE(option_type::text, ''), lot_size, tick_size::text,
	       freeze_quantity, is_active, last_synced_at
	FROM instruments
`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanInstrument(row rowScanner) (Instrument, error) {
	var (
		inst       Instrument
		exchange   string
		instType   string
		underlying string
		expiry     sql.NullString
		strike     sql.NullString
		optionType string
		tick       string
	)
	err := row.Scan(
		&inst.ID, &exchange, &inst.TradingSymbol, &inst.Name, &instType,
		&underlying, &expiry, &strike, &optionType, &inst.LotSize, &tick,
		&inst.FreezeQuantity, &inst.IsActive, &inst.LastSyncedAt,
	)
	if err != nil {
		return Instrument{}, err
	}
	inst.Exchange = Exchange(exchange)
	inst.InstrumentType = InstrumentType(instType)
	inst.Underlying = underlying
	inst.OptionType = OptionType(optionType)
	if expiry.Valid {
		t, err := time.Parse(DateLayout, expiry.String)
		if err != nil {
			return Instrument{}, fmt.Errorf("instruments: parse expiry %q: %w", expiry.String, err)
		}
		inst.ExpiryDate = ptrTime(t)
	}
	if strike.Valid {
		d, err := decimal.NewFromString(strike.String)
		if err != nil {
			return Instrument{}, fmt.Errorf("instruments: parse strike %q: %w", strike.String, err)
		}
		inst.StrikePrice = &d
	}
	inst.TickSize, err = decimal.NewFromString(tick)
	if err != nil {
		return Instrument{}, fmt.Errorf("instruments: parse tick_size %q: %w", tick, err)
	}
	return inst, nil
}

func (s *Store) GetByID(ctx context.Context, id int64) (Instrument, error) {
	if s == nil || s.pool == nil {
		return Instrument{}, fmt.Errorf("%w: nil store", ErrInstrumentNotFound)
	}
	inst, err := scanInstrument(s.pool.QueryRow(ctx, instrumentSelect+` WHERE id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return Instrument{}, fmt.Errorf("%w: id %d", ErrInstrumentNotFound, id)
	}
	if err != nil {
		return Instrument{}, fmt.Errorf("instruments: get id %d: %w", id, err)
	}
	return inst, nil
}

func (s *Store) GetByExchangeSymbol(ctx context.Context, exchange Exchange, symbol string) (Instrument, error) {
	if s == nil || s.pool == nil {
		return Instrument{}, fmt.Errorf("%w: nil store", ErrInstrumentNotFound)
	}
	exchange = Exchange(strings.ToUpper(strings.TrimSpace(string(exchange))))
	symbol = strings.TrimSpace(symbol)
	inst, err := scanInstrument(s.pool.QueryRow(ctx,
		instrumentSelect+` WHERE exchange = $1::exchange_code AND tradingsymbol = $2`, string(exchange), symbol))
	if errors.Is(err, pgx.ErrNoRows) {
		return Instrument{}, fmt.Errorf("%w: %s %s", ErrInstrumentNotFound, exchange, symbol)
	}
	if err != nil {
		return Instrument{}, fmt.Errorf("instruments: get %s %s: %w", exchange, symbol, err)
	}
	return inst, nil
}

// OptionQuery selects the contract whose strike is closest to SpotPrice
// (ATM), preferring the earliest expiry on or after today unless Expiry is
// pinned. Ties choose the lower strike. Exchange is optional; when empty the
// nearest contract across NSE/BSE/NFO/MCX is returned.
type OptionQuery struct {
	Underlying string
	OptionType OptionType
	SpotPrice  decimal.Decimal
	Expiry     *time.Time
	Exchange   *Exchange
	AsOf       time.Time
}

var istZone = time.FixedZone("IST", 5*60*60+30*60)

// ResolveOption implements dynamic strike resolution such as NIFTY ATM CE.
func (s *Store) ResolveOption(ctx context.Context, q OptionQuery) (Instrument, error) {
	if s == nil || s.pool == nil {
		return Instrument{}, fmt.Errorf("%w: nil store", ErrInstrumentNotFound)
	}
	underlying := strings.ToUpper(strings.TrimSpace(q.Underlying))
	optionType := OptionType(strings.ToUpper(strings.TrimSpace(string(q.OptionType))))
	if underlying == "" || !q.SpotPrice.IsPositive() {
		return Instrument{}, fmt.Errorf("%w: underlying and positive spot price are required", ErrInvalidRecord)
	}
	if optionType != OptionCE && optionType != OptionPE {
		return Instrument{}, fmt.Errorf("%w: option_type must be CE or PE", ErrInvalidRecord)
	}

	asOf := q.AsOf
	if asOf.IsZero() {
		asOf = time.Now()
	}
	today := asOf.In(istZone).Format(DateLayout)

	var (
		row  pgx.Row
		args []any
	)
	base := instrumentSelect + ` WHERE is_active = TRUE AND instrument_type = $1::instrument_type
		AND underlying = $2 AND option_type = $3::option_type`
	args = append(args, string(optionType), underlying, string(optionType))

	if q.Exchange != nil && strings.TrimSpace(string(*q.Exchange)) != "" {
		base += ` AND exchange = $4::exchange_code`
		args = append(args, strings.ToUpper(strings.TrimSpace(string(*q.Exchange))))
	}
	if q.Expiry != nil {
		y, m, d := q.Expiry.Date()
		base += fmt.Sprintf(` AND expiry_date = $%d::date`, len(args)+1)
		args = append(args, time.Date(y, m, d, 0, 0, 0, 0, time.UTC).Format(DateLayout))
	} else {
		base += fmt.Sprintf(` AND expiry_date >= $%d::date`, len(args)+1)
		args = append(args, today)
	}
	base += fmt.Sprintf(`
		ORDER BY expiry_date ASC, ABS(strike_price - $%d::numeric) ASC, strike_price ASC, id ASC
		LIMIT 1`, len(args)+1)
	args = append(args, q.SpotPrice.StringFixed(4))

	row = s.pool.QueryRow(ctx, base, args...)
	inst, err := scanInstrument(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return Instrument{}, fmt.Errorf("%w: no %s contract for %s near %s", ErrInstrumentNotFound, optionType, underlying, q.SpotPrice.String())
	}
	if err != nil {
		return Instrument{}, fmt.Errorf("instruments: resolve option %s %s: %w", underlying, optionType, err)
	}
	return inst, nil
}
