"use client";

import dynamic from "next/dynamic";
import { useEffect, useMemo, useState } from "react";
import { FlaskConical, ListChecks } from "lucide-react";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { EmptyRow, TBody, TD, TH, THead, TR, Table } from "@/components/ui/table";
import { api, errorMessage } from "@/lib/api";
import { formatDateTime, formatINR, formatPct, formatPrice, pnlClass } from "@/lib/format";
import type { BacktestResult, Instrument, Strategy } from "@/lib/types";
import { useUser } from "@/lib/use-user";

const EquityChart = dynamic(
  () => import("@/components/charts/equity-chart").then((m) => m.EquityChart),
  { ssr: false, loading: () => <div className="h-[260px] w-full animate-pulse rounded bg-secondary/40" /> },
);

const TIMEFRAMES = ["1m", "5m", "15m", "1H", "1D"] as const;

function isoDate(daysAgo: number): string {
  const d = new Date(Date.now() - daysAgo * 86400_000);
  return d.toISOString().slice(0, 10);
}

export default function BacktestPage() {
  const { user, loading } = useUser();
  const [strategies, setStrategies] = useState<Strategy[]>([]);
  const [instruments, setInstruments] = useState<Instrument[]>([]);
  const [strategyId, setStrategyId] = useState("");
  const [instrumentId, setInstrumentId] = useState(0);
  const [timeframe, setTimeframe] = useState<(typeof TIMEFRAMES)[number]>("1D");
  const [startDate, setStartDate] = useState(isoDate(90));
  const [endDate, setEndDate] = useState(isoDate(0));
  const [capital, setCapital] = useState("100000");
  const [product, setProduct] = useState("MIS");
  const [busy, setBusy] = useState(false);
  const [result, setResult] = useState<BacktestResult | null>(null);
  const [message, setMessage] = useState<string | null>(null);

  useEffect(() => {
    if (!user) return;
    api.strategies().then((res) => {
      setStrategies(res.strategies);
      if (res.strategies[0]) setStrategyId((cur) => cur || res.strategies[0].id);
    }).catch(() => undefined);
    api.instruments("").then((res) => {
      setInstruments(res.instruments);
      if (res.instruments[0]) setInstrumentId((cur) => cur || res.instruments[0].id);
    }).catch(() => undefined);
  }, [user]);

  const run = async () => {
    setBusy(true);
    setMessage(null);
    setResult(null);
    try {
      const res = await api.runBacktest({
        strategy_id: strategyId,
        instrument_id: instrumentId,
        timeframe,
        start_date: startDate,
        end_date: endDate,
        initial_capital: capital,
        product,
      });
      setResult(res);
      if (res.status === "FAILED") setMessage(res.error ?? "backtest failed");
    } catch (err) {
      setMessage(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };

  const metrics = result?.metrics;
  const trades = useMemo(() => result?.trades ?? [], [result]);

  if (!loading && !user) {
    return (
      <div className="mx-auto max-w-md p-10 text-center">
        <p className="text-sm text-muted-foreground">Sign in to run backtests.</p>
        <a href="/login" className="mt-3 inline-block text-sm text-profit underline">Go to sign in</a>
      </div>
    );
  }

  return (
    <div className="mx-auto max-w-7xl space-y-4 p-4">
      <Card>
        <CardHeader>
          <CardTitle className="flex items-center gap-2">
            <FlaskConical className="h-4 w-4" /> Run a backtest
          </CardTitle>
          <CardDescription>
            Pine strategy → historical candles → Indian charges → tearsheet.
          </CardDescription>
        </CardHeader>
        <CardContent className="grid gap-3 md:grid-cols-7">
          <label className="space-y-1 text-xs text-muted-foreground md:col-span-2">
            Strategy
            <select
              value={strategyId}
              onChange={(e) => setStrategyId(e.target.value)}
              className="h-9 w-full rounded-md border border-input bg-transparent px-2 text-xs text-foreground"
            >
              {strategies.map((s) => (
                <option key={s.id} value={s.id} className="bg-card">{s.name}</option>
              ))}
              {strategies.length === 0 && <option className="bg-card">No saved strategies</option>}
            </select>
          </label>
          <label className="space-y-1 text-xs text-muted-foreground">
            Instrument
            <select
              value={instrumentId}
              onChange={(e) => setInstrumentId(Number(e.target.value))}
              className="h-9 w-full rounded-md border border-input bg-transparent px-2 text-xs text-foreground"
            >
              {instruments.map((i) => (
                <option key={i.id} value={i.id} className="bg-card">{i.symbol}</option>
              ))}
            </select>
          </label>
          <label className="space-y-1 text-xs text-muted-foreground">
            Timeframe
            <select
              value={timeframe}
              onChange={(e) => setTimeframe(e.target.value as (typeof TIMEFRAMES)[number])}
              className="h-9 w-full rounded-md border border-input bg-transparent px-2 text-xs text-foreground"
            >
              {TIMEFRAMES.map((tf) => (
                <option key={tf} value={tf} className="bg-card">{tf}</option>
              ))}
            </select>
          </label>
          <label className="space-y-1 text-xs text-muted-foreground">
            From
            <input type="date" value={startDate} onChange={(e) => setStartDate(e.target.value)} className="h-9 w-full rounded-md border border-input bg-transparent px-2 text-xs text-foreground" />
          </label>
          <label className="space-y-1 text-xs text-muted-foreground">
            To
            <input type="date" value={endDate} onChange={(e) => setEndDate(e.target.value)} className="h-9 w-full rounded-md border border-input bg-transparent px-2 text-xs text-foreground" />
          </label>
          <label className="space-y-1 text-xs text-muted-foreground">
            Capital (₹)
            <input value={capital} onChange={(e) => setCapital(e.target.value)} className="h-9 w-full rounded-md border border-input bg-transparent px-2 text-xs text-foreground tabular-nums" />
          </label>
          <label className="space-y-1 text-xs text-muted-foreground">
            Product
            <select
              value={product}
              onChange={(e) => setProduct(e.target.value)}
              className="h-9 w-full rounded-md border border-input bg-transparent px-2 text-xs text-foreground"
            >
              {["MIS", "CNC", "NRML"].map((p) => (
                <option key={p} value={p} className="bg-card">{p}</option>
              ))}
            </select>
          </label>
          <div className="flex items-end md:col-span-2">
            <Button
              variant="primary"
              label="Run backtest"
              onClick={() => void run()}
              isDisabled={busy || !strategyId || !instrumentId}
              isLoading={busy}
              width="100%"
              className="w-full"
            >
              Run backtest
            </Button>
          </div>
        </CardContent>
      </Card>

      {message && (
        <div className="rounded-md border border-loss/40 bg-loss/10 px-3 py-2 text-xs text-loss" role="alert">
          {message}
        </div>
      )}

      {metrics && result && (
        <>
          <div className="flex flex-wrap items-center gap-2">
            <h2 className="text-sm font-semibold uppercase tracking-wider text-muted-foreground">Tearsheet</h2>
            <Badge variant="success">{result.status}</Badge>
            <span className="text-[10px] text-muted-foreground">run {result.run_id.slice(0, 8)}</span>
          </div>

          <div className="grid gap-2 sm:grid-cols-2 lg:grid-cols-4 xl:grid-cols-6" data-testid="tearsheet-kpis">
            <Kpi label="Net P&L" value={formatINR(metrics.totalReturn)} tone={pnlClass(metrics.totalReturn)} sub={formatPct(metrics.totalReturnPct)} />
            <Kpi label="Final equity" value={formatINR(metrics.finalEquity)} />
            <Kpi label="Win rate" value={formatPct(metrics.winRatePct)} sub={`${metrics.winningTrades}W / ${metrics.losingTrades}L`} />
            <Kpi label="Profit factor" value={metrics.profitFactor ?? "∞"} />
            <Kpi label="Expectancy" value={formatINR(metrics.expectancy)} />
            <Kpi label="Total charges" value={formatINR(metrics.totalCharges)} tone="text-muted-foreground" />
            <Kpi label="Max drawdown" value={formatINR(metrics.maxDrawdown)} tone="text-loss" sub={formatPct(metrics.maxDrawdownPct)} />
            <Kpi label="Sharpe" value={metrics.sharpe ?? "—"} />
            <Kpi label="Sortino" value={metrics.sortino ?? "—"} />
            <Kpi label="Calmar" value={metrics.calmar ?? "—"} />
            <Kpi label="Max consec. wins" value={String(metrics.maxConsecutiveWins)} />
            <Kpi label="Max consec. losses" value={String(metrics.maxConsecutiveLosses)} />
          </div>

          <Card>
            <CardHeader>
              <CardTitle>Equity &amp; drawdown</CardTitle>
            </CardHeader>
            <CardContent>
              <EquityChart points={result.equity ?? []} />
            </CardContent>
          </Card>

          <Card>
            <CardHeader className="flex-row items-center justify-between space-y-0">
              <div>
                <CardTitle className="flex items-center gap-2">
                  <ListChecks className="h-4 w-4" /> Trade ledger
                </CardTitle>
                <CardDescription>{trades.length} trades with charges</CardDescription>
              </div>
            </CardHeader>
            <CardContent className="p-0">
              <div className="max-h-[380px] overflow-auto scrollbar-thin">
                <Table data-testid="trade-ledger">
                  <THead>
                    <TR>
                      <TH>#</TH>
                      <TH>Side</TH>
                      <TH className="text-right">Qty</TH>
                      <TH>Entry</TH>
                      <TH>Exit</TH>
                      <TH className="text-right">Gross</TH>
                      <TH className="text-right">Charges</TH>
                      <TH className="text-right">Net</TH>
                    </TR>
                  </THead>
                  <TBody>
                    {trades.map((t) => (
                      <TR key={t.tradeNo}>
                        <TD>{t.tradeNo}</TD>
                        <TD>
                          <Badge variant={t.direction === "LONG" ? "success" : "error"}>{t.direction}</Badge>
                        </TD>
                        <TD className="text-right">{t.quantity}</TD>
                        <TD className="text-muted-foreground">{formatDateTime(t.entryTs)} @ {formatPrice(t.entryPrice)}</TD>
                        <TD className="text-muted-foreground">{formatDateTime(t.exitTs)} @ {formatPrice(t.exitPrice)}</TD>
                        <TD className={`text-right ${pnlClass(t.grossPnl)}`}>{formatINR(t.grossPnl)}</TD>
                        <TD className="text-right text-muted-foreground">{formatINR(t.charges)}</TD>
                        <TD className={`text-right font-semibold ${pnlClass(t.netPnl)}`}>{formatINR(t.netPnl)}</TD>
                      </TR>
                    ))}
                    {trades.length === 0 && <EmptyRow colSpan={8} text="No trades were generated by this strategy" />}
                  </TBody>
                </Table>
              </div>
            </CardContent>
          </Card>
        </>
      )}
    </div>
  );
}

function Kpi({ label, value, sub, tone }: { label: string; value: string; sub?: string; tone?: string }) {
  return (
    <div className="rounded-lg border border-border bg-card p-3">
      <div className="text-[10px] uppercase tracking-wider text-muted-foreground">{label}</div>
      <div className={`mt-1 font-mono text-base font-semibold tabular-nums ${tone ?? "text-foreground"}`}>{value}</div>
      {sub && <div className="font-mono text-[10px] tabular-nums text-muted-foreground">{sub}</div>}
    </div>
  );
}
