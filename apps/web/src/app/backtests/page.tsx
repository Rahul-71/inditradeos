"use client";

import dynamic from "next/dynamic";
import { useMemo, useState } from "react";
import { ArrowDownUp, Play } from "lucide-react";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { errorMessage, quantApi } from "@/lib/api";
import { demoTearsheet } from "@/lib/demo-data";
import { formatDateTime, formatINR, formatPct, formatPrice, pnlClass } from "@/lib/format";
import type { BacktestResponse } from "@/lib/types";
import { useTradingStore } from "@/stores/trading-store";

const EquityChart = dynamic(
  () => import("@/components/charts/equity-chart").then((m) => m.EquityChart),
  { ssr: false, loading: () => <div className="h-[260px] w-full animate-pulse rounded bg-secondary/40" /> },
);

const TEMPLATES = ["ema_crossover", "supertrend_trend", "vwap_rsi_reversion"] as const;

type SortKey = "trade_no" | "net_pnl" | "gross_pnl" | "charges" | "entry_time";

export default function BacktestsPage() {
  const userId = useTradingStore((s) => s.userId);
  const instruments = useTradingStore((s) => s.instruments);
  const [template, setTemplate] = useState<(typeof TEMPLATES)[number]>("ema_crossover");
  const [instrumentId, setInstrumentId] = useState<number>(1);
  const [timeframe, setTimeframe] = useState("15m");
  const [startDate, setStartDate] = useState("2026-12-01");
  const [endDate, setEndDate] = useState("2026-12-17");
  const [capital, setCapital] = useState("500000");
  const [busy, setBusy] = useState(false);
  const [result, setResult] = useState<BacktestResponse | null>(null);
  const [usingDemo, setUsingDemo] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [sort, setSort] = useState<{ key: SortKey; dir: "asc" | "desc" }>({ key: "trade_no", dir: "asc" });

  const run = async () => {
    setBusy(true);
    setError(null);
    try {
      const dsl = await quantApi.template(template);
      const res = await quantApi.runBacktest({
        user_id: userId,
        name: `${template} ${instrumentId} ${timeframe}`,
        strategy_dsl: dsl,
        instrument_id: instrumentId,
        timeframe,
        start_date: startDate,
        end_date: endDate,
        initial_capital: capital,
        idempotency_key: `${template}-${instrumentId}-${timeframe}-${startDate}-${endDate}-${capital}`,
      });
      setResult(res);
      setUsingDemo(false);
    } catch (err) {
      // Offline demo tearsheet so the dashboard is always inspectable.
      const demo = demoTearsheet();
      setResult({
        run_id: "demo-run",
        status: "COMPLETED (demo)",
        metrics: demo.metrics as unknown as BacktestResponse["metrics"],
        equity_curve: demo.equity as unknown as BacktestResponse["equity_curve"],
        trades: demo.trades as unknown as BacktestResponse["trades"],
      });
      setUsingDemo(true);
      setError(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };

  const sortedTrades = useMemo(() => {
    if (!result) return [];
    const list = [...result.trades];
    list.sort((a, b) => {
      const av = a[sort.key];
      const bv = b[sort.key];
      const cmp =
        typeof av === "number" && typeof bv === "number"
          ? av - bv
          : String(av).localeCompare(String(bv));
      return sort.dir === "asc" ? cmp : -cmp;
    });
    return list;
  }, [result, sort]);

  const toggleSort = (key: SortKey) =>
    setSort((s) => ({ key, dir: s.key === key && s.dir === "asc" ? "desc" : "asc" }));

  const m = result?.metrics;

  return (
    <div className="mx-auto max-w-7xl space-y-6 p-6">
      <div>
        <h1 className="text-xl font-semibold tracking-tight">Backtest &amp; Tearsheet</h1>
        <p className="text-sm text-muted-foreground">
          Run a strategy over historical candles in quant-py and inspect the full tearsheet.
        </p>
      </div>

      <Card>
        <CardHeader>
          <CardTitle>Run configuration</CardTitle>
          <CardDescription>Choose a template or author a custom DSL in the API.</CardDescription>
        </CardHeader>
        <CardContent className="grid gap-3 md:grid-cols-6">
          <div className="space-y-1.5 md:col-span-2">
            <Label htmlFor="template">Template</Label>
            <select
              id="template"
              value={template}
              onChange={(e) => setTemplate(e.target.value as (typeof TEMPLATES)[number])}
              className="h-9 w-full rounded-md border border-input bg-transparent px-2 text-sm focus:outline-none"
            >
              {TEMPLATES.map((t) => (
                <option key={t} value={t} className="bg-card">
                  {t}
                </option>
              ))}
            </select>
          </div>
          <div className="space-y-1.5">
            <Label htmlFor="instrument">Instrument</Label>
            <select
              id="instrument"
              value={instrumentId}
              onChange={(e) => setInstrumentId(Number(e.target.value))}
              className="h-9 w-full rounded-md border border-input bg-transparent px-2 text-sm focus:outline-none"
            >
              {instruments.map((i) => (
                <option key={i.id} value={i.id} className="bg-card">
                  {i.symbol}
                </option>
              ))}
              {!instruments.some((i) => i.id === instrumentId) && (
                <option value={instrumentId} className="bg-card">
                  #{instrumentId}
                </option>
              )}
            </select>
          </div>
          <div className="space-y-1.5">
            <Label htmlFor="tf">Timeframe</Label>
            <select
              id="tf"
              value={timeframe}
              onChange={(e) => setTimeframe(e.target.value)}
              className="h-9 w-full rounded-md border border-input bg-transparent px-2 text-sm focus:outline-none"
            >
              {["1m", "3m", "5m", "15m", "1h", "1d"].map((tf) => (
                <option key={tf} value={tf} className="bg-card">
                  {tf}
                </option>
              ))}
            </select>
          </div>
          <div className="space-y-1.5">
            <Label htmlFor="start">Start</Label>
            <Input id="start" type="date" value={startDate} onChange={(e) => setStartDate(e.target.value)} />
          </div>
          <div className="space-y-1.5">
            <Label htmlFor="end">End</Label>
            <Input id="end" type="date" value={endDate} onChange={(e) => setEndDate(e.target.value)} />
          </div>
          <div className="space-y-1.5 md:col-span-2">
            <Label htmlFor="capital">Initial capital (₹)</Label>
            <Input id="capital" value={capital} onChange={(e) => setCapital(e.target.value)} className="tabular-nums" />
          </div>
          <div className="flex items-end md:col-span-2">
            <Button onClick={() => void run()} disabled={busy} className="w-full gap-2" data-testid="run-backtest">
              <Play className="h-3.5 w-3.5" />
              {busy ? "Running…" : "Run backtest"}
            </Button>
          </div>
        </CardContent>
      </Card>

      {error && (
        <div className="rounded-md border border-paper/40 bg-paper/10 px-3 py-2 text-xs text-paper">
          {usingDemo
            ? `quant-py unreachable (${error}) — showing a deterministic demo tearsheet.`
            : error}
        </div>
      )}

      {m && result && (
        <>
          <div className="flex items-center gap-2">
            <h2 className="text-sm font-semibold uppercase tracking-wider text-muted-foreground">Tearsheet</h2>
            <Badge variant={usingDemo ? "paper" : "profit"}>{result.status}</Badge>
            <span className="text-[10px] text-muted-foreground">run {result.run_id.slice(0, 8)}</span>
          </div>

          <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-4 xl:grid-cols-5" data-testid="tearsheet-kpis">
            <Kpi label="Net P&L" value={formatINR(m.total_return)} tone={pnlClass(m.total_return)} sub={formatPct(m.total_return_pct)} />
            <Kpi label="Gross P&L" value={formatINR(Number(m.total_return) + Number(m.total_charges))} tone={pnlClass(Number(m.total_return) + Number(m.total_charges))} />
            <Kpi label="Total Charges" value={formatINR(m.total_charges)} tone="text-muted-foreground" />
            <Kpi label="Win Rate" value={formatPct(m.win_rate_pct)} sub={`${m.winning_trades}W / ${m.losing_trades}L`} />
            <Kpi label="Profit Factor" value={m.profit_factor ?? "∞"} />
            <Kpi label="Sharpe" value={m.sharpe ?? "—"} />
            <Kpi label="Sortino" value={m.sortino ?? "—"} />
            <Kpi label="Max Drawdown" value={formatINR(m.max_drawdown)} tone="text-loss" sub={formatPct(m.max_drawdown_pct)} />
            <Kpi label="Expectancy" value={formatINR(m.expectancy ?? null)} />
            <Kpi
              label="Max Consecutive"
              value={`${m.max_consecutive_wins ?? 0}W / ${m.max_consecutive_losses ?? 0}L`}
            />
          </div>

          <Card>
            <CardHeader>
              <CardTitle>Equity &amp; Drawdown</CardTitle>
            </CardHeader>
            <CardContent>
              <EquityChart points={result.equity_curve} />
            </CardContent>
          </Card>

          <Card>
            <CardHeader>
              <CardTitle>Trade-by-Trade Ledger</CardTitle>
              <CardDescription>{result.trades.length} trades · click headers to sort</CardDescription>
            </CardHeader>
            <CardContent className="p-0">
              <div className="max-h-[420px] overflow-auto scrollbar-thin">
                <Table data-testid="trade-ledger">
                  <TableHeader>
                    <TableRow>
                      <SortHead label="#" onClick={() => toggleSort("trade_no")} />
                      <TableHead>Direction</TableHead>
                      <TableHead className="text-right">Qty</TableHead>
                      <TableHead>Entry</TableHead>
                      <TableHead>Exit</TableHead>
                      <SortHead label="Gross P&L" align="right" onClick={() => toggleSort("gross_pnl")} />
                      <SortHead label="Charges" align="right" onClick={() => toggleSort("charges")} />
                      <SortHead label="Net P&L" align="right" onClick={() => toggleSort("net_pnl")} />
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {sortedTrades.map((t) => (
                      <TableRow key={t.trade_no}>
                        <TableCell>{t.trade_no}</TableCell>
                        <TableCell>
                          <Badge variant={t.direction === "LONG" ? "profit" : "loss"}>{t.direction}</Badge>
                        </TableCell>
                        <TableCell className="text-right">{t.quantity}</TableCell>
                        <TableCell className="text-muted-foreground">
                          {formatDateTime(t.entry_time)} @ {formatPrice(t.entry_price)}
                        </TableCell>
                        <TableCell className="text-muted-foreground">
                          {formatDateTime(t.exit_time)} @ {formatPrice(t.exit_price)}
                        </TableCell>
                        <TableCell className={`text-right ${pnlClass(t.gross_pnl)}`}>{formatINR(t.gross_pnl)}</TableCell>
                        <TableCell className="text-right text-muted-foreground">{formatINR(t.charges)}</TableCell>
                        <TableCell className={`text-right font-semibold ${pnlClass(t.net_pnl)}`}>{formatINR(t.net_pnl)}</TableCell>
                      </TableRow>
                    ))}
                  </TableBody>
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

function SortHead({ label, onClick, align }: { label: string; onClick: () => void; align?: "right" }) {
  return (
    <TableHead className={align === "right" ? "text-right" : undefined}>
      <button type="button" onClick={onClick} className="inline-flex items-center gap-1 hover:text-foreground">
        {label}
        <ArrowDownUp className="h-3 w-3" />
      </button>
    </TableHead>
  );
}
