"use client";

import { useEffect, useState } from "react";

import { Badge } from "@/components/ui/badge";
import { formatINR, pnlClass } from "@/lib/format";
import { useTradingStore } from "@/stores/trading-store";

export function MtmHeader() {
  const positions = useTradingStore((s) => s.positions);
  const accounts = useTradingStore((s) => s.accounts);
  const selectedAccountId = useTradingStore((s) => s.selectedAccountId);
  const mode = useTradingStore((s) => s.mode);
  const dataState = useTradingStore((s) => s.dataState);
  const [mounted, setMounted] = useState(false);

  useEffect(() => setMounted(true), []);

  const account = accounts.find((a) => a.id === selectedAccountId);
  const unrealized = positions.reduce((sum, p) => sum + Number(p.unrealized_pnl), 0);
  const realized = positions.reduce((sum, p) => sum + Number(p.realized_pnl), 0);
  const mtm = unrealized + realized;

  return (
    <div
      className="flex flex-wrap items-center gap-x-6 gap-y-2 border-b border-border bg-card/60 px-4 py-2"
      data-testid="mtm-header"
    >
      <div className="flex flex-col">
        <span className="text-[10px] uppercase tracking-wider text-muted-foreground">MTM P&amp;L</span>
        <span className={`font-mono text-lg font-bold tabular-nums ${pnlClass(mtm)}`}>
          {mounted ? (mtm >= 0 ? "+" : "") + formatINR(mtm) : "—"}
        </span>
      </div>
      <Metric label="Unrealized" value={formatINR(unrealized)} tone={pnlClass(unrealized)} />
      <Metric label="Realized" value={formatINR(realized)} tone={pnlClass(realized)} />
      <Metric label="Open positions" value={String(positions.filter((p) => p.net_quantity !== 0).length)} />
      <Metric label="Available" value={formatINR(account?.cash_balance ?? 0)} />
      <Metric label="Blocked" value={formatINR(account?.blocked_margin ?? 0)} />
      <div className="ml-auto flex items-center gap-2">
        <Badge variant={dataState === "ready" ? "profit" : "muted"}>
          {dataState === "ready" ? "LIVE DATA" : dataState === "demo" ? "DEMO DATA" : dataState.toUpperCase()}
        </Badge>
        <Badge variant={mode === "PAPER" ? "paper" : "live"}>{mode}</Badge>
      </div>
    </div>
  );
}

function Metric({ label, value, tone }: { label: string; value: string; tone?: string }) {
  return (
    <div className="flex flex-col">
      <span className="text-[10px] uppercase tracking-wider text-muted-foreground">{label}</span>
      <span className={`font-mono text-xs tabular-nums ${tone ?? "text-foreground"}`}>{value}</span>
    </div>
  );
}
