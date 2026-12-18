// Types mirroring the oms-go / quant-py JSON responses.

export type TradingMode = "PAPER" | "LIVE";
export type BrokerName = "PAPER" | "ZERODHA" | "DHAN";
export type OrderSide = "BUY" | "SELL";
export type OrderType = "MARKET" | "LIMIT" | "SL" | "SL-M";
export type ProductType = "MIS" | "CNC" | "NRML";
export type OrderStatus =
  | "CREATED"
  | "RISK_REJECTED"
  | "PENDING_SUBMIT"
  | "OPEN"
  | "PARTIALLY_FILLED"
  | "FILLED"
  | "PENDING_CANCEL"
  | "CANCELLED"
  | "REJECTED"
  | "EXPIRED";

export interface Account {
  id: string;
  user_id: string;
  name: string;
  mode: TradingMode;
  broker: BrokerName;
  is_active: boolean;
  is_default: boolean;
  cash_balance: string;
  blocked_margin: string;
  realized_pnl: string;
  charges_paid: string;
  day_start_equity: string;
}

export interface Position {
  instrument_id: number;
  symbol: string;
  exchange: string;
  instrument_type: string;
  product_type: ProductType;
  trade_date: string;
  net_quantity: number;
  avg_price: string;
  last_price: string;
  realized_pnl: string;
  unrealized_pnl: string;
  margin_blocked: string;
}

export interface Order {
  id: string;
  instrument_id: number;
  symbol: string;
  side: OrderSide;
  order_type: OrderType;
  product_type: ProductType;
  quantity: number;
  filled_quantity: number;
  price: string;
  trigger_price: string;
  protection_price: string;
  average_fill_price: string;
  status: OrderStatus;
  source: string;
  reject_reason: string;
  created_at: string;
  client_order_id: string;
}

export interface Trade {
  id: string;
  order_id: string;
  symbol: string;
  side: OrderSide;
  quantity: number;
  price: string;
  gross_value: string;
  total_charges: string;
  net_cash_flow: string;
  filled_at: string;
}

export interface LedgerEntry {
  id: number;
  entry_type: string;
  amount: string;
  balance_after: string;
  description: string;
  created_at: string;
}

export interface Instrument {
  id: number;
  exchange: string;
  symbol: string;
  instrument_type: string;
  lot_size: number;
  tick_size: string;
  underlying: string;
  expiry: string;
  strike: string;
  option_type: string;
}

export interface RMSSettings {
  account_id: string;
  max_daily_loss_amount: string;
  max_daily_loss_pct: string;
  max_open_positions: number;
  max_capital_per_trade: string;
  auto_square_off_enabled: boolean;
  auto_square_off_time: string;
}

export interface KillSwitchState {
  user: { is_active: boolean; reason: string | null; activated_at: string | null };
  accounts: { account_id: string; is_active: boolean; reason: string; activated_at: string | null }[];
}

export interface BrokerConnection {
  id: string;
  user_id: string;
  broker: "ZERODHA" | "DHAN";
  label: string;
  auth_status: string;
  token_status: "VALID" | "EXPIRED" | "NEEDS_LOGIN";
  token_issued_at: string | null;
  token_expires_at: string | null;
  created_at: string | null;
}

export interface Strategy {
  id: string;
  user_id: string;
  account_id: string;
  name: string;
  status: "DRAFT" | "ACTIVE" | "PAUSED" | "ARCHIVED";
  engine: string;
  paused_reason: string;
  definition: unknown;
  created_at: string;
  updated_at: string;
}

export interface Candle {
  time: number; // unix seconds
  open: number;
  high: number;
  low: number;
  close: number;
  volume?: number;
}

export interface PlaceOrderInput {
  user_id: string;
  account_id: string;
  instrument_id: number;
  side: OrderSide;
  order_type: OrderType;
  product_type: ProductType;
  validity: "DAY" | "IOC";
  quantity: number;
  price?: string;
  trigger_price?: string;
  protection_price?: string;
  ltp: string;
  client_order_id?: string;
}

export interface PlaceOrderResult {
  orders: { id: string; client_order_id: string; broker_order_id: string; status: string; quantity: number }[];
  rejected: boolean;
  reject_reason: string;
  correlation_id: string;
  rms_code: string;
}

// quant-py
export interface TearsheetMetrics {
  total_return: string;
  total_return_pct: string;
  cagr_pct: string | null;
  sharpe: string | null;
  sortino: string | null;
  max_drawdown: string;
  max_drawdown_pct: string;
  win_rate_pct: string;
  profit_factor: string | null;
  total_trades: number;
  winning_trades: number;
  losing_trades: number;
  total_charges: string;
  final_equity: string;
  expectancy?: string | null;
  calmar?: string | null;
  max_consecutive_wins?: number;
  max_consecutive_losses?: number;
}

export interface BacktestTrade {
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
}

export interface EquityPoint {
  seq: number;
  ts: string;
  equity: string;
  cash: string;
  drawdown: string;
  drawdown_pct: string;
}

export interface BacktestResponse {
  run_id: string;
  status: string;
  metrics: TearsheetMetrics;
  equity_curve: EquityPoint[];
  trades: BacktestTrade[];
}

export interface PineParseResponse {
  strategy_dsl: Record<string, unknown> | null;
  warnings: string[];
  unsupported: string[];
}
