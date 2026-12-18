-- ============================================================================
-- IndiTradeOS — initial PostgreSQL 16 + TimescaleDB schema
-- Migration: 001_init.sql
--
-- Conventions
--   * Every monetary / price / P&L value is NUMERIC(18,4) (or wider for
--     notional aggregates). No REAL / DOUBLE PRECISION / MONEY columns.
--   * Timestamps are TIMESTAMPTZ. Trading dates are IST calendar dates.
--   * JSONB payloads may carry money only as decimal STRINGS (for example
--     "1250.5000"), never as JSON floating-point numbers. Event payloads must
--     never contain API keys, secrets, tokens or passwords.
--   * The broker OPS limiter (hard ceiling: 8 OPS per broker/exchange), HMAC
--     replay/idempotency locks and hot RMS counters live in Redis. PostgreSQL
--     is the durable system of record.
-- ============================================================================

BEGIN;

SET LOCAL TIME ZONE 'Asia/Kolkata';

CREATE EXTENSION IF NOT EXISTS timescaledb;

-- ----------------------------------------------------------------------------
-- Enumerations
-- ----------------------------------------------------------------------------

CREATE TYPE broker_name AS ENUM ('PAPER', 'ZERODHA', 'DHAN');
CREATE TYPE trading_mode AS ENUM ('PAPER', 'LIVE');

CREATE TYPE broker_connection_status AS ENUM (
  'PENDING_AUTH', 'ACTIVE', 'EXPIRED', 'REVOKED', 'ERROR'
);
CREATE TYPE broker_auth_flow AS ENUM ('OAUTH_REDIRECT', 'TOTP');
CREATE TYPE broker_auth_status AS ENUM (
  'INITIATED', 'CALLBACK_RECEIVED', 'COMPLETED', 'FAILED', 'EXPIRED'
);

CREATE TYPE exchange_code AS ENUM ('NSE', 'BSE', 'NFO', 'MCX');
CREATE TYPE instrument_type AS ENUM ('EQ', 'IDX', 'FUT', 'CE', 'PE');
CREATE TYPE option_type AS ENUM ('CE', 'PE');

-- Canonical API values are lowercase: 1m, 3m, 5m, 15m, 1h, 1d.
CREATE TYPE candle_timeframe AS ENUM ('1m', '3m', '5m', '15m', '1h', '1d');

CREATE TYPE order_side AS ENUM ('BUY', 'SELL');
CREATE TYPE order_type AS ENUM ('MARKET', 'LIMIT', 'SL', 'SL-M');
CREATE TYPE product_type AS ENUM ('MIS', 'NRML', 'CNC');
CREATE TYPE order_validity AS ENUM ('DAY', 'IOC');
CREATE TYPE order_status AS ENUM (
  'CREATED',
  'RISK_REJECTED',
  'PENDING_SUBMIT',
  'OPEN',
  'PARTIALLY_FILLED',
  'FILLED',
  'PENDING_CANCEL',
  'CANCELLED',
  'REJECTED',
  'EXPIRED'
);
CREATE TYPE order_source AS ENUM (
  'TERMINAL', 'WEBHOOK', 'STRATEGY', 'FORWARD_TEST',
  'SQUARE_OFF', 'KILL_SWITCH', 'SYSTEM'
);

CREATE TYPE strategy_engine AS ENUM ('DSL', 'WEBHOOK');
CREATE TYPE strategy_status AS ENUM ('DRAFT', 'ACTIVE', 'PAUSED', 'ARCHIVED');
CREATE TYPE forward_test_status AS ENUM ('ACTIVE', 'PAUSED', 'STOPPED', 'FAILED');

CREATE TYPE webhook_delivery_status AS ENUM (
  'PROCESSING', 'ACCEPTED', 'DUPLICATE', 'REJECTED', 'FAILED'
);
CREATE TYPE signal_action AS ENUM ('BUY', 'SELL', 'CLOSE');
CREATE TYPE signal_status AS ENUM (
  'RECEIVED', 'VALIDATED', 'RISK_APPROVED', 'RISK_REJECTED',
  'ORDER_CREATED', 'REJECTED'
);

CREATE TYPE paper_ledger_entry_type AS ENUM (
  'OPENING_BALANCE', 'TRADE_SETTLEMENT', 'CHARGE', 'ADJUSTMENT', 'RESET'
);

CREATE TYPE audit_actor_type AS ENUM (
  'USER', 'SYSTEM', 'WEBHOOK', 'BROKER', 'RISK', 'SCHEDULER'
);
CREATE TYPE alert_severity AS ENUM ('INFO', 'WARNING', 'ERROR', 'CRITICAL');
CREATE TYPE notification_channel_type AS ENUM ('TELEGRAM');
CREATE TYPE alert_delivery_status AS ENUM (
  'PENDING', 'PROCESSING', 'SENT', 'FAILED', 'DEAD'
);

CREATE TYPE kill_switch_event_type AS ENUM (
  'ACTIVATED', 'DEACTIVATED',
  'SQUARE_OFF_COMPLETED', 'SQUARE_OFF_PARTIAL', 'SQUARE_OFF_FAILED'
);

CREATE TYPE backtest_status AS ENUM (
  'QUEUED', 'RUNNING', 'COMPLETED', 'FAILED', 'CANCELLED'
);
CREATE TYPE trade_direction AS ENUM ('LONG', 'SHORT');
CREATE TYPE job_status AS ENUM ('RUNNING', 'SUCCEEDED', 'FAILED', 'SKIPPED');

-- ----------------------------------------------------------------------------
-- Shared helpers
-- ----------------------------------------------------------------------------

CREATE FUNCTION set_updated_at() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  NEW.updated_at := clock_timestamp();
  RETURN NEW;
END;
$$;

-- ----------------------------------------------------------------------------
-- Identity and sessions
-- ----------------------------------------------------------------------------

CREATE TABLE users (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  email TEXT NOT NULL,
  password_hash TEXT NOT NULL,
  display_name TEXT NOT NULL DEFAULT '',
  timezone TEXT NOT NULL DEFAULT 'Asia/Kolkata',
  is_active BOOLEAN NOT NULL DEFAULT TRUE,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  CONSTRAINT users_email_not_blank_chk CHECK (btrim(email) <> ''),
  CONSTRAINT users_password_hash_not_blank_chk CHECK (btrim(password_hash) <> ''),
  CONSTRAINT users_timezone_not_blank_chk CHECK (btrim(timezone) <> '')
);

CREATE UNIQUE INDEX uq_users_email_lower ON users (lower(email));

COMMENT ON TABLE users IS
  'Application users. Soft-deactivate with is_active; audit FKs prevent hard deletion.';

CREATE TABLE user_sessions (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  refresh_token_hash BYTEA NOT NULL UNIQUE,
  user_agent TEXT,
  ip INET,
  expires_at TIMESTAMPTZ NOT NULL,
  revoked_at TIMESTAMPTZ,
  last_seen_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  CONSTRAINT user_sessions_refresh_hash_len_chk CHECK (octet_length(refresh_token_hash) = 32),
  CONSTRAINT user_sessions_expiry_chk CHECK (expires_at > created_at)
);

CREATE INDEX idx_user_sessions_user ON user_sessions (user_id, expires_at DESC);

-- ----------------------------------------------------------------------------
-- Broker connections (encrypted credentials) and trading accounts
-- ----------------------------------------------------------------------------

CREATE TABLE broker_connections (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  user_id UUID NOT NULL REFERENCES users(id) ON DELETE RESTRICT,
  broker broker_name NOT NULL,
  label TEXT NOT NULL,
  -- AES-256-GCM envelopes. Nonces are 96-bit. AAD must bind row id, user id,
  -- broker and field name (see Step 2 vault implementation).
  api_key_ciphertext BYTEA NOT NULL,
  api_key_nonce BYTEA NOT NULL,
  api_key_key_version SMALLINT NOT NULL DEFAULT 1,
  api_secret_ciphertext BYTEA NOT NULL,
  api_secret_nonce BYTEA NOT NULL,
  api_secret_key_version SMALLINT NOT NULL DEFAULT 1,
  access_token_ciphertext BYTEA,
  access_token_nonce BYTEA,
  access_token_key_version SMALLINT,
  auth_status broker_connection_status NOT NULL DEFAULT 'PENDING_AUTH',
  token_issued_at TIMESTAMPTZ,
  token_expires_at TIMESTAMPTZ,
  last_authenticated_at TIMESTAMPTZ,
  last_used_at TIMESTAMPTZ,
  last_error TEXT,
  is_active BOOLEAN NOT NULL DEFAULT TRUE,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  CONSTRAINT broker_connections_broker_chk CHECK (broker IN ('ZERODHA', 'DHAN')),
  CONSTRAINT broker_connections_label_uniq UNIQUE (user_id, broker, label),
  CONSTRAINT broker_connections_label_chk CHECK (char_length(btrim(label)) BETWEEN 1 AND 80),
  CONSTRAINT broker_connections_identity_uniq UNIQUE (id, user_id, broker),
  CONSTRAINT broker_connections_api_key_nonce_chk CHECK (octet_length(api_key_nonce) = 12),
  CONSTRAINT broker_connections_api_secret_nonce_chk CHECK (octet_length(api_secret_nonce) = 12),
  CONSTRAINT broker_connections_key_version_chk CHECK (api_key_key_version > 0),
  CONSTRAINT broker_connections_secret_version_chk CHECK (api_secret_key_version > 0),
  CONSTRAINT broker_connections_access_token_shape_chk CHECK (
    (access_token_ciphertext IS NULL
      AND access_token_nonce IS NULL
      AND access_token_key_version IS NULL)
    OR
    (access_token_ciphertext IS NOT NULL
      AND octet_length(access_token_ciphertext) > 0
      AND access_token_nonce IS NOT NULL
      AND octet_length(access_token_nonce) = 12
      AND access_token_key_version IS NOT NULL
      AND access_token_key_version > 0)
  ),
  CONSTRAINT broker_connections_active_token_chk CHECK (
    auth_status <> 'ACTIVE'
    OR (access_token_ciphertext IS NOT NULL AND token_expires_at IS NOT NULL)
  ),
  CONSTRAINT broker_connections_token_window_chk CHECK (
    token_expires_at IS NULL
    OR token_issued_at IS NULL
    OR token_expires_at > token_issued_at
  ),
  CONSTRAINT broker_connections_key_cipher_len_chk CHECK (octet_length(api_key_ciphertext) > 0),
  CONSTRAINT broker_connections_secret_cipher_len_chk CHECK (octet_length(api_secret_ciphertext) > 0)
);

CREATE INDEX idx_broker_connections_user ON broker_connections (user_id, is_active);
CREATE INDEX idx_broker_connections_token_expiry
  ON broker_connections (token_expires_at)
  WHERE auth_status = 'ACTIVE';

COMMENT ON TABLE broker_connections IS
  'Per-user broker API credentials. API key, API secret and daily access token are individually AES-256-GCM encrypted at rest. Plaintext secrets are never persisted, returned after entry, or logged.';
COMMENT ON COLUMN broker_connections.last_error IS
  'Sanitised error text only. Never store request headers, tokens or API keys here.';

CREATE TABLE broker_auth_sessions (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  broker_connection_id UUID NOT NULL,
  broker broker_name NOT NULL,
  flow broker_auth_flow NOT NULL,
  state_hash BYTEA NOT NULL UNIQUE,
  status broker_auth_status NOT NULL DEFAULT 'INITIATED',
  expires_at TIMESTAMPTZ NOT NULL,
  completed_at TIMESTAMPTZ,
  error_message TEXT,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  CONSTRAINT broker_auth_sessions_broker_chk CHECK (broker IN ('ZERODHA', 'DHAN')),
  CONSTRAINT broker_auth_sessions_connection_fk
    FOREIGN KEY (broker_connection_id, user_id, broker)
    REFERENCES broker_connections (id, user_id, broker) ON DELETE CASCADE,
  CONSTRAINT broker_auth_sessions_state_hash_len_chk CHECK (octet_length(state_hash) = 32),
  CONSTRAINT broker_auth_sessions_expiry_chk CHECK (expires_at > created_at),
  CONSTRAINT broker_auth_sessions_completed_chk CHECK (
    status <> 'COMPLETED' OR completed_at IS NOT NULL
  )
);

CREATE INDEX idx_broker_auth_sessions_user
  ON broker_auth_sessions (user_id, broker, created_at DESC);
CREATE INDEX idx_broker_auth_sessions_pending
  ON broker_auth_sessions (expires_at)
  WHERE status IN ('INITIATED', 'CALLBACK_RECEIVED');

COMMENT ON TABLE broker_auth_sessions IS
  'Short-lived daily OAuth / 2FA (TOTP) re-authentication attempts. Only the hashed OAuth state nonce is stored; raw request tokens and access tokens are never stored here.';

CREATE TABLE trading_accounts (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  user_id UUID NOT NULL REFERENCES users(id) ON DELETE RESTRICT,
  name TEXT NOT NULL,
  mode trading_mode NOT NULL,
  execution_broker broker_name NOT NULL,
  broker_connection_id UUID,
  base_currency CHAR(3) NOT NULL DEFAULT 'INR',
  is_default BOOLEAN NOT NULL DEFAULT FALSE,
  is_active BOOLEAN NOT NULL DEFAULT TRUE,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  CONSTRAINT trading_accounts_name_chk CHECK (char_length(btrim(name)) BETWEEN 1 AND 80),
  CONSTRAINT trading_accounts_currency_chk CHECK (base_currency = 'INR'),
  CONSTRAINT trading_accounts_broker_mode_chk CHECK (
    (mode = 'PAPER' AND execution_broker = 'PAPER')
    OR
    (mode = 'LIVE'
      AND execution_broker IN ('ZERODHA', 'DHAN')
      AND broker_connection_id IS NOT NULL)
  ),
  -- For LIVE accounts the broker connection must belong to the same user and
  -- match execution_broker. Null broker_connection_id (PAPER) skips the check.
  CONSTRAINT trading_accounts_connection_scope_fk
    FOREIGN KEY (broker_connection_id, user_id, execution_broker)
    REFERENCES broker_connections (id, user_id, broker) ON DELETE RESTRICT,
  CONSTRAINT trading_accounts_owner_uniq UNIQUE (id, user_id),
  CONSTRAINT trading_accounts_route_uniq UNIQUE (id, user_id, mode, execution_broker)
);

CREATE UNIQUE INDEX uq_trading_accounts_default_per_mode
  ON trading_accounts (user_id, mode)
  WHERE is_default;
CREATE INDEX idx_trading_accounts_user ON trading_accounts (user_id, is_active);

COMMENT ON TABLE trading_accounts IS
  'Logical execution accounts. PAPER accounts always route through PaperBroker (Dummy INR wallet). LIVE accounts route through the linked Zerodha/Dhan broker connection. mode and execution_broker are immutable after creation so order snapshots remain valid.';
COMMENT ON COLUMN trading_accounts.id IS
  'Primary identifier used by PaperBroker and the ledger.';

-- A live account must not be silently converted into a paper account (or into
-- another broker) because orders/fills snapshot the route at placement time.
CREATE FUNCTION prevent_trading_account_route_change() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  IF NEW.user_id IS DISTINCT FROM OLD.user_id
     OR NEW.mode IS DISTINCT FROM OLD.mode
     OR NEW.execution_broker IS DISTINCT FROM OLD.execution_broker THEN
    RAISE EXCEPTION 'trading account owner, mode and execution_broker are immutable; create a new account instead'
      USING ERRCODE = '55000';
  END IF;
  RETURN NEW;
END;
$$;

CREATE TRIGGER trg_trading_accounts_route_immutable
BEFORE UPDATE ON trading_accounts
FOR EACH ROW EXECUTE FUNCTION prevent_trading_account_route_change();

-- ----------------------------------------------------------------------------
-- Per-account Pre-Trade RMS configuration
-- ----------------------------------------------------------------------------

CREATE TABLE risk_settings (
  account_id UUID PRIMARY KEY REFERENCES trading_accounts(id) ON DELETE CASCADE,
  max_daily_loss_amount NUMERIC(18,4) NOT NULL DEFAULT 10000.0000,
  max_daily_loss_pct NUMERIC(7,4) NOT NULL DEFAULT 2.0000,
  max_open_positions INTEGER NOT NULL DEFAULT 5,
  max_capital_per_trade NUMERIC(18,4) NOT NULL DEFAULT 100000.0000,
  auto_square_off_enabled BOOLEAN NOT NULL DEFAULT TRUE,
  auto_square_off_time TIME WITHOUT TIME ZONE NOT NULL DEFAULT '15:15:00',
  mpp_slippage_bps NUMERIC(9,4) NOT NULL DEFAULT 25.0000,
  paper_slippage_bps NUMERIC(9,4) NOT NULL DEFAULT 5.0000,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  CONSTRAINT risk_settings_daily_loss_amount_chk CHECK (max_daily_loss_amount > 0),
  CONSTRAINT risk_settings_daily_loss_pct_chk CHECK (
    max_daily_loss_pct > 0 AND max_daily_loss_pct <= 100
  ),
  CONSTRAINT risk_settings_open_positions_chk CHECK (max_open_positions > 0),
  CONSTRAINT risk_settings_capital_per_trade_chk CHECK (max_capital_per_trade > 0),
  CONSTRAINT risk_settings_mpp_bps_chk CHECK (mpp_slippage_bps BETWEEN 0 AND 1000),
  CONSTRAINT risk_settings_slippage_bps_chk CHECK (paper_slippage_bps BETWEEN 0 AND 1000)
);

COMMENT ON TABLE risk_settings IS
  'Per-account Pre-Trade RMS limits. A daily-loss breach occurs when net loss exceeds EITHER max_daily_loss_amount OR max_daily_loss_pct of day-start equity. auto_square_off_time is interpreted in Asia/Kolkata (default 15:15 IST) and applies to MIS positions only. The 8 OPS egress limiter is a service-level hard ceiling per broker/exchange and is not configurable per account.';

-- ----------------------------------------------------------------------------
-- Paper wallet and immutable ledger
-- ----------------------------------------------------------------------------

CREATE TABLE paper_accounts (
  account_id UUID PRIMARY KEY REFERENCES trading_accounts(id) ON DELETE RESTRICT,
  currency CHAR(3) NOT NULL DEFAULT 'INR',
  initial_capital NUMERIC(18,4) NOT NULL DEFAULT 500000.0000,
  cash_balance NUMERIC(18,4) NOT NULL DEFAULT 500000.0000,
  blocked_margin NUMERIC(18,4) NOT NULL DEFAULT 0,
  realized_pnl NUMERIC(18,4) NOT NULL DEFAULT 0,
  total_charges_paid NUMERIC(18,4) NOT NULL DEFAULT 0,
  day_start_equity NUMERIC(18,4) NOT NULL DEFAULT 500000.0000,
  day_start_date DATE NOT NULL DEFAULT ((now() AT TIME ZONE 'Asia/Kolkata')::date),
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  CONSTRAINT paper_accounts_currency_chk CHECK (currency = 'INR'),
  CONSTRAINT paper_accounts_initial_capital_chk CHECK (initial_capital > 0),
  CONSTRAINT paper_accounts_cash_balance_chk CHECK (cash_balance >= 0),
  CONSTRAINT paper_accounts_blocked_margin_chk CHECK (blocked_margin >= 0),
  CONSTRAINT paper_accounts_margin_le_cash_chk CHECK (blocked_margin <= cash_balance),
  CONSTRAINT paper_accounts_charges_chk CHECK (total_charges_paid >= 0),
  CONSTRAINT paper_accounts_day_start_equity_chk CHECK (day_start_equity > 0)
);

COMMENT ON TABLE paper_accounts IS
  'Virtual INR wallet for PaperBroker. Default initial capital is INR 5,00,000.0000. cash_balance is total wallet cash (including blocked_margin); available cash = cash_balance - blocked_margin. realized_pnl is gross realized P&L; total_charges_paid is tracked separately so net P&L = realized_pnl - total_charges_paid.';

-- ----------------------------------------------------------------------------
-- Instrument master (NSE / BSE / NFO / MCX)
-- ----------------------------------------------------------------------------

CREATE TABLE instruments (
  id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  exchange exchange_code NOT NULL,
  tradingsymbol TEXT NOT NULL,
  name TEXT NOT NULL DEFAULT '',
  instrument_type instrument_type NOT NULL,
  underlying TEXT,
  expiry_date DATE,
  strike_price NUMERIC(18,4),
  option_type option_type,
  lot_size INTEGER NOT NULL DEFAULT 1,
  tick_size NUMERIC(18,4) NOT NULL DEFAULT 0.0500,
  freeze_quantity BIGINT NOT NULL DEFAULT 0,
  is_active BOOLEAN NOT NULL DEFAULT TRUE,
  last_synced_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  CONSTRAINT instruments_exchange_symbol_uniq UNIQUE (exchange, tradingsymbol),
  CONSTRAINT instruments_symbol_not_blank_chk CHECK (char_length(btrim(tradingsymbol)) BETWEEN 1 AND 64),
  CONSTRAINT instruments_lot_size_chk CHECK (lot_size > 0),
  CONSTRAINT instruments_tick_size_chk CHECK (tick_size > 0),
  CONSTRAINT instruments_freeze_quantity_chk CHECK (freeze_quantity >= 0),
  CONSTRAINT instruments_strike_positive_chk CHECK (strike_price IS NULL OR strike_price > 0),
  CONSTRAINT instruments_derivative_shape_chk CHECK (
    (instrument_type IN ('EQ', 'IDX')
      AND underlying IS NULL
      AND expiry_date IS NULL
      AND strike_price IS NULL
      AND option_type IS NULL)
    OR
    (instrument_type = 'FUT'
      AND underlying IS NOT NULL
      AND expiry_date IS NOT NULL
      AND strike_price IS NULL
      AND option_type IS NULL)
    OR
    (instrument_type = 'CE'
      AND underlying IS NOT NULL
      AND expiry_date IS NOT NULL
      AND strike_price IS NOT NULL
      AND option_type = 'CE')
    OR
    (instrument_type = 'PE'
      AND underlying IS NOT NULL
      AND expiry_date IS NOT NULL
      AND strike_price IS NOT NULL
      AND option_type = 'PE')
  )
);

CREATE INDEX idx_instruments_option_chain
  ON instruments (underlying, expiry_date, option_type, strike_price)
  WHERE is_active AND instrument_type IN ('CE', 'PE');
CREATE INDEX idx_instruments_futures
  ON instruments (underlying, expiry_date)
  WHERE is_active AND instrument_type = 'FUT';
CREATE INDEX idx_instruments_exchange_active
  ON instruments (exchange, is_active);

COMMENT ON TABLE instruments IS
  'Canonical Indian instrument master synced daily at 08:30 IST for NSE/BSE/NFO/MCX. Contains lot sizes, tick sizes (default INR 0.05), expiry/strike and exchange freeze quantities. Dynamic strike resolution (for example NIFTY ATM CE) queries the option-chain index by underlying, expiry, option type and strike.';
COMMENT ON COLUMN instruments.freeze_quantity IS
  'Exchange freeze quantity for the instrument; 0 means not applicable.';

CREATE TABLE instrument_broker_tokens (
  id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  instrument_id BIGINT NOT NULL REFERENCES instruments(id) ON DELETE CASCADE,
  broker broker_name NOT NULL,
  broker_token TEXT NOT NULL,
  exchange_segment TEXT,
  trading_symbol TEXT,
  raw_payload JSONB NOT NULL DEFAULT '{}'::jsonb,
  synced_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  CONSTRAINT instrument_broker_tokens_broker_chk CHECK (broker IN ('ZERODHA', 'DHAN')),
  CONSTRAINT instrument_broker_tokens_broker_token_uniq UNIQUE (broker, broker_token),
  CONSTRAINT instrument_broker_tokens_instrument_broker_uniq UNIQUE (instrument_id, broker),
  CONSTRAINT instrument_broker_tokens_token_chk CHECK (char_length(btrim(broker_token)) BETWEEN 1 AND 64)
);

COMMENT ON TABLE instrument_broker_tokens IS
  'Maps canonical instruments to broker-specific tokens/security IDs (Zerodha instrument_token, Dhan securityId) and exchange segments.';

-- ----------------------------------------------------------------------------
-- Time-series market data (TimescaleDB hypertables)
-- ----------------------------------------------------------------------------

CREATE TABLE candles (
  instrument_id BIGINT NOT NULL REFERENCES instruments(id) ON DELETE RESTRICT,
  timeframe candle_timeframe NOT NULL,
  bucket_start TIMESTAMPTZ NOT NULL,
  open NUMERIC(18,4) NOT NULL,
  high NUMERIC(18,4) NOT NULL,
  low NUMERIC(18,4) NOT NULL,
  close NUMERIC(18,4) NOT NULL,
  volume NUMERIC(20,4) NOT NULL DEFAULT 0,
  turnover NUMERIC(24,4) NOT NULL DEFAULT 0,
  open_interest NUMERIC(20,4),
  tick_count INTEGER NOT NULL DEFAULT 0,
  source TEXT NOT NULL DEFAULT 'oms-go',
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (instrument_id, timeframe, bucket_start),
  CONSTRAINT candles_prices_positive_chk CHECK (
    open > 0 AND high > 0 AND low > 0 AND close > 0
  ),
  CONSTRAINT candles_ohlc_chk CHECK (
    high >= GREATEST(open, close, low)
    AND low <= LEAST(open, close, high)
  ),
  CONSTRAINT candles_volume_chk CHECK (volume >= 0),
  CONSTRAINT candles_turnover_chk CHECK (turnover >= 0),
  CONSTRAINT candles_open_interest_chk CHECK (open_interest IS NULL OR open_interest >= 0),
  CONSTRAINT candles_tick_count_chk CHECK (tick_count >= 0)
);

SELECT create_hypertable(
  'candles',
  by_range('bucket_start', INTERVAL '30 days'),
  if_not_exists => TRUE
);

-- Recent chunks stay uncompressed for fast upserts from the candle aggregator;
-- chunks older than 30 days are compressed by background policy.
ALTER TABLE candles SET (
  timescaledb.compress,
  timescaledb.compress_segmentby = 'instrument_id, timeframe',
  timescaledb.compress_orderby = 'bucket_start DESC'
);

SELECT add_compression_policy('candles', INTERVAL '30 days', if_not_exists => TRUE);

COMMENT ON TABLE candles IS
  'OHLCV candles for 1m/3m/5m/15m/1h/1d, stored as a TimescaleDB hypertable keyed by (instrument_id, timeframe, bucket_start). Aggregation is performed by oms-go and published via Redis Pub/Sub.';

CREATE TABLE market_ticks (
  instrument_id BIGINT NOT NULL REFERENCES instruments(id) ON DELETE RESTRICT,
  ts TIMESTAMPTZ NOT NULL,
  last_price NUMERIC(18,4) NOT NULL,
  last_quantity BIGINT NOT NULL DEFAULT 0,
  volume NUMERIC(20,4),
  open_interest NUMERIC(20,4),
  bid_price NUMERIC(18,4),
  ask_price NUMERIC(18,4),
  source broker_name NOT NULL,
  received_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
  CONSTRAINT market_ticks_last_price_chk CHECK (last_price > 0),
  CONSTRAINT market_ticks_last_quantity_chk CHECK (last_quantity >= 0),
  CONSTRAINT market_ticks_volume_chk CHECK (volume IS NULL OR volume >= 0),
  CONSTRAINT market_ticks_open_interest_chk CHECK (open_interest IS NULL OR open_interest >= 0),
  CONSTRAINT market_ticks_quote_chk CHECK (
    (bid_price IS NULL AND ask_price IS NULL)
    OR (bid_price IS NOT NULL AND ask_price IS NOT NULL
        AND bid_price > 0 AND ask_price > 0 AND ask_price >= bid_price)
  ),
  CONSTRAINT market_ticks_source_chk CHECK (source IN ('PAPER', 'ZERODHA', 'DHAN'))
);

SELECT create_hypertable(
  'market_ticks',
  by_range('ts', INTERVAL '1 day'),
  if_not_exists => TRUE
);

CREATE INDEX idx_market_ticks_instrument_ts
  ON market_ticks (instrument_id, ts DESC);

-- Raw ticks are short-lived: compress after 1 day and retain for 7 days.
-- Aggregated candles are the durable history.
ALTER TABLE market_ticks SET (
  timescaledb.compress,
  timescaledb.compress_segmentby = 'instrument_id',
  timescaledb.compress_orderby = 'ts DESC'
);

SELECT add_compression_policy('market_ticks', INTERVAL '1 day', if_not_exists => TRUE);
SELECT add_retention_policy('market_ticks', INTERVAL '7 days', if_not_exists => TRUE);

COMMENT ON TABLE market_ticks IS
  'Short-retention raw tick hypertable (7 days, compressed after 1 day) for audit/replay of tick-to-candle aggregation.';

-- ----------------------------------------------------------------------------
-- Strategies, forward tests and TradingView webhook bridge
-- ----------------------------------------------------------------------------

CREATE TABLE strategies (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  user_id UUID NOT NULL REFERENCES users(id) ON DELETE RESTRICT,
  account_id UUID NOT NULL,
  name TEXT NOT NULL,
  description TEXT NOT NULL DEFAULT '',
  engine strategy_engine NOT NULL DEFAULT 'DSL',
  status strategy_status NOT NULL DEFAULT 'DRAFT',
  definition JSONB NOT NULL DEFAULT '{}'::jsonb,
  definition_version INTEGER NOT NULL DEFAULT 1,
  paused_reason TEXT,
  paused_at TIMESTAMPTZ,
  activated_at TIMESTAMPTZ,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  CONSTRAINT strategies_name_chk CHECK (char_length(btrim(name)) BETWEEN 1 AND 120),
  CONSTRAINT strategies_user_name_uniq UNIQUE (user_id, name),
  CONSTRAINT strategies_definition_version_chk CHECK (definition_version > 0),
  CONSTRAINT strategies_definition_object_chk CHECK (jsonb_typeof(definition) = 'object'),
  CONSTRAINT strategies_account_owner_fk
    FOREIGN KEY (account_id, user_id)
    REFERENCES trading_accounts (id, user_id) ON DELETE RESTRICT,
  CONSTRAINT strategies_identity_uniq UNIQUE (id, account_id, user_id)
);

CREATE INDEX idx_strategies_user_status ON strategies (user_id, status);

COMMENT ON TABLE strategies IS
  'Strategy definitions (DSL or webhook-driven). status ACTIVE means eligible to trade; the Kill Switch pauses all ACTIVE strategies and records paused_reason = KILL_SWITCH. definition is a JSON object; monetary constants inside it must be decimal strings, not floats.';

CREATE TABLE forward_tests (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  user_id UUID NOT NULL,
  strategy_id UUID NOT NULL,
  account_id UUID NOT NULL,
  status forward_test_status NOT NULL DEFAULT 'ACTIVE',
  initial_capital NUMERIC(18,4) NOT NULL,
  config JSONB NOT NULL DEFAULT '{}'::jsonb,
  error_message TEXT,
  started_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  stopped_at TIMESTAMPTZ,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  CONSTRAINT forward_tests_initial_capital_chk CHECK (initial_capital > 0),
  CONSTRAINT forward_tests_config_object_chk CHECK (jsonb_typeof(config) = 'object'),
  CONSTRAINT forward_tests_time_chk CHECK (stopped_at IS NULL OR stopped_at >= started_at),
  CONSTRAINT forward_tests_account_owner_fk
    FOREIGN KEY (account_id, user_id)
    REFERENCES trading_accounts (id, user_id) ON DELETE RESTRICT,
  CONSTRAINT forward_tests_strategy_scope_fk
    FOREIGN KEY (strategy_id, account_id, user_id)
    REFERENCES strategies (id, account_id, user_id) ON DELETE RESTRICT,
  CONSTRAINT forward_tests_identity_uniq UNIQUE (id, account_id, user_id)
);

-- At most one live/paused forward test per strategy, and one active forward
-- test per paper account (keeps P&L attribution and risk limits unambiguous).
CREATE UNIQUE INDEX uq_forward_tests_strategy_live
  ON forward_tests (strategy_id)
  WHERE status IN ('ACTIVE', 'PAUSED');
CREATE UNIQUE INDEX uq_forward_tests_account_active
  ON forward_tests (account_id)
  WHERE status = 'ACTIVE';
CREATE INDEX idx_forward_tests_user ON forward_tests (user_id, created_at DESC);

COMMENT ON TABLE forward_tests IS
  'Live paper-trading runs of a strategy against PaperBroker. Orders raised during a run carry forward_test_id for attribution. Only PAPER accounts are permitted (enforced by trigger below).';

CREATE FUNCTION enforce_forward_test_paper_account() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
  acct_mode trading_mode;
BEGIN
  SELECT mode INTO acct_mode
  FROM trading_accounts
  WHERE id = NEW.account_id;

  IF acct_mode IS DISTINCT FROM 'PAPER' THEN
    RAISE EXCEPTION 'forward tests require a PAPER trading account (account %)', NEW.account_id
      USING ERRCODE = '23514';
  END IF;
  RETURN NEW;
END;
$$;

CREATE TRIGGER trg_forward_tests_paper_only
BEFORE INSERT OR UPDATE ON forward_tests
FOR EACH ROW EXECUTE FUNCTION enforce_forward_test_paper_account();

CREATE TABLE webhook_endpoints (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  user_id UUID NOT NULL REFERENCES users(id) ON DELETE RESTRICT,
  strategy_id UUID NOT NULL,
  account_id UUID NOT NULL,
  -- SHA-256 of the random URL token. The raw token appears only in the
  -- generated URL returned once to the user.
  url_token_hash BYTEA NOT NULL UNIQUE,
  url_token_prefix TEXT NOT NULL,
  -- AES-256-GCM envelope for the per-endpoint / per-user HMAC-SHA256 secret.
  hmac_secret_ciphertext BYTEA NOT NULL,
  hmac_secret_nonce BYTEA NOT NULL,
  hmac_key_version SMALLINT NOT NULL DEFAULT 1,
  hmac_window_seconds INTEGER NOT NULL DEFAULT 300,
  is_active BOOLEAN NOT NULL DEFAULT TRUE,
  last_used_at TIMESTAMPTZ,
  last_source_ip INET,
  rotated_at TIMESTAMPTZ,
  revoked_at TIMESTAMPTZ,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  CONSTRAINT webhook_endpoints_strategy_uniq UNIQUE (strategy_id),
  CONSTRAINT webhook_endpoints_strategy_scope_fk
    FOREIGN KEY (strategy_id, account_id, user_id)
    REFERENCES strategies (id, account_id, user_id) ON DELETE RESTRICT,
  CONSTRAINT webhook_endpoints_url_hash_len_chk CHECK (octet_length(url_token_hash) = 32),
  CONSTRAINT webhook_endpoints_prefix_chk CHECK (char_length(url_token_prefix) BETWEEN 4 AND 16),
  CONSTRAINT webhook_endpoints_hmac_nonce_chk CHECK (octet_length(hmac_secret_nonce) = 12),
  CONSTRAINT webhook_endpoints_hmac_key_version_chk CHECK (hmac_key_version > 0),
  CONSTRAINT webhook_endpoints_hmac_window_chk CHECK (hmac_window_seconds BETWEEN 30 AND 3600),
  CONSTRAINT webhook_endpoints_hmac_cipher_len_chk CHECK (octet_length(hmac_secret_ciphertext) > 0),
  CONSTRAINT webhook_endpoints_active_shape_chk CHECK (
    (is_active = TRUE AND revoked_at IS NULL)
    OR is_active = FALSE
  )
);

CREATE INDEX idx_webhook_endpoints_user ON webhook_endpoints (user_id, is_active);

COMMENT ON TABLE webhook_endpoints IS
  'One authenticated TradingView webhook endpoint per strategy. Requests must present the URL token whose SHA-256 equals url_token_hash AND a valid HMAC-SHA256 signature over timestamp + raw body using the decrypted hmac secret. Timestamp must be inside hmac_window_seconds; Redis idempotency lock + webhook_deliveries unique key prevent duplicate execution.';

CREATE TABLE webhook_deliveries (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  webhook_id UUID NOT NULL REFERENCES webhook_endpoints(id) ON DELETE RESTRICT,
  idempotency_key TEXT NOT NULL,
  body_sha256 BYTEA NOT NULL,
  signature_verified BOOLEAN NOT NULL DEFAULT FALSE,
  status webhook_delivery_status NOT NULL DEFAULT 'PROCESSING',
  http_status SMALLINT,
  source_ip INET,
  payload JSONB,
  error_code TEXT,
  error_message TEXT,
  received_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
  completed_at TIMESTAMPTZ,
  CONSTRAINT webhook_deliveries_idempotency_uniq UNIQUE (webhook_id, idempotency_key),
  CONSTRAINT webhook_deliveries_idempotency_key_chk CHECK (char_length(idempotency_key) BETWEEN 1 AND 200),
  CONSTRAINT webhook_deliveries_body_hash_len_chk CHECK (octet_length(body_sha256) = 32),
  CONSTRAINT webhook_deliveries_http_status_chk CHECK (
    http_status IS NULL OR http_status BETWEEN 100 AND 599
  ),
  CONSTRAINT webhook_deliveries_payload_object_chk CHECK (
    payload IS NULL OR jsonb_typeof(payload) = 'object'
  ),
  CONSTRAINT webhook_deliveries_verified_payload_chk CHECK (
    signature_verified = TRUE OR payload IS NULL
  ),
  CONSTRAINT webhook_deliveries_accepted_verified_chk CHECK (
    status NOT IN ('ACCEPTED', 'DUPLICATE') OR signature_verified = TRUE
  )
);

CREATE INDEX idx_webhook_deliveries_webhook
  ON webhook_deliveries (webhook_id, received_at DESC);
CREATE INDEX idx_webhook_deliveries_processing
  ON webhook_deliveries (received_at)
  WHERE status = 'PROCESSING';

COMMENT ON TABLE webhook_deliveries IS
  'Durable webhook inbox and idempotency ledger. (webhook_id, idempotency_key) is unique as a second line of defence behind the Redis lock. Only signature-verified payloads are stored.';

CREATE TABLE signals (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  user_id UUID NOT NULL,
  account_id UUID NOT NULL,
  strategy_id UUID,
  webhook_delivery_id UUID UNIQUE REFERENCES webhook_deliveries(id) ON DELETE RESTRICT,
  instrument_id BIGINT REFERENCES instruments(id) ON DELETE RESTRICT,
  symbol TEXT,
  action signal_action NOT NULL,
  quantity BIGINT,
  order_type order_type,
  product_type product_type,
  price NUMERIC(18,4),
  trigger_price NUMERIC(18,4),
  payload JSONB NOT NULL DEFAULT '{}'::jsonb,
  status signal_status NOT NULL DEFAULT 'RECEIVED',
  reject_reason TEXT,
  correlation_id UUID NOT NULL DEFAULT gen_random_uuid(),
  received_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
  processed_at TIMESTAMPTZ,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  CONSTRAINT signals_identity_uniq UNIQUE (id, account_id, user_id),
  CONSTRAINT signals_account_owner_fk
    FOREIGN KEY (account_id, user_id)
    REFERENCES trading_accounts (id, user_id) ON DELETE RESTRICT,
  CONSTRAINT signals_strategy_scope_fk
    FOREIGN KEY (strategy_id, account_id, user_id)
    REFERENCES strategies (id, account_id, user_id) ON DELETE RESTRICT,
  CONSTRAINT signals_quantity_chk CHECK (quantity IS NULL OR quantity > 0),
  CONSTRAINT signals_price_chk CHECK (price IS NULL OR price > 0),
  CONSTRAINT signals_trigger_price_chk CHECK (trigger_price IS NULL OR trigger_price > 0),
  CONSTRAINT signals_payload_object_chk CHECK (jsonb_typeof(payload) = 'object')
);

CREATE INDEX idx_signals_user_received ON signals (user_id, received_at DESC);
CREATE INDEX idx_signals_strategy_received ON signals (strategy_id, received_at DESC)
  WHERE strategy_id IS NOT NULL;
CREATE INDEX idx_signals_correlation ON signals (correlation_id);

COMMENT ON TABLE signals IS
  'Normalised trading intent from TradingView webhooks or in-app strategies. One signal may fan out into multiple orders (for example entry + protective legs); orders.signal_id links back.';

-- ----------------------------------------------------------------------------
-- Orders, fills, positions and daily P&L
-- ----------------------------------------------------------------------------

CREATE TABLE orders (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  user_id UUID NOT NULL,
  account_id UUID NOT NULL,
  -- Route snapshot; immutable and FK-checked against the owning account.
  trading_mode trading_mode NOT NULL,
  execution_broker broker_name NOT NULL,
  instrument_id BIGINT NOT NULL REFERENCES instruments(id) ON DELETE RESTRICT,
  strategy_id UUID,
  forward_test_id UUID,
  signal_id UUID,
  client_order_id TEXT NOT NULL,
  broker_order_id TEXT,
  side order_side NOT NULL,
  order_type order_type NOT NULL,
  product_type product_type NOT NULL,
  validity order_validity NOT NULL DEFAULT 'DAY',
  quantity BIGINT NOT NULL,
  filled_quantity BIGINT NOT NULL DEFAULT 0,
  cancelled_quantity BIGINT NOT NULL DEFAULT 0,
  price NUMERIC(18,4),
  trigger_price NUMERIC(18,4),
  -- Market Price Protection: worst acceptable routed price for MARKET / SL-M
  -- intent. When set, egress places a protected LIMIT / SL-LIMIT order at this
  -- price instead of an unprotected market order.
  protection_price NUMERIC(18,4),
  average_fill_price NUMERIC(18,4),
  status order_status NOT NULL DEFAULT 'CREATED',
  source order_source NOT NULL DEFAULT 'TERMINAL',
  reject_reason TEXT,
  acked_at TIMESTAMPTZ,
  -- Durable stop-trigger state for SL/SL-M so a triggered stop remains active
  -- across subsequent quotes even after price moves back through the trigger.
  triggered_at TIMESTAMPTZ,
  completed_at TIMESTAMPTZ,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  CONSTRAINT orders_account_scope_fk
    FOREIGN KEY (account_id, user_id, trading_mode, execution_broker)
    REFERENCES trading_accounts (id, user_id, mode, execution_broker) ON DELETE RESTRICT,
  CONSTRAINT orders_strategy_scope_fk
    FOREIGN KEY (strategy_id, account_id, user_id)
    REFERENCES strategies (id, account_id, user_id) ON DELETE RESTRICT,
  CONSTRAINT orders_forward_test_scope_fk
    FOREIGN KEY (forward_test_id, account_id, user_id)
    REFERENCES forward_tests (id, account_id, user_id) ON DELETE RESTRICT,
  CONSTRAINT orders_signal_scope_fk
    FOREIGN KEY (signal_id, account_id, user_id)
    REFERENCES signals (id, account_id, user_id) ON DELETE RESTRICT,
  CONSTRAINT orders_client_order_uniq UNIQUE (account_id, client_order_id),
  CONSTRAINT orders_identity_uniq UNIQUE (id, account_id, instrument_id, side),
  CONSTRAINT orders_client_order_id_chk CHECK (
    char_length(btrim(client_order_id)) BETWEEN 1 AND 80
  ),
  CONSTRAINT orders_broker_order_id_chk CHECK (
    broker_order_id IS NULL OR char_length(btrim(broker_order_id)) BETWEEN 1 AND 128
  ),
  CONSTRAINT orders_quantity_chk CHECK (quantity > 0),
  CONSTRAINT orders_filled_quantity_chk CHECK (filled_quantity >= 0 AND filled_quantity <= quantity),
  CONSTRAINT orders_cancelled_quantity_chk CHECK (cancelled_quantity >= 0),
  CONSTRAINT orders_filled_cancelled_chk CHECK (filled_quantity + cancelled_quantity <= quantity),
  CONSTRAINT orders_price_chk CHECK (price IS NULL OR price > 0),
  CONSTRAINT orders_trigger_price_chk CHECK (trigger_price IS NULL OR trigger_price > 0),
  CONSTRAINT orders_protection_price_chk CHECK (protection_price IS NULL OR protection_price > 0),
  -- MPP only applies to MARKET / SL-M intent; LIMIT / SL already carry a price.
  CONSTRAINT orders_protection_price_scope_chk CHECK (
    protection_price IS NULL OR order_type IN ('MARKET', 'SL-M')
  ),
  CONSTRAINT orders_average_fill_price_chk CHECK (
    average_fill_price IS NULL OR average_fill_price > 0
  ),
  -- LIMIT and SL need a limit price; MARKET and SL-M must not carry one.
  CONSTRAINT orders_price_shape_chk CHECK (
    (order_type IN ('LIMIT', 'SL') AND price IS NOT NULL)
    OR (order_type IN ('MARKET', 'SL-M') AND price IS NULL)
  ),
  -- SL and SL-M need a trigger price; MARKET and LIMIT must not carry one.
  CONSTRAINT orders_trigger_shape_chk CHECK (
    (order_type IN ('SL', 'SL-M') AND trigger_price IS NOT NULL)
    OR (order_type IN ('MARKET', 'LIMIT') AND trigger_price IS NULL)
  ),
  CONSTRAINT orders_reject_reason_chk CHECK (
    status NOT IN ('REJECTED', 'RISK_REJECTED')
    OR (reject_reason IS NOT NULL AND btrim(reject_reason) <> '')
  ),
  CONSTRAINT orders_filled_price_chk CHECK (
    filled_quantity = 0 OR average_fill_price IS NOT NULL
  ),
  CONSTRAINT orders_forward_test_source_chk CHECK (
    source <> 'FORWARD_TEST' OR forward_test_id IS NOT NULL
  )
);

CREATE UNIQUE INDEX uq_orders_account_broker_order_id
  ON orders (account_id, broker_order_id)
  WHERE broker_order_id IS NOT NULL;
CREATE INDEX idx_orders_active_by_account
  ON orders (account_id, status, created_at)
  WHERE status IN ('CREATED', 'PENDING_SUBMIT', 'OPEN', 'PARTIALLY_FILLED', 'PENDING_CANCEL');
CREATE INDEX idx_orders_user_created ON orders (user_id, created_at DESC);
CREATE INDEX idx_orders_instrument_created ON orders (instrument_id, created_at DESC);
CREATE INDEX idx_orders_strategy_created ON orders (strategy_id, created_at DESC)
  WHERE strategy_id IS NOT NULL;
CREATE INDEX idx_orders_signal ON orders (signal_id)
  WHERE signal_id IS NOT NULL;

COMMENT ON TABLE orders IS
  'OMS order state machine. Lifecycle: CREATED -> PENDING_SUBMIT -> OPEN -> PARTIALLY_FILLED -> FILLED, or CANCELLED / REJECTED / EXPIRED; RMS rejects become RISK_REJECTED. trading_mode/execution_broker are snapshots of the account route. client_order_id is the idempotency key towards the broker and is unique per account.';
COMMENT ON COLUMN orders.protection_price IS
  'Optional Market Price Protection cap computed by RMS/egress from LTP and the account mpp_slippage_bps. Stored in NUMERIC(18,4) so protected routing never relies on binary floating point.';

CREATE TABLE fills (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  order_id UUID NOT NULL,
  account_id UUID NOT NULL REFERENCES trading_accounts(id) ON DELETE RESTRICT,
  instrument_id BIGINT NOT NULL REFERENCES instruments(id) ON DELETE RESTRICT,
  broker_fill_id TEXT NOT NULL,
  side order_side NOT NULL,
  quantity BIGINT NOT NULL,
  price NUMERIC(18,4) NOT NULL,
  gross_value NUMERIC(18,4) GENERATED ALWAYS AS (price * quantity) STORED,
  brokerage NUMERIC(18,4) NOT NULL DEFAULT 0,
  stt_ctt NUMERIC(18,4) NOT NULL DEFAULT 0,
  exchange_txn_fee NUMERIC(18,4) NOT NULL DEFAULT 0,
  sebi_fee NUMERIC(18,4) NOT NULL DEFAULT 0,
  gst NUMERIC(18,4) NOT NULL DEFAULT 0,
  stamp_duty NUMERIC(18,4) NOT NULL DEFAULT 0,
  total_charges NUMERIC(18,4) NOT NULL DEFAULT 0,
  net_cash_flow NUMERIC(18,4) NOT NULL,
  filled_at TIMESTAMPTZ NOT NULL,
  created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
  CONSTRAINT fills_order_scope_fk
    FOREIGN KEY (order_id, account_id, instrument_id, side)
    REFERENCES orders (id, account_id, instrument_id, side) ON DELETE RESTRICT,
  CONSTRAINT fills_account_broker_fill_uniq UNIQUE (account_id, broker_fill_id),
  CONSTRAINT fills_broker_fill_id_chk CHECK (char_length(btrim(broker_fill_id)) BETWEEN 1 AND 128),
  CONSTRAINT fills_quantity_chk CHECK (quantity > 0),
  CONSTRAINT fills_price_chk CHECK (price > 0),
  CONSTRAINT fills_charge_non_negative_chk CHECK (
    brokerage >= 0 AND stt_ctt >= 0 AND exchange_txn_fee >= 0
    AND sebi_fee >= 0 AND gst >= 0 AND stamp_duty >= 0 AND total_charges >= 0
  ),
  CONSTRAINT fills_charges_total_chk CHECK (
    total_charges = brokerage + stt_ctt + exchange_txn_fee + sebi_fee + gst + stamp_duty
  ),
  -- BUY always consumes cash. SELL normally credits cash, but may be slightly
  -- negative for tiny orders whose statutory charges exceed the gross value.
  CONSTRAINT fills_cashflow_math_chk CHECK (
    (side = 'BUY' AND net_cash_flow = -(gross_value + total_charges))
    OR (side = 'SELL' AND net_cash_flow = gross_value - total_charges)
  )
);

CREATE INDEX idx_fills_order ON fills (order_id);
CREATE INDEX idx_fills_account_time ON fills (account_id, filled_at DESC);
CREATE INDEX idx_fills_instrument_time ON fills (instrument_id, filled_at DESC);

COMMENT ON TABLE fills IS
  'Immutable execution records (append-only trigger below). Each fill stores the full Indian statutory charge breakdown: flat brokerage, STT/CTT, exchange transaction fee, SEBI fee, 18% GST, stamp duty. net_cash_flow is signed: BUY = -(gross_value + charges), SELL = gross_value - charges. PaperBroker and live broker fills share this table.';
COMMENT ON COLUMN fills.gross_value IS
  'Generated as price * quantity in exact NUMERIC arithmetic.';

CREATE TABLE paper_ledger_entries (
  id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  account_id UUID NOT NULL REFERENCES paper_accounts(account_id) ON DELETE RESTRICT,
  fill_id UUID REFERENCES fills(id) ON DELETE RESTRICT,
  entry_type paper_ledger_entry_type NOT NULL,
  amount NUMERIC(18,4) NOT NULL,
  balance_after NUMERIC(18,4) NOT NULL,
  reference_type TEXT NOT NULL DEFAULT 'SYSTEM',
  reference_id TEXT,
  description TEXT NOT NULL DEFAULT '',
  created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
  CONSTRAINT paper_ledger_entries_amount_non_zero_chk CHECK (amount <> 0),
  CONSTRAINT paper_ledger_entries_balance_after_chk CHECK (balance_after >= 0),
  CONSTRAINT paper_ledger_entries_fill_shape_chk CHECK (
    entry_type NOT IN ('TRADE_SETTLEMENT', 'CHARGE') OR fill_id IS NOT NULL
  ),
  CONSTRAINT paper_ledger_entries_charge_sign_chk CHECK (entry_type <> 'CHARGE' OR amount < 0),
  CONSTRAINT paper_ledger_entries_opening_sign_chk CHECK (
    entry_type <> 'OPENING_BALANCE' OR amount > 0
  ),
  CONSTRAINT paper_ledger_entries_reference_chk CHECK (char_length(btrim(reference_type)) BETWEEN 1 AND 64)
);

-- At most one settlement entry and one aggregate charge entry per fill.
CREATE UNIQUE INDEX uq_paper_ledger_entries_fill_entry_type
  ON paper_ledger_entries (fill_id, entry_type)
  WHERE fill_id IS NOT NULL;
CREATE INDEX idx_paper_ledger_entries_account
  ON paper_ledger_entries (account_id, id DESC);

COMMENT ON TABLE paper_ledger_entries IS
  'Append-only virtual INR cash ledger. For every fill, TRADE_SETTLEMENT posts the gross cash movement (-gross_value on BUY, +gross_value on SELL) and CHARGE posts -total_charges; the two entries sum to fills.net_cash_flow. Account opening posts a positive OPENING_BALANCE. Adjustments/resets are new entries, never edits. paper_accounts.cash_balance must equal the latest balance_after for the account.';

CREATE TABLE positions (
  account_id UUID NOT NULL REFERENCES trading_accounts(id) ON DELETE RESTRICT,
  instrument_id BIGINT NOT NULL REFERENCES instruments(id) ON DELETE RESTRICT,
  product_type product_type NOT NULL,
  trade_date DATE NOT NULL DEFAULT ((now() AT TIME ZONE 'Asia/Kolkata')::date),
  net_quantity BIGINT NOT NULL DEFAULT 0,
  avg_price NUMERIC(18,4),
  realized_pnl NUMERIC(18,4) NOT NULL DEFAULT 0,
  unrealized_pnl NUMERIC(18,4) NOT NULL DEFAULT 0,
  last_price NUMERIC(18,4),
  margin_blocked NUMERIC(18,4) NOT NULL DEFAULT 0,
  opened_at TIMESTAMPTZ,
  closed_at TIMESTAMPTZ,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (account_id, instrument_id, product_type, trade_date),
  CONSTRAINT positions_avg_price_chk CHECK (avg_price IS NULL OR avg_price > 0),
  CONSTRAINT positions_last_price_chk CHECK (last_price IS NULL OR last_price > 0),
  CONSTRAINT positions_margin_blocked_chk CHECK (margin_blocked >= 0),
  CONSTRAINT positions_flat_shape_chk CHECK (
    (net_quantity = 0 AND avg_price IS NULL AND margin_blocked = 0)
    OR (net_quantity <> 0 AND avg_price IS NOT NULL)
  ),
  CONSTRAINT positions_flat_unrealized_chk CHECK (
    net_quantity <> 0 OR unrealized_pnl = 0
  ),
  CONSTRAINT positions_time_chk CHECK (
    opened_at IS NULL OR closed_at IS NULL OR closed_at >= opened_at
  )
);

CREATE INDEX idx_positions_open_by_account
  ON positions (account_id, trade_date)
  WHERE net_quantity <> 0;
CREATE INDEX idx_positions_open_by_instrument
  ON positions (instrument_id)
  WHERE net_quantity <> 0;

COMMENT ON TABLE positions IS
  'Net day positions per account/instrument/product/trade_date (IST). net_quantity is signed (positive long, negative short); avg_price is the open-position average and becomes NULL when flat. realized_pnl is gross (before charges). Paper margin is blocked/released here; marks update unrealized_pnl and last_price.';

CREATE TABLE account_daily_stats (
  account_id UUID NOT NULL REFERENCES trading_accounts(id) ON DELETE RESTRICT,
  trade_date DATE NOT NULL DEFAULT ((now() AT TIME ZONE 'Asia/Kolkata')::date),
  day_start_equity NUMERIC(18,4) NOT NULL,
  realized_pnl NUMERIC(18,4) NOT NULL DEFAULT 0,
  unrealized_pnl NUMERIC(18,4) NOT NULL DEFAULT 0,
  charges_paid NUMERIC(18,4) NOT NULL DEFAULT 0,
  net_pnl NUMERIC(18,4) GENERATED ALWAYS AS (
    realized_pnl + unrealized_pnl - charges_paid
  ) STORED,
  open_positions INTEGER NOT NULL DEFAULT 0,
  orders_placed INTEGER NOT NULL DEFAULT 0,
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (account_id, trade_date),
  CONSTRAINT account_daily_stats_equity_chk CHECK (day_start_equity > 0),
  CONSTRAINT account_daily_stats_charges_chk CHECK (charges_paid >= 0),
  CONSTRAINT account_daily_stats_open_positions_chk CHECK (open_positions >= 0),
  CONSTRAINT account_daily_stats_orders_chk CHECK (orders_placed >= 0)
);

COMMENT ON TABLE account_daily_stats IS
  'Durable per-account daily P&L snapshot used by RMS and the terminal header. realized_pnl is gross; charges_paid covers all fills that day; net_pnl = realized_pnl + unrealized_pnl - charges_paid. Day-start equity is snapshotted at session start.';

-- ----------------------------------------------------------------------------
-- Immutable audit trail and alert outbox
-- ----------------------------------------------------------------------------

CREATE TABLE audit_events (
  id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  correlation_id UUID NOT NULL DEFAULT gen_random_uuid(),
  user_id UUID REFERENCES users(id) ON DELETE RESTRICT,
  account_id UUID REFERENCES trading_accounts(id) ON DELETE RESTRICT,
  strategy_id UUID REFERENCES strategies(id) ON DELETE RESTRICT,
  order_id UUID REFERENCES orders(id) ON DELETE RESTRICT,
  signal_id UUID REFERENCES signals(id) ON DELETE RESTRICT,
  webhook_delivery_id UUID REFERENCES webhook_deliveries(id) ON DELETE RESTRICT,
  event_type TEXT NOT NULL,
  actor_type audit_actor_type NOT NULL DEFAULT 'SYSTEM',
  actor_id TEXT,
  severity alert_severity NOT NULL DEFAULT 'INFO',
  summary TEXT NOT NULL,
  payload JSONB NOT NULL DEFAULT '{}'::jsonb,
  occurred_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
  CONSTRAINT audit_events_type_chk CHECK (event_type ~ '^[A-Z][A-Z0-9_]{2,63}$'),
  CONSTRAINT audit_events_summary_chk CHECK (char_length(btrim(summary)) BETWEEN 1 AND 500),
  CONSTRAINT audit_events_payload_object_chk CHECK (jsonb_typeof(payload) = 'object'),
  -- Defence in depth against accidental secret logging at the top level.
  -- Payload keys are lowercase by convention; nested values are the caller's
  -- responsibility and are additionally scrubbed by the Go audit writer.
  CONSTRAINT audit_events_no_secret_keys_chk CHECK (
    NOT (payload ?| ARRAY[
      'api_key', 'api_secret', 'access_token', 'refresh_token',
      'token', 'url_token', 'hmac_secret', 'secret_token',
      'password', 'secret', 'webhook_secret', 'authorization', 'master_key'
    ])
  )
);

CREATE INDEX idx_audit_events_user_id ON audit_events (user_id, id DESC);
CREATE INDEX idx_audit_events_order_id ON audit_events (order_id, id)
  WHERE order_id IS NOT NULL;
CREATE INDEX idx_audit_events_signal_id ON audit_events (signal_id, id)
  WHERE signal_id IS NOT NULL;
CREATE INDEX idx_audit_events_correlation ON audit_events (correlation_id, id);
CREATE INDEX idx_audit_events_type_time ON audit_events (event_type, occurred_at DESC);
CREATE INDEX idx_audit_events_webhook_delivery ON audit_events (webhook_delivery_id, id)
  WHERE webhook_delivery_id IS NOT NULL;

COMMENT ON TABLE audit_events IS
  'Append-only lifecycle audit log. Typical chain: SIGNAL_RECEIVED -> RMS_CHECK_PASSED/FAILED -> ORDER_DISPATCHED -> BROKER_ACK -> FILLED / REJECTED / CANCELLED. Append-only enforced by trigger: UPDATE, DELETE and TRUNCATE fail. Monies in payload must be decimal strings (e.g. "1250.5000"), never floating-point numbers, and secrets must never be included.';
COMMENT ON COLUMN audit_events.correlation_id IS
  'Groups every event belonging to one signal/order/kill-switch action. Generated once at ingress and propagated to orders, fills and notifications.';

CREATE TABLE notification_channels (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  channel notification_channel_type NOT NULL DEFAULT 'TELEGRAM',
  destination TEXT NOT NULL,
  min_severity alert_severity NOT NULL DEFAULT 'INFO',
  is_active BOOLEAN NOT NULL DEFAULT TRUE,
  is_verified BOOLEAN NOT NULL DEFAULT FALSE,
  verified_at TIMESTAMPTZ,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  CONSTRAINT notification_channels_destination_uniq UNIQUE (user_id, channel, destination),
  CONSTRAINT notification_channels_destination_chk CHECK (
    char_length(btrim(destination)) BETWEEN 1 AND 128
  ),
  CONSTRAINT notification_channels_verified_chk CHECK (
    is_verified = FALSE OR verified_at IS NOT NULL
  )
);

COMMENT ON TABLE notification_channels IS
  'Per-user alert destinations. For Telegram, destination is the chat ID; the bot token is service configuration loaded from environment variables and is never stored in the database.';

CREATE TABLE alert_outbox (
  id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  audit_event_id BIGINT NOT NULL REFERENCES audit_events(id) ON DELETE RESTRICT,
  channel notification_channel_type NOT NULL DEFAULT 'TELEGRAM',
  destination TEXT NOT NULL,
  message TEXT NOT NULL,
  status alert_delivery_status NOT NULL DEFAULT 'PENDING',
  attempts SMALLINT NOT NULL DEFAULT 0,
  max_attempts SMALLINT NOT NULL DEFAULT 5,
  next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  locked_at TIMESTAMPTZ,
  locked_by TEXT,
  sent_at TIMESTAMPTZ,
  last_error TEXT,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  CONSTRAINT alert_outbox_event_channel_dest_uniq UNIQUE (audit_event_id, channel, destination),
  CONSTRAINT alert_outbox_destination_chk CHECK (char_length(btrim(destination)) BETWEEN 1 AND 128),
  CONSTRAINT alert_outbox_message_chk CHECK (char_length(btrim(message)) BETWEEN 1 AND 4096),
  CONSTRAINT alert_outbox_attempts_chk CHECK (
    attempts >= 0 AND max_attempts BETWEEN 1 AND 20 AND attempts <= max_attempts
  ),
  CONSTRAINT alert_outbox_sent_chk CHECK (status <> 'SENT' OR sent_at IS NOT NULL)
);

CREATE INDEX idx_alert_outbox_claim
  ON alert_outbox (next_attempt_at, id)
  WHERE status IN ('PENDING', 'PROCESSING');

COMMENT ON TABLE alert_outbox IS
  'Transactional outbox for asynchronous Telegram alerts. Written in the same transaction as the triggering audit event; a background worker claims due rows with FOR UPDATE SKIP LOCKED, retries with backoff, and marks exhausted retries DEAD. message is pre-rendered plain text and must never contain secrets.';

-- ----------------------------------------------------------------------------
-- Kill switch (global per user)
-- ----------------------------------------------------------------------------

CREATE TABLE kill_switch_state (
  user_id UUID PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
  is_active BOOLEAN NOT NULL DEFAULT FALSE,
  reason TEXT,
  activated_at TIMESTAMPTZ,
  activated_by UUID REFERENCES users(id) ON DELETE RESTRICT,
  deactivated_at TIMESTAMPTZ,
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  CONSTRAINT kill_switch_state_active_shape_chk CHECK (
    (is_active = TRUE AND activated_at IS NOT NULL)
    OR (is_active = FALSE AND activated_at IS NULL AND activated_by IS NULL)
  )
);

COMMENT ON TABLE kill_switch_state IS
  'Authoritative per-user PANIC / KILL SWITCH state. When active, oms-go rejects all new webhook/strategy/manual orders, cancels pending orders, squares off open MIS positions and pauses active strategies. Mirrored to Redis for low-latency checks.';

CREATE TABLE kill_switch_events (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  user_id UUID NOT NULL REFERENCES users(id) ON DELETE RESTRICT,
  event_type kill_switch_event_type NOT NULL,
  reason TEXT,
  triggered_by UUID REFERENCES users(id) ON DELETE RESTRICT,
  correlation_id UUID NOT NULL DEFAULT gen_random_uuid(),
  summary JSONB NOT NULL DEFAULT '{}'::jsonb,
  created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
  CONSTRAINT kill_switch_events_summary_object_chk CHECK (jsonb_typeof(summary) = 'object')
);

CREATE INDEX idx_kill_switch_events_user
  ON kill_switch_events (user_id, created_at DESC);

COMMENT ON TABLE kill_switch_events IS
  'Activation/deactivation and square-off outcome records. summary contains identifiers and integer counts only (for example cancelled_orders, squared_off_positions, failed_count); no monetary floats.';

-- ----------------------------------------------------------------------------
-- Backtesting and tearsheet persistence (quant-py)
-- ----------------------------------------------------------------------------

CREATE TABLE backtest_runs (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  user_id UUID NOT NULL REFERENCES users(id) ON DELETE RESTRICT,
  strategy_id UUID REFERENCES strategies(id) ON DELETE RESTRICT,
  name TEXT NOT NULL,
  status backtest_status NOT NULL DEFAULT 'QUEUED',
  instrument_id BIGINT NOT NULL REFERENCES instruments(id) ON DELETE RESTRICT,
  timeframe candle_timeframe NOT NULL,
  start_date DATE NOT NULL,
  end_date DATE NOT NULL,
  initial_capital NUMERIC(18,4) NOT NULL,
  params JSONB NOT NULL DEFAULT '{}'::jsonb,
  idempotency_key TEXT,
  error_message TEXT,
  queued_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  started_at TIMESTAMPTZ,
  finished_at TIMESTAMPTZ,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  CONSTRAINT backtest_runs_name_chk CHECK (char_length(btrim(name)) BETWEEN 1 AND 120),
  CONSTRAINT backtest_runs_initial_capital_chk CHECK (initial_capital > 0),
  CONSTRAINT backtest_runs_date_chk CHECK (end_date >= start_date),
  CONSTRAINT backtest_runs_params_object_chk CHECK (jsonb_typeof(params) = 'object'),
  CONSTRAINT backtest_runs_idempotency_chk CHECK (
    idempotency_key IS NULL OR char_length(btrim(idempotency_key)) BETWEEN 1 AND 120
  ),
  CONSTRAINT backtest_runs_idempotency_uniq UNIQUE (user_id, idempotency_key),
  CONSTRAINT backtest_runs_time_chk CHECK (
    finished_at IS NULL OR started_at IS NULL OR finished_at >= started_at
  )
);

CREATE INDEX idx_backtest_runs_user ON backtest_runs (user_id, created_at DESC);
CREATE INDEX idx_backtest_runs_queue
  ON backtest_runs (queued_at)
  WHERE status IN ('QUEUED', 'RUNNING');

COMMENT ON TABLE backtest_runs IS
  'Backtest jobs submitted to quant-py. params may hold money/price constants only as decimal strings. idempotency_key deduplicates retried run submissions per user.';

CREATE TABLE backtest_metrics (
  run_id UUID PRIMARY KEY REFERENCES backtest_runs(id) ON DELETE CASCADE,
  total_return NUMERIC(18,4) NOT NULL,
  total_return_pct NUMERIC(18,8) NOT NULL,
  cagr_pct NUMERIC(18,8),
  sharpe NUMERIC(18,8),
  sortino NUMERIC(18,8),
  max_drawdown NUMERIC(18,4) NOT NULL,
  max_drawdown_pct NUMERIC(18,8) NOT NULL,
  win_rate_pct NUMERIC(18,8) NOT NULL,
  profit_factor NUMERIC(18,8),
  total_trades INTEGER NOT NULL,
  winning_trades INTEGER NOT NULL,
  losing_trades INTEGER NOT NULL,
  total_charges NUMERIC(18,4) NOT NULL,
  final_equity NUMERIC(18,4) NOT NULL,
  computed_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  CONSTRAINT backtest_metrics_max_dd_chk CHECK (max_drawdown >= 0),
  CONSTRAINT backtest_metrics_max_dd_pct_chk CHECK (max_drawdown_pct BETWEEN 0 AND 100),
  CONSTRAINT backtest_metrics_win_rate_chk CHECK (win_rate_pct BETWEEN 0 AND 100),
  CONSTRAINT backtest_metrics_profit_factor_chk CHECK (profit_factor IS NULL OR profit_factor >= 0),
  CONSTRAINT backtest_metrics_trades_chk CHECK (
    total_trades >= 0 AND winning_trades >= 0 AND losing_trades >= 0
    AND winning_trades + losing_trades <= total_trades
  ),
  CONSTRAINT backtest_metrics_charges_chk CHECK (total_charges >= 0)
);

COMMENT ON TABLE backtest_metrics IS
  'Tearsheet summary metrics calculated by quant-py in exact decimal arithmetic. Ratios/percentages use NUMERIC(18,8); monetary values use NUMERIC(18,4). profit_factor is NULL when there are no losing trades.';

CREATE TABLE backtest_equity_points (
  run_id UUID NOT NULL REFERENCES backtest_runs(id) ON DELETE CASCADE,
  seq INTEGER NOT NULL,
  ts TIMESTAMPTZ NOT NULL,
  equity NUMERIC(18,4) NOT NULL,
  cash NUMERIC(18,4) NOT NULL,
  drawdown NUMERIC(18,4) NOT NULL DEFAULT 0,
  drawdown_pct NUMERIC(18,8) NOT NULL DEFAULT 0,
  PRIMARY KEY (run_id, seq),
  CONSTRAINT backtest_equity_points_seq_chk CHECK (seq >= 0),
  CONSTRAINT backtest_equity_points_drawdown_chk CHECK (drawdown >= 0),
  CONSTRAINT backtest_equity_points_drawdown_pct_chk CHECK (drawdown_pct BETWEEN 0 AND 100)
);

COMMENT ON TABLE backtest_equity_points IS
  'Equity curve for a backtest, ordered by seq. Primary key (run_id, seq) supports streaming inserts and ordered chart reads.';

CREATE TABLE backtest_trades (
  id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  run_id UUID NOT NULL REFERENCES backtest_runs(id) ON DELETE CASCADE,
  trade_no INTEGER NOT NULL,
  instrument_id BIGINT REFERENCES instruments(id) ON DELETE RESTRICT,
  symbol TEXT NOT NULL DEFAULT '',
  direction trade_direction NOT NULL,
  quantity BIGINT NOT NULL,
  entry_time TIMESTAMPTZ NOT NULL,
  entry_price NUMERIC(18,4) NOT NULL,
  exit_time TIMESTAMPTZ NOT NULL,
  exit_price NUMERIC(18,4) NOT NULL,
  gross_pnl NUMERIC(18,4) NOT NULL,
  charges NUMERIC(18,4) NOT NULL DEFAULT 0,
  net_pnl NUMERIC(18,4) NOT NULL,
  notes TEXT,
  CONSTRAINT backtest_trades_run_trade_uniq UNIQUE (run_id, trade_no),
  CONSTRAINT backtest_trades_trade_no_chk CHECK (trade_no >= 1),
  CONSTRAINT backtest_trades_quantity_chk CHECK (quantity > 0),
  CONSTRAINT backtest_trades_prices_chk CHECK (entry_price > 0 AND exit_price > 0),
  CONSTRAINT backtest_trades_time_chk CHECK (exit_time >= entry_time),
  CONSTRAINT backtest_trades_charges_chk CHECK (charges >= 0),
  CONSTRAINT backtest_trades_net_pnl_chk CHECK (net_pnl = gross_pnl - charges),
  CONSTRAINT backtest_trades_gross_pnl_chk CHECK (
    gross_pnl = CASE
      WHEN direction = 'LONG' THEN (exit_price - entry_price) * quantity
      ELSE (entry_price - exit_price) * quantity
    END
  )
);

CREATE INDEX idx_backtest_trades_run ON backtest_trades (run_id, trade_no);

-- ----------------------------------------------------------------------------
-- Scheduler job history (08:30 IST instrument sync, 15:15 IST MIS square-off)
-- ----------------------------------------------------------------------------

CREATE TABLE job_runs (
  id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  job_name TEXT NOT NULL,
  scope_key TEXT NOT NULL DEFAULT 'global',
  scheduled_for TIMESTAMPTZ NOT NULL,
  status job_status NOT NULL DEFAULT 'RUNNING',
  started_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
  finished_at TIMESTAMPTZ,
  records_processed INTEGER NOT NULL DEFAULT 0,
  error_message TEXT,
  details JSONB NOT NULL DEFAULT '{}'::jsonb,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  CONSTRAINT job_runs_slot_uniq UNIQUE (job_name, scope_key, scheduled_for),
  CONSTRAINT job_runs_name_chk CHECK (job_name ~ '^[a-z][a-z0-9_]{1,63}$'),
  CONSTRAINT job_runs_scope_chk CHECK (char_length(btrim(scope_key)) BETWEEN 1 AND 120),
  CONSTRAINT job_runs_records_chk CHECK (records_processed >= 0),
  CONSTRAINT job_runs_details_object_chk CHECK (jsonb_typeof(details) = 'object'),
  CONSTRAINT job_runs_time_chk CHECK (finished_at IS NULL OR finished_at >= started_at),
  CONSTRAINT job_runs_failed_reason_chk CHECK (
    status <> 'FAILED' OR (error_message IS NOT NULL AND btrim(error_message) <> '')
  )
);

CREATE INDEX idx_job_runs_recent ON job_runs (job_name, scheduled_for DESC);

COMMENT ON TABLE job_runs IS
  'Scheduler run ledger. UNIQUE (job_name, scope_key, scheduled_for) makes jobs idempotent across OMS replicas. Examples: instrument_sync/global/08:30 IST, mis_square_off/<account_id>/15:15 IST.';

-- ----------------------------------------------------------------------------
-- updated_at triggers for mutable tables
-- ----------------------------------------------------------------------------

DO $$
DECLARE
  tbl TEXT;
BEGIN
  FOREACH tbl IN ARRAY ARRAY[
    'users',
    'broker_connections',
    'broker_auth_sessions',
    'trading_accounts',
    'risk_settings',
    'paper_accounts',
    'instruments',
    'candles',
    'strategies',
    'forward_tests',
    'webhook_endpoints',
    'orders',
    'positions',
    'account_daily_stats',
    'notification_channels',
    'alert_outbox',
    'kill_switch_state',
    'backtest_runs'
  ] LOOP
    EXECUTE format(
      'CREATE TRIGGER %I BEFORE UPDATE ON %I FOR EACH ROW EXECUTE FUNCTION set_updated_at()',
      'trg_' || tbl || '_set_updated_at',
      tbl
    );
  END LOOP;
END;
$$;

-- ----------------------------------------------------------------------------
-- Append-only enforcement: audit_events, fills, paper_ledger_entries
-- ----------------------------------------------------------------------------

CREATE FUNCTION prevent_append_only_mutation() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  RAISE EXCEPTION '% is append-only: % is not permitted', TG_TABLE_NAME, TG_OP
    USING ERRCODE = '55000';
END;
$$;

DO $$
DECLARE
  tbl TEXT;
BEGIN
  FOREACH tbl IN ARRAY ARRAY['audit_events', 'fills', 'paper_ledger_entries'] LOOP
    EXECUTE format(
      'CREATE TRIGGER %I BEFORE UPDATE OR DELETE ON %I FOR EACH ROW EXECUTE FUNCTION prevent_append_only_mutation()',
      'trg_' || tbl || '_append_only_row',
      tbl
    );
    EXECUTE format(
      'CREATE TRIGGER %I BEFORE TRUNCATE ON %I FOR EACH STATEMENT EXECUTE FUNCTION prevent_append_only_mutation()',
      'trg_' || tbl || '_append_only_truncate',
      tbl
    );
  END LOOP;
END;
$$;

-- ----------------------------------------------------------------------------
-- Account bootstrap is intentionally NOT implemented as database triggers.
-- User defaults (kill-switch state, default Paper trading account, risk
-- settings, paper wallet + OPENING_BALANCE ledger entry) are provisioned
-- explicitly in Go by oms-go.BootstrapUser inside one PostgreSQL transaction.
-- ----------------------------------------------------------------------------

COMMIT;
