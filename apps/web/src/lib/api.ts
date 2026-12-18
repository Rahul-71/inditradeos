// Thin fetch wrappers around the oms-go and quant-py APIs, proxied by Next
// rewrites (/api/oms -> oms-go, /api/quant -> quant-py).

import type {
  Account,
  BacktestResponse,
  BrokerConnection,
  Instrument,
  KillSwitchState,
  LedgerEntry,
  Order,
  PineParseResponse,
  PlaceOrderInput,
  PlaceOrderResult,
  Position,
  RMSSettings,
  Strategy,
  Trade,
} from "./types";

const OMS = "/api/oms";
const QUANT = "/api/quant";

// The API token is optional in development; when set it is injected by the
// deployment (server-side env) and never shipped to the browser. The Next
// rewrite proxies same-origin requests, so no browser token is required.
async function request<T>(url: string, init?: RequestInit): Promise<T> {
  const res = await fetch(url, {
    ...init,
    headers: {
      "Content-Type": "application/json",
      ...(init?.headers ?? {}),
    },
    cache: "no-store",
  });
  if (!res.ok) {
    let detail = "";
    try {
      const body = (await res.json()) as { error?: string; detail?: string };
      detail = body.error ?? body.detail ?? "";
    } catch {
      // ignore non-JSON error bodies
    }
    throw new Error(detail || `${res.status} ${res.statusText}`);
  }
  return (await res.json()) as T;
}

export const omsApi = {
  accounts: (userId?: string) =>
    request<{ accounts: Account[] }>(`${OMS}/v1/accounts${userId ? `?user_id=${encodeURIComponent(userId)}` : ""}`),

  positions: (accountId: string) =>
    request<{ positions: Position[] }>(`${OMS}/v1/positions?account_id=${encodeURIComponent(accountId)}`),

  orders: (accountId: string, limit = 100) =>
    request<{ orders: Order[] }>(
      `${OMS}/v1/orders?account_id=${encodeURIComponent(accountId)}&limit=${limit}`,
    ),

  placeOrder: (input: PlaceOrderInput) =>
    request<PlaceOrderResult>(`${OMS}/v1/orders`, {
      method: "POST",
      body: JSON.stringify(input),
    }),

  trades: (accountId: string, limit = 100) =>
    request<{ trades: Trade[] }>(
      `${OMS}/v1/trades?account_id=${encodeURIComponent(accountId)}&limit=${limit}`,
    ),

  ledger: (accountId: string, limit = 100) =>
    request<{ entries: LedgerEntry[] }>(
      `${OMS}/v1/ledger?account_id=${encodeURIComponent(accountId)}&limit=${limit}`,
    ),

  instruments: (q: string, exchange?: string) =>
    request<{ instruments: Instrument[] }>(
      `${OMS}/v1/instruments/search?q=${encodeURIComponent(q)}${
        exchange ? `&exchange=${encodeURIComponent(exchange)}` : ""
      }`,
    ),

  rms: (accountId: string) =>
    request<RMSSettings>(`${OMS}/v1/rms?account_id=${encodeURIComponent(accountId)}`),

  updateRMS: (patch: Partial<RMSSettings> & { account_id: string }) =>
    request<RMSSettings>(`${OMS}/v1/rms`, { method: "PUT", body: JSON.stringify(patch) }),

  killSwitchState: (userId: string) =>
    request<KillSwitchState>(`${OMS}/v1/killswitch?user_id=${encodeURIComponent(userId)}`),

  killSwitch: (payload: {
    action: "activate" | "deactivate";
    scope: "user" | "account";
    user_id: string;
    account_id?: string;
    reason?: string;
  }) =>
    request<Record<string, unknown>>(`${OMS}/v1/killswitch`, {
      method: "POST",
      body: JSON.stringify(payload),
    }),

  strategies: (userId?: string, accountId?: string) => {
    const params = new URLSearchParams();
    if (userId) params.set("user_id", userId);
    if (accountId) params.set("account_id", accountId);
    const qs = params.toString();
    return request<{ strategies: Strategy[] }>(`${OMS}/v1/strategies${qs ? `?${qs}` : ""}`);
  },

  setStrategyStatus: (id: string, status: Strategy["status"]) =>
    request<{ id: string; status: string }>(`${OMS}/v1/strategies/${id}`, {
      method: "PATCH",
      body: JSON.stringify({ status }),
    }),

  brokerConnections: (userId?: string) =>
    request<{ connections: BrokerConnection[] }>(
      `${OMS}/v1/broker-connections${userId ? `?user_id=${encodeURIComponent(userId)}` : ""}`,
    ),

  createBrokerConnection: (payload: {
    user_id: string;
    broker: "ZERODHA" | "DHAN";
    label?: string;
    api_key: string;
    api_secret: string;
    access_token: string;
    token_expires_at?: string;
  }) =>
    request<{ id: string; broker: string; label: string }>(`${OMS}/v1/broker-connections`, {
      method: "POST",
      body: JSON.stringify(payload),
    }),

  syncBrokerConnection: (id: string) =>
    request<{ id: string; status: string; token_expires_at: string | null }>(
      `${OMS}/v1/broker-connections/${id}/sync`,
      { method: "POST" },
    ),
};

export const quantApi = {
  parsePine: (pineScript: string) =>
    request<PineParseResponse>(`${QUANT}/v1/strategies/parse-pine`, {
      method: "POST",
      body: JSON.stringify({ pine_script: pineScript }),
    }),

  templates: () => request<{ templates: string[] }>(`${QUANT}/v1/strategies/templates`),

  template: (name: string) => request<Record<string, unknown>>(`${QUANT}/v1/strategies/templates/${name}`),

  runBacktest: (payload: {
    user_id: string;
    name: string;
    strategy_dsl: Record<string, unknown>;
    instrument_id: number;
    timeframe: string;
    start_date: string;
    end_date: string;
    initial_capital: string;
    idempotency_key?: string;
  }) =>
    request<BacktestResponse>(`${QUANT}/v1/backtests`, {
      method: "POST",
      body: JSON.stringify(payload),
    }),

  getBacktest: (runId: string) => request<BacktestResponse>(`${QUANT}/v1/backtests/${runId}`),
};

export function errorMessage(err: unknown): string {
  if (err instanceof Error) return err.message;
  return String(err);
}
