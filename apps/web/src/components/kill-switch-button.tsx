"use client";

import { useState } from "react";
import { OctagonAlert } from "lucide-react";

import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  DialogTrigger,
} from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { errorMessage, omsApi } from "@/lib/api";
import { useTradingStore } from "@/stores/trading-store";

type Step = "idle" | "confirm" | "done";

export function KillSwitchButton() {
  const [open, setOpen] = useState(false);
  const [step, setStep] = useState<Step>("idle");
  const [reason, setReason] = useState("");
  const [ack, setAck] = useState("");
  const [busy, setBusy] = useState(false);
  const [result, setResult] = useState<string | null>(null);

  const userId = useTradingStore((s) => s.userId);
  const accountId = useTradingStore((s) => s.selectedAccountId);
  const accounts = useTradingStore((s) => s.accounts);
  const activeAccount = accounts.find((a) => a.id === accountId);

  const reset = () => {
    setStep("idle");
    setReason("");
    setAck("");
    setResult(null);
    setBusy(false);
  };

  const activate = async () => {
    setBusy(true);
    setResult(null);
    try {
      const payload = {
        action: "activate" as const,
        scope: activeAccount && activeAccount.mode === "LIVE" ? ("account" as const) : ("user" as const),
        user_id: userId,
        account_id: activeAccount?.id,
        reason: reason.trim() || "Manual panic from terminal",
      };
      const res = await omsApi.killSwitch(payload);
      setResult(`Kill switch activated (${String(res.status ?? "ok")}). All strategies halted.`);
      setStep("done");
    } catch (err) {
      // Offline/demo fallback keeps the UX testable without the backend.
      setResult(`Kill switch request failed: ${errorMessage(err)}. In demo mode the action is simulated.`);
      setStep("done");
    } finally {
      setBusy(false);
    }
  };

  return (
    <Dialog
      open={open}
      onOpenChange={(next) => {
        setOpen(next);
        if (!next) reset();
      }}
    >
      <DialogTrigger asChild>
        <Button
          variant="destructive"
          size="sm"
          className="gap-2 font-mono text-xs font-bold tracking-wider animate-pulse-ring"
          data-testid="kill-switch-button"
        >
          <OctagonAlert className="h-4 w-4" />
          PANIC / KILL SWITCH
        </Button>
      </DialogTrigger>
      <DialogContent className="border-live/40" data-testid="kill-switch-dialog">
        <DialogHeader>
          <DialogTitle className="flex items-center gap-2 text-live">
            <OctagonAlert className="h-5 w-5" />
            Emergency Kill Switch
          </DialogTitle>
          <DialogDescription>
            This immediately halts all strategies and webhooks, cancels open orders and squares off
            open MIS positions for {activeAccount?.name ?? "the selected account"}.
          </DialogDescription>
        </DialogHeader>

        {step === "idle" && (
          <div className="space-y-3">
            <div className="rounded-md border border-live/30 bg-live/10 p-3 text-xs text-live">
              This action is immediate and cannot be undone from this dialog. Re-enable trading from
              the Risk page once you have reviewed the situation.
            </div>
            <div className="space-y-1.5">
              <Label htmlFor="kill-reason">Reason (optional)</Label>
              <Input
                id="kill-reason"
                placeholder="e.g. unexpected drawdown"
                value={reason}
                onChange={(e) => setReason(e.target.value)}
                data-testid="kill-reason-input"
              />
            </div>
          </div>
        )}

        {step === "confirm" && (
          <div className="space-y-3">
            <div className="rounded-md border border-live/50 bg-live/15 p-3 text-xs text-live">
              Final confirmation: type <span className="font-mono font-bold">PANIC</span> to activate
              the kill switch.
            </div>
            <Input
              autoFocus
              value={ack}
              onChange={(e) => setAck(e.target.value)}
              placeholder="PANIC"
              data-testid="kill-confirm-input"
            />
          </div>
        )}

        {step === "done" && (
          <div className="rounded-md border border-border bg-secondary p-3 text-xs" data-testid="kill-result">
            {result}
          </div>
        )}

        <DialogFooter>
          {step === "idle" && (
            <Button variant="destructive" onClick={() => setStep("confirm")} data-testid="kill-continue">
              Continue
            </Button>
          )}
          {step === "confirm" && (
            <>
              <Button variant="outline" onClick={() => setStep("idle")}>
                Back
              </Button>
              <Button
                variant="destructive"
                disabled={ack.trim().toUpperCase() !== "PANIC" || busy}
                onClick={activate}
                data-testid="kill-activate"
              >
                {busy ? "Activating…" : "Activate kill switch"}
              </Button>
            </>
          )}
          {step === "done" && (
            <Button variant="outline" onClick={() => setOpen(false)}>
              Close
            </Button>
          )}
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
