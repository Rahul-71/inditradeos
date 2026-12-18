"use client";

import dynamic from "next/dynamic";
import { useCallback, useEffect, useMemo, useState } from "react";
import { ClipboardCopy, Code2, Plus, Save, Trash2, Webhook } from "lucide-react";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { TextInput } from "@/components/ui/text-input";
import { api, errorMessage } from "@/lib/api";
import { formatDateTime } from "@/lib/format";
import type { Candle, Instrument, PlotSeries, Strategy, ValidateResponse } from "@/lib/types";
import { useUser } from "@/lib/use-user";

const PriceChart = dynamic(() => import("@/components/charts/price-chart").then((m) => m.PriceChart), {
  ssr: false,
  loading: () => <div className="h-[340px] w-full animate-pulse rounded bg-secondary/40" />,
});

const TIMEFRAMES = ["1m", "5m", "15m", "1H", "1D"] as const;

const SAMPLE_PINE = `//@version=6
strategy("EMA Cross", overlay=true, initial_capital=100000, default_qty_type=strategy.fixed, default_qty_value=10, commission_type=strategy.commission.cash_per_order, commission_value=20)
fast = ta.ema(close, 9)
slow = ta.ema(close, 21)
plot(fast, "Fast EMA", color=color.blue)
plot(slow, "Slow EMA", color=color.orange)
if ta.crossover(fast, slow)
    strategy.entry("Long", strategy.long)
if ta.crossunder(fast, slow)
    strategy.close("Long")`;

export default function StrategiesPage() {
  const { user, loading: userLoading } = useUser();
  const [strategies, setStrategies] = useState<Strategy[]>([]);
  const [activeId, setActiveId] = useState<string | null>(null);
  const [name, setName] = useState("My strategy");
  const [source, setSource] = useState(SAMPLE_PINE);
  const [instruments, setInstruments] = useState<Instrument[]>([]);
  const [instrumentId, setInstrumentId] = useState<number>(0);
  const [timeframe, setTimeframe] = useState<(typeof TIMEFRAMES)[number]>("1D");
  const [candles, setCandles] = useState<Candle[]>([]);
  const [validation, setValidation] = useState<ValidateResponse | null>(null);
  const [plotToggles, setPlotToggles] = useState<Record<string, boolean>>({});
  const [busy, setBusy] = useState(false);
  const [message, setMessage] = useState<string | null>(null);
  const [webhook, setWebhook] = useState<{ url: string; mode: string; token: string } | null>(null);
  const [webhookMode, setWebhookMode] = useState<"native" | "hmac">("native");

  const load = useCallback(async () => {
    try {
      const res = await api.strategies();
      setStrategies(res.strategies);
      setMessage(null);
    } catch (err) {
      setMessage(errorMessage(err));
    }
  }, []);

  useEffect(() => {
    if (!user) return;
    void load();
    api
      .instruments("")
      .then((res) => {
        setInstruments(res.instruments);
        if (res.instruments.length > 0) setInstrumentId((cur) => cur || res.instruments[0].id);
      })
      .catch(() => undefined);
  }, [user, load]);

  useEffect(() => {
    if (!instrumentId) return;
    api
      .candles(instrumentId, timeframe, timeframe === "1D" ? 180 : 30)
      .then((res) => setCandles(res.candles))
      .catch(() => setCandles([]));
  }, [instrumentId, timeframe]);

  const selectStrategy = (s: Strategy) => {
    setActiveId(s.id);
    setName(s.name);
    setSource(s.pine_source);
    setValidation(null);
    setPlotToggles({});
    setWebhook(null);
  };

  const newStrategy = () => {
    setActiveId(null);
    setName("My strategy");
    setSource(SAMPLE_PINE);
    setValidation(null);
    setPlotToggles({});
    setWebhook(null);
  };

  const save = async () => {
    setBusy(true);
    setMessage(null);
    try {
      if (activeId) {
        await api.updateStrategy(activeId, { name, pine_source: source });
        setMessage("Strategy saved.");
      } else {
        const res = await api.createStrategy(name, source);
        setActiveId(res.strategy.id);
        setMessage("Strategy created.");
      }
      await load();
    } catch (err) {
      setMessage(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };

  const remove = async () => {
    if (!activeId) return;
    setBusy(true);
    try {
      await api.deleteStrategy(activeId);
      newStrategy();
      await load();
      setMessage("Strategy deleted.");
    } catch (err) {
      setMessage(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };

  const validate = async () => {
    if (!instrumentId) return;
    setBusy(true);
    setMessage(null);
    try {
      const res = await api.validatePine(source, instrumentId, timeframe);
      setValidation(res);
      const toggles: Record<string, boolean> = {};
      for (const plot of res.plots ?? []) toggles[plot.title] = true;
      setPlotToggles(toggles);
    } catch (err) {
      setValidation({ ok: false, error: errorMessage(err) });
    } finally {
      setBusy(false);
    }
  };

  const generateWebhook = async (mode: "native" | "hmac") => {
    if (!activeId) {
      setMessage("Save the strategy before generating a webhook.");
      return;
    }
    try {
      const res = await api.createWebhookEndpoint(activeId, mode);
      setWebhook({ url: `${window.location.origin}${res.url_path}`, mode, token: res.token });
      setWebhookMode(mode);
    } catch (err) {
      setMessage(errorMessage(err));
    }
  };

  const selectedPlots: PlotSeries[] = useMemo(
    () => (validation?.plots ?? []).filter((p) => plotToggles[p.title] !== false),
    [validation, plotToggles],
  );

  const alertTemplate = useMemo(() => {
    const body: Record<string, string> =
      webhookMode === "native"
        ? {
            token: webhook?.token ?? "<TOKEN>",
            symbol: "{{ticker}}",
            action: "{{strategy.order.action}}",
            quantity: "{{strategy.order.contracts}}",
            order_type: "MARKET",
            product_type: "MIS",
            price: "{{close}}",
            idempotency_key: "{{strategy.order.id}}-{{time}}",
          }
        : {
            symbol: "{{ticker}}",
            action: "{{strategy.order.action}}",
            quantity: "{{strategy.order.contracts}}",
            order_type: "MARKET",
            product_type: "MIS",
            price: "{{close}}",
            idempotency_key: "{{strategy.order.id}}-{{time}}",
          };
    return JSON.stringify(body, null, 2);
  }, [webhookMode, webhook]);

  if (!userLoading && !user) {
    return (
      <div className="mx-auto max-w-md p-10 text-center">
        <p className="text-sm text-muted-foreground">Sign in to create and run strategies.</p>
        <a href="/login" className="mt-3 inline-block text-sm text-profit underline">
          Go to sign in
        </a>
      </div>
    );
  }

  return (
    <div className="grid gap-4 p-4 xl:grid-cols-[260px_minmax(0,1fr)]">
      {/* Strategy list */}
      <aside className="space-y-2">
        <Button variant="primary" label="New strategy" onClick={newStrategy} className="w-full" width="100%">
          <Plus className="h-3.5 w-3.5" /> New strategy
        </Button>
        <Card className="divide-y divide-border">
          {strategies.map((s) => (
            <button
              key={s.id}
              type="button"
              onClick={() => selectStrategy(s)}
              className={`block w-full px-3 py-2 text-left text-xs transition-colors hover:bg-secondary/60 ${
                activeId === s.id ? "bg-secondary" : ""
              }`}
            >
              <span className="block truncate font-medium">{s.name}</span>
              <span className="block text-[10px] text-muted-foreground">{formatDateTime(s.updated_at)}</span>
            </button>
          ))}
          {strategies.length === 0 && (
            <p className="px-3 py-6 text-center text-xs text-muted-foreground">No saved strategies</p>
          )}
        </Card>
      </aside>

      {/* Editor + preview */}
      <div className="min-w-0 space-y-4">
        <Card>
          <CardHeader className="flex-row items-center justify-between space-y-0">
            <div>
              <CardTitle className="flex items-center gap-2">
                <Code2 className="h-4 w-4" /> Pine Script editor
              </CardTitle>
              <CardDescription>Run real Pine v5/v6 via the PineTS runtime.</CardDescription>
            </div>
            <div className="flex items-center gap-2">
              {activeId && (
                <Button variant="ghost" label="Delete" onClick={() => void remove()} isDisabled={busy}>
                  <Trash2 className="h-3.5 w-3.5" />
                </Button>
              )}
              <Button variant="secondary" label="Save" onClick={() => void save()} isDisabled={busy}>
                <Save className="h-3.5 w-3.5" /> Save
              </Button>
            </div>
          </CardHeader>
          <CardContent className="space-y-3">
            <TextInput label="Strategy name" hideLabel={false} value={name} onChange={setName} />
            <textarea
              value={source}
              onChange={(e) => setSource(e.target.value)}
              rows={16}
              spellCheck={false}
              className="w-full rounded-md border border-input bg-background p-3 font-mono text-[11px] leading-relaxed focus:outline-none focus:ring-1 focus:ring-ring scrollbar-thin"
              data-testid="pine-editor"
            />
            <div className="flex flex-wrap items-end gap-2">
              <label className="text-xs text-muted-foreground">
                Instrument
                <select
                  value={instrumentId}
                  onChange={(e) => setInstrumentId(Number(e.target.value))}
                  className="ml-2 h-8 rounded-md border border-input bg-transparent px-2 text-xs"
                >
                  {instruments.map((i) => (
                    <option key={i.id} value={i.id} className="bg-card">
                      {i.exchange}:{i.symbol}
                    </option>
                  ))}
                </select>
              </label>
              <label className="text-xs text-muted-foreground">
                Timeframe
                <select
                  value={timeframe}
                  onChange={(e) => setTimeframe(e.target.value as (typeof TIMEFRAMES)[number])}
                  className="ml-2 h-8 rounded-md border border-input bg-transparent px-2 text-xs"
                >
                  {TIMEFRAMES.map((tf) => (
                    <option key={tf} value={tf} className="bg-card">
                      {tf}
                    </option>
                  ))}
                </select>
              </label>
              <Button variant="primary" label="Validate & preview" onClick={() => void validate()} isDisabled={busy || !instrumentId}>
                Validate &amp; preview
              </Button>
              {message && <span className="text-[11px] text-muted-foreground">{message}</span>}
            </div>
          </CardContent>
        </Card>

        {validation && (
          <div className="grid gap-4 lg:grid-cols-[minmax(0,1fr)_300px]">
            <Card>
              <CardHeader className="flex-row items-center justify-between space-y-0">
                <CardTitle>Chart preview</CardTitle>
                <div className="flex items-center gap-2">
                  {validation.ok ? (
                    <Badge variant={validation.isStrategy ? "success" : "info"}>
                      {validation.isStrategy ? "STRATEGY" : "INDICATOR"}
                    </Badge>
                  ) : (
                    <Badge variant="error">ERROR</Badge>
                  )}
                  {validation.dataSource && <Badge variant="neutral">{validation.dataSource.toUpperCase()}</Badge>}
                </div>
              </CardHeader>
              <CardContent>
                {validation.ok ? (
                  <PriceChart candles={candles} plots={selectedPlots} height={340} />
                ) : (
                  <p className="py-8 text-center text-xs text-loss">{validation.error}</p>
                )}
              </CardContent>
            </Card>

            <div className="space-y-3">
              <Card>
                <CardHeader>
                  <CardTitle>Indicators on chart</CardTitle>
                  <CardDescription>Plot outputs from your Pine script</CardDescription>
                </CardHeader>
                <CardContent className="space-y-1.5">
                  {(validation.plots ?? []).map((plot) => (
                    <label key={plot.title} className="flex items-center gap-2 text-xs">
                      <input
                        type="checkbox"
                        checked={plotToggles[plot.title] !== false}
                        onChange={(e) =>
                          setPlotToggles((t) => ({ ...t, [plot.title]: e.target.checked }))
                        }
                      />
                      <span
                        className="inline-block h-2 w-2 rounded-full"
                        style={{ background: plot.color ?? "#38bdf8" }}
                      />
                      <span className="truncate font-mono">{plot.title}</span>
                    </label>
                  ))}
                  {(validation.plots ?? []).length === 0 && (
                    <p className="text-xs text-muted-foreground">No plot() outputs found.</p>
                  )}
                </CardContent>
              </Card>

              {validation.warnings && validation.warnings.length > 0 && (
                <Card>
                  <CardHeader>
                    <CardTitle>Warnings</CardTitle>
                  </CardHeader>
                  <CardContent>
                    <ul className="list-disc space-y-1 pl-4 text-[11px] text-paper">
                      {validation.warnings.map((w) => (
                        <li key={w}>{w}</li>
                      ))}
                    </ul>
                  </CardContent>
                </Card>
              )}

              {validation.isStrategy && (
                <Card>
                  <CardHeader>
                    <CardTitle>Strategy preview</CardTitle>
                  </CardHeader>
                  <CardContent className="space-y-1 text-xs">
                    <div className="flex justify-between">
                      <span className="text-muted-foreground">Trades</span>
                      <span className="tabular-nums">{validation.tradeCount ?? 0}</span>
                    </div>
                    <div className="flex justify-between">
                      <span className="text-muted-foreground">Pine net profit</span>
                      <span className="tabular-nums">{validation.pineMetrics?.netProfit?.toFixed(2) ?? "—"}</span>
                    </div>
                    <div className="flex justify-between">
                      <span className="text-muted-foreground">Pine max DD</span>
                      <span className="tabular-nums">{validation.pineMetrics?.maxDrawdown?.toFixed(2) ?? "—"}</span>
                    </div>
                  </CardContent>
                </Card>
              )}
            </div>
          </div>
        )}

        {/* Webhook generator */}
        <Card>
          <CardHeader>
            <CardTitle className="flex items-center gap-2">
              <Webhook className="h-4 w-4" /> TradingView webhook
            </CardTitle>
            <CardDescription>
              Forward-test full Pine fidelity: run the script on TradingView and send order alerts here.
            </CardDescription>
          </CardHeader>
          <CardContent className="space-y-3">
            <div className="flex flex-wrap items-center gap-2">
              <Button variant="secondary" label="Native mode" onClick={() => void generateWebhook("native")}>
                Native (token in payload)
              </Button>
              <Button variant="secondary" label="HMAC mode" onClick={() => void generateWebhook("hmac")}>
                HMAC-SHA256
              </Button>
              {webhook && (
                <Badge variant={webhook.mode === "native" ? "info" : "success"}>{webhook.mode.toUpperCase()}</Badge>
              )}
            </div>
            {webhook && (
              <div className="space-y-2">
                <div className="flex items-center gap-2">
                  <code className="min-w-0 flex-1 truncate rounded-md border border-border bg-secondary/60 px-2 py-1.5 font-mono text-[11px]">
                    {webhook.url}
                  </code>
                  <Button
                    variant="ghost"
                    label="Copy URL"
                    onClick={() => void navigator.clipboard.writeText(webhook.url).catch(() => undefined)}
                  >
                    <ClipboardCopy className="h-3.5 w-3.5" />
                  </Button>
                </div>
                <p className="text-[10px] text-paper">
                  The token is shown only once. Store it now; it cannot be retrieved again.
                </p>
              </div>
            )}
            <div>
              <div className="mb-1 flex items-center justify-between">
                <span className="text-[11px] text-muted-foreground">Pine alert message template</span>
                <Button
                  variant="ghost"
                  label="Copy JSON"
                  onClick={() => void navigator.clipboard.writeText(alertTemplate).catch(() => undefined)}
                >
                  <ClipboardCopy className="h-3.5 w-3.5" />
                </Button>
              </div>
              <pre className="max-h-52 overflow-auto rounded-md border border-border bg-secondary/40 p-2 font-mono text-[10px] scrollbar-thin">
                {alertTemplate}
              </pre>
              <p className="mt-1 text-[10px] text-muted-foreground">
                Use <code>{"{{strategy.order.alert_message}}"}</code> in your TradingView alert, or paste this
                JSON as the alert message.
              </p>
            </div>
          </CardContent>
        </Card>
      </div>
    </div>
  );
}
