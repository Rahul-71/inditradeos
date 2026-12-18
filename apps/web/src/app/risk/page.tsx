"use client";

import { useEffect, useState } from "react";
import { ShieldAlert, ShieldCheck } from "lucide-react";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Switch } from "@/components/ui/switch";
import { errorMessage, omsApi } from "@/lib/api";
import { useTradingStore } from "@/stores/trading-store";
import type { KillSwitchState, RMSSettings } from "@/lib/types";

const DEMO_RMS: RMSSettings = {
  account_id: "",
  max_daily_loss_amount: "10000.0000",
  max_daily_loss_pct: "2.0000",
  max_open_positions: 5,
  max_capital_per_trade: "100000.0000",
  auto_square_off_enabled: true,
  auto_square_off_time: "15:15:00",
};

export default function RiskPage() {
  const userId = useTradingStore((s) => s.userId);
  const accountId = useTradingStore((s) => s.selectedAccountId);
  const accounts = useTradingStore((s) => s.accounts);
  const [rms, setRms] = useState<RMSSettings>(DEMO_RMS);
  const [kill, setKill] = useState<KillSwitchState | null>(null);
  const [message, setMessage] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  useEffect(() => {
    if (!accountId) return;
    omsApi
      .rms(accountId)
      .then(setRms)
      .catch(() => setRms({ ...DEMO_RMS, account_id: accountId }));
    omsApi
      .killSwitchState(userId)
      .then(setKill)
      .catch(() =>
        setKill({
          user: { is_active: false, reason: null, activated_at: null },
          accounts: [],
        }),
      );
  }, [accountId, userId]);

  const save = async () => {
    if (!accountId) return;
    setBusy(true);
    setMessage(null);
    try {
      const updated = await omsApi.updateRMS({
        account_id: accountId,
        max_daily_loss_amount: rms.max_daily_loss_amount,
        max_daily_loss_pct: rms.max_daily_loss_pct,
        max_open_positions: rms.max_open_positions,
        max_capital_per_trade: rms.max_capital_per_trade,
        auto_square_off_enabled: rms.auto_square_off_enabled,
        auto_square_off_time: rms.auto_square_off_time,
      });
      setRms(updated);
      setMessage("RMS limits saved.");
    } catch (err) {
      setMessage(`Could not save (demo mode): ${errorMessage(err)}`);
    } finally {
      setBusy(false);
    }
  };

  const toggleKill = async (activate: boolean) => {
    setBusy(true);
    setMessage(null);
    try {
      await omsApi.killSwitch({
        action: activate ? "activate" : "deactivate",
        scope: "user",
        user_id: userId,
        reason: activate ? "Risk page activation" : "Risk page deactivation",
      });
      setKill((k) =>
        k
          ? { ...k, user: { is_active: activate, reason: activate ? "Risk page activation" : null, activated_at: new Date().toISOString() } }
          : k,
      );
      setMessage(activate ? "Kill switch ACTIVATED." : "Kill switch deactivated.");
    } catch (err) {
      setMessage(`Kill switch request failed: ${errorMessage(err)}`);
    } finally {
      setBusy(false);
    }
  };

  const activeAccount = accounts.find((a) => a.id === accountId);
  const killed = kill?.user.is_active ?? false;

  return (
    <div className="mx-auto max-w-5xl space-y-6 p-6">
      <div>
        <h1 className="text-xl font-semibold tracking-tight">Risk Management</h1>
        <p className="text-sm text-muted-foreground">
          Pre-trade RMS limits for {activeAccount?.name ?? "the selected account"} and the global
          kill switch.
        </p>
      </div>

      <Card className={killed ? "border-live/60" : "border-profit/40"}>
        <CardHeader className="flex-row items-center justify-between space-y-0">
          <div>
            <CardTitle className="flex items-center gap-2">
              {killed ? <ShieldAlert className="h-4 w-4 text-live" /> : <ShieldCheck className="h-4 w-4 text-profit" />}
              Global Kill Switch
            </CardTitle>
            <CardDescription>
              Halts webhooks and strategies, cancels open orders, squares off MIS positions.
            </CardDescription>
          </div>
          <Badge variant={killed ? "live" : "profit"}>{killed ? "ACTIVE" : "ARMED"}</Badge>
        </CardHeader>
        <CardContent className="flex items-center gap-3">
          <Button
            variant={killed ? "outline" : "destructive"}
            onClick={() => void toggleKill(!killed)}
            disabled={busy}
            data-testid="risk-kill-toggle"
          >
            {killed ? "Deactivate kill switch" : "Activate kill switch"}
          </Button>
          {kill?.user.reason && <span className="text-xs text-muted-foreground">{kill.user.reason}</span>}
        </CardContent>
      </Card>

      <Card>
        <CardHeader>
          <CardTitle>Pre-Trade RMS Limits</CardTitle>
          <CardDescription>
            Enforced atomically before every order dispatch. A breach rejects the order.
          </CardDescription>
        </CardHeader>
        <CardContent className="grid gap-4 md:grid-cols-2">
          <Field label="Max daily loss (₹)">
            <Input
              value={rms.max_daily_loss_amount}
              onChange={(e) => setRms({ ...rms, max_daily_loss_amount: e.target.value })}
              className="tabular-nums"
            />
          </Field>
          <Field label="Max daily loss (% of equity)">
            <Input
              value={rms.max_daily_loss_pct}
              onChange={(e) => setRms({ ...rms, max_daily_loss_pct: e.target.value })}
              className="tabular-nums"
            />
          </Field>
          <Field label="Max open positions">
            <Input
              type="number"
              value={rms.max_open_positions}
              onChange={(e) => setRms({ ...rms, max_open_positions: Number(e.target.value) })}
              className="tabular-nums"
            />
          </Field>
          <Field label="Max capital per trade (₹)">
            <Input
              value={rms.max_capital_per_trade}
              onChange={(e) => setRms({ ...rms, max_capital_per_trade: e.target.value })}
              className="tabular-nums"
            />
          </Field>
          <div className="flex items-center justify-between rounded-md border border-border px-3 py-2">
            <div>
              <div className="text-xs font-medium">Auto square-off (MIS)</div>
              <div className="text-[10px] text-muted-foreground">Closes intraday positions at the configured IST time.</div>
            </div>
            <Switch
              checked={rms.auto_square_off_enabled}
              onCheckedChange={(v) => setRms({ ...rms, auto_square_off_enabled: v })}
              aria-label="Auto square-off"
            />
          </div>
          <Field label="Auto square-off time (IST)">
            <Input
              type="time"
              step={1}
              value={rms.auto_square_off_time.slice(0, 8)}
              onChange={(e) => setRms({ ...rms, auto_square_off_time: e.target.value })}
              className="tabular-nums"
              disabled={!rms.auto_square_off_enabled}
            />
          </Field>
          <div className="md:col-span-2 flex items-center gap-3">
            <Button onClick={() => void save()} disabled={busy} data-testid="save-rms">
              {busy ? "Saving…" : "Save limits"}
            </Button>
            {message && <span className="text-xs text-muted-foreground">{message}</span>}
          </div>
        </CardContent>
      </Card>
    </div>
  );
}

function Field({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <div className="space-y-1.5">
      <Label>{label}</Label>
      {children}
    </div>
  );
}
