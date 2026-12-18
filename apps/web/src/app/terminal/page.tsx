"use client";

import dynamic from "next/dynamic";
import { useEffect, useMemo, useState } from "react";

import { BottomDock } from "@/components/terminal/bottom-dock";
import { MtmHeader } from "@/components/terminal/mtm-header";
import { OrderTicket } from "@/components/terminal/order-ticket";
import { ModeBanner } from "@/components/mode-badge";
import { cn } from "@/lib/utils";
import { createMarketSocket } from "@/lib/ws";
import type { Candle } from "@/lib/types";
import { useTradingStore } from "@/stores/trading-store";

const PriceChart = dynamic(
  () => import("@/components/charts/price-chart").then((m) => m.PriceChart),
  { ssr: false, loading: () => <div className="h-[420px] w-full animate-pulse rounded bg-secondary/40" /> },
);

const TIMEFRAMES = ["1m", "3m", "5m", "15m", "1H", "1D"] as const;
type Timeframe = (typeof TIMEFRAMES)[number];

const TIMEFRAME_MINUTES: Record<Timeframe, number> = {
  "1m": 1,
  "3m": 3,
  "5m": 5,
  "15m": 15,
  "1H": 60,
  "1D": 1440,
};

function resample(candles: Candle[], minutes: number): Candle[] {
  if (minutes <= 1) return candles;
  const bucket = minutes * 60;
  const out: Candle[] = [];
  for (const c of candles) {
    const key = Math.floor(c.time / bucket) * bucket;
    const last = out[out.length - 1];
    if (last && last.time === key) {
      last.high = Math.max(last.high, c.high);
      last.low = Math.min(last.low, c.low);
      last.close = c.close;
      last.volume = (last.volume ?? 0) + (c.volume ?? 0);
    } else {
      out.push({ ...c, time: key });
    }
  }
  return out;
}

export default function TerminalPage() {
  const mode = useTradingStore((s) => s.mode);
  const candles = useTradingStore((s) => s.candles);
  const upsertCandle = useTradingStore((s) => s.upsertCandle);
  const orders = useTradingStore((s) => s.orders);
  const refreshAll = useTradingStore((s) => s.refreshAll);
  const [timeframe, setTimeframe] = useState<Timeframe>("15m");
  const [overlays, setOverlays] = useState({ ema: true, vwap: false, supertrend: false });
  const [wsStatus, setWsStatus] = useState<string>("demo");

  useEffect(() => {
    void refreshAll();
  }, [refreshAll]);

  // Live market feed only when explicitly configured (keeps offline demo
  // console-error free).
  useEffect(() => {
    const url = process.env.NEXT_PUBLIC_OMS_WS_URL;
    if (!url) {
      setWsStatus("demo");
      return;
    }
    const close = createMarketSocket({
      url,
      onStatus: (s) => setWsStatus(s),
      onMessage: (msg) => {
        if (msg.instrument_id && msg.open && msg.high && msg.low && msg.close) {
          upsertCandle({
            time: msg.bucket_start ? Math.floor(new Date(msg.bucket_start).getTime() / 1000) : Math.floor(Date.now() / 1000),
            open: Number(msg.open),
            high: Number(msg.high),
            low: Number(msg.low),
            close: Number(msg.close),
            volume: Number(msg.volume ?? 0),
          });
        }
      },
    });
    return close;
  }, [upsertCandle]);

  const displayCandles = useMemo(
    () => resample(candles, TIMEFRAME_MINUTES[timeframe]),
    [candles, timeframe],
  );

  const markers = useMemo(
    () =>
      orders
        .filter((o) => o.status === "FILLED" && Number(o.average_fill_price) > 0)
        .map((o) => ({
          time: Math.floor(new Date(o.created_at).getTime() / 1000),
          position: (o.side === "BUY" ? "belowBar" : "aboveBar") as "belowBar" | "aboveBar",
          color: o.side === "BUY" ? "#22c55e" : "#ef4444",
          shape: (o.side === "BUY" ? "arrowUp" : "arrowDown") as "arrowUp" | "arrowDown",
          text: `${o.side} ${o.filled_quantity}`,
        })),
    [orders],
  );

  return (
    <div className="flex h-[calc(100vh-3.5rem)] flex-col">
      <div className="flex items-center gap-3 px-3 pt-2">
        <ModeBanner mode={mode} />
        <span className="ml-auto text-[10px] uppercase tracking-wider text-muted-foreground">
          feed: {wsStatus}
        </span>
      </div>
      <MtmHeader />

      <div className="flex min-h-0 flex-1 flex-col xl:flex-row">
        {/* Chart + dock */}
        <div className="flex min-h-0 flex-1 flex-col">
          <div className="flex items-center gap-2 border-b border-border px-3 py-1.5">
            <div className="flex items-center rounded-md border border-border p-0.5">
              {TIMEFRAMES.map((tf) => (
                <button
                  key={tf}
                  type="button"
                  onClick={() => setTimeframe(tf)}
                  className={cn(
                    "rounded px-2 py-0.5 font-mono text-[11px] transition-colors",
                    timeframe === tf
                      ? "bg-secondary text-foreground"
                      : "text-muted-foreground hover:text-foreground",
                  )}
                  aria-pressed={timeframe === tf}
                >
                  {tf}
                </button>
              ))}
            </div>
            <div className="ml-2 flex items-center gap-1">
              {(
                [
                  ["ema", "EMA 20"],
                  ["vwap", "VWAP"],
                  ["supertrend", "SuperTrend"],
                ] as const
              ).map(([key, label]) => (
                <button
                  key={key}
                  type="button"
                  onClick={() => setOverlays((o) => ({ ...o, [key]: !o[key] }))}
                  aria-pressed={overlays[key]}
                  className={cn(
                    "rounded border px-2 py-0.5 text-[10px] transition-colors",
                    overlays[key]
                      ? "border-profit/40 bg-profit/10 text-profit"
                      : "border-border text-muted-foreground hover:text-foreground",
                  )}
                >
                  {label}
                </button>
              ))}
            </div>
          </div>

          <div className="px-2 py-1">
            <PriceChart candles={displayCandles} overlays={overlays} markers={markers} height={360} />
          </div>

          <div className="min-h-[180px] flex-1 border-t border-border">
            <BottomDock />
          </div>
        </div>

        {/* Order ticket */}
        <aside className="w-full shrink-0 border-t border-border bg-card/40 xl:w-80 xl:border-l xl:border-t-0">
          <OrderTicket />
        </aside>
      </div>
    </div>
  );
}
