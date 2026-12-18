// Typed client for our own API routes (same origin).

import type {
  BacktestResult,
  CandleResponse,
  ForwardDetail,
  ForwardSession,
  Instrument,
  Strategy,
  User,
  ValidateResponse,
} from "./types";

async function req<T>(url: string, init?: RequestInit): Promise<T> {
  const res = await fetch(url, {
    ...init,
    headers: { "Content-Type": "application/json", ...(init?.headers ?? {}) },
    cache: "no-store",
  });
  if (!res.ok) {
    let message = `${res.status} ${res.statusText}`;
    try {
      const body = (await res.json()) as { error?: string };
      if (body.error) message = body.error;
    } catch {
      // non-JSON error body
    }
    throw new Error(message);
  }
  return (await res.json()) as T;
}

export const api = {
  // auth
  me: () => req<{ user: User | null; googleConfigured: boolean }>("/api/auth/me"),
  login: (email: string, password: string) =>
    req<{ user: User }>("/api/auth/login", { method: "POST", body: JSON.stringify({ email, password }) }),
  register: (email: string, password: string, displayName?: string) =>
    req<{ user: User }>("/api/auth/register", {
      method: "POST",
      body: JSON.stringify({ email, password, displayName }),
    }),
  logout: () => req<{ ok: true }>("/api/auth/logout", { method: "POST" }),

  // market
  instruments: (q: string, exchange?: string) =>
    req<{ instruments: Instrument[] }>(
      `/api/market/instruments?q=${encodeURIComponent(q)}${exchange ? `&exchange=${exchange}` : ""}`,
    ),
  candles: (instrumentId: number, timeframe: string, days = 60) =>
    req<CandleResponse>(
      `/api/market/candles?instrument_id=${instrumentId}&timeframe=${timeframe}&days=${days}`,
    ),

  // strategies
  strategies: () => req<{ strategies: Strategy[] }>("/api/strategies"),
  createStrategy: (name: string, pineSource: string) =>
    req<{ strategy: Strategy }>("/api/strategies", {
      method: "POST",
      body: JSON.stringify({ name, pine_source: pineSource }),
    }),
  updateStrategy: (id: string, patch: { name?: string; pine_source?: string }) =>
    req<{ strategy: Strategy }>(`/api/strategies/${id}`, { method: "PATCH", body: JSON.stringify(patch) }),
  deleteStrategy: (id: string) =>
    req<{ ok: true }>(`/api/strategies/${id}`, { method: "DELETE" }),
  validatePine: (pineSource: string, instrumentId: number, timeframe: string) =>
    req<ValidateResponse>("/api/strategies/validate", {
      method: "POST",
      body: JSON.stringify({ pine_source: pineSource, instrument_id: instrumentId, timeframe }),
    }),

  // backtests
  runBacktest: (input: {
    strategy_id: string;
    instrument_id: number;
    timeframe: string;
    start_date: string;
    end_date: string;
    initial_capital: string;
    product?: string;
  }) => req<BacktestResult>("/api/backtests", { method: "POST", body: JSON.stringify(input) }),
  backtestRuns: () =>
    req<{ runs: (BacktestResult & { strategy_name: string; symbol: string; created_at: string })[] }>(
      "/api/backtests",
    ),
  backtest: (id: string) => req<{ run: BacktestResult }>(`/api/backtests/${id}`),

  // forward / paper
  forwardSessions: () => req<{ sessions: ForwardSession[] }>("/api/forward"),
  startForward: (input: {
    strategy_id: string;
    instrument_id: number;
    timeframe: string;
    capital: string;
  }) => req<{ session_id: string; status: string }>("/api/forward", { method: "POST", body: JSON.stringify(input) }),
  forwardDetail: (id: string) => req<{ session: ForwardDetail }>(`/api/forward/${id}`),
  tickForward: (id: string) =>
    req<{ tick: { processed: number; errors: number }; session: ForwardDetail }>(`/api/forward/${id}`, {
      method: "POST",
    }),
  stopForward: (id: string) => req<{ ok: true }>(`/api/forward/${id}`, { method: "DELETE" }),

  // webhook endpoints
  webhookEndpoints: () =>
    req<{ endpoints: { id: string; strategy_id: string; mode: string; created_at: string; strategy_name: string }[] }>(
      "/api/webhooks/endpoints",
    ),
  createWebhookEndpoint: (strategyId: string, mode: "native" | "hmac") =>
    req<{ endpoint: { id: string }; token: string; url_path: string }>("/api/webhooks/endpoints", {
      method: "POST",
      body: JSON.stringify({ strategy_id: strategyId, mode }),
    }),
};

export function errorMessage(err: unknown): string {
  return err instanceof Error ? err.message : String(err);
}
