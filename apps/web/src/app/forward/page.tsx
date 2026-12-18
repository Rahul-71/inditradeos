"use client";

import { useCallback, useEffect, useState } from "react";
import { PlayCircle, RefreshCw, Square } from "lucide-react";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { EmptyRow, TBody, TD, TH, THead, TR, Table } from "@/components/ui/table";
import { api, errorMessage } from "@/lib/api";
import { formatDateTime, formatINR, formatPrice, pnlClass } from "@/lib/format";
import type { ForwardDetail, ForwardSession, Instrument, Strategy } from "@/lib/types";
import { useUser } from "@/lib/use-user";

const TIMEFRAMES = ["1m", "5m", "15m", "1H", "1D"] as const;

export default function ForwardPage() {
  const { user, loading } = useUser();
  const [sessions, setSessions] = useState<ForwardSession[]>([]);
  const [strategies, setStrategies] = useState<Strategy[]>([]);
  const [instruments, setInstruments] = useState<Instrument[]>([]);
  const [strategyId, setStrategyId] = useState("");
  const [instrumentId, setInstrumentId] = useState(0);
  const [timeframe, setTimeframe] = useState<(typeof TIMEFRAMES)[number]>("5m");
  const [capital, setCapital] = useState("100000");
  const [selectedId, setSelectedId] = useState<string | null>(null);
  const [detail, setDetail] = useState<ForwardDetail | null>(null);
  const [message, setMessage] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  const loadSessions = useCallback(async () => {
    try {
      const res = await api.forwardSessions();
      setSessions(res.sessions);
    } catch (err) {
      setMessage(errorMessage(err));
    }
  }, []);

  useEffect(() => {
    if (!user) return;
    void loadSessions();
    api.strategies().then((res) => {
      setStrategies(res.strategies);
      if (res.strategies[0]) setStrategyId((cur) => cur || res.strategies[0].id);
    }).catch(() => undefined);
    api.instruments("").then((res) => {
      setInstruments(res.instruments);
      if (res.instruments[0]) setInstrumentId((cur) => cur || res.instruments[0].id);
    }).catch(() => undefined);
  }, [user, loadSessions]);

  const loadDetail = useCallback(async (id: string) => {
    try {
      const res = await api.forwardDetail(id);
      setDetail(res.session);
    } catch (err) {
      setMessage(errorMessage(err));
    }
  }, []);

  useEffect(() => {
    if (!selectedId) return;
    void loadDetail(selectedId);
    const timer = setInterval(() => void loadDetail(selectedId), 5000);
    return () => clearInterval(timer);
  }, [selectedId, loadDetail]);

  const start = async () => {
    setBusy(true);
    setMessage(null);
    try {
      const res = await api.startForward({ strategy_id: strategyId, instrument_id: instrumentId, timeframe, capital });
      setSelectedId(res.session_id);
      await loadSessions();
    } catch (err) {
      setMessage(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };

  const tick = async () => {
    if (!selectedId) return;
    setBusy(true);
    try {
      const res = await api.tickForward(selectedId);
      setDetail(res.session);
      setMessage(`Tick: processed ${res.tick.processed}, errors ${res.tick.errors}`);
      await loadSessions();
    } catch (err) {
      setMessage(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };

  const stop = async () => {
    if (!selectedId) return;
    setBusy(true);
    try {
      await api.stopForward(selectedId);
      await loadSessions();
      await loadDetail(selectedId);
    } catch (err) {
      setMessage(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };

  if (!loading && !user) {
    return (
      <div className="mx-auto max-w-md p-10 text-center">
        <p className="text-sm text-muted-foreground">Sign in to run paper trading sessions.</p>
        <a href="/login" className="mt-3 inline-block text-sm text-profit underline">Go to sign in</a>
      </div>
    );
  }

  return (
    <div className="mx-auto max-w-7xl space-y-4 p-4">
      <Card>
        <CardHeader>
          <CardTitle className="flex items-center gap-2">
            <PlayCircle className="h-4 w-4" /> Start a forward (paper) session
          </CardTitle>
          <CardDescription>
            The strategy is evaluated on fresh candles and mirrored into a Dummy ₹ wallet. MIS is squared off at 15:15 IST.
          </CardDescription>
        </CardHeader>
        <CardContent className="grid gap-3 md:grid-cols-5">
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
              {strategies.length === 0 && <option className="bg-card">No strategies</option>}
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
            Capital (₹)
            <input value={capital} onChange={(e) => setCapital(e.target.value)} className="h-9 w-full rounded-md border border-input bg-transparent px-2 text-xs text-foreground tabular-nums" />
          </label>
          <div className="md:col-span-5">
            <Button variant="primary" label="Start session" onClick={() => void start()} isDisabled={busy || !strategyId || !instrumentId}>
              Start session
            </Button>
            {message && <span className="ml-3 text-[11px] text-muted-foreground">{message}</span>}
          </div>
        </CardContent>
      </Card>

      <div className="grid gap-4 xl:grid-cols-[320px_minmax(0,1fr)]">
        <Card className="overflow-hidden">
          <CardHeader>
            <CardTitle>Sessions</CardTitle>
          </CardHeader>
          <div className="max-h-[520px] divide-y divide-border overflow-auto scrollbar-thin">
            {sessions.map((s) => (
              <button
                key={s.id}
                type="button"
                onClick={() => setSelectedId(s.id)}
                className={`block w-full px-3 py-2 text-left text-xs hover:bg-secondary/60 ${selectedId === s.id ? "bg-secondary" : ""}`}
              >
                <div className="flex items-center justify-between gap-2">
                  <span className="truncate font-medium">{s.strategy_name ?? s.strategy_id.slice(0, 8)}</span>
                  <Badge variant={s.status === "RUNNING" ? "success" : "neutral"}>{s.status}</Badge>
                </div>
                <div className="mt-0.5 flex items-center justify-between text-[10px] text-muted-foreground">
                  <span className="font-mono">{s.symbol} · {s.timeframe}</span>
                  <span className={`tabular-nums ${pnlClass(s.realized_pnl)}`}>{formatINR(s.realized_pnl)}</span>
                </div>
              </button>
            ))}
            {sessions.length === 0 && (
              <p className="px-3 py-6 text-center text-xs text-muted-foreground">No sessions yet</p>
            )}
          </div>
        </Card>

        {detail ? (
          <div className="space-y-4">
            <Card>
              <CardHeader className="flex-row items-center justify-between space-y-0">
                <div>
                  <CardTitle className="flex items-center gap-2">
                    {detail.strategy_name} <Badge variant={detail.status === "RUNNING" ? "success" : "neutral"}>{detail.status}</Badge>
                  </CardTitle>
                  <CardDescription>
                    {detail.symbol} · {detail.timeframe} · started {formatDateTime(detail.started_at)}
                  </CardDescription>
                </div>
                <div className="flex gap-2">
                  <Button variant="secondary" label="Tick now" onClick={() => void tick()} isDisabled={busy}>
                    <RefreshCw className="h-3.5 w-3.5" /> Tick now
                  </Button>
                  <Button variant="destructive" label="Stop session" onClick={() => void stop()} isDisabled={busy || detail.status !== "RUNNING"}>
                    <Square className="h-3.5 w-3.5" /> Stop
                  </Button>
                </div>
              </CardHeader>
              <CardContent className="grid grid-cols-2 gap-2 text-xs sm:grid-cols-4">
                <Stat label="Cash" value={formatINR(detail.cash)} />
                <Stat label="Realized P&L" value={formatINR(detail.realized_pnl)} tone={pnlClass(detail.realized_pnl)} />
                <Stat label="Charges" value={formatINR(detail.charges_paid)} />
                <Stat label="Last bar" value={detail.last_ts ? formatDateTime(detail.last_ts) : "—"} />
                {detail.last_error && (
                  <div className="col-span-full rounded-md border border-loss/40 bg-loss/10 p-2 text-[11px] text-loss">
                    {detail.last_error}
                  </div>
                )}
              </CardContent>
            </Card>

            <Card>
              <CardHeader>
                <CardTitle>Positions</CardTitle>
              </CardHeader>
              <CardContent className="p-0">
                <Table>
                  <THead>
                    <TR>
                      <TH>Symbol</TH>
                      <TH className="text-right">Net Qty</TH>
                      <TH className="text-right">Avg Price</TH>
                      <TH className="text-right">Realized</TH>
                    </TR>
                  </THead>
                  <TBody>
                    {detail.positions.map((p) => (
                      <TR key={p.instrument_id}>
                        <TD className="font-mono">{p.symbol}</TD>
                        <TD className={`text-right ${p.net_qty >= 0 ? "text-profit" : "text-loss"}`}>{p.net_qty}</TD>
                        <TD className="text-right">{formatPrice(p.avg_price)}</TD>
                        <TD className={`text-right ${pnlClass(p.realized_pnl)}`}>{formatINR(p.realized_pnl)}</TD>
                      </TR>
                    ))}
                    {detail.positions.length === 0 && <EmptyRow colSpan={4} text="No positions" />}
                  </TBody>
                </Table>
              </CardContent>
            </Card>

            <Card>
              <CardHeader>
                <CardTitle>Paper orders</CardTitle>
              </CardHeader>
              <CardContent className="p-0">
                <div className="max-h-64 overflow-auto scrollbar-thin">
                  <Table>
                    <THead>
                      <TR>
                        <TH>Time</TH>
                        <TH>Side</TH>
                        <TH className="text-right">Qty</TH>
                        <TH className="text-right">Price</TH>
                        <TH>Reason</TH>
                        <TH>Status</TH>
                      </TR>
                    </THead>
                    <TBody>
                      {detail.orders.map((o) => (
                        <TR key={o.id}>
                          <TD className="text-muted-foreground">{formatDateTime(o.created_at)}</TD>
                          <TD className={o.side === "BUY" ? "text-profit" : "text-loss"}>{o.side}</TD>
                          <TD className="text-right">{o.quantity}</TD>
                          <TD className="text-right">{formatPrice(o.price)}</TD>
                          <TD className="text-muted-foreground">{o.reason}</TD>
                          <TD><Badge variant={o.status === "FILLED" ? "success" : "neutral"}>{o.status}</Badge></TD>
                        </TR>
                      ))}
                      {detail.orders.length === 0 && <EmptyRow colSpan={6} text="No orders yet" />}
                    </TBody>
                  </Table>
                </div>
              </CardContent>
            </Card>

            <Card>
              <CardHeader>
                <CardTitle>Dummy ₹ ledger</CardTitle>
              </CardHeader>
              <CardContent className="p-0">
                <div className="max-h-56 overflow-auto scrollbar-thin">
                  <Table>
                    <THead>
                      <TR>
                        <TH>Time</TH>
                        <TH>Type</TH>
                        <TH className="text-right">Amount</TH>
                        <TH className="text-right">Balance</TH>
                        <TH>Description</TH>
                      </TR>
                    </THead>
                    <TBody>
                      {detail.ledger.map((e) => (
                        <TR key={e.id}>
                          <TD className="text-muted-foreground">{formatDateTime(e.created_at)}</TD>
                          <TD><Badge variant="neutral">{e.entry_type}</Badge></TD>
                          <TD className={`text-right ${pnlClass(e.amount)}`}>{formatINR(e.amount)}</TD>
                          <TD className="text-right">{formatINR(e.balance_after)}</TD>
                          <TD className="text-muted-foreground">{e.description}</TD>
                        </TR>
                      ))}
                    </TBody>
                  </Table>
                </div>
              </CardContent>
            </Card>
          </div>
        ) : (
          <Card className="flex items-center justify-center p-10 text-sm text-muted-foreground">
            Select a session to see its paper account.
          </Card>
        )}
      </div>
    </div>
  );
}

function Stat({ label, value, tone }: { label: string; value: string; tone?: string }) {
  return (
    <div>
      <div className="text-[10px] uppercase tracking-wider text-muted-foreground">{label}</div>
      <div className={`font-mono text-sm tabular-nums ${tone ?? ""}`}>{value}</div>
    </div>
  );
}
