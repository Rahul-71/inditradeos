"use client";

import { useEffect, useState } from "react";
import { KeyRound, RefreshCw, ShieldCheck } from "lucide-react";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { errorMessage, omsApi } from "@/lib/api";
import { demoBrokerConnections } from "@/lib/demo-data";
import { formatDateTime } from "@/lib/format";
import type { BrokerConnection } from "@/lib/types";
import { useTradingStore } from "@/stores/trading-store";

const BROKER_LABEL: Record<string, string> = {
  ZERODHA: "Zerodha · Kite Connect v3",
  DHAN: "DhanHQ v2",
};

export default function BrokersPage() {
  const userId = useTradingStore((s) => s.userId);
  const [connections, setConnections] = useState<BrokerConnection[]>(demoBrokerConnections);
  const [offline, setOffline] = useState(false);
  const [broker, setBroker] = useState<"ZERODHA" | "DHAN">("ZERODHA");
  const [label, setLabel] = useState("");
  const [apiKey, setApiKey] = useState("");
  const [apiSecret, setApiSecret] = useState("");
  const [accessToken, setAccessToken] = useState("");
  const [expiresAt, setExpiresAt] = useState("");
  const [busy, setBusy] = useState(false);
  const [message, setMessage] = useState<string | null>(null);
  const [syncState, setSyncState] = useState<Record<string, string>>({});

  useEffect(() => {
    omsApi
      .brokerConnections(userId)
      .then((res) => {
        setConnections(res.connections);
        setOffline(false);
      })
      .catch(() => setOffline(true));
  }, [userId]);

  const submit = async () => {
    setBusy(true);
    setMessage(null);
    try {
      await omsApi.createBrokerConnection({
        user_id: userId,
        broker,
        label: label || undefined,
        api_key: apiKey,
        api_secret: apiSecret,
        access_token: accessToken,
        token_expires_at: expiresAt ? new Date(expiresAt).toISOString() : undefined,
      });
      setMessage("Credentials encrypted and stored. Connection ready for morning sync.");
      setApiKey("");
      setApiSecret("");
      setAccessToken("");
      const res = await omsApi.brokerConnections(userId);
      setConnections(res.connections);
    } catch (err) {
      setMessage(`Could not store credentials: ${errorMessage(err)}`);
    } finally {
      setBusy(false);
    }
  };

  const sync = async (id: string) => {
    setSyncState((s) => ({ ...s, [id]: "syncing" }));
    try {
      const res = await omsApi.syncBrokerConnection(id);
      setSyncState((s) => ({ ...s, [id]: res.status }));
    } catch (err) {
      setSyncState((s) => ({ ...s, [id]: `ERROR: ${errorMessage(err)}` }));
    }
  };

  return (
    <div className="mx-auto max-w-6xl space-y-6 p-6">
      <div>
        <h1 className="text-xl font-semibold tracking-tight">Broker Connections</h1>
        <p className="text-sm text-muted-foreground">
          Kite Connect and DhanHQ credentials are encrypted at rest (AES-256-GCM, AAD-bound).
          Access tokens expire daily and must be refreshed each morning.
        </p>
      </div>

      {offline && (
        <div className="rounded-md border border-paper/40 bg-paper/10 px-3 py-2 text-xs text-paper">
          oms-go API is unreachable — showing demo connections. Start the stack to manage real credentials.
        </div>
      )}

      <div className="grid gap-4 md:grid-cols-2">
        {connections.map((c) => (
          <Card key={c.id} className="border-border">
            <CardHeader className="flex-row items-start justify-between space-y-0">
              <div>
                <CardTitle className="flex items-center gap-2">
                  {BROKER_LABEL[c.broker] ?? c.broker}
                </CardTitle>
                <CardDescription>{c.label}</CardDescription>
              </div>
              <Badge
                variant={c.token_status === "VALID" ? "profit" : c.token_status === "EXPIRED" ? "loss" : "paper"}
              >
                {c.token_status}
              </Badge>
            </CardHeader>
            <CardContent className="space-y-3">
              <div className="grid grid-cols-2 gap-2 text-xs">
                <div>
                  <div className="text-muted-foreground">Auth status</div>
                  <div className="font-mono">{c.auth_status}</div>
                </div>
                <div>
                  <div className="text-muted-foreground">Token expires</div>
                  <div className="font-mono tabular-nums">{formatDateTime(c.token_expires_at)}</div>
                </div>
              </div>
              <div className="flex items-center gap-2">
                <Button size="sm" variant="outline" className="gap-1.5" onClick={() => void sync(c.id)}>
                  <RefreshCw className="h-3.5 w-3.5" />
                  Morning Sync
                </Button>
                {syncState[c.id] && (
                  <Badge variant={syncState[c.id] === "SYNCED" ? "profit" : syncState[c.id] === "EXPIRED" ? "loss" : "muted"}>
                    {syncState[c.id]}
                  </Badge>
                )}
              </div>
            </CardContent>
          </Card>
        ))}
      </div>

      <Card>
        <CardHeader>
          <CardTitle className="flex items-center gap-2">
            <KeyRound className="h-4 w-4" /> Add / refresh credentials
          </CardTitle>
          <CardDescription>
            Secrets are encrypted server-side and never returned by the API.
          </CardDescription>
        </CardHeader>
        <CardContent className="grid gap-3 md:grid-cols-2">
          <div className="space-y-1.5">
            <Label htmlFor="broker-select">Broker</Label>
            <select
              id="broker-select"
              value={broker}
              onChange={(e) => setBroker(e.target.value as "ZERODHA" | "DHAN")}
              className="h-9 w-full rounded-md border border-input bg-transparent px-2 text-sm focus:outline-none"
            >
              <option value="ZERODHA" className="bg-card">Zerodha (Kite Connect v3)</option>
              <option value="DHAN" className="bg-card">DhanHQ v2</option>
            </select>
          </div>
          <div className="space-y-1.5">
            <Label htmlFor="broker-label">Label</Label>
            <Input id="broker-label" value={label} onChange={(e) => setLabel(e.target.value)} placeholder="Primary" />
          </div>
          <div className="space-y-1.5">
            <Label htmlFor="api-key">API key</Label>
            <Input id="api-key" value={apiKey} onChange={(e) => setApiKey(e.target.value)} autoComplete="off" />
          </div>
          <div className="space-y-1.5">
            <Label htmlFor="api-secret">API secret</Label>
            <Input id="api-secret" type="password" value={apiSecret} onChange={(e) => setApiSecret(e.target.value)} autoComplete="new-password" />
          </div>
          <div className="space-y-1.5">
            <Label htmlFor="access-token">Access token</Label>
            <Input id="access-token" type="password" value={accessToken} onChange={(e) => setAccessToken(e.target.value)} autoComplete="new-password" />
          </div>
          <div className="space-y-1.5">
            <Label htmlFor="token-expiry">Token expiry</Label>
            <Input id="token-expiry" type="datetime-local" value={expiresAt} onChange={(e) => setExpiresAt(e.target.value)} />
          </div>
          <div className="md:col-span-2 flex items-center gap-3">
            <Button onClick={() => void submit()} disabled={busy || offline || !apiKey || !accessToken}>
              {busy ? "Encrypting…" : "Store encrypted credentials"}
            </Button>
            <span className="flex items-center gap-1 text-[11px] text-muted-foreground">
              <ShieldCheck className="h-3.5 w-3.5" /> AES-256-GCM · AAD-bound per field
            </span>
          </div>
          {message && <p className="md:col-span-2 text-xs text-muted-foreground">{message}</p>}
        </CardContent>
      </Card>
    </div>
  );
}
