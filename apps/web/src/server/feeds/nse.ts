// NSE instrument universe from the official NIFTY index constituent CSVs
// (niftyindices.com, verified reachable). Candles for NSE symbols come from
// Yahoo or a connected broker feed.

import { getDb } from "../db";
import { parseCSVLine } from "./bhavcopy";

const NIFTY_500_URL = "https://niftyindices.com/IndexConstituent/ind_nifty500list.csv";

export async function ingestNSESymbols(): Promise<number> {
  const res = await fetch(NIFTY_500_URL, {
    headers: { "User-Agent": "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) Chrome/120 Safari/537.36" },
    cache: "no-store",
  });
  if (!res.ok) throw new Error(`nifty500 list: HTTP ${res.status}`);
  const csv = await res.text();
  const lines = csv.split(/\r?\n/).filter((l) => l.trim().length > 0);
  if (lines.length < 2) return 0;
  const header = parseCSVLine(lines[0]).map((h) => h.trim().toLowerCase());
  const iSym = header.findIndex((h) => h === "symbol");
  const iName = header.findIndex((h) => h.includes("company name"));
  const iIsin = header.findIndex((h) => h.includes("isin"));
  if (iSym < 0) return 0;

  const db = getDb();
  const upsert = db.prepare(`
    INSERT INTO instruments (exchange, symbol, name, isin, active)
    VALUES ('NSE', ?, ?, ?, 1)
    ON CONFLICT (exchange, symbol) DO UPDATE SET
      name = CASE WHEN excluded.name <> '' THEN excluded.name ELSE instruments.name END,
      isin = COALESCE(excluded.isin, instruments.isin),
      active = 1
  `);
  let count = 0;
  const tx = db.transaction(() => {
    for (const line of lines.slice(1)) {
      const f = parseCSVLine(line);
      const sym = (f[iSym] ?? "").trim();
      if (!sym) continue;
      const name = iName >= 0 ? (f[iName] ?? "").trim() : "";
      const isin = iIsin >= 0 ? (f[iIsin] ?? "").trim() : "";
      upsert.run(sym, name, isin || null);
      count++;
    }
  });
  tx();
  return count;
}
