// SQLite storage for the terminal. One file, zero external services.
// A module-level singleton survives Next.js hot reloads in development.

import fs from "node:fs";
import path from "node:path";
import Database from "better-sqlite3";

export type DB = Database.Database;

const globalForDb = globalThis as unknown as { __inditradeDb?: DB };

function dbPath(): string {
  return process.env.INDITRADE_DB_PATH ?? path.join(process.cwd(), "data", "inditrade.db");
}

function open(): DB {
  const file = dbPath();
  fs.mkdirSync(path.dirname(file), { recursive: true });
  const db = new Database(file);
  db.pragma("journal_mode = WAL");
  db.pragma("foreign_keys = ON");
  db.pragma("busy_timeout = 5000");
  migrate(db);
  return db;
}

export function getDb(): DB {
  if (!globalForDb.__inditradeDb) {
    globalForDb.__inditradeDb = open();
  }
  return globalForDb.__inditradeDb;
}

function migrate(db: DB): void {
  db.exec(`
    CREATE TABLE IF NOT EXISTS users (
      id TEXT PRIMARY KEY,
      email TEXT NOT NULL UNIQUE,
      password_hash TEXT,
      display_name TEXT NOT NULL DEFAULT '',
      created_at TEXT NOT NULL
    );

    CREATE TABLE IF NOT EXISTS oauth_accounts (
      id INTEGER PRIMARY KEY AUTOINCREMENT,
      user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
      provider TEXT NOT NULL,
      provider_account_id TEXT NOT NULL,
      UNIQUE (provider, provider_account_id)
    );

    CREATE TABLE IF NOT EXISTS instruments (
      id INTEGER PRIMARY KEY AUTOINCREMENT,
      exchange TEXT NOT NULL,
      symbol TEXT NOT NULL,
      name TEXT NOT NULL DEFAULT '',
      isin TEXT,
      lot_size INTEGER NOT NULL DEFAULT 1,
      tick_size TEXT NOT NULL DEFAULT '0.0500',
      active INTEGER NOT NULL DEFAULT 1,
      UNIQUE (exchange, symbol)
    );
    CREATE INDEX IF NOT EXISTS idx_instruments_symbol ON instruments (symbol);

    CREATE TABLE IF NOT EXISTS candles (
      instrument_id INTEGER NOT NULL REFERENCES instruments(id) ON DELETE CASCADE,
      timeframe TEXT NOT NULL,
      ts INTEGER NOT NULL,
      open TEXT NOT NULL,
      high TEXT NOT NULL,
      low TEXT NOT NULL,
      close TEXT NOT NULL,
      volume TEXT NOT NULL DEFAULT '0',
      source TEXT NOT NULL DEFAULT 'bhavcopy',
      PRIMARY KEY (instrument_id, timeframe, ts)
    );

    CREATE TABLE IF NOT EXISTS strategies (
      id TEXT PRIMARY KEY,
      user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
      name TEXT NOT NULL,
      pine_source TEXT NOT NULL,
      created_at TEXT NOT NULL,
      updated_at TEXT NOT NULL
    );
    CREATE INDEX IF NOT EXISTS idx_strategies_user ON strategies (user_id, created_at DESC);

    CREATE TABLE IF NOT EXISTS backtest_runs (
      id TEXT PRIMARY KEY,
      user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
      strategy_id TEXT NOT NULL REFERENCES strategies(id) ON DELETE CASCADE,
      instrument_id INTEGER NOT NULL REFERENCES instruments(id),
      timeframe TEXT NOT NULL,
      start_ts INTEGER NOT NULL,
      end_ts INTEGER NOT NULL,
      initial_capital TEXT NOT NULL,
      params_json TEXT NOT NULL DEFAULT '{}',
      status TEXT NOT NULL DEFAULT 'RUNNING',
      metrics_json TEXT,
      equity_json TEXT,
      plots_json TEXT,
      error TEXT,
      created_at TEXT NOT NULL
    );

    CREATE TABLE IF NOT EXISTS backtest_trades (
      id INTEGER PRIMARY KEY AUTOINCREMENT,
      run_id TEXT NOT NULL REFERENCES backtest_runs(id) ON DELETE CASCADE,
      trade_no INTEGER NOT NULL,
      direction TEXT NOT NULL,
      quantity INTEGER NOT NULL,
      entry_ts INTEGER NOT NULL,
      entry_price TEXT NOT NULL,
      exit_ts INTEGER NOT NULL,
      exit_price TEXT NOT NULL,
      gross_pnl TEXT NOT NULL,
      charges TEXT NOT NULL,
      net_pnl TEXT NOT NULL
    );
    CREATE INDEX IF NOT EXISTS idx_backtest_trades_run ON backtest_trades (run_id, trade_no);

    CREATE TABLE IF NOT EXISTS forward_sessions (
      id TEXT PRIMARY KEY,
      user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
      strategy_id TEXT NOT NULL REFERENCES strategies(id) ON DELETE CASCADE,
      instrument_id INTEGER NOT NULL REFERENCES instruments(id),
      timeframe TEXT NOT NULL,
      status TEXT NOT NULL DEFAULT 'RUNNING',
      initial_capital TEXT NOT NULL,
      cash TEXT NOT NULL,
      realized_pnl TEXT NOT NULL DEFAULT '0',
      charges_paid TEXT NOT NULL DEFAULT '0',
      started_at TEXT NOT NULL,
      stopped_at TEXT,
      last_ts INTEGER,
      last_error TEXT
    );

    CREATE TABLE IF NOT EXISTS paper_orders (
      id TEXT PRIMARY KEY,
      session_id TEXT NOT NULL REFERENCES forward_sessions(id) ON DELETE CASCADE,
      instrument_id INTEGER NOT NULL,
      side TEXT NOT NULL,
      quantity INTEGER NOT NULL,
      price TEXT NOT NULL,
      status TEXT NOT NULL,
      reason TEXT NOT NULL DEFAULT '',
      created_at TEXT NOT NULL,
      filled_at TEXT
    );

    CREATE TABLE IF NOT EXISTS paper_positions (
      session_id TEXT NOT NULL REFERENCES forward_sessions(id) ON DELETE CASCADE,
      instrument_id INTEGER NOT NULL,
      net_qty INTEGER NOT NULL DEFAULT 0,
      avg_price TEXT NOT NULL DEFAULT '0',
      realized_pnl TEXT NOT NULL DEFAULT '0',
      PRIMARY KEY (session_id, instrument_id)
    );

    CREATE TABLE IF NOT EXISTS paper_ledger (
      id INTEGER PRIMARY KEY AUTOINCREMENT,
      session_id TEXT NOT NULL REFERENCES forward_sessions(id) ON DELETE CASCADE,
      entry_type TEXT NOT NULL,
      amount TEXT NOT NULL,
      balance_after TEXT NOT NULL,
      description TEXT NOT NULL DEFAULT '',
      created_at TEXT NOT NULL
    );

    CREATE TABLE IF NOT EXISTS webhook_endpoints (
      id TEXT PRIMARY KEY,
      user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
      strategy_id TEXT NOT NULL REFERENCES strategies(id) ON DELETE CASCADE,
      token_hash TEXT NOT NULL UNIQUE,
      mode TEXT NOT NULL DEFAULT 'native',
      created_at TEXT NOT NULL
    );

    CREATE TABLE IF NOT EXISTS webhook_deliveries (
      id INTEGER PRIMARY KEY AUTOINCREMENT,
      endpoint_id TEXT NOT NULL REFERENCES webhook_endpoints(id) ON DELETE CASCADE,
      idempotency_key TEXT NOT NULL,
      payload TEXT NOT NULL,
      status TEXT NOT NULL,
      created_at TEXT NOT NULL,
      UNIQUE (endpoint_id, idempotency_key)
    );

    CREATE TABLE IF NOT EXISTS kv (
      key TEXT PRIMARY KEY,
      value TEXT NOT NULL
    );
  `);
}

// --- kv helpers -------------------------------------------------------------

export function kvGet(key: string): string | null {
  const row = getDb().prepare("SELECT value FROM kv WHERE key = ?").get(key) as
    | { value: string }
    | undefined;
  return row?.value ?? null;
}

export function kvSet(key: string, value: string): void {
  getDb()
    .prepare("INSERT INTO kv (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value")
    .run(key, value);
}
