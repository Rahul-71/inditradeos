// Feed registry: instrument search, candle loading and latest prices with a
// clear source priority:
//   1. broker gateway (real-time, when configured)
//   2. Yahoo (free intraday, may be rate-limited)
//   3. BSE Bhavcopy (free official daily candles, always available)

import { getDb } from "../db";
import { ensureDailyRange, ingestLatest } from "./bhavcopy";
import { brokerConfigured, fetchBrokerCandles } from "./broker";
import { FeedUnavailable, fetchYahooCandles } from "./yahoo";

export interface Instrument {
  id: number;
  exchange: string;
  symbol: string;
  name: string;
  lot_size: number;
  tick_size: string;
}

export interface Candle {
  ts: number;
  open: number;
  high: number;
  low: number;
  close: number;
  volume: number;
}

export interface CandleResult {
  candles: Candle[];
  source: string;
  note?: string;
}

export const TIMEFRAMES = ["1m", "5m", "15m", "1H", "1D"] as const;
export type Timeframe = (typeof TIMEFRAMES)[number];

const YAHOO_INTERVAL: Record<string, string> = {
  "1m": "1m",
  "5m": "5m",
  "15m": "15m",
  "1H": "60m",
  "1D": "1d",
};

const TF_SECONDS: Record<string, number> = {
  "1m": 60,
  "5m": 300,
  "15m": 900,
  "1H": 3600,
  "1D": 86400,
};

export function searchInstruments(q: string, exchange?: string, limit = 30): Instrument[] {
  const rows = getDb()
    .prepare(
      `SELECT i.id, i.exchange, i.symbol, i.name, i.lot_size, i.tick_size FROM instruments i
       WHERE i.active = 1
         AND (? = '' OR i.exchange = ?)
         AND (? = '' OR i.symbol LIKE ? OR i.name LIKE ?)
       ORDER BY CASE WHEN i.symbol = ? THEN 0 WHEN i.symbol LIKE ? THEN 1 ELSE 2 END,
                CASE WHEN EXISTS (SELECT 1 FROM candles c WHERE c.instrument_id = i.id AND c.ts >= strftime('%s','now') - 10*86400) THEN 0 ELSE 1 END,
                i.exchange, i.symbol
       LIMIT ?`,
    )
    .all(
      exchange ?? "", exchange ?? "",
      q, `%${q}%`, `%${q}%`,
      q, `${q}%`,
      limit,
    ) as Instrument[];
  return rows;
}

export function getInstrument(id: number): Instrument | null {
  const row = getDb()
    .prepare("SELECT id, exchange, symbol, name, lot_size, tick_size FROM instruments WHERE id = ?")
    .get(id) as Instrument | undefined;
  return row ?? null;
}

function readDailyCandles(instrumentId: number, fromTs: number, toTs: number): Candle[] {
  const rows = getDb()
    .prepare(
      `SELECT ts, open, high, low, close, volume FROM candles
       WHERE instrument_id = ? AND timeframe = '1D' AND ts >= ? AND ts <= ?
       ORDER BY ts`,
    )
    .all(instrumentId, fromTs, toTs) as { ts: number; open: string; high: string; low: string; close: string; volume: string }[];
  return rows.map((r) => ({
    ts: r.ts,
    open: Number(r.open),
    high: Number(r.high),
    low: Number(r.low),
    close: Number(r.close),
    volume: Number(r.volume),
  }));
}

export async function getCandles(
  instrument: Instrument,
  timeframe: Timeframe,
  fromTs: number,
  toTs: number,
): Promise<CandleResult> {
  if (timeframe === "1D") {
    const existing = readDailyCandles(instrument.id, fromTs, toTs);
    // Expected ~5 trading days per 7 calendar days; backfill when coverage is poor.
    const expected = Math.max(1, Math.floor(((toTs - fromTs) / 86400) * (5 / 7)));
    if (existing.length < expected * 0.8) {
      try {
        await ensureDailyRange(fromTs, toTs);
      } catch {
        // network failure: fall through to whatever is stored
      }
    }
    const candles = readDailyCandles(instrument.id, fromTs, toTs);
    return { candles, source: "bhavcopy" };
  }

  const interval = YAHOO_INTERVAL[timeframe] ?? "5m";

  if (brokerConfigured()) {
    try {
      const candles = await fetchBrokerCandles(instrument.symbol, instrument.exchange, timeframe, fromTs, toTs);
      if (candles.length > 0) return { candles: coalesce(candles), source: "broker" };
    } catch {
      // fall through
    }
  }

  try {
    const candles = await fetchYahooCandles(instrument.symbol, instrument.exchange, interval, fromTs, toTs);
    if (candles.length > 0) return { candles: coalesce(candles), source: "yahoo" };
  } catch (err) {
    const reason = err instanceof FeedUnavailable ? err.message : "yahoo unavailable";
    const daily = readDailyCandles(instrument.id, fromTs, toTs);
    if (daily.length > 0) {
      return {
        candles: daily,
        source: "bhavcopy",
        note: `${timeframe} unavailable (${reason}); showing daily candles`,
      };
    }
    return { candles: [], source: "none", note: reason };
  }

  return { candles: [], source: "none", note: "no data for this symbol/timeframe" };
}

function coalesce(candles: { ts: number; open: number; high: number; low: number; close: number; volume: number }[]): Candle[] {
  // Yahoo may repeat timestamps; keep the last value per timestamp.
  const map = new Map<number, Candle>();
  for (const c of candles) map.set(c.ts, c);
  return [...map.values()].sort((a, b) => a.ts - b.ts);
}

export async function getLatestPrice(
  instrument: Instrument,
): Promise<{ price: string; ts: number; source: string } | null> {
  const now = Math.floor(Date.now() / 1000);
  const from = now - 7 * 86400;
  try {
    const res = await getCandles(instrument, "5m", from, now);
    if (res.candles.length > 0) {
      const last = res.candles[res.candles.length - 1];
      return { price: String(last.close), ts: last.ts, source: res.source };
    }
  } catch {
    // fall through to daily
  }
  const daily = readDailyCandles(instrument.id, 0, now);
  if (daily.length > 0) {
    const last = daily[daily.length - 1];
    return { price: String(last.close), ts: last.ts, source: "bhavcopy" };
  }
  return null;
}

export { TF_SECONDS };

// bootstrapInstruments seeds the universe on first run (BSE bhavcopy latest +
// NSE NIFTY 500 list).
export async function bootstrapInstruments(): Promise<{ bse: number; nse: number; errors: string[] }> {
  const errors: string[] = [];
  let bse = 0;
  let nse = 0;
  try {
    const res = await ingestLatest();
    bse = res?.instruments ?? 0;
  } catch (err) {
    errors.push(`BSE bhavcopy: ${(err as Error).message}`);
  }
  try {
    const { ingestNSESymbols } = await import("./nse");
    nse = await ingestNSESymbols();
  } catch (err) {
    errors.push(`NSE list: ${(err as Error).message}`);
  }
  return { bse, nse, errors };
}
