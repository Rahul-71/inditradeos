"use client";

import dynamic from "next/dynamic";
import { useCallback, useEffect, useMemo, useState } from "react";

import { Badge } from "@/components/ui/badge";
import { Card } from "@/components/ui/card";
import { TextInput } from "@/components/ui/text-input";
import { api, errorMessage } from "@/lib/api";
import { formatCompact, formatPrice } from "@/lib/format";
import type { Candle, Instrument } from "@/lib/types";
import { cn } from "@/lib/utils";

const PriceChart = dynamic(() => import("@/components/charts/price-chart").then((m) => m.PriceChart), {
  ssr: false,
  loading: () => <div className="h-[440px] w-full animate-pulse rounded bg-secondary/40" />,
});

const TIMEFRAMES = ["1m", "5m", "15m", "1H", "1D"] as const;

export default function MarketPage() {
  const [query, setQuery] = useState("");
  const [instruments, setInstruments] = useState<Instrument[]>([]);
  const [selected, setSelected] = useState<Instrument | null>(null);
  const [timeframe, setTimeframe] = useState<(typeof TIMEFRAMES)[number]>("1D");
  const [candles, setCandles] = useState<Candle[]>([]);
  const [source, setSource] = useState<string>("");
  const [note, setNote] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const search = useCallback(async (q: string) => {
    try {
      const res = await api.instruments(q);
      setInstruments(res.instruments);
      setSelected((cur) => cur ?? res.instruments[0] ?? null);
    } catch (err) {
      setError(errorMessage(err));
    }
  }, []);

  useEffect(() => {
    const handle = setTimeout(() => void search(query), 250);
    return () => clearTimeout(handle);
  }, [query, search]);

  useEffect(() => {
    if (!selected) return;
    let alive = true;
    setBusy(true);
    setError(null);
    api
      .candles(selected.id, timeframe, timeframe === "1D" ? 180 : 30)
      .then((res) => {
        if (!alive) return;
        setCandles(res.candles);
        setSource(res.source);
        setNote(res.note);
      })
      .catch((err) => {
        if (alive) setError(errorMessage(err));
      })
      .finally(() => alive && setBusy(false));
    return () => {
      alive = false;
    };
  }, [selected, timeframe]);

  const last = candles[candles.length - 1];
  const prev = candles[candles.length - 2];
  const change = last && prev ? last.close - prev.close : 0;
  const changePct = prev && prev.close ? (change / prev.close) * 100 : 0;

  const stats = useMemo(() => {
    if (!last) return null;
    const highs = candles.map((c) => c.high);
    const lows = candles.map((c) => c.low);
    return {
      high: Math.max(...highs),
      low: Math.min(...lows),
      volume: candles.reduce((a, c) => a + c.volume, 0),
    };
  }, [candles, last]);

  return (
    <div className="flex h-[calc(100vh-3.5rem)] flex-col lg:flex-row">
      {/* Stock list */}
      <aside className="flex w-full shrink-0 flex-col border-b border-border bg-card/30 lg:w-72 lg:border-b-0 lg:border-r">
        <div className="space-y-2 p-3">
          <TextInput label="Search stocks" value={query} onChange={setQuery} placeholder="RELIANCE, NIFTY, INFY…" />
          <p className="text-[10px] text-muted-foreground">
            NSE + BSE universe · {instruments.length} matches
          </p>
        </div>
        <ul className="min-h-0 flex-1 overflow-auto scrollbar-thin">
          {instruments.map((inst) => (
            <li key={inst.id}>
              <button
                type="button"
                onClick={() => setSelected(inst)}
                className={cn(
                  "flex w-full items-center justify-between px-3 py-2 text-left text-xs transition-colors hover:bg-secondary/60",
                  selected?.id === inst.id && "bg-secondary",
                )}
              >
                <span className="min-w-0">
                  <span className="block truncate font-mono text-foreground">{inst.symbol}</span>
                  <span className="block truncate text-[10px] text-muted-foreground">{inst.name || inst.exchange}</span>
                </span>
                <Badge variant={inst.exchange === "NSE" ? "info" : "neutral"}>{inst.exchange}</Badge>
              </button>
            </li>
          ))}
          {instruments.length === 0 && (
            <li className="px-3 py-6 text-center text-xs text-muted-foreground">No instruments yet</li>
          )}
        </ul>
      </aside>

      {/* Chart */}
      <section className="flex min-w-0 flex-1 flex-col">
        <div className="flex flex-wrap items-center gap-3 border-b border-border px-4 py-2">
          <div className="min-w-0">
            <div className="flex items-baseline gap-2">
              <h2 className="truncate font-mono text-sm font-semibold">{selected?.symbol ?? "Select a stock"}</h2>
              {selected && <span className="text-[10px] text-muted-foreground">{selected.exchange}</span>}
            </div>
            {last && (
              <div className="flex items-baseline gap-2">
                <span className="font-mono text-lg font-bold tabular-nums">{formatPrice(last.close)}</span>
                <span className={`font-mono text-xs tabular-nums ${change >= 0 ? "text-profit" : "text-loss"}`}>
                  {change >= 0 ? "+" : ""}
                  {formatPrice(change)} ({changePct.toFixed(2)}%)
                </span>
              </div>
            )}
          </div>
          <div className="ml-auto flex items-center gap-2">
            {source && (
              <Badge variant={source === "bhavcopy" ? "warning" : source === "yahoo" ? "info" : "success"}>
                {source.toUpperCase()}
              </Badge>
            )}
            <div className="flex items-center rounded-md border border-border p-0.5">
              {TIMEFRAMES.map((tf) => (
                <button
                  key={tf}
                  type="button"
                  onClick={() => setTimeframe(tf)}
                  aria-pressed={timeframe === tf}
                  className={cn(
                    "rounded px-2 py-0.5 font-mono text-[11px] transition-colors",
                    timeframe === tf ? "bg-secondary text-foreground" : "text-muted-foreground hover:text-foreground",
                  )}
                >
                  {tf}
                </button>
              ))}
            </div>
          </div>
        </div>

        {note && (
          <div className="border-b border-border bg-paper/10 px-4 py-1.5 text-[11px] text-paper">{note}</div>
        )}
        {error && (
          <div className="border-b border-border bg-loss/10 px-4 py-1.5 text-[11px] text-loss" role="alert">
            {error}
          </div>
        )}

        <div className="min-h-0 flex-1 px-2 py-1">
          {busy && candles.length === 0 ? (
            <div className="flex h-full items-center justify-center text-xs text-muted-foreground">
              Loading candles…
            </div>
          ) : (
            <PriceChart candles={candles} height={440} />
          )}
        </div>

        {stats && (
          <div className="grid grid-cols-2 gap-2 border-t border-border p-3 text-xs sm:grid-cols-4">
            <Stat label="Period high" value={formatPrice(stats.high)} />
            <Stat label="Period low" value={formatPrice(stats.low)} />
            <Stat label="Total volume" value={formatCompact(stats.volume)} />
            <Stat label="Bars" value={String(candles.length)} />
          </div>
        )}
      </section>
    </div>
  );
}

function Stat({ label, value }: { label: string; value: string }) {
  return (
    <Card className="p-2.5">
      <div className="text-[10px] uppercase tracking-wider text-muted-foreground">{label}</div>
      <div className="font-mono text-sm tabular-nums">{value}</div>
    </Card>
  );
}
