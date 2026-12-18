// Optional broker price feed. A broker gateway (for example a Kite Connect or
// DhanHQ adapter, or the oms-go service preserved in git history) can be
// plugged in without changing the app: point BROKER_GATEWAY_URL at an HTTP
// endpoint that returns OHLCV JSON in this shape:
//
//   GET {url}/candles?symbol=RELIANCE&exchange=NSE&interval=5m&from=...&to=...
//   -> { "candles": [{ "ts": 1700000000, "open": 100, "high": 101, "low": 99, "close": 100.5, "volume": 1000 }] }
//
// When it is not configured the app uses the free feeds (bhavcopy / Yahoo).

import type { YahooCandle } from "./yahoo";

interface BrokerCandle {
  ts: number;
  open: number;
  high: number;
  low: number;
  close: number;
  volume?: number;
}

export function brokerConfigured(): boolean {
  return Boolean(process.env.BROKER_GATEWAY_URL);
}

export async function fetchBrokerCandles(
  symbol: string,
  exchange: string,
  interval: string,
  fromTs: number,
  toTs: number,
): Promise<YahooCandle[]> {
  const base = process.env.BROKER_GATEWAY_URL?.replace(/\/$/, "");
  if (!base) throw new Error("broker feed not configured");
  const params = new URLSearchParams({
    symbol,
    exchange,
    interval,
    from: String(fromTs),
    to: String(toTs),
  });
  const headers: Record<string, string> = {};
  if (process.env.BROKER_GATEWAY_TOKEN) {
    headers.Authorization = `Bearer ${process.env.BROKER_GATEWAY_TOKEN}`;
  }
  const res = await fetch(`${base}/candles?${params}`, { headers, cache: "no-store" });
  if (!res.ok) throw new Error(`broker gateway: HTTP ${res.status}`);
  const body = (await res.json()) as { candles?: BrokerCandle[] };
  return (body.candles ?? []).map((c) => ({
    ts: c.ts,
    open: c.open,
    high: c.high,
    low: c.low,
    close: c.close,
    volume: c.volume ?? 0,
  }));
}
