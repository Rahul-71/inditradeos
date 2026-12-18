// BSE Bhavcopy feed: the full BSE equity universe plus official daily OHLCV.
// This is the dependable free source (verified reachable); NSE symbols are
// seeded separately and can use Yahoo or a broker feed for intraday.

import { getDb, kvGet, kvSet } from "../db";

const BHAVCOPY_URL = (yyyymmdd: string) =>
  `https://www.bseindia.com/download/BhavCopy/Equity/BhavCopy_BSE_CM_0_0_0_${yyyymmdd}_F_0000.CSV`;

const IST_OFFSET_SECONDS = 5.5 * 3600;
const DAILY_TF = "1D";

export interface BhavRow {
  symbol: string;
  name: string;
  isin: string;
  open: string;
  high: string;
  low: string;
  close: string;
  volume: string;
}

function isTradingDay(d: Date): boolean {
  const day = d.getUTCDay();
  return day !== 0 && day !== 6;
}

function ymd(d: Date): string {
  return `${d.getUTCFullYear()}${String(d.getUTCMonth() + 1).padStart(2, "0")}${String(d.getUTCDate()).padStart(2, "0")}`;
}

function dayStartSeconds(d: Date): number {
  return Math.floor(Date.UTC(d.getUTCFullYear(), d.getUTCMonth(), d.getUTCDate()) / 1000) - IST_OFFSET_SECONDS;
}

// parseCSVLine splits one CSV row honouring double-quoted fields.
export function parseCSVLine(line: string): string[] {
  const out: string[] = [];
  let cur = "";
  let inQuotes = false;
  for (let i = 0; i < line.length; i++) {
    const ch = line[i];
    if (inQuotes) {
      if (ch === '"') {
        if (line[i + 1] === '"') {
          cur += '"';
          i++;
        } else {
          inQuotes = false;
        }
      } else {
        cur += ch;
      }
    } else if (ch === '"') {
      inQuotes = true;
    } else if (ch === ",") {
      out.push(cur);
      cur = "";
    } else {
      cur += ch;
    }
  }
  out.push(cur);
  return out;
}

export function parseBhavcopy(csv: string): BhavRow[] {
  const lines = csv.split(/\r?\n/).filter((l) => l.trim().length > 0);
  if (lines.length < 2) return [];
  const header = parseCSVLine(lines[0]);
  const idx = (name: string) => header.indexOf(name);
  const iSym = idx("TckrSymb");
  const iName = idx("FinInstrmNm");
  const iIsin = idx("ISIN");
  const iType = idx("FinInstrmTp");
  const iSeg = idx("Sgmt");
  const iOpen = idx("OpnPric");
  const iHigh = idx("HghPric");
  const iLow = idx("LwPric");
  const iClose = idx("ClsPric");
  const iVol = idx("TtlTradgVol");
  if (iSym < 0 || iClose < 0) return [];

  const rows: BhavRow[] = [];
  for (const line of lines.slice(1)) {
    const f = parseCSVLine(line);
    if (iSeg >= 0 && f[iSeg] !== "CM") continue;
    if (iType >= 0 && f[iType] !== "STK") continue;
    const close = f[iClose];
    if (!close || Number(close) <= 0) continue;
    rows.push({
      symbol: f[iSym],
      name: iName >= 0 ? f[iName] : "",
      isin: iIsin >= 0 ? f[iIsin] : "",
      open: f[iOpen] || close,
      high: f[iHigh] || close,
      low: f[iLow] || close,
      close,
      volume: iVol >= 0 ? f[iVol] || "0" : "0",
    });
  }
  return rows;
}

async function fetchBhavcopy(date: Date): Promise<BhavRow[] | null> {
  const res = await fetch(BHAVCOPY_URL(ymd(date)), {
    headers: { "User-Agent": "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) Chrome/120 Safari/537.36" },
    cache: "no-store",
  });
  if (res.status === 404) return null;
  if (!res.ok) throw new Error(`bhavcopy ${ymd(date)}: HTTP ${res.status}`);
  return parseBhavcopy(await res.text());
}

export interface IngestResult {
  date: string;
  instruments: number;
  inserted: boolean;
}

// ingestDate downloads and stores one trading day (idempotent, cached in kv).
export async function ingestDate(date: Date): Promise<IngestResult | null> {
  const key = `bhavcopy:${ymd(date)}`;
  const rows = await fetchBhavcopy(date);
  if (rows === null) return null;
  if (kvGet(key) === "done") {
    return { date: ymd(date), instruments: rows.length, inserted: false };
  }

  const db = getDb();
  const ts = dayStartSeconds(date);
  const upsertInst = db.prepare(`
    INSERT INTO instruments (exchange, symbol, name, isin, active)
    VALUES ('BSE', ?, ?, ?, 1)
    ON CONFLICT (exchange, symbol) DO UPDATE SET
      name = CASE WHEN excluded.name <> '' THEN excluded.name ELSE instruments.name END,
      isin = COALESCE(excluded.isin, instruments.isin),
      active = 1
  `);
  const findInst = db.prepare("SELECT id FROM instruments WHERE exchange = 'BSE' AND symbol = ?");
  const upsertCandle = db.prepare(`
    INSERT INTO candles (instrument_id, timeframe, ts, open, high, low, close, volume, source)
    VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'bhavcopy')
    ON CONFLICT (instrument_id, timeframe, ts) DO UPDATE SET
      open = excluded.open, high = excluded.high, low = excluded.low,
      close = excluded.close, volume = excluded.volume
  `);

  const tx = db.transaction((items: BhavRow[]) => {
    for (const row of items) {
      upsertInst.run(row.symbol, row.name, row.isin || null);
      const inst = findInst.get(row.symbol) as { id: number } | undefined;
      if (!inst) continue;
      upsertCandle.run(inst.id, DAILY_TF, ts, row.open, row.high, row.low, row.close, row.volume);
    }
  });
  tx(rows);
  kvSet(key, "done");
  return { date: ymd(date), instruments: rows.length, inserted: true };
}

// ingestLatest finds the most recent available trading day and stores it.
export async function ingestLatest(): Promise<IngestResult | null> {
  const today = new Date();
  for (let i = 0; i < 12; i++) {
    const d = new Date(Date.UTC(today.getUTCFullYear(), today.getUTCMonth(), today.getUTCDate() - i));
    if (!isTradingDay(d)) continue;
    const res = await ingestDate(d);
    if (res) return res;
  }
  return null;
}

// ingestRange stores every trading day in [from, to] (bounded to maxDays).
export async function ingestRange(from: Date, to: Date, maxDays = 400): Promise<number> {
  let count = 0;
  const cursor = new Date(Date.UTC(from.getUTCFullYear(), from.getUTCMonth(), from.getUTCDate()));
  const end = Date.UTC(to.getUTCFullYear(), to.getUTCMonth(), to.getUTCDate());
  while (cursor.getTime() <= end && count < maxDays) {
    if (isTradingDay(cursor)) {
      const res = await ingestDate(cursor);
      if (res?.inserted) count++;
    }
    cursor.setUTCDate(cursor.getUTCDate() + 1);
  }
  return count;
}

// ensureDailyRange makes sure candles exist for the range; returns how many
// trading days were fetched.
export async function ensureDailyRange(startTs: number, endTs: number): Promise<number> {
  const from = new Date((startTs + IST_OFFSET_SECONDS) * 1000);
  const to = new Date((endTs + IST_OFFSET_SECONDS) * 1000);
  return ingestRange(from, to);
}
