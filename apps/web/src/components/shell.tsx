"use client";

import Link from "next/link";
import { usePathname, useRouter } from "next/navigation";
import {
  CandlestickChart,
  Code2,
  FlaskConical,
  LogOut,
  PlayCircle,
  ShieldAlert,
  Wallet,
} from "lucide-react";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { api } from "@/lib/api";
import { cn } from "@/lib/utils";
import { useUser } from "@/lib/use-user";

const NAV = [
  { href: "/market", label: "Market", icon: CandlestickChart },
  { href: "/strategies", label: "Strategies", icon: Code2 },
  { href: "/backtest", label: "Backtest", icon: FlaskConical },
  { href: "/forward", label: "Forward (Paper)", icon: PlayCircle },
];

export function Shell({ children }: { children: React.ReactNode }) {
  const pathname = usePathname();
  const router = useRouter();
  const { user, loading } = useUser();
  const isLogin = pathname === "/login";

  const logout = async () => {
    await api.logout().catch(() => undefined);
    router.push("/login");
    router.refresh();
  };

  if (isLogin) {
    return <>{children}</>;
  }

  return (
    <div className="flex min-h-screen">
      <aside className="sticky top-0 flex h-screen w-14 shrink-0 flex-col border-r border-border bg-card/50 md:w-52">
        <Link href="/market" className="flex h-14 items-center gap-2 px-3">
          <span className="flex h-8 w-8 items-center justify-center rounded bg-profit/15 font-mono text-sm font-black text-profit">
            इ
          </span>
          <span className="hidden text-sm font-semibold tracking-tight md:block">
            IndiTrade<span className="text-profit">OS</span>
          </span>
        </Link>
        <nav className="flex flex-1 flex-col gap-1 px-2 py-2" aria-label="Primary">
          {NAV.map(({ href, label, icon: Icon }) => {
            const active = pathname === href || pathname.startsWith(href + "/");
            return (
              <Link
                key={href}
                href={href}
                className={cn(
                  "flex items-center gap-2.5 rounded-md px-2.5 py-2 text-xs font-medium transition-colors",
                  active
                    ? "bg-secondary text-foreground"
                    : "text-muted-foreground hover:bg-secondary/60 hover:text-foreground",
                )}
              >
                <Icon className="h-4 w-4 shrink-0" />
                <span className="hidden md:inline">{label}</span>
              </Link>
            );
          })}
        </nav>
        <div className="border-t border-border p-2">
          {user ? (
            <div className="flex flex-col gap-2">
              <div className="hidden items-center gap-2 px-1 md:flex">
                <Wallet className="h-3.5 w-3.5 text-muted-foreground" />
                <span className="truncate text-[11px] text-muted-foreground">{user.email}</span>
              </div>
              <Button variant="ghost" label="Sign out" onClick={logout} className="w-full justify-start">
                <LogOut className="h-3.5 w-3.5" />
                <span className="hidden md:inline">Sign out</span>
              </Button>
            </div>
          ) : (
            <Link
              href="/login"
              className="flex items-center gap-2 rounded-md px-2.5 py-2 text-xs text-muted-foreground hover:bg-secondary/60 hover:text-foreground"
            >
              <ShieldAlert className="h-4 w-4" />
              <span className="hidden md:inline">{loading ? "Checking session…" : "Sign in"}</span>
            </Link>
          )}
        </div>
      </aside>

      <div className="flex min-w-0 flex-1 flex-col">
        <header className="sticky top-0 z-30 flex h-14 items-center gap-3 border-b border-border bg-background/95 px-4 backdrop-blur">
          <h1 className="text-sm font-semibold tracking-tight">
            {NAV.find((n) => pathname.startsWith(n.href))?.label ?? "Terminal"}
          </h1>
          <div className="ml-auto flex items-center gap-2">
            <Badge variant="warning">PAPER</Badge>
            <span className="hidden text-[10px] uppercase tracking-wider text-muted-foreground sm:inline">
              Dummy ₹ · no real capital
            </span>
          </div>
        </header>
        <div className="min-w-0 flex-1">{children}</div>
      </div>
    </div>
  );
}
