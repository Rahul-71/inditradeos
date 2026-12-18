// Backtest: run a saved Pine strategy over historical candles, apply Indian
// statutory charges to every trade leg, and produce the tearsheet.

import { getDb } from "./db";
import { calculateCharges, addDecimals, subDecimals, cmpDecimals, type Exchange, type InstrumentType, type ProductType } from "./charges";
import { getCandles, getInstrument, type Timeframe } from "./feeds";
import { runPine, type PlotSeries } from "./pine";

export interface TradeRecord {
  tradeNo: number;
  direction: "LONG" | "SHORT";
  quantity: number;
  entryTs: number;
  entryPrice: string;
  exitTs: number;
  exitPrice: string;
  grossPnl: string;
  charges: string;
  netPnl: string;
}

export interface EquityPoint {
  ts: number;
  equity: string;
  drawdown: string;
  drawdownPct: string;
}

export interface BacktestMetrics {
  totalReturn: string;
  totalReturnPct: string;
  winRatePct: string;
  profitFactor: string | null;
  expectancy: string;
  maxDrawdown: string;
  maxDrawdownPct: string;
  sharpe: string | null;
  sortino: string | null;
  calmar: string | null;
  totalTrades: number;
  winningTrades: number;
  losingTrades: number;
  maxConsecutiveWins: number;
  maxConsecutiveLosses: number;
  totalCharges: string;
  finalEquity: string;
}

export interface BacktestParams {
  product?: ProductType;
  slippageBps?: number;
}

function fixed(n: number, places = 4): string {
  return n.toFixed(places);
}

// buildTrades converts Pine closed trades into charged ledger entries.
export function buildTrades(
  pineTrades: { entryTs: number; exitTs: number; entryPrice: number; exitPrice: number; size: number }[],
  exchange: Exchange,
  instType: InstrumentType,
  product: ProductType,
): TradeRecord[] {
  const out: TradeRecord[] = [];
  let n = 0;
  for (const t of pineTrades) {
    const qty = Math.max(1, Math.round(Math.abs(t.size)));
    if (qty === 0 || t.entryPrice <= 0 || t.exitPrice <= 0) continue;
    const long = t.size >= 0;
    const entrySide = long ? "BUY" : "SELL";
    const exitSide = long ? "SELL" : "BUY";

    const entryCharges = calculateCharges(exchange, instType, product, entrySide, fixed(t.entryPrice), qty);
    const exitCharges = calculateCharges(exchange, instType, product, exitSide, fixed(t.exitPrice), qty);
    const charges = addDecimals(entryCharges.totalCharges, exitCharges.totalCharges);

    const rawGross = long
      ? (t.exitPrice - t.entryPrice) * qty
      : (t.entryPrice - t.exitPrice) * qty;
    const gross = fixed(rawGross);
    const net = subDecimals(gross, charges);

    n += 1;
    out.push({
      tradeNo: n,
      direction: long ? "LONG" : "SHORT",
      quantity: qty,
      entryTs: t.entryTs,
      entryPrice: fixed(t.entryPrice),
      exitTs: t.exitTs,
      exitPrice: fixed(t.exitPrice),
      grossPnl: gross,
      charges,
      netPnl: net,
    });
  }
  return out;
}

export function computeMetrics(trades: TradeRecord[], initialCapital: string): {
  metrics: BacktestMetrics;
  equity: EquityPoint[];
} {
  const initial = Number(initialCapital);
  let equity = initial;
  let peak = initial;
  let maxDD = 0;
  let maxDDPct = 0;
  const equityPoints: EquityPoint[] = [];
  let wins = 0;
  let losses = 0;
  let grossProfit = 0;
  let grossLoss = 0;
  let totalCharges = 0;
  let consecWins = 0;
  let consecLosses = 0;
  let maxWins = 0;
  let maxLosses = 0;
  const returns: number[] = [];

  for (const t of trades) {
    const net = Number(t.netPnl);
    equity += net;
    peak = Math.max(peak, equity);
    const dd = peak - equity;
    const ddPct = peak > 0 ? (dd / peak) * 100 : 0;
    maxDD = Math.max(maxDD, dd);
    maxDDPct = Math.max(maxDDPct, ddPct);
    totalCharges += Number(t.charges);
    returns.push(initial > 0 ? net / initial : 0);

    if (net > 0) {
      wins += 1;
      grossProfit += net;
      consecWins += 1;
      consecLosses = 0;
      maxWins = Math.max(maxWins, consecWins);
    } else if (net < 0) {
      losses += 1;
      grossLoss += Math.abs(net);
      consecLosses += 1;
      consecWins = 0;
      maxLosses = Math.max(maxLosses, consecLosses);
    }

    equityPoints.push({
      ts: t.exitTs,
      equity: fixed(equity),
      drawdown: fixed(dd),
      drawdownPct: fixed(ddPct, 8),
    });
  }

  const total = trades.length;
  const netTotal = equity - initial;
  const winRate = total > 0 ? (wins / total) * 100 : 0;

  const mean = returns.length > 0 ? returns.reduce((a, b) => a + b, 0) / returns.length : 0;
  const variance =
    returns.length > 1
      ? returns.reduce((a, b) => a + (b - mean) ** 2, 0) / (returns.length - 1)
      : 0;
  const std = Math.sqrt(variance);
  const sharpe = std > 0 ? (mean / std) * Math.sqrt(252) : null;
  const downside = returns.filter((r) => r < 0);
  const downsideVar =
    downside.length > 0 ? downside.reduce((a, b) => a + b * b, 0) / downside.length : 0;
  const downsideStd = Math.sqrt(downsideVar);
  const sortino = downsideStd > 0 ? (mean / downsideStd) * Math.sqrt(252) : null;
  const totalReturnPct = initial > 0 ? (netTotal / initial) * 100 : 0;
  const calmar = maxDDPct > 0 ? totalReturnPct / maxDDPct : null;

  return {
    metrics: {
      totalReturn: fixed(netTotal),
      totalReturnPct: fixed(totalReturnPct, 8),
      winRatePct: fixed(winRate, 8),
      profitFactor: grossLoss > 0 ? fixed(grossProfit / grossLoss, 8) : null,
      expectancy: fixed(total > 0 ? netTotal / total : 0),
      maxDrawdown: fixed(maxDD),
      maxDrawdownPct: fixed(maxDDPct, 8),
      sharpe: sharpe === null ? null : fixed(sharpe, 8),
      sortino: sortino === null ? null : fixed(sortino, 8),
      calmar: calmar === null ? null : fixed(calmar, 8),
      totalTrades: total,
      winningTrades: wins,
      losingTrades: losses,
      maxConsecutiveWins: maxWins,
      maxConsecutiveLosses: maxLosses,
      totalCharges: fixed(totalCharges),
      finalEquity: fixed(equity),
    },
    equity: equityPoints,
  };
}

export interface BacktestResult {
  trades: TradeRecord[];
  metrics: BacktestMetrics;
  equity: EquityPoint[];
  plots: PlotSeries[];
  warnings: string[];
}

export async function executeBacktest(
  instrumentId: number,
  timeframe: Timeframe,
  pineSource: string,
  startTs: number,
  endTs: number,
  initialCapital: string,
  params: BacktestParams = {},
): Promise<BacktestResult> {
  const instrument = getInstrument(instrumentId);
  if (!instrument) throw new Error("instrument not found");
  const { candles } = await getCandles(instrument, timeframe, startTs, endTs);
  if (candles.length < 2) {
    throw new Error(
      `not enough candles for ${instrument.symbol} (${instrument.exchange}) in the selected range: got ${candles.length}. ` +
        (instrument.exchange === "NSE"
          ? "NSE intraday history needs Yahoo or a broker feed; daily BSE data is available for BSE symbols."
          : "Try a longer date range."),
    );
  }

  const pine = await runPine(pineSource, candles);
  if (!pine.isStrategy) {
    // An indicator-only script: return plots without trades.
    const { metrics, equity } = computeMetrics([], initialCapital);
    return { trades: [], metrics, equity, plots: pine.plots, warnings: pine.warnings };
  }

  const instType: InstrumentType = instrument.symbol.match(/\d(CE|PE)$/)
    ? (instrument.symbol.endsWith("PE") ? "PE" : "CE")
    : "EQ";
  const trades = buildTrades(
    pine.trades,
    instrument.exchange as Exchange,
    instType,
    params.product ?? "MIS",
  );
  const { metrics, equity } = computeMetrics(trades, initialCapital);
  return { trades, metrics, equity, plots: pine.plots, warnings: pine.warnings };
}

// --- persistence ------------------------------------------------------------

export function insertRun(input: {
  userId: string;
  strategyId: string;
  instrumentId: number;
  timeframe: string;
  startTs: number;
  endTs: number;
  initialCapital: string;
  params: BacktestParams;
}): string {
  const id = crypto.randomUUID();
  getDb()
    .prepare(
      `INSERT INTO backtest_runs
        (id, user_id, strategy_id, instrument_id, timeframe, start_ts, end_ts,
         initial_capital, params_json, status, created_at)
       VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 'RUNNING', ?)`,
    )
    .run(
      id,
      input.userId,
      input.strategyId,
      input.instrumentId,
      input.timeframe,
      input.startTs,
      input.endTs,
      input.initialCapital,
      JSON.stringify(input.params),
      new Date().toISOString(),
    );
  return id;
}

export function finishRun(runId: string, result: BacktestResult): void {
  const db = getDb();
  const tx = db.transaction(() => {
    db.prepare(
      `UPDATE backtest_runs SET status = 'COMPLETED', metrics_json = ?, equity_json = ?, plots_json = ?
       WHERE id = ?`,
    ).run(
      JSON.stringify(result.metrics),
      JSON.stringify(result.equity),
      JSON.stringify(result.plots),
      runId,
    );
    const insertTrade = db.prepare(
      `INSERT INTO backtest_trades
        (run_id, trade_no, direction, quantity, entry_ts, entry_price, exit_ts,
         exit_price, gross_pnl, charges, net_pnl)
       VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
    );
    for (const t of result.trades) {
      insertTrade.run(
        runId,
        t.tradeNo,
        t.direction,
        t.quantity,
        t.entryTs,
        t.entryPrice,
        t.exitTs,
        t.exitPrice,
        t.grossPnl,
        t.charges,
        t.netPnl,
      );
    }
  });
  tx();
}

export function failRun(runId: string, message: string): void {
  getDb()
    .prepare("UPDATE backtest_runs SET status = 'FAILED', error = ? WHERE id = ?")
    .run(message.slice(0, 500), runId);
}

export function loadRun(runId: string, userId: string) {
  const db = getDb();
  const run = db
    .prepare(
      `SELECT r.*, i.symbol, i.exchange FROM backtest_runs r
       JOIN instruments i ON i.id = r.instrument_id
       WHERE r.id = ? AND r.user_id = ?`,
    )
    .get(runId, userId) as Record<string, unknown> | undefined;
  if (!run) return null;
  const trades = db
    .prepare(
      `SELECT trade_no, direction, quantity, entry_ts, entry_price, exit_ts, exit_price,
              gross_pnl, charges, net_pnl
       FROM backtest_trades WHERE run_id = ? ORDER BY trade_no`,
    )
    .all(runId);
  return {
    ...run,
    metrics: run.metrics_json ? JSON.parse(String(run.metrics_json)) : null,
    equity: run.equity_json ? JSON.parse(String(run.equity_json)) : [],
    plots: run.plots_json ? JSON.parse(String(run.plots_json)) : [],
    trades,
  };
}

export { cmpDecimals };
