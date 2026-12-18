// Client-side types mirroring the JSON returned by our API routes.

export interface User {
  id: string;
  email: string;
  displayName: string;
}

export interface Instrument {
  id: number;
  exchange: string;
  symbol: string;
  name: string;
  lot_size: number;
  tick_size: string;
}

export interface Candle {
  ts: number;
  open: number;
  high: number;
  low: number;
  close: number;
  volume: number;
}

export interface CandleResponse {
  instrument: Instrument;
  timeframe: string;
  source: string;
  note: string | null;
  candles: Candle[];
}

export interface Strategy {
  id: string;
  name: string;
  pine_source: string;
  created_at: string;
  updated_at: string;
}

export interface PlotSeries {
  title: string;
  color?: string;
  overlay: boolean;
  points: { ts: number; value: number | null }[];
}

export interface ValidateResponse {
  ok: boolean;
  error?: string;
  isStrategy?: boolean;
  warnings?: string[];
  plots?: PlotSeries[];
  tradeCount?: number;
  pineMetrics?: Record<string, number | undefined>;
  candleCount?: number;
  dataSource?: string;
}

export interface BacktestTrade {
  tradeNo: number;
  direction: "LONG" | "SHORT";
  quantity: number;
  entryTs: number;
  entryPrice: string;
  exitTs: number;
  exitPrice: string;
  grossPnl: string;
  charges: string;
  netPnl: string;
}

export interface BacktestMetrics {
  totalReturn: string;
  totalReturnPct: string;
  winRatePct: string;
  profitFactor: string | null;
  expectancy: string;
  maxDrawdown: string;
  maxDrawdownPct: string;
  sharpe: string | null;
  sortino: string | null;
  calmar: string | null;
  totalTrades: number;
  winningTrades: number;
  losingTrades: number;
  maxConsecutiveWins: number;
  maxConsecutiveLosses: number;
  totalCharges: string;
  finalEquity: string;
}

export interface EquityPoint {
  ts: number;
  equity: string;
  drawdown: string;
  drawdownPct: string;
}

export interface BacktestResult {
  run_id: string;
  status: string;
  error?: string;
  trades?: BacktestTrade[];
  metrics?: BacktestMetrics;
  equity?: EquityPoint[];
  plots?: PlotSeries[];
  warnings?: string[];
}

export interface ForwardSession {
  id: string;
  user_id: string;
  strategy_id: string;
  instrument_id: number;
  timeframe: string;
  status: string;
  initial_capital: string;
  cash: string;
  realized_pnl: string;
  charges_paid: string;
  started_at: string;
  stopped_at: string | null;
  last_ts: number | null;
  last_error: string | null;
  strategy_name?: string;
  symbol?: string;
  exchange?: string;
}

export interface ForwardDetail extends ForwardSession {
  positions: {
    session_id: string;
    instrument_id: number;
    symbol: string;
    net_qty: number;
    avg_price: string;
    realized_pnl: string;
  }[];
  orders: {
    id: string;
    side: string;
    quantity: number;
    price: string;
    status: string;
    reason: string;
    created_at: string;
  }[];
  ledger: {
    id: number;
    entry_type: string;
    amount: string;
    balance_after: string;
    description: string;
    created_at: string;
  }[];
}
