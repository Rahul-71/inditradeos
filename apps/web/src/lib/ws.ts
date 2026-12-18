// Market-data WebSocket client with reconnect. Messages are JSON ticks or
// candles published by oms-go on /ws/market.

export interface MarketSocketOptions {
  url: string;
  instruments?: number[];
  onMessage: (msg: MarketMessage) => void;
  onStatus?: (status: "connecting" | "open" | "closed" | "error") => void;
}

export interface MarketMessage {
  instrument_id?: number;
  timeframe?: string;
  bucket_start?: string;
  open?: string;
  high?: string;
  low?: string;
  close?: string;
  volume?: string;
  price?: string;
  at?: string;
  [key: string]: unknown;
}

export function createMarketSocket(opts: MarketSocketOptions): () => void {
  let ws: WebSocket | null = null;
  let closed = false;
  let retry = 0;
  let timer: ReturnType<typeof setTimeout> | null = null;

  const connect = () => {
    if (closed) return;
    opts.onStatus?.("connecting");
    try {
      ws = new WebSocket(opts.url);
    } catch {
      opts.onStatus?.("error");
      schedule();
      return;
    }
    ws.onopen = () => {
      retry = 0;
      opts.onStatus?.("open");
    };
    ws.onmessage = (ev) => {
      try {
        opts.onMessage(JSON.parse(String(ev.data)) as MarketMessage);
      } catch {
        // ignore malformed frames
      }
    };
    ws.onerror = () => opts.onStatus?.("error");
    ws.onclose = () => {
      opts.onStatus?.("closed");
      ws = null;
      schedule();
    };
  };

  const schedule = () => {
    if (closed) return;
    retry = Math.min(retry + 1, 6);
    const delay = Math.min(1000 * 2 ** retry, 15000);
    timer = setTimeout(connect, delay);
  };

  connect();

  return () => {
    closed = true;
    if (timer) clearTimeout(timer);
    ws?.close();
  };
}
