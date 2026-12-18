"use client";

import { cn } from "@/lib/utils";
import type { TradingMode } from "@/lib/types";

export function ModeBadge({
  mode,
  onChange,
  size = "default",
}: {
  mode: TradingMode;
  onChange: (mode: TradingMode) => void;
  size?: "default" | "sm";
}) {
  return (
    <div
      role="group"
      aria-label="Trading mode"
      className={cn(
        "inline-flex items-center rounded-md border border-border bg-secondary p-0.5",
        size === "sm" && "text-[10px]",
      )}
      data-testid="mode-switcher"
    >
      <button
        type="button"
        onClick={() => onChange("PAPER")}
        aria-pressed={mode === "PAPER"}
        className={cn(
          "rounded px-2 py-1 font-mono text-xs font-semibold tracking-wide transition-colors",
          mode === "PAPER"
            ? "bg-paper text-black shadow"
            : "text-muted-foreground hover:text-foreground",
        )}
      >
        PAPER (Dummy ₹)
      </button>
      <button
        type="button"
        onClick={() => onChange("LIVE")}
        aria-pressed={mode === "LIVE"}
        className={cn(
          "rounded border px-2 py-1 font-mono text-xs font-semibold tracking-wide transition-colors",
          mode === "LIVE"
            ? "border-live/70 bg-live/20 text-live shadow"
            : "border-transparent text-muted-foreground hover:text-foreground",
        )}
      >
        LIVE
      </button>
    </div>
  );
}

export function ModeBanner({ mode }: { mode: TradingMode }) {
  if (mode === "PAPER") {
    return (
      <div className="flex items-center gap-2 rounded-md border border-paper/40 bg-paper/10 px-3 py-1.5 text-xs text-paper">
        <span className="h-2 w-2 rounded-full bg-paper" />
        <span className="font-mono font-semibold">PAPER MODE</span>
        <span className="text-paper/80">Orders execute against the Dummy ₹ wallet. No real capital at risk.</span>
      </div>
    );
  }
  return (
    <div className="flex items-center gap-2 rounded-md border border-live/60 bg-live/10 px-3 py-1.5 text-xs text-live animate-pulse-ring">
      <span className="h-2 w-2 rounded-full bg-live" />
      <span className="font-mono font-semibold">LIVE MODE</span>
      <span className="text-live/80">Real money. Orders are routed to the broker. Proceed with caution.</span>
    </div>
  );
}
