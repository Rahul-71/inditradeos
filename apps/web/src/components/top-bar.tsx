"use client";

import Link from "next/link";
import { usePathname } from "next/navigation";
import { Activity, CandlestickChart, FlaskConical, PlugZap, ShieldAlert } from "lucide-react";

import { cn } from "@/lib/utils";
import { useTradingStore } from "@/stores/trading-store";
import { KillSwitchButton } from "@/components/kill-switch-button";
import { ModeBadge } from "@/components/mode-badge";

const NAV = [
  { href: "/terminal", label: "Terminal", icon: CandlestickChart },
  { href: "/brokers", label: "Brokers", icon: PlugZap },
  { href: "/strategies", label: "Strategies", icon: Activity },
  { href: "/backtests", label: "Backtests", icon: FlaskConical },
  { href: "/risk", label: "Risk", icon: ShieldAlert },
];

export function TopBar() {
  const pathname = usePathname();
  const mode = useTradingStore((s) => s.mode);
  const setMode = useTradingStore((s) => s.setMode);
  const accounts = useTradingStore((s) => s.accounts);
  const selectedAccountId = useTradingStore((s) => s.selectedAccountId);
  const setSelectedAccount = useTradingStore((s) => s.setSelectedAccount);

  return (
    <header className="sticky top-0 z-40 flex h-14 items-center gap-4 border-b border-border bg-background/95 px-4 backdrop-blur">
      <Link href="/terminal" className="flex items-center gap-2">
        <span className="flex h-7 w-7 items-center justify-center rounded bg-profit/15 font-mono text-sm font-black text-profit">
          इ
        </span>
        <span className="hidden font-semibold tracking-tight sm:block">
          IndiTrade<span className="text-profit">OS</span>
        </span>
      </Link>

      <nav className="flex items-center gap-1" aria-label="Primary">
        {NAV.map(({ href, label, icon: Icon }) => {
          const active = pathname === href || pathname.startsWith(href + "/");
          return (
            <Link
              key={href}
              href={href}
              className={cn(
                "flex items-center gap-1.5 rounded-md px-2.5 py-1.5 text-xs font-medium transition-colors",
                active
                  ? "bg-secondary text-foreground"
                  : "text-muted-foreground hover:bg-secondary/60 hover:text-foreground",
              )}
            >
              <Icon className="h-3.5 w-3.5" />
              <span className="hidden md:inline">{label}</span>
            </Link>
          );
        })}
      </nav>

      <div className="ml-auto flex items-center gap-3">
        <select
          aria-label="Trading account"
          value={selectedAccountId ?? ""}
          onChange={(e) => setSelectedAccount(e.target.value)}
          className="hidden h-8 max-w-[180px] rounded-md border border-input bg-transparent px-2 text-xs text-muted-foreground focus:outline-none lg:block"
        >
          {accounts.map((a) => (
            <option key={a.id} value={a.id} className="bg-card">
              {a.name} · {a.mode}
            </option>
          ))}
        </select>
        <ModeBadge mode={mode} onChange={setMode} />
        <KillSwitchButton />
      </div>
    </header>
  );
}
