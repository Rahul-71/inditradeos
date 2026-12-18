"use client";

import { useEffect, useMemo, useState } from "react";
import { ClipboardCopy, Code2, Radio, Webhook } from "lucide-react";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Switch } from "@/components/ui/switch";
import { Label } from "@/components/ui/label";
import { errorMessage, omsApi, quantApi } from "@/lib/api";
import { demoStrategies } from "@/lib/demo-data";
import type { PineParseResponse, Strategy } from "@/lib/types";
import { useTradingStore } from "@/stores/trading-store";

type AuthMode = "native" | "hmac";

const PINE_SAMPLE = `//@version=5
strategy("EMA Cross", overlay=true)
fast = ta.ema(close, 10)
slow = ta.ema(close, 20)
if ta.crossover(fast, slow)
    strategy.entry("Long", strategy.long)
if ta.crossunder(fast, slow)
    strategy.close("Long")`;

export default function StrategiesPage() {
  const userId = useTradingStore((s) => s.userId);
  const [strategies, setStrategies] = useState<Strategy[]>(demoStrategies);
  const [authMode, setAuthMode] = useState<AuthMode>("native");
  const [webhookToken] = useState(() => {
    if (typeof window === "undefined") return "local-dev-token";
    const bytes = new Uint8Array(24);
    window.crypto.getRandomValues(bytes);
    return Array.from(bytes, (b) => b.toString(16).padStart(2, "0")).join("");
  });
  const [pineScript, setPineScript] = useState(PINE_SAMPLE);
  const [pineResult, setPineResult] = useState<PineParseResponse | null>(null);
  const [pineError, setPineError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [copied, setCopied] = useState<string | null>(null);

  useEffect(() => {
    omsApi
      .strategies(userId)
      .then((res) => setStrategies(res.strategies))
      .catch(() => setStrategies(demoStrategies));
  }, [userId]);

  const endpoint = useMemo(() => {
    const origin = typeof window !== "undefined" ? window.location.origin : "https://terminal.inditradeos.local";
    return `${origin}/webhooks/tradingview/${webhookToken}`;
  }, [webhookToken]);

  const alertTemplate = useMemo(() => {
    const body =
      authMode === "native"
        ? {
            token: webhookToken,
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
  }, [authMode, webhookToken]);

  const copy = async (text: string, key: string) => {
    try {
      await navigator.clipboard.writeText(text);
      setCopied(key);
      setTimeout(() => setCopied(null), 1500);
    } catch {
      setCopied(null);
    }
  };

  const convertPine = async () => {
    setBusy(true);
    setPineError(null);
    try {
      setPineResult(await quantApi.parsePine(pineScript));
    } catch (err) {
      setPineResult(null);
      setPineError(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };

  const toggleStrategy = async (s: Strategy, next: boolean) => {
    const status: Strategy["status"] = next ? "ACTIVE" : "PAUSED";
    setStrategies((list) => list.map((x) => (x.id === s.id ? { ...x, status } : x)));
    try {
      await omsApi.setStrategyStatus(s.id, status);
    } catch {
      // keep optimistic state; demo mode has no backend
    }
  };

  return (
    <div className="mx-auto max-w-6xl space-y-6 p-6">
      <div>
        <h1 className="text-xl font-semibold tracking-tight">Strategies &amp; TradingView Webhooks</h1>
        <p className="text-sm text-muted-foreground">
          Generate webhook endpoints, convert Pine Script, and route signals to paper or live accounts.
        </p>
      </div>

      <div className="grid gap-6 lg:grid-cols-2">
        {/* Webhook generator */}
        <Card>
          <CardHeader>
            <CardTitle className="flex items-center gap-2">
              <Webhook className="h-4 w-4" /> Webhook Generator
            </CardTitle>
            <CardDescription>Per-strategy high-entropy token endpoint.</CardDescription>
          </CardHeader>
          <CardContent className="space-y-4">
            <div className="space-y-1.5">
              <Label>Endpoint URL</Label>
              <div className="flex items-center gap-2">
                <code className="flex-1 truncate rounded-md border border-border bg-secondary/60 px-2 py-1.5 font-mono text-[11px]" data-testid="webhook-url">
                  {endpoint}
                </code>
                <Button size="icon" variant="outline" onClick={() => void copy(endpoint, "url")} aria-label="Copy endpoint URL">
                  <ClipboardCopy className="h-3.5 w-3.5" />
                </Button>
              </div>
              {copied === "url" && <span className="text-[10px] text-profit">Copied</span>}
            </div>

            <div className="space-y-1.5">
              <Label>Authentication mode</Label>
              <div className="grid grid-cols-2 gap-2">
                <Button
                  type="button"
                  variant={authMode === "native" ? "default" : "outline"}
                  size="sm"
                  onClick={() => setAuthMode("native")}
                  data-testid="auth-native"
                >
                  Native TradingView
                </Button>
                <Button
                  type="button"
                  variant={authMode === "hmac" ? "default" : "outline"}
                  size="sm"
                  onClick={() => setAuthMode("hmac")}
                  data-testid="auth-hmac"
                >
                  HMAC-SHA256
                </Button>
              </div>
              <p className="text-[11px] text-muted-foreground">
                {authMode === "native"
                  ? "Token in payload + static egress IP allowlist + Redis idempotency lock."
                  : "Signature headers: X-Webhook-Timestamp and X-Webhook-Signature = HMAC(timestamp + \".\" + body)."}
              </p>
            </div>

            <div className="space-y-1.5">
              <Label>Pine alert message template</Label>
              <pre className="max-h-56 overflow-auto rounded-md border border-border bg-secondary/40 p-2 font-mono text-[10px] scrollbar-thin" data-testid="alert-template">
{alertTemplate}
              </pre>
              <div className="flex items-center justify-between">
                <span className="text-[10px] text-muted-foreground">
                  Use in <code>alert_message</code>: {"{{strategy.order.alert_message}}"}
                </span>
                <Button size="sm" variant="outline" onClick={() => void copy(alertTemplate, "template")}>
                  {copied === "template" ? "Copied" : "Copy JSON"}
                </Button>
              </div>
            </div>
          </CardContent>
        </Card>

        {/* Pine converter */}
        <Card>
          <CardHeader>
            <CardTitle className="flex items-center gap-2">
              <Code2 className="h-4 w-4" /> Pine → DSL Converter
            </CardTitle>
            <CardDescription>Maps common Pine patterns into the strategy DSL.</CardDescription>
          </CardHeader>
          <CardContent className="space-y-3">
            <textarea
              value={pineScript}
              onChange={(e) => setPineScript(e.target.value)}
              rows={8}
              spellCheck={false}
              className="w-full rounded-md border border-input bg-transparent p-2 font-mono text-[11px] focus:outline-none focus:ring-1 focus:ring-ring scrollbar-thin"
              data-testid="pine-input"
            />
            <Button onClick={() => void convertPine()} disabled={busy} size="sm">
              {busy ? "Parsing…" : "Parse Pine Script"}
            </Button>
            {pineError && (
              <p className="text-xs text-loss" role="alert">
                {pineError}
              </p>
            )}
            {pineResult && (
              <div className="space-y-2" data-testid="pine-result">
                {pineResult.unsupported.length > 0 && (
                  <div className="rounded-md border border-paper/40 bg-paper/10 p-2 text-[11px] text-paper">
                    <div className="font-semibold">Unsupported Pine features</div>
                    <ul className="list-disc pl-4">
                      {pineResult.unsupported.map((u) => (
                        <li key={u}>{u}</li>
                      ))}
                    </ul>
                  </div>
                )}
                {pineResult.warnings.length > 0 && (
                  <div className="rounded-md border border-border bg-secondary/40 p-2 text-[11px] text-muted-foreground">
                    <div className="font-semibold">Warnings</div>
                    <ul className="list-disc pl-4">
                      {pineResult.warnings.map((u) => (
                        <li key={u}>{u}</li>
                      ))}
                    </ul>
                  </div>
                )}
                <pre className="max-h-56 overflow-auto rounded-md border border-border bg-secondary/40 p-2 font-mono text-[10px] scrollbar-thin">
                  {JSON.stringify(pineResult.strategy_dsl, null, 2)}
                </pre>
              </div>
            )}
          </CardContent>
        </Card>
      </div>

      {/* Strategy list */}
      <Card>
        <CardHeader>
          <CardTitle className="flex items-center gap-2">
            <Radio className="h-4 w-4" /> Active Strategies
          </CardTitle>
          <CardDescription>Enable or pause strategies and route them to paper or live.</CardDescription>
        </CardHeader>
        <CardContent className="space-y-2">
          {strategies.map((s) => (
            <div
              key={s.id}
              className="flex items-center justify-between rounded-md border border-border px-3 py-2"
              data-testid={`strategy-${s.name}`}
            >
              <div className="flex items-center gap-3">
                <Switch
                  checked={s.status === "ACTIVE"}
                  onCheckedChange={(v) => void toggleStrategy(s, v)}
                  aria-label={`Toggle ${s.name}`}
                />
                <div>
                  <div className="text-sm font-medium">{s.name}</div>
                  <div className="text-[10px] text-muted-foreground">
                    {s.engine} · {s.account_id.slice(0, 8)}… {s.paused_reason && `· ${s.paused_reason}`}
                  </div>
                </div>
              </div>
              <div className="flex items-center gap-2">
                <Badge variant={s.status === "ACTIVE" ? "profit" : s.status === "PAUSED" ? "paper" : "muted"}>
                  {s.status}
                </Badge>
              </div>
            </div>
          ))}
          {strategies.length === 0 && (
            <p className="py-4 text-center text-xs text-muted-foreground">No strategies yet.</p>
          )}
        </CardContent>
      </Card>
    </div>
  );
}
