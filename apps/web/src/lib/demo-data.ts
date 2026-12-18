// Deterministic demo data so every view renders (and Playwright can verify
// the UI) without a running backend. Live API responses replace these when the
// stack is up.

import type {
  Account,
  BrokerConnection,
  Candle,
  Instrument,
  LedgerEntry,
  Order,
  Position,
  Strategy,
  Trade,
} from "./types";

export const DEMO_USER_ID = "00000000-0000-0000-0000-000000000001";

export const demoAccounts: Account[] = [
  {
    id: "11111111-1111-1111-1111-111111111111",
    user_id: DEMO_USER_ID,
    name: "Paper Trading (Dummy ₹)",
    mode: "PAPER",
    broker: "PAPER",
    is_active: true,
    is_default: true,
    cash_balance: "512340.5000",
    blocked_margin: "42310.0000",
    realized_pnl: "8450.2500",
    charges_paid: "312.4000",
    day_start_equity: "500000.0000",
  },
  {
    id: "22222222-2222-2222-2222-222222222222",
    user_id: DEMO_USER_ID,
    name: "Zerodha Live",
    mode: "LIVE",
    broker: "ZERODHA",
    is_active: true,
    is_default: false,
    cash_balance: "0",
    blocked_margin: "0",
    realized_pnl: "0",
    charges_paid: "0",
    day_start_equity: "0",
  },
];

export const demoPositions: Position[] = [
  {
    instrument_id: 1, symbol: "RELIANCE", exchange: "NSE", instrument_type: "EQ",
    product_type: "MIS", trade_date: "2026-12-18", net_quantity: 25,
    avg_price: "2840.5000", last_price: "2856.2000", realized_pnl: "0.0000",
    unrealized_pnl: "392.5000", margin_blocked: "14202.5000",
  },
  {
    instrument_id: 2, symbol: "NIFTY2612225000CE", exchange: "NFO", instrument_type: "CE",
    product_type: "NRML", trade_date: "2026-12-18", net_quantity: -50,
    avg_price: "128.3500", last_price: "121.1000", realized_pnl: "0.0000",
    unrealized_pnl: "362.5000", margin_blocked: "28107.5000",
  },
];

export const demoOrders: Order[] = [
  {
    id: "aaaa1111-1111-1111-1111-111111111111", instrument_id: 1, symbol: "RELIANCE",
    side: "BUY", order_type: "LIMIT", product_type: "MIS", quantity: 25, filled_quantity: 25,
    price: "2840.5000", trigger_price: "0", protection_price: "0",
    average_fill_price: "2840.5000", status: "FILLED", source: "TERMINAL",
    reject_reason: "", created_at: new Date(Date.now() - 3_600_000).toISOString(),
    client_order_id: "WEB-demo-1",
  },
  {
    id: "bbbb2222-2222-2222-2222-222222222222", instrument_id: 2, symbol: "NIFTY2612225000CE",
    side: "SELL", order_type: "MARKET", product_type: "NRML", quantity: 50, filled_quantity: 0,
    price: "0", trigger_price: "0", protection_price: "120.0000",
    average_fill_price: "0", status: "OPEN", source: "WEBHOOK",
    reject_reason: "", created_at: new Date(Date.now() - 600_000).toISOString(),
    client_order_id: "WH-demo-2",
  },
];

export const demoTrades: Trade[] = [
  {
    id: "cccc3333-3333-3333-3333-333333333333", order_id: demoOrders[0].id,
    symbol: "RELIANCE", side: "BUY", quantity: 25, price: "2840.5000",
    gross_value: "71012.5000", total_charges: "38.4200", net_cash_flow: "-71050.9200",
    filled_at: new Date(Date.now() - 3_500_000).toISOString(),
  },
];

export const demoLedger: LedgerEntry[] = [
  { id: 3, entry_type: "CHARGE", amount: "-38.4200", balance_after: "512340.5000", description: "Fill charges", created_at: new Date(Date.now() - 3_500_000).toISOString() },
  { id: 2, entry_type: "TRADE_SETTLEMENT", amount: "-71012.5000", balance_after: "512378.9200", description: "BUY 25 RELIANCE", created_at: new Date(Date.now() - 3_500_000).toISOString() },
  { id: 1, entry_type: "OPENING_BALANCE", amount: "500000.0000", balance_after: "500000.0000", description: "Paper account opening", created_at: new Date(Date.now() - 86_400_000).toISOString() },
];

export const demoInstruments: Instrument[] = [
  { id: 1, exchange: "NSE", symbol: "RELIANCE", instrument_type: "EQ", lot_size: 1, tick_size: "0.0500", underlying: "", expiry: "", strike: "0", option_type: "" },
  { id: 2, exchange: "NFO", symbol: "NIFTY2612225000CE", instrument_type: "CE", lot_size: 50, tick_size: "0.0500", underlying: "NIFTY", expiry: "2026-12-24", strike: "25000", option_type: "CE" },
  { id: 3, exchange: "NSE", symbol: "HDFCBANK", instrument_type: "EQ", lot_size: 1, tick_size: "0.0500", underlying: "", expiry: "", strike: "0", option_type: "" },
  { id: 4, exchange: "NSE", symbol: "INFY", instrument_type: "EQ", lot_size: 1, tick_size: "0.0500", underlying: "", expiry: "", strike: "0", option_type: "" },
];

export const demoBrokerConnections: BrokerConnection[] = [
  {
    id: "dddd4444-4444-4444-4444-444444444444", user_id: DEMO_USER_ID, broker: "ZERODHA",
    label: "Primary Kite", auth_status: "COMPLETED", token_status: "VALID",
    token_issued_at: new Date(Date.now() - 3_600_000).toISOString(),
    token_expires_at: new Date(Date.now() + 22_000_000).toISOString(),
    created_at: new Date(Date.now() - 86_400_000).toISOString(),
  },
  {
    id: "eeee5555-5555-5555-5555-555555555555", user_id: DEMO_USER_ID, broker: "DHAN",
    label: "DhanHQ v2", auth_status: "EXPIRED", token_status: "EXPIRED",
    token_issued_at: new Date(Date.now() - 90_000_000).toISOString(),
    token_expires_at: new Date(Date.now() - 3_600_000).toISOString(),
    created_at: new Date(Date.now() - 172_800_000).toISOString(),
  },
];

export const demoStrategies: Strategy[] = [
  {
    id: "ffff6666-6666-6666-6666-666666666666", user_id: DEMO_USER_ID,
    account_id: demoAccounts[0].id, name: "EMA Crossover 15m", status: "ACTIVE",
    engine: "DSL", paused_reason: "", definition: { kind: "ema_crossover" },
    created_at: new Date(Date.now() - 172_800_000).toISOString(),
    updated_at: new Date(Date.now() - 3_600_000).toISOString(),
  },
  {
    id: "99997777-7777-7777-7777-777777777777", user_id: DEMO_USER_ID,
    account_id: demoAccounts[0].id, name: "VWAP RSI Reversion", status: "PAUSED",
    engine: "DSL", paused_reason: "MANUAL", definition: { kind: "vwap_rsi_reversion" },
    created_at: new Date(Date.now() - 86_400_000).toISOString(),
    updated_at: new Date(Date.now() - 7_200_000).toISOString(),
  },
];

// Deterministic pseudo-random candles (seeded LCG) so snapshots are stable.
export function demoCandles(count = 300, timeframeMinutes = 15, startPrice = 25000): Candle[] {
  let seed = 42;
  const rand = () => {
    seed = (seed * 1664525 + 1013904223) % 4294967296;
    return seed / 4294967296;
  };
  const candles: Candle[] = [];
  let price = startPrice;
  const now = Math.floor(Date.now() / 1000);
  const step = timeframeMinutes * 60;
  const start = now - count * step;
  for (let i = 0; i < count; i++) {
    const drift = Math.sin(i / 18) * 12 + (rand() - 0.5) * 30;
    const open = price;
    const close = Math.max(1, open + drift);
    const high = Math.max(open, close) + rand() * 18;
    const low = Math.min(open, close) - rand() * 18;
    candles.push({
      time: start + i * step,
      open: round2(open),
      high: round2(high),
      low: round2(low),
      close: round2(close),
      volume: Math.round(1000 + rand() * 9000),
    });
    price = close;
  }
  return candles;
}

function round2(n: number): number {
  return Math.round(n * 100) / 100;
}

// Deterministic demo tearsheet so /backtests renders without the quant-py
// backend (Playwright verifies the KPI cards, curves and ledger).
export function demoTearsheet(): {
  metrics: Record<string, unknown>;
  equity: { seq: number; ts: string; equity: string; cash: string; drawdown: string; drawdown_pct: string }[];
  trades: {
    trade_no: number;
    direction: "LONG" | "SHORT";
    quantity: number;
    entry_time: string;
    entry_price: string;
    exit_time: string;
    exit_price: string;
    gross_pnl: string;
    charges: string;
    net_pnl: string;
  }[];
} {
  let seed = 7;
  const rand = () => {
    seed = (seed * 1664525 + 1013904223) % 4294967296;
    return seed / 4294967296;
  };
  const trades = [];
  const equity = [];
  let capital = 500000;
  let peak = capital;
  const start = Date.now() - 30 * 86_400_000;
  for (let i = 1; i <= 30; i++) {
    const entry = 100 + rand() * 50;
    const win = rand() > 0.42;
    const exit = win ? entry * (1 + rand() * 0.03) : entry * (1 - rand() * 0.02);
    const qty = 10 + Math.floor(rand() * 40);
    const gross = (exit - entry) * qty;
    const charges = 20 + rand() * 40;
    const net = gross - charges;
    capital += net;
    peak = Math.max(peak, capital);
    const dd = peak - capital;
    const entryTime = new Date(start + i * 86_400_000).toISOString();
    const exitTime = new Date(start + i * 86_400_000 + 3_600_000).toISOString();
    trades.push({
      trade_no: i,
      direction: "LONG" as const,
      quantity: qty,
      entry_time: entryTime,
      entry_price: entry.toFixed(4),
      exit_time: exitTime,
      exit_price: exit.toFixed(4),
      gross_pnl: gross.toFixed(4),
      charges: charges.toFixed(4),
      net_pnl: net.toFixed(4),
    });
    equity.push({
      seq: i,
      ts: exitTime,
      equity: capital.toFixed(4),
      cash: capital.toFixed(4),
      drawdown: dd.toFixed(4),
      drawdown_pct: ((dd / peak) * 100).toFixed(4),
    });
  }
  const wins = trades.filter((t) => Number(t.net_pnl) > 0);
  const losses = trades.filter((t) => Number(t.net_pnl) <= 0);
  const grossProfit = wins.reduce((a, t) => a + Number(t.net_pnl), 0);
  const grossLoss = Math.abs(losses.reduce((a, t) => a + Number(t.net_pnl), 0));
  const netPnl = capital - 500000;
  const charges = trades.reduce((a, t) => a + Number(t.charges), 0);
  const maxDD = Math.max(...equity.map((e) => Number(e.drawdown)));
  const maxDDPct = Math.max(...equity.map((e) => Number(e.drawdown_pct)));
  return {
    metrics: {
      total_return: netPnl.toFixed(4),
      total_return_pct: ((netPnl / 500000) * 100).toFixed(8),
      cagr_pct: "18.24000000",
      sharpe: "1.42000000",
      sortino: "2.01000000",
      max_drawdown: maxDD.toFixed(4),
      max_drawdown_pct: maxDDPct.toFixed(8),
      win_rate_pct: ((wins.length / trades.length) * 100).toFixed(8),
      profit_factor: grossLoss > 0 ? (grossProfit / grossLoss).toFixed(8) : null,
      total_trades: trades.length,
      winning_trades: wins.length,
      losing_trades: losses.length,
      total_charges: charges.toFixed(4),
      final_equity: capital.toFixed(4),
      expectancy: (netPnl / trades.length).toFixed(4),
      calmar: "1.12000000",
      max_consecutive_wins: 5,
      max_consecutive_losses: 3,
    },
    equity,
    trades,
  };
}
