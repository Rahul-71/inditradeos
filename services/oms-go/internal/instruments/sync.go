package instruments

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// SyncResult reports how many rows a snapshot upserted and deactivated.
type SyncResult struct {
	Upserted    int64
	Deactivated int64
	Exchanges   []Exchange
}

// SyncSnapshot atomically upserts every record and marks active instruments
// in the snapshot's exchanges that are absent from the snapshot as inactive.
// An empty snapshot is rejected so an upstream outage cannot wipe the master.
func SyncSnapshot(ctx context.Context, pool *pgxpool.Pool, records []Record, syncedAt time.Time) (SyncResult, error) {
	if pool == nil {
		return SyncResult{}, fmt.Errorf("%w: nil pool", ErrInvalidRecord)
	}
	if len(records) == 0 {
		return SyncResult{}, fmt.Errorf("%w: refusing to sync an empty snapshot", ErrInvalidRecord)
	}
	if syncedAt.IsZero() {
		syncedAt = time.Now().UTC()
	} else {
		syncedAt = syncedAt.UTC()
	}

	seen := make(map[string]struct{}, len(records))
	exchangeSet := make(map[Exchange]struct{})
	normalised := make([]Record, len(records))
	for i := range records {
		rec := records[i]
		if err := rec.Validate(); err != nil {
			return SyncResult{}, fmt.Errorf("record %d: %w", i, err)
		}
		key := string(rec.Exchange) + "\x00" + rec.TradingSymbol
		if _, dup := seen[key]; dup {
			return SyncResult{}, fmt.Errorf("%w: %s %s", ErrDuplicateInstrument, rec.Exchange, rec.TradingSymbol)
		}
		seen[key] = struct{}{}
		exchangeSet[rec.Exchange] = struct{}{}
		normalised[i] = rec
	}
	exchanges := make([]string, 0, len(exchangeSet))
	for e := range exchangeSet {
		exchanges = append(exchanges, string(e))
	}
	sort.Strings(exchanges)

	tx, err := pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return SyncResult{}, fmt.Errorf("instruments: begin sync: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, `
		CREATE TEMP TABLE instrument_import (
			exchange TEXT NOT NULL,
			tradingsymbol TEXT NOT NULL,
			name TEXT NOT NULL,
			instrument_type TEXT NOT NULL,
			underlying TEXT NOT NULL,
			expiry_date TEXT NOT NULL,
			strike_price TEXT NOT NULL,
			option_type TEXT NOT NULL,
			lot_size TEXT NOT NULL,
			tick_size TEXT NOT NULL,
			freeze_quantity TEXT NOT NULL
		) ON COMMIT DROP
	`); err != nil {
		return SyncResult{}, fmt.Errorf("instruments: create import table: %w", err)
	}

	rows := make([][]any, len(normalised))
	for i, rec := range normalised {
		expiry := ""
		if rec.ExpiryDate != nil {
			expiry = rec.ExpiryDate.UTC().Format(DateLayout)
		}
		strike := ""
		if rec.StrikePrice != nil {
			strike = rec.StrikePrice.StringFixed(4)
		}
		rows[i] = []any{
			string(rec.Exchange),
			rec.TradingSymbol,
			rec.Name,
			string(rec.InstrumentType),
			rec.Underlying,
			expiry,
			strike,
			string(rec.OptionType),
			fmt.Sprintf("%d", rec.LotSize),
			rec.TickSize.StringFixed(4),
			fmt.Sprintf("%d", rec.FreezeQuantity),
		}
	}
	copied, err := tx.CopyFrom(ctx, pgx.Identifier{"instrument_import"}, canonicalHeaders,
		pgx.CopyFromRows(rows))
	if err != nil {
		return SyncResult{}, fmt.Errorf("instruments: copy snapshot: %w", err)
	}
	if copied != int64(len(rows)) {
		return SyncResult{}, fmt.Errorf("instruments: copied %d of %d rows", copied, len(rows))
	}

	tag, err := tx.Exec(ctx, `
		INSERT INTO instruments (
			exchange, tradingsymbol, name, instrument_type, underlying,
			expiry_date, strike_price, option_type, lot_size, tick_size,
			freeze_quantity, is_active, last_synced_at
		)
		SELECT
			exchange::exchange_code, tradingsymbol, name, instrument_type::instrument_type,
			NULLIF(underlying, ''), NULLIF(expiry_date, '')::date,
			NULLIF(strike_price, '')::numeric, NULLIF(option_type, '')::option_type,
			lot_size::integer, tick_size::numeric, freeze_quantity::bigint,
			TRUE, $1
		FROM instrument_import
		ON CONFLICT (exchange, tradingsymbol) DO UPDATE SET
			name = EXCLUDED.name,
			instrument_type = EXCLUDED.instrument_type,
			underlying = EXCLUDED.underlying,
			expiry_date = EXCLUDED.expiry_date,
			strike_price = EXCLUDED.strike_price,
			option_type = EXCLUDED.option_type,
			lot_size = EXCLUDED.lot_size,
			tick_size = EXCLUDED.tick_size,
			freeze_quantity = EXCLUDED.freeze_quantity,
			is_active = TRUE,
			last_synced_at = EXCLUDED.last_synced_at,
			updated_at = now()
	`, syncedAt)
	if err != nil {
		return SyncResult{}, fmt.Errorf("instruments: upsert snapshot: %w", err)
	}

	deactivateTag, err := tx.Exec(ctx, `
		UPDATE instruments i
		SET is_active = FALSE, updated_at = now()
		WHERE i.exchange::text = ANY($1)
		  AND i.is_active = TRUE
		  AND NOT EXISTS (
			SELECT 1 FROM instrument_import t
			WHERE t.exchange = i.exchange::text
			  AND t.tradingsymbol = i.tradingsymbol
		  )
	`, exchanges)
	if err != nil {
		return SyncResult{}, fmt.Errorf("instruments: deactivate stale rows: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return SyncResult{}, fmt.Errorf("instruments: commit sync: %w", err)
	}

	result := SyncResult{
		Upserted:    tag.RowsAffected(),
		Deactivated: deactivateTag.RowsAffected(),
	}
	for _, e := range exchanges {
		result.Exchanges = append(result.Exchanges, Exchange(e))
	}
	return result, nil
}
