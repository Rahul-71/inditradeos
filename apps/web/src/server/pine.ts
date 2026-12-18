// Pine Script execution via PineTS (LuxAlgo), an open-source Pine v5/v6
// runtime (AGPL-3.0). We feed it our own candles and read back plots and
// strategy state.

import { PineTS } from "pinets";

import type { Candle } from "./feeds";

export interface PlotSeries {
  title: string;
  color?: string;
  overlay: boolean;
  points: { ts: number; value: number | null }[];
}

export interface PineTrade {
  entryTs: number;
  exitTs: number;
  entryPrice: number;
  exitPrice: number;
  size: number; // signed
  profit: number; // net of Pine's commission
  commission: number;
}

export interface PineRunResult {
  plots: PlotSeries[];
  warnings: string[];
  isStrategy: boolean;
  positionSeries: (number | null)[];
  trades: PineTrade[];
  pineMetrics: {
    netProfit?: number;
    grossProfit?: number;
    grossLoss?: number;
    maxDrawdown?: number;
    winTrades?: number;
    lossTrades?: number;
    equity?: number;
  };
}

interface RawPlot {
  title: string;
  options?: { color?: string; overlay?: boolean };
  data?: { time: number; value: number | null; options?: { color?: string } }[];
}

interface RawTrade {
  entry_price?: number;
  entry_time?: number;
  exit_price?: number;
  exit_time?: number;
  size?: number;
  profit?: number;
  commission?: number;
}

export class PineError extends Error {
  constructor(message: string) {
    super(message);
    this.name = "PineError";
  }
}

function toPineCandles(candles: Candle[]) {
  return candles.map((c) => ({
    openTime: c.ts * 1000,
    open: c.open,
    high: c.high,
    low: c.low,
    close: c.close,
    volume: c.volume,
  }));
}

// appendProbe adds a plot of strategy internals so we can read per-bar state.
function appendProbe(source: string): { source: string; probed: boolean } {
  const isStrategy = /(^|\n)\s*strategy\s*\(/.test(source);
  if (!isStrategy) return { source, probed: false };
  return {
    source: `${source}\nplot(strategy.equity, "__equity__")\nplot(strategy.position_size, "__position__")\n`,
    probed: true,
  };
}

export async function runPine(source: string, candles: Candle[]): Promise<PineRunResult> {
  if (candles.length === 0) {
    throw new PineError("no candles available for this symbol/timeframe");
  }
  if (!source.trim()) {
    throw new PineError("Pine source is empty");
  }
  const { source: probedSource, probed } = appendProbe(source);

  let ctx: {
    plots?: Record<string, RawPlot>;
    warnings?: unknown[];
    strategy?: {
      closedtrades?: RawTrade[];
      netprofit?: number;
      grossprofit?: number;
      grossloss?: number;
      max_drawdown?: number;
      wintrades?: number;
      losstrades?: number;
      equity?: number;
    };
  };
  try {
    const pineTS = new PineTS(toPineCandles(candles));
    ctx = (await pineTS.run(probedSource)) as unknown as typeof ctx;
  } catch (err) {
    const message = err instanceof Error ? err.message : String(err);
    throw new PineError(`Pine runtime error: ${message}`);
  }

  const plots: PlotSeries[] = [];
  let equityValues: (number | null)[] = [];
  let positionSeries: (number | null)[] = [];

  for (const [key, plot] of Object.entries(ctx.plots ?? {})) {
    const title = plot.title ?? key;
    if (title === "__equity__") {
      equityValues = (plot.data ?? []).map((d) => d.value);
      continue;
    }
    if (title === "__position__") {
      positionSeries = (plot.data ?? []).map((d) => d.value);
      continue;
    }
    // Skip PineTS pseudo-plots (__labels__, __lines__, __boxes__, …).
    if (key.startsWith("__") || title.startsWith("__")) continue;
    const data = plot.data ?? [];
    const points = data.map((d) => ({ ts: Math.floor(d.time / 1000), value: d.value }));
    plots.push({
      title,
      color: plot.data?.[0]?.options?.color ?? plot.options?.color,
      overlay: plot.options?.overlay ?? true,
      points,
    });
  }

  const strategy = ctx.strategy;
  const trades: PineTrade[] = (strategy?.closedtrades ?? []).map((t) => ({
    entryTs: Math.floor((t.entry_time ?? 0) / 1000),
    exitTs: Math.floor((t.exit_time ?? 0) / 1000),
    entryPrice: t.entry_price ?? 0,
    exitPrice: t.exit_price ?? 0,
    size: t.size ?? 0,
    profit: t.profit ?? 0,
    commission: t.commission ?? 0,
  }));

  const warnings = (ctx.warnings ?? []).map((w) =>
    typeof w === "string" ? w : JSON.stringify(w),
  );

  return {
    plots,
    warnings,
    isStrategy: probed,
    positionSeries,
    trades,
    pineMetrics: {
      netProfit: strategy?.netprofit,
      grossProfit: strategy?.grossprofit,
      grossLoss: strategy?.grossloss,
      maxDrawdown: strategy?.max_drawdown,
      winTrades: strategy?.wintrades,
      lossTrades: strategy?.losstrades,
      equity: equityValues.length > 0 ? (equityValues[equityValues.length - 1] ?? undefined) : strategy?.equity,
    },
  };
}
