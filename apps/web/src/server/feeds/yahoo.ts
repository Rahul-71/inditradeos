// Yahoo Finance chart API (free, no key). NSE symbols use the .NS suffix and
// BSE the .BO suffix. Yahoo rate-limits aggressively, so callers must handle
// FeedUnavailable and fall back to bhavcopy daily candles.

export class FeedUnavailable extends Error {
  constructor(message: string) {
    super(message);
    this.name = "FeedUnavailable";
  }
}

export interface YahooCandle {
  ts: number; // unix seconds
  open: number;
  high: number;
  low: number;
  close: number;
  volume: number;
}

const HOSTS = ["https://query1.finance.yahoo.com", "https://query2.finance.yahoo.com"];
let crumbCache: { crumb: string; cookie: string; at: number } | null = null;

async function getCrumb(): Promise<{ crumb: string; cookie: string }> {
  if (crumbCache && Date.now() - crumbCache.at < 10 * 60_000) {
    return crumbCache;
  }
  const ua = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 Chrome/120 Safari/537.36";
  const cookieRes = await fetch("https://fc.yahoo.com", { headers: { "User-Agent": ua }, redirect: "manual" });
  const setCookie = cookieRes.headers.get("set-cookie") ?? "";
  const cookie = setCookie.split(";")[0] ?? "";
  const crumbRes = await fetch(`${HOSTS[0]}/v1/test/getcrumb`, {
    headers: { "User-Agent": ua, Cookie: cookie },
  });
  if (!crumbRes.ok) throw new FeedUnavailable(`yahoo crumb: HTTP ${crumbRes.status}`);
  const crumb = (await crumbRes.text()).trim();
  if (!crumb || crumb.includes("Too Many")) throw new FeedUnavailable("yahoo rate limited");
  crumbCache = { crumb, cookie, at: Date.now() };
  return crumbCache;
}

export function yahooSymbol(symbol: string, exchange: string): string {
  return exchange === "BSE" ? `${symbol}.BO` : `${symbol}.NS`;
}

export async function fetchYahooCandles(
  symbol: string,
  exchange: string,
  interval: string,
  fromTs: number,
  toTs: number,
): Promise<YahooCandle[]> {
  const { crumb, cookie } = await getCrumb();
  const ticker = yahooSymbol(symbol, exchange);
  const params = new URLSearchParams({
    period1: String(fromTs),
    period2: String(toTs),
    interval,
    includePrePost: "false",
    events: "div,splits",
    crumb,
  });
  const ua = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 Chrome/120 Safari/537.36";
  let lastErr = "";
  for (const host of HOSTS) {
    const res = await fetch(`${host}/v8/finance/chart/${encodeURIComponent(ticker)}?${params}`, {
      headers: { "User-Agent": ua, Cookie: cookie },
      cache: "no-store",
    });
    if (res.status === 429) {
      lastErr = "yahoo rate limited (429)";
      continue;
    }
    if (!res.ok) {
      lastErr = `yahoo HTTP ${res.status}`;
      continue;
    }
    const body = (await res.json()) as {
      chart?: {
        result?: {
          timestamp?: number[];
          indicators?: { quote?: { open?: (number | null)[]; high?: (number | null)[]; low?: (number | null)[]; close?: (number | null)[]; volume?: (number | null)[] }[] };
        }[];
      };
    };
    const result = body.chart?.result?.[0];
    const quote = result?.indicators?.quote?.[0];
    const times = result?.timestamp ?? [];
    const out: YahooCandle[] = [];
    for (let i = 0; i < times.length; i++) {
      const o = quote?.open?.[i];
      const h = quote?.high?.[i];
      const l = quote?.low?.[i];
      const c = quote?.close?.[i];
      if (o == null || h == null || l == null || c == null) continue;
      out.push({ ts: times[i], open: o, high: h, low: l, close: c, volume: quote?.volume?.[i] ?? 0 });
    }
    return out;
  }
  throw new FeedUnavailable(lastErr || "yahoo unavailable");
}
