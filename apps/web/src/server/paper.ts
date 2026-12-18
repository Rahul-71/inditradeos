// Forward (paper) trading: each session evaluates a Pine strategy on fresh
// candles, mirrors its target position into a paper wallet, and records
// orders/fills/ledger. No real money, no broker calls.

import { getDb } from "./db";
import {
  addDecimals,
  calculateCharges,
  mulDecimals,
  subDecimals,
  type Exchange,
  type InstrumentType,
} from "./charges";
import { getCandles, getInstrument, type Timeframe } from "./feeds";
import { runPine } from "./pine";

const IST_OFFSET_SECONDS = 5.5 * 3600;
const MIS_SQUARE_OFF_SECONDS = 15 * 3600 + 15 * 60; // 15:15 IST
const LOOKBACK_SECONDS: Record<string, number> = {
  "1m": 3 * 86400,
  "5m": 10 * 86400,
  "15m": 30 * 86400,
  "1H": 90 * 86400,
  "1D": 730 * 86400,
};

export interface SessionRow {
  id: string;
  user_id: string;
  strategy_id: string;
  instrument_id: number;
  timeframe: string;
  status: string;
  initial_capital: string;
  cash: string;
  realized_pnl: string;
  charges_paid: string;
  started_at: string;
  last_ts: number | null;
  last_error: string | null;
}

function istSecondsOfDay(): number {
  const d = new Date(Date.now() + IST_OFFSET_SECONDS * 1000);
  return d.getUTCHours() * 3600 + d.getUTCMinutes() * 60 + d.getUTCSeconds();
}

function instrumentTypeFor(symbol: string): InstrumentType {
  if (/\dPE$/.test(symbol)) return "PE";
  if (/\dCE$/.test(symbol)) return "CE";
  if (/FUT$/i.test(symbol)) return "FUT";
  return "EQ";
}

export function startSession(input: {
  userId: string;
  strategyId: string;
  instrumentId: number;
  timeframe: Timeframe;
  capital: string;
}): string {
  const db = getDb();
  const strategy = db
    .prepare("SELECT pine_source FROM strategies WHERE id = ? AND user_id = ?")
    .get(input.strategyId, input.userId) as { pine_source: string } | undefined;
  if (!strategy) throw new Error("strategy not found");
  const instrument = getInstrument(input.instrumentId);
  if (!instrument) throw new Error("instrument not found");

  const id = crypto.randomUUID();
  const now = new Date().toISOString();
  const tx = db.transaction(() => {
    db.prepare(
      `INSERT INTO forward_sessions
        (id, user_id, strategy_id, instrument_id, timeframe, status,
         initial_capital, cash, realized_pnl, charges_paid, started_at)
       VALUES (?, ?, ?, ?, ?, 'RUNNING', ?, ?, '0', '0', ?)`,
    ).run(id, input.userId, input.strategyId, input.instrumentId, input.timeframe, input.capital, input.capital, now);
    db.prepare(
      `INSERT INTO paper_ledger
        (session_id, entry_type, amount, balance_after, description, created_at)
       VALUES (?, 'OPENING_BALANCE', ?, ?, 'Paper session opening balance', ?)`,
    ).run(id, input.capital, input.capital, now);
  });
  tx();
  return id;
}

export function stopSession(sessionId: string, userId: string): boolean {
  const tag = getDb()
    .prepare(
      "UPDATE forward_sessions SET status = 'STOPPED', stopped_at = ? WHERE id = ? AND user_id = ? AND status = 'RUNNING'",
    )
    .run(new Date().toISOString(), sessionId, userId);
  return tag.changes > 0;
}

export function listSessions(userId: string) {
  return getDb()
    .prepare(
      `SELECT s.*, st.name AS strategy_name, i.symbol, i.exchange
       FROM forward_sessions s
       JOIN strategies st ON st.id = s.strategy_id
       JOIN instruments i ON i.id = s.instrument_id
       WHERE s.user_id = ?
       ORDER BY s.started_at DESC`,
    )
    .all(userId);
}

export function sessionDetail(sessionId: string, userId: string) {
  const db = getDb();
  const session = db
    .prepare(
      `SELECT s.*, st.name AS strategy_name, i.symbol, i.exchange
       FROM forward_sessions s
       JOIN strategies st ON st.id = s.strategy_id
       JOIN instruments i ON i.id = s.instrument_id
       WHERE s.id = ? AND s.user_id = ?`,
    )
    .get(sessionId, userId) as (SessionRow & { strategy_name: string; symbol: string; exchange: string }) | undefined;
  if (!session) return null;
  const positions = db
    .prepare(
      `SELECT p.*, i.symbol FROM paper_positions p
       JOIN instruments i ON i.id = p.instrument_id
       WHERE p.session_id = ?`,
    )
    .all(sessionId);
  const orders = db
    .prepare("SELECT * FROM paper_orders WHERE session_id = ? ORDER BY created_at DESC LIMIT 100")
    .all(sessionId);
  const ledger = db
    .prepare("SELECT * FROM paper_ledger WHERE session_id = ? ORDER BY id DESC LIMIT 100")
    .all(sessionId);
  return { ...session, positions, orders, ledger };
}

function lastClosePrice(candles: { close: number }[]): number {
  return candles[candles.length - 1]?.close ?? 0;
}

// executeFill applies one paper market fill with charges and updates the
// position, wallet and ledger atomically.
function executeFill(input: {
  session: SessionRow;
  instrumentId: number;
  side: "BUY" | "SELL";
  quantity: number;
  price: number;
  reason: string;
  exchange: Exchange;
  instType: InstrumentType;
}): void {
  const db = getDb();
  const { session } = input;
  const priceStr = input.price.toFixed(4);
  const charges = calculateCharges(input.exchange, input.instType, "MIS", input.side, priceStr, input.quantity);

  const pos = db
    .prepare("SELECT net_qty, avg_price, realized_pnl FROM paper_positions WHERE session_id = ? AND instrument_id = ?")
    .get(session.id, input.instrumentId) as { net_qty: number; avg_price: string; realized_pnl: string } | undefined;
  const curQty = pos?.net_qty ?? 0;
  const curAvg = pos?.avg_price ?? "0";
  const curRealized = pos?.realized_pnl ?? "0";

  const signed = input.side === "BUY" ? input.quantity : -input.quantity;
  const newQty = curQty + signed;
  let newAvg = curAvg;
  let realizedDelta = "0";

  if (curQty === 0 || Math.sign(curQty) === Math.sign(signed)) {
    // Opening or scaling: weighted average price.
    const totalAbs = Math.abs(curQty) + input.quantity;
    const weighted = addDecimals(
      mulDecimals(curAvg, Math.abs(curQty)),
      mulDecimals(priceStr, input.quantity),
    );
    newAvg = totalAbs > 0 ? (Number(weighted) / totalAbs).toFixed(4) : "0";
  } else {
    // Reducing or flipping: realise P&L on the closed portion.
    const closed = Math.min(Math.abs(curQty), input.quantity);
    const diff =
      curQty > 0
        ? subDecimals(priceStr, curAvg) // long closed at price
        : subDecimals(curAvg, priceStr); // short covered at price
    realizedDelta = mulDecimals(diff, closed);
    if (Math.abs(signed) > Math.abs(curQty)) {
      newAvg = priceStr; // flipped: new position at fill price
    } else if (newQty === 0) {
      newAvg = "0";
    }
  }

  const newRealized = addDecimals(curRealized, realizedDelta);
  const cashDelta = subDecimals(
    mulDecimals(priceStr, input.quantity),
    charges.totalCharges,
  );
  const cashChange = input.side === "SELL" ? cashDelta : subDecimals("0", cashDelta);
  const newCash = addDecimals(session.cash, cashChange);
  const newCharges = addDecimals(session.charges_paid, charges.totalCharges);

  const now = new Date().toISOString();
  const orderId = crypto.randomUUID();
  const tx = db.transaction(() => {
    db.prepare(
      `INSERT INTO paper_orders
        (id, session_id, instrument_id, side, quantity, price, status, reason, created_at, filled_at)
       VALUES (?, ?, ?, ?, ?, ?, 'FILLED', ?, ?, ?)`,
    ).run(orderId, session.id, input.instrumentId, input.side, input.quantity, priceStr, input.reason, now, now);
    db.prepare(
      `INSERT INTO paper_positions (session_id, instrument_id, net_qty, avg_price, realized_pnl)
       VALUES (?, ?, ?, ?, ?)
       ON CONFLICT (session_id, instrument_id) DO UPDATE SET
         net_qty = excluded.net_qty, avg_price = excluded.avg_price, realized_pnl = excluded.realized_pnl`,
    ).run(session.id, input.instrumentId, newQty, newAvg, newRealized);
    db.prepare(
      `INSERT INTO paper_ledger
        (session_id, entry_type, amount, balance_after, description, created_at)
       VALUES (?, 'TRADE_SETTLEMENT', ?, ?, ?, ?)`,
    ).run(session.id, cashChange, newCash, `${input.side} ${input.quantity} @ ${priceStr} (${input.reason})`, now);
    db.prepare(
      `INSERT INTO paper_ledger
        (session_id, entry_type, amount, balance_after, description, created_at)
       VALUES (?, 'CHARGE', ?, ?, 'Statutory charges', ?)`,
    ).run(session.id, subDecimals("0", charges.totalCharges), newCash, now);
    db.prepare(
      `UPDATE forward_sessions SET cash = ?, realized_pnl = ?, charges_paid = ? WHERE id = ?`,
    ).run(newCash, newRealized, newCharges, session.id);
  });
  tx();

  // Keep the in-memory copy consistent for the rest of this tick.
  session.cash = newCash;
  session.realized_pnl = newRealized;
  session.charges_paid = newCharges;
}

// tickSession advances one running session. Returns true when something changed.
export async function tickSession(session: SessionRow): Promise<boolean> {
  const db = getDb();
  const instrument = getInstrument(session.instrument_id);
  if (!instrument) throw new Error("instrument missing");
  const strategy = db
    .prepare("SELECT pine_source FROM strategies WHERE id = ?")
    .get(session.strategy_id) as { pine_source: string } | undefined;
  if (!strategy) throw new Error("strategy missing");

  const now = Math.floor(Date.now() / 1000);
  const from = now - (LOOKBACK_SECONDS[session.timeframe] ?? 30 * 86400);
  const { candles } = await getCandles(instrument, session.timeframe as Timeframe, from, now);
  if (candles.length < 10) {
    db.prepare("UPDATE forward_sessions SET last_error = ? WHERE id = ?").run(
      "not enough candle history yet",
      session.id,
    );
    return false;
  }

  const pine = await runPine(strategy.pine_source, candles);
  if (!pine.isStrategy) {
    throw new Error("forward testing requires a strategy() Pine script");
  }
  const lastPos = [...pine.positionSeries].reverse().find((v) => v !== null && v !== undefined);
  const target = lastPos ? Math.round(lastPos) : 0;
  const price = lastClosePrice(candles);
  if (price <= 0) return false;

  const pos = db
    .prepare("SELECT net_qty FROM paper_positions WHERE session_id = ? AND instrument_id = ?")
    .get(session.id, session.instrument_id) as { net_qty: number } | undefined;
  let current = pos?.net_qty ?? 0;
  let changed = false;
  const exchange = instrument.exchange as Exchange;
  const instType = instrumentTypeFor(instrument.symbol);

  // MIS square-off after 15:15 IST: force flat.
  if (current !== 0 && istSecondsOfDay() >= MIS_SQUARE_OFF_SECONDS) {
    const side = current > 0 ? "SELL" : "BUY";
    executeFill({
      session, instrumentId: session.instrument_id, side, quantity: Math.abs(current),
      price, reason: "MIS_SQUARE_OFF", exchange, instType,
    });
    current = 0;
    changed = true;
  }

  if (target !== current) {
    const delta = target - current;
    const side = delta > 0 ? "BUY" : "SELL";
    executeFill({
      session, instrumentId: session.instrument_id, side, quantity: Math.abs(delta),
      price, reason: "STRATEGY", exchange, instType,
    });
    changed = true;
  }

  db.prepare("UPDATE forward_sessions SET last_ts = ?, last_error = NULL WHERE id = ?").run(
    candles[candles.length - 1].ts,
    session.id,
  );
  return changed;
}

export function runningSessions(): SessionRow[] {
  return getDb()
    .prepare("SELECT * FROM forward_sessions WHERE status = 'RUNNING' ORDER BY started_at")
    .all() as SessionRow[];
}

export function markSessionError(sessionId: string, message: string): void {
  getDb()
    .prepare("UPDATE forward_sessions SET last_error = ? WHERE id = ?")
    .run(message.slice(0, 500), sessionId);
}

// applyExternalOrder places a market paper order in a running session, used by
// TradingView webhook deliveries (the Pine script runs on TradingView and only
// the order intent arrives here).
export async function applyExternalOrder(
  sessionId: string,
  side: "BUY" | "SELL",
  quantity: number,
  reason: string,
): Promise<void> {
  if (quantity <= 0) throw new Error("quantity must be positive");
  const db = getDb();
  const session = db
    .prepare("SELECT * FROM forward_sessions WHERE id = ? AND status = 'RUNNING'")
    .get(sessionId) as SessionRow | undefined;
  if (!session) throw new Error("no running session for this strategy");
  const instrument = getInstrument(session.instrument_id);
  if (!instrument) throw new Error("instrument missing");

  const now = Math.floor(Date.now() / 1000);
  const from = now - (LOOKBACK_SECONDS[session.timeframe] ?? 30 * 86400);
  const { candles } = await getCandles(instrument, session.timeframe as Timeframe, from, now);
  const price = lastClosePrice(candles);
  if (price <= 0) throw new Error("no price available");

  executeFill({
    session,
    instrumentId: session.instrument_id,
    side,
    quantity: Math.round(quantity),
    price,
    reason,
    exchange: instrument.exchange as Exchange,
    instType: instrumentTypeFor(instrument.symbol),
  });
}
