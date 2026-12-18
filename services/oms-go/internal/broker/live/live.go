// Package live provides the shared database plumbing for the live broker
// adapters (Zerodha Kite, DhanHQ): LIVE account validation, AES-256-GCM
// credential decryption via the vault, broker-token resolution and the
// PENDING_SUBMIT order lifecycle.
//
// The order lifecycle is deliberately split in two database transactions with
// the broker REST call in between:
//
//  1. InsertPending persists the order as PENDING_SUBMIT (duplicate
//     client_order_id is rejected here, before any broker side effect).
//  2. The adapter calls the broker REST API.
//  3. MarkSubmitted / MarkRejected records the outcome.
//
// If the process crashes between (1) and (3) the order stays PENDING_SUBMIT;
// the reconciliation layer resolves it from the broker orderbook instead of
// guessing. Broker-specific request mapping (Market Price Protection, product
// and status translation) lives in the individual broker packages.
package live

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/shopspring/decimal"

	"inditradeos/oms-go/internal/broker"
	"inditradeos/oms-go/internal/vault"
)

// BrokerName identifies the live broker an adapter serves.
const (
	BrokerZerodha = "ZERODHA"
	BrokerDhan    = "DHAN"
)

// istZone is India Standard Time, fixed at UTC+05:30 (no DST).
var istZone = time.FixedZone("IST", 5*60*60+30*60)

// ISTZone exposes the fixed IST zone for trade-date calculations.
func ISTZone() *time.Location { return istZone }

// Querier is the subset of pgx used by the helpers. *pgxpool.Pool and pgx.Tx
// both satisfy it, so the same code runs inside and outside transactions.
type Querier interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Credentials holds decrypted broker credentials for one connection. Values
// must never be logged.
type Credentials struct {
	APIKey      string
	APISecret   string
	AccessToken string
}

// Account is a validated LIVE trading account with its broker connection.
type Account struct {
	AccountID    uuid.UUID
	UserID       uuid.UUID
	ConnectionID uuid.UUID
	BrokerName   string // ZERODHA | DHAN
}

// Instrument is a canonical instrument joined with its broker-side identity.
type Instrument struct {
	InstrumentID    int64
	Exchange        string // canonical: NSE | BSE | NFO | MCX
	InstrumentType  string // EQ | IDX | FUT | CE | PE
	Tradingsymbol   string
	LotSize         int64
	TickSize        decimal.Decimal
	BrokerToken     string // Kite instrument_token / Dhan securityId
	ExchangeSegment string // broker segment; may be empty until token sync fills it
}

// IsDerivative reports whether the instrument is an F&O / commodity contract.
func (i Instrument) IsDerivative() bool {
	switch i.InstrumentType {
	case "FUT", "CE", "PE":
		return true
	}
	return i.Exchange == "NFO" || i.Exchange == "MCX"
}

// Loader resolves accounts, credentials and instruments from PostgreSQL and
// decrypts broker credentials with the AES-256-GCM vault.
type Loader struct {
	Pool  *pgxpool.Pool
	Vault *vault.Vault
}

// LoadAccount validates that accountID is an active LIVE account routed to
// brokerName and returns it with its broker connection id.
func (l *Loader) LoadAccount(ctx context.Context, q Querier, accountID uuid.UUID, brokerName string) (Account, error) {
	if accountID == uuid.Nil {
		return Account{}, fmt.Errorf("%w: account id is required", broker.ErrInvalidOrder)
	}
	var userID, connID string
	err := q.QueryRow(ctx, `
		SELECT user_id::text, broker_connection_id::text
		FROM trading_accounts
		WHERE id = $1::uuid AND mode = 'LIVE' AND execution_broker = $2 AND is_active
	`, accountID.String(), brokerName).Scan(&userID, &connID)
	if errors.Is(err, pgx.ErrNoRows) {
		return Account{}, fmt.Errorf("%w: %s is not an active LIVE %s account",
			broker.ErrAccountNotFound, accountID, brokerName)
	}
	if err != nil {
		return Account{}, fmt.Errorf("live: load account: %w", err)
	}
	uid, err := uuid.Parse(userID)
	if err != nil {
		return Account{}, fmt.Errorf("live: parse account user id: %w", err)
	}
	cid, err := uuid.Parse(connID)
	if err != nil {
		return Account{}, fmt.Errorf("live: parse broker connection id: %w", err)
	}
	return Account{AccountID: accountID, UserID: uid, ConnectionID: cid, BrokerName: brokerName}, nil
}

// connectionRow is the encrypted broker_connections payload.
type connectionRow struct {
	keyCipher  []byte
	keyNonce   []byte
	keyVersion int16
	secCipher  []byte
	secNonce   []byte
	secVersion int16
	tokCipher  []byte
	tokNonce   []byte
	tokVersion sql.NullInt16
	authStatus string
	expiresAt  sql.NullTime
	isActive   bool
}

// LoadCredentials decrypts the broker connection credentials bound to the
// account. Each field is opened with its own AAD binding (connection row id,
// user id, broker, field name), so a stolen ciphertext cannot be replayed
// under another owner, broker or field. The api_secret is only needed for
// postback verification; api_key and access_token are required for REST.
func (l *Loader) LoadCredentials(ctx context.Context, q Querier, acct Account) (Credentials, error) {
	if l == nil || l.Vault == nil {
		return Credentials{}, fmt.Errorf("live: a vault is required for live brokers")
	}
	var row connectionRow
	err := q.QueryRow(ctx, `
		SELECT api_key_ciphertext, api_key_nonce, api_key_key_version,
		       api_secret_ciphertext, api_secret_nonce, api_secret_key_version,
		       access_token_ciphertext, access_token_nonce, access_token_key_version,
		       auth_status::text, token_expires_at, is_active
		FROM broker_connections
		WHERE id = $1::uuid AND user_id = $2::uuid AND broker = $3
	`, acct.ConnectionID.String(), acct.UserID.String(), acct.BrokerName).Scan(
		&row.keyCipher, &row.keyNonce, &row.keyVersion,
		&row.secCipher, &row.secNonce, &row.secVersion,
		&row.tokCipher, &row.tokNonce, &row.tokVersion,
		&row.authStatus, &row.expiresAt, &row.isActive,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return Credentials{}, fmt.Errorf("%w: broker connection %s not found for account %s",
			broker.ErrAccountNotFound, acct.ConnectionID, acct.AccountID)
	}
	if err != nil {
		return Credentials{}, fmt.Errorf("live: load broker connection: %w", err)
	}
	if !row.isActive {
		return Credentials{}, fmt.Errorf("%w: broker connection %s is inactive",
			broker.ErrAccountNotFound, acct.ConnectionID)
	}
	if row.tokCipher == nil || len(row.tokCipher) == 0 {
		return Credentials{}, fmt.Errorf("%w: broker connection %s has no access token (status %s)",
			broker.ErrAccountNotFound, acct.ConnectionID, row.authStatus)
	}

	creds := Credentials{}
	if creds.APIKey, err = l.decryptField(q, acct, "api_key", row.keyCipher, row.keyNonce, uint16(row.keyVersion)); err != nil {
		return Credentials{}, err
	}
	if creds.APISecret, err = l.decryptField(q, acct, "api_secret", row.secCipher, row.secNonce, uint16(row.secVersion)); err != nil {
		return Credentials{}, err
	}
	if creds.AccessToken, err = l.decryptField(q, acct, "access_token",
		row.tokCipher, row.tokNonce, uint16(row.tokVersion.Int16)); err != nil {
		return Credentials{}, err
	}
	if creds.APIKey == "" || creds.AccessToken == "" {
		return Credentials{}, fmt.Errorf("%w: broker connection %s decrypted credentials are empty",
			broker.ErrAccountNotFound, acct.ConnectionID)
	}
	return creds, nil
}

func (l *Loader) decryptField(q Querier, acct Account, field string, ciphertext, nonce []byte, keyVersion uint16) (string, error) {
	aad, err := vault.BrokerCredentialAAD(acct.ConnectionID, acct.UserID, acct.BrokerName, field)
	if err != nil {
		return "", fmt.Errorf("live: build AAD for %s: %w", field, err)
	}
	plaintext, err := l.Vault.Decrypt(vault.Envelope{
		Ciphertext: ciphertext,
		Nonce:      nonce,
		KeyVersion: keyVersion,
	}, aad)
	if err != nil {
		// Never include ciphertext or key material in the error.
		return "", fmt.Errorf("live: decrypt %s for connection %s: %w", field, acct.ConnectionID, err)
	}
	return string(plaintext), nil
}

// LoadInstrument resolves a canonical instrument and its broker token for the
// given broker. The instrument must exist, be active and have a token row for
// the broker.
func (l *Loader) LoadInstrument(ctx context.Context, q Querier, instrumentID int64, brokerName string) (Instrument, error) {
	if instrumentID <= 0 {
		return Instrument{}, fmt.Errorf("%w: instrument id must be positive", broker.ErrInvalidOrder)
	}
	var (
		inst                               Instrument
		exchangeText, typeText, symbolText string
		tickText                           string
		token, segment                     sql.NullString
		active                             bool
	)
	err := q.QueryRow(ctx, `
		SELECT i.exchange::text, i.instrument_type::text, i.tradingsymbol,
		       i.lot_size, i.tick_size::text, i.is_active,
		       t.broker_token, t.exchange_segment
		FROM instruments i
		LEFT JOIN instrument_broker_tokens t
		       ON t.instrument_id = i.id AND t.broker = $2::broker_name
		WHERE i.id = $1
	`, instrumentID, brokerName).Scan(
		&exchangeText, &typeText, &symbolText,
		&inst.LotSize, &tickText, &active,
		&token, &segment,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return Instrument{}, fmt.Errorf("%w: instrument %d", broker.ErrInstrumentNotFound, instrumentID)
	}
	if err != nil {
		return Instrument{}, fmt.Errorf("live: load instrument: %w", err)
	}
	if !active {
		return Instrument{}, fmt.Errorf("%w: instrument %d", broker.ErrInstrumentInactive, instrumentID)
	}
	if !token.Valid || token.String == "" {
		return Instrument{}, fmt.Errorf("%w: instrument %d has no %s broker token",
			broker.ErrInstrumentNotFound, instrumentID, brokerName)
	}
	tick, err := decimal.NewFromString(tickText)
	if err != nil {
		return Instrument{}, fmt.Errorf("live: parse tick size: %w", err)
	}
	inst.InstrumentID = instrumentID
	inst.Exchange = exchangeText
	inst.InstrumentType = typeText
	inst.Tradingsymbol = symbolText
	inst.TickSize = tick
	inst.BrokerToken = token.String
	if segment.Valid {
		inst.ExchangeSegment = segment.String
	}
	return inst, nil
}

// ResolveInstrumentByToken maps a broker token back to a canonical instrument
// id. Used by position synchronisation, where the broker reports its own
// tokens.
func ResolveInstrumentByToken(ctx context.Context, q Querier, brokerName, brokerToken string) (int64, error) {
	var id int64
	err := q.QueryRow(ctx, `
		SELECT instrument_id FROM instrument_broker_tokens
		WHERE broker = $1::broker_name AND broker_token = $2
	`, brokerName, brokerToken).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, fmt.Errorf("%w: %s token %q is not in the instrument master",
			broker.ErrInstrumentNotFound, brokerName, brokerToken)
	}
	if err != nil {
		return 0, fmt.Errorf("live: resolve %s token %q: %w", brokerName, brokerToken, err)
	}
	return id, nil
}

// InsertPending writes the order row as PENDING_SUBMIT before the broker REST
// call. Returns broker.ErrDuplicateOrder when (account_id, client_order_id)
// is already taken. The route snapshot (LIVE + broker) is taken from acct.
func InsertPending(ctx context.Context, q Querier, req broker.PlaceOrderRequest, acct Account) (uuid.UUID, error) {
	orderID := uuid.New()
	_, err := q.Exec(ctx, `
		INSERT INTO orders (
			id, user_id, account_id, trading_mode, execution_broker, instrument_id,
			strategy_id, forward_test_id, signal_id, client_order_id,
			side, order_type, product_type, validity, quantity,
			price, trigger_price, protection_price, status, source
		) VALUES (
			$1::uuid, $2::uuid, $3::uuid, 'LIVE', $4::broker_name, $5,
			$6::uuid, $7::uuid, $8::uuid, $9,
			$10::order_side, $11::order_type, $12::product_type, $13::order_validity, $14,
			$15::numeric, $16::numeric, $17::numeric, 'PENDING_SUBMIT', $18::order_source
		)
	`,
		orderID.String(), req.UserID.String(), acct.AccountID.String(), acct.BrokerName,
		req.InstrumentID,
		nullableUUID(req.StrategyID), nullableUUID(req.ForwardTestID), nullableUUID(req.SignalID),
		req.ClientOrderID,
		string(req.Side), string(req.OrderType), string(req.ProductType), string(req.Validity), req.Quantity,
		nullableDecimal(req.Price), nullableDecimal(req.TriggerPrice), nullableDecimal(req.ProtectionPrice),
		string(req.Source),
	)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "orders_client_order_uniq" {
			return uuid.Nil, fmt.Errorf("%w: client_order_id %q already used on account %s",
				broker.ErrDuplicateOrder, req.ClientOrderID, acct.AccountID)
		}
		return uuid.Nil, fmt.Errorf("live: insert pending order: %w", err)
	}
	return orderID, nil
}

// MarkSubmitted records the broker order id and moves the order from
// PENDING_SUBMIT to OPEN. It is a no-op error when the row is no longer
// PENDING_SUBMIT (a concurrent update won the race).
func MarkSubmitted(ctx context.Context, q Querier, accountID, orderID uuid.UUID, brokerOrderID string) error {
	tag, err := q.Exec(ctx, `
		UPDATE orders
		SET broker_order_id = $2, status = 'OPEN', acked_at = now()
		WHERE id = $1::uuid AND account_id = $3::uuid AND status = 'PENDING_SUBMIT'
	`, orderID.String(), brokerOrderID, accountID.String())
	if err != nil {
		return fmt.Errorf("live: mark order submitted: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("live: order %s is no longer PENDING_SUBMIT", orderID)
	}
	return nil
}

// MarkRejected records a definitive broker rejection with a reason. Only
// PENDING_SUBMIT / OPEN orders can be rejected here.
func MarkRejected(ctx context.Context, q Querier, accountID, orderID uuid.UUID, reason string) error {
	if reason == "" {
		reason = "rejected by broker"
	}
	tag, err := q.Exec(ctx, `
		UPDATE orders
		SET status = 'REJECTED', reject_reason = $2, completed_at = now()
		WHERE id = $1::uuid AND account_id = $3::uuid AND status IN ('PENDING_SUBMIT', 'OPEN')
	`, orderID.String(), reason, accountID.String())
	if err != nil {
		return fmt.Errorf("live: mark order rejected: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("live: order %s cannot be rejected from its current status", orderID)
	}
	return nil
}

// MarkCancelled moves an open order to CANCELLED with the cancelled
// quantity. Only OPEN / PARTIALLY_FILLED / PENDING_CANCEL orders qualify.
func MarkCancelled(ctx context.Context, q Querier, accountID, orderID uuid.UUID, cancelledQty int64) error {
	tag, err := q.Exec(ctx, `
		UPDATE orders
		SET status = 'CANCELLED', cancelled_quantity = $2, completed_at = now()
		WHERE id = $1::uuid AND account_id = $3::uuid
		  AND status IN ('OPEN', 'PARTIALLY_FILLED', 'PENDING_CANCEL')
	`, orderID.String(), cancelledQty, accountID.String())
	if err != nil {
		return fmt.Errorf("live: mark order cancelled: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("live: order %s cannot be cancelled from its current status", orderID)
	}
	return nil
}

// ApplyModification records broker-confirmed changes to quantity, price and
// trigger price. Nil arguments leave the stored value unchanged. The orders
// table shape constraints keep price/trigger consistent with the order type.
func ApplyModification(ctx context.Context, q Querier, accountID, orderID uuid.UUID,
	quantity *int64, price, trigger *decimal.Decimal) error {
	tag, err := q.Exec(ctx, `
		UPDATE orders
		SET quantity = COALESCE($2, quantity),
		    price = COALESCE($3::numeric, price),
		    trigger_price = COALESCE($4::numeric, trigger_price)
		WHERE id = $1::uuid AND account_id = $5::uuid
	`, orderID.String(), nullableInt64(quantity), nullableDecimal(price),
		nullableDecimal(trigger), accountID.String())
	if err != nil {
		return fmt.Errorf("live: apply order modification: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("live: order %s not found for modification", orderID)
	}
	return nil
}

// LoadOrder reads one order row scoped to an account.
func LoadOrder(ctx context.Context, q Querier, accountID, orderID uuid.UUID) (broker.Order, error) {
	row := q.QueryRow(ctx, orderSelectColumns+`
		WHERE id = $1::uuid AND account_id = $2::uuid
	`, orderID.String(), accountID.String())
	order, err := ScanOrder(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return broker.Order{}, broker.ErrOrderNotFound
	}
	if err != nil {
		return broker.Order{}, fmt.Errorf("live: load order: %w", err)
	}
	return order, nil
}

const orderSelectColumns = `
	SELECT id::text, user_id::text, account_id::text, COALESCE(broker_order_id, ''),
	       instrument_id, client_order_id, side::text, order_type::text,
	       product_type::text, validity::text, quantity, filled_quantity,
	       cancelled_quantity, price::text, trigger_price::text,
	       protection_price::text, average_fill_price::text, status::text,
	       COALESCE(reject_reason, ''), triggered_at, acked_at, completed_at,
	       created_at, updated_at
	FROM orders
`

// ScanOrder decodes one row of orderSelectColumns into broker.Order.
func ScanOrder(row pgx.Row) (broker.Order, error) {
	var (
		order                                    broker.Order
		id, userID, accountID                    string
		price, trigger, protection, avg          sql.NullString
		side, orderType, product, validity, stat string
		triggered, acked, completed              sql.NullTime
	)
	err := row.Scan(
		&id, &userID, &accountID, &order.BrokerOrderID,
		&order.InstrumentID, &order.ClientOrderID, &side, &orderType,
		&product, &validity, &order.Quantity, &order.FilledQuantity,
		&order.CancelledQuantity, &price, &trigger,
		&protection, &avg, &stat,
		&order.RejectReason, &triggered, &acked, &completed,
		&order.CreatedAt, &order.UpdatedAt,
	)
	if err != nil {
		return broker.Order{}, err
	}
	if order.ID, err = parseUUID("order id", id); err != nil {
		return broker.Order{}, err
	}
	if order.UserID, err = parseUUID("user id", userID); err != nil {
		return broker.Order{}, err
	}
	if order.AccountID, err = parseUUID("account id", accountID); err != nil {
		return broker.Order{}, err
	}
	order.Side = broker.Side(side)
	order.OrderType = broker.OrderType(orderType)
	order.ProductType = broker.ProductType(product)
	order.Validity = broker.Validity(validity)
	order.Status = broker.OrderStatus(stat)
	if order.Price, err = parseNullDecimal(price); err != nil {
		return broker.Order{}, err
	}
	if order.TriggerPrice, err = parseNullDecimal(trigger); err != nil {
		return broker.Order{}, err
	}
	if order.ProtectionPrice, err = parseNullDecimal(protection); err != nil {
		return broker.Order{}, err
	}
	if order.AverageFillPrice, err = parseNullDecimal(avg); err != nil {
		return broker.Order{}, err
	}
	if triggered.Valid {
		t := triggered.Time
		order.TriggeredAt = &t
	}
	if acked.Valid {
		t := acked.Time
		order.AckedAt = &t
	}
	if completed.Valid {
		t := completed.Time
		order.CompletedAt = &t
	}
	return order, nil
}

// ValidateInstrumentConstraints enforces lot-size multiples and tick
// alignment for the monetary fields of a placement request.
func ValidateInstrumentConstraints(req *broker.PlaceOrderRequest, inst Instrument) error {
	if req.Quantity%inst.LotSize != 0 {
		return fmt.Errorf("%w: quantity %d is not a multiple of lot size %d",
			broker.ErrInvalidOrder, req.Quantity, inst.LotSize)
	}
	for name, v := range map[string]*decimal.Decimal{
		"price": req.Price, "trigger_price": req.TriggerPrice, "protection_price": req.ProtectionPrice,
	} {
		if v == nil {
			continue
		}
		if !v.IsPositive() {
			return fmt.Errorf("%w: %s must be positive", broker.ErrInvalidOrder, name)
		}
		if mod := v.Mod(inst.TickSize); !mod.IsZero() {
			return fmt.Errorf("%w: %s %s is not a multiple of tick size %s",
				broker.ErrInvalidOrder, name, v.String(), inst.TickSize.String())
		}
	}
	return nil
}

func parseUUID(field, raw string) (uuid.UUID, error) {
	id, err := uuid.Parse(raw)
	if err != nil {
		return uuid.Nil, fmt.Errorf("live: parse %s: %w", field, err)
	}
	return id, nil
}

func nullableUUID(id *uuid.UUID) any {
	if id == nil {
		return nil
	}
	return id.String()
}

func nullableDecimal(v *decimal.Decimal) any {
	if v == nil {
		return nil
	}
	return v.StringFixed(4)
}

func nullableInt64(v *int64) any {
	if v == nil {
		return nil
	}
	return *v
}

func parseNullDecimal(v sql.NullString) (*decimal.Decimal, error) {
	if !v.Valid {
		return nil, nil
	}
	d, err := decimal.NewFromString(v.String)
	if err != nil {
		return nil, fmt.Errorf("live: parse decimal %q: %w", v.String, err)
	}
	return &d, nil
}
