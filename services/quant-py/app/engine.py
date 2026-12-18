"""Anti-lookahead backtesting engine.

Core rule: a signal evaluated on candle t close executes on candle t+1 open
(with configurable slippage). Intra-bar risk is conservative: if both SL and
Target are touched in the same candle's high/low range, SL is assumed hit
first. MIS positions are auto-squared-off at 15:15 IST each trading day.

All money calculations use Decimal for exact parity with oms-go.
"""

from __future__ import annotations

from datetime import datetime, timezone
from decimal import Decimal, ROUND_DOWN
from typing import Any, Optional

import polars as pl
from zoneinfo import ZoneInfo

from .charges import FeeSchedule, calculate, default_indian_fee_schedule
from .indicators import compute_indicators
from .schema import (
    Exchange,
    InstrumentType,
    ProductType,
    Side,
    TradeDirection,
    TradeLedgerEntry,
)

IST = ZoneInfo("Asia/Kolkata")
ZERO = Decimal("0")
ONE = Decimal("1")
HUNDRED = Decimal("100")
TEN_THOUSAND = Decimal("10000")


def _to_ist(ts: Any) -> datetime:
    """Convert a timestamp to IST-aware datetime."""
    if isinstance(ts, str):
        ts = datetime.fromisoformat(ts.replace("Z", "+00:00"))
    if ts.tzinfo is None:
        ts = ts.replace(tzinfo=timezone.utc)
    return ts.astimezone(IST)


def _is_mis_square_off_time(ts: datetime) -> bool:
    """True if the timestamp is at or after 15:15 IST on a trading day."""
    ist_ts = _to_ist(ts)
    return ist_ts.hour == 15 and ist_ts.minute >= 15


class BacktestEngine:
    def __init__(
        self,
        request,
        candles_df: pl.DataFrame,
        instrument_symbol: str,
        instrument_id: int,
        lot_size: int = 1,
        tick_size: Decimal = Decimal("0.05"),
        freeze_quantity: int = 0,
    ):
        self.request = request
        self.dsl = request.strategy_dsl
        self.instrument_symbol = instrument_symbol
        self.instrument_id = instrument_id
        self.lot_size = lot_size
        self.tick_size = tick_size
        self.freeze_quantity = freeze_quantity
        self.schedule = default_indian_fee_schedule()

        # State
        self.capital = request.initial_capital
        self.cash = request.initial_capital
        self.position_qty: int = 0
        self.position_side: Optional[Side] = None
        self.position_entry_price: Decimal = ZERO
        self.position_entry_time: Optional[datetime] = None
        self.trades: list[TradeLedgerEntry] = []
        self.equity_points: list[dict] = []
        self.trade_no = 0
        self._pending_entry: Optional[dict] = None  # entry to execute at next open
        self._peak_equity: Decimal = ZERO
        self._prev_values: dict[str, Decimal] = {}  # previous candle values for crossover

        # Pre-compute indicators
        self.df = compute_indicators(candles_df, [i.model_dump() for i in self.dsl.indicators])
        self._n = len(self.df)

    def run(self):
        """Run the backtest. Returns (trades, equity_points)."""
        if self._n == 0:
            return [], []

        rows = self.df.iter_rows(named=True)

        for i, row in enumerate(rows):
            ts = row["bucket_start"]
            close = Decimal(str(row["close"]))
            high = Decimal(str(row["high"]))
            low = Decimal(str(row["low"]))
            open_price = Decimal(str(row["open"]))

            # --- 1. Process pending entry from previous candle (t -> t+1 open) ---
            if self._pending_entry is not None and self.position_qty == 0:
                self._execute_entry(row)
                self._pending_entry = None

            # --- 2. Exit checks for open position (intra-bar, conservative SL-first) ---
            if self.position_qty > 0:
                exit_price, exit_reason = self._check_exit(high, low, close, row)
                if exit_price is not None:
                    self._close_position(exit_price, ts, exit_reason)
                    self._record_equity(i, ts, close)
                    self._update_prev_values(row)
                    continue

            # --- 3. MIS square-off at 15:15 IST ---
            if (
                self.dsl.product_type == "MIS"
                and self.dsl.mis_square_off
                and self.position_qty > 0
                and _is_mis_square_off_time(ts)
            ):
                self._close_position(close, ts, "MIS_SQUARE_OFF")
                self._record_equity(i, ts, close)
                self._update_prev_values(row)
                continue

            # --- 4. Evaluate entry signal on candle t close ---
            if self.position_qty == 0 and self._pending_entry is None:
                signal = self._evaluate_signal(row, i)
                if signal is not None:
                    self._pending_entry = {
                        "side": signal,
                        "signal_ts": ts,
                        "signal_close": close,
                    }

            # --- 5. Record equity point ---
            self._record_equity(i, ts, close)
            self._update_prev_values(row)

        # --- End of data: close any open position at last close ---
        if self.position_qty > 0:
            last_row = self.df.row(self._n - 1, named=True)
            last_close = Decimal(str(last_row["close"]))
            last_ts = last_row["bucket_start"]
            self._close_position(last_close, last_ts, "END_OF_DATA")

        return self.trades, self.equity_points

    def _check_exit(self, high, low, close, row):
        """Check if SL or Target is hit. Conservative: SL first if both."""
        if self.dsl.exits is None:
            return None, None

        entry = self.position_entry_price
        side = self.position_side

        sl_price = None
        target_price = None

        if self.dsl.exits.stop_loss_pct is not None:
            sl_pct = self.dsl.exits.stop_loss_pct / HUNDRED
            if side == Side.BUY:
                sl_price = entry * (ONE - sl_pct)
            else:
                sl_price = entry * (ONE + sl_pct)

        if self.dsl.exits.target_pct is not None:
            target_pct = self.dsl.exits.target_pct / HUNDRED
            if side == Side.BUY:
                target_price = entry * (ONE + target_pct)
            else:
                target_price = entry * (ONE - target_pct)

        sl_hit = False
        target_hit = False

        if side == Side.BUY:
            if sl_price is not None and low <= sl_price:
                sl_hit = True
            if target_price is not None and high >= target_price:
                target_hit = True
        else:
            if sl_price is not None and high >= sl_price:
                sl_hit = True
            if target_price is not None and low <= target_price:
                target_hit = True

        if sl_hit:
            return sl_price, "STOP_LOSS"
        if target_hit:
            return target_price, "TARGET"

        return None, None

    def _evaluate_signal(self, row, idx):
        """Evaluate entry conditions on candle t close. Returns side or None."""
        if not self.dsl.entry_conditions:
            return None

        def get_val(ref):
            if ref in ("close", "open", "high", "low", "typical"):
                col = "typical" if ref == "typical" else ref
                return Decimal(str(row.get(col, 0)))
            val = row.get(ref)
            if val is None:
                return None
            return Decimal(str(val))

        for cond in self.dsl.entry_conditions:
            left_val = get_val(cond.left)
            if cond.value is not None:
                right_val = cond.value
            else:
                right_val = get_val(cond.right)

            if left_val is None or right_val is None:
                return None

            cond_met = self._check_condition(cond, cond.kind, left_val, right_val, idx)
            if not cond_met:
                return None

        return Side.BUY

    def _check_condition(self, cond, kind, left, right, idx):
        """Check a condition. For crossover kinds, uses previous-bar values."""
        left_ref = cond.left
        right_ref = cond.right if hasattr(cond, "right") and cond.right else cond.left

        if kind == "CROSSES_ABOVE":
            # left crossed above right: left > right now AND left <= right before
            if left <= right:
                return False
            prev_left = self._get_prev_value(left_ref, idx)
            prev_right = self._get_prev_value(right_ref, idx)
            if prev_left is None:
                return True  # First bar with data, treat as cross if above
            if prev_right is None:
                return left > right
            return prev_left <= prev_right and left > right
        if kind == "CROSSES_BELOW":
            if left >= right:
                return False
            prev_left = self._get_prev_value(left_ref, idx)
            prev_right = self._get_prev_value(right_ref, idx)
            if prev_left is None:
                return True
            if prev_right is None:
                return left < right
            return prev_left >= prev_right and left < right
        if kind == "GT":
            return left > right
        if kind == "LT":
            return left < right
        if kind == "GTE":
            return left >= right
        if kind == "LTE":
            return left <= right
        return False

    def _get_prev_value(self, ref, idx):
        """Get the previous value of a reference (indicator or price column)."""
        if idx == 0:
            return None
        # Check stored prev values
        if ref in self._prev_values:
            return self._prev_values[ref]
        # Otherwise, look up from the dataframe
        prev_row = self.df.row(idx - 1, named=True)
        if ref in ("close", "open", "high", "low", "typical"):
            col = "typical" if ref == "typical" else ref
            val = prev_row.get(col)
        else:
            val = prev_row.get(ref)
        if val is None:
            return None
        return Decimal(str(val))

    def _update_prev_values(self, row):
        """Store previous candle values for crossover detection."""
        for cond in self.dsl.entry_conditions:
            for ref in (cond.left, cond.right):
                if ref and ref not in ("", ):
                    val = row.get(ref)
                    if val is not None:
                        self._prev_values[ref] = Decimal(str(val))
        # Also store price columns
        for col in ("close", "open", "high", "low"):
            if col in row:
                self._prev_values[col] = Decimal(str(row[col]))

    def _execute_entry(self, row):
        """Execute a pending entry at the current candle's open (t+1 from signal)."""
        pending = self._pending_entry
        if pending is None:
            return

        open_price = Decimal(str(row["open"]))
        slippage = Decimal(self.dsl.slippage_bps) / TEN_THOUSAND

        side = pending["side"]
        if side == Side.BUY:
            entry_price = open_price * (ONE + slippage)
        else:
            entry_price = open_price * (ONE - slippage)

        entry_price = entry_price.quantize(Decimal("0.0001"), rounding=ROUND_DOWN)

        quantity = self._compute_quantity(entry_price)
        if quantity <= 0:
            return

        if self.freeze_quantity > 0 and quantity > self.freeze_quantity:
            quantity = self.freeze_quantity

        entry_charges = calculate(
            self.schedule,
            Exchange(self.dsl.exchange),
            InstrumentType(self.dsl.instrument_type),
            ProductType(self.dsl.product_type),
            side,
            entry_price,
            quantity,
        )

        trade_value = entry_price * Decimal(quantity)
        total_cost = trade_value + entry_charges.total_charges
        if total_cost > self.cash:
            return

        self.cash -= total_cost
        self.position_qty = quantity
        self.position_side = side
        self.position_entry_price = entry_price
        self.position_entry_time = row["bucket_start"]

    def _compute_quantity(self, price):
        sizing = self.dsl.position_sizing
        if sizing.kind == "FIXED_QTY":
            return int(sizing.value)
        if sizing.kind == "PCT_CAPITAL":
            pct = sizing.value / HUNDRED
            alloc = self.cash * pct
            qty = (alloc / price).quantize(Decimal("1"), rounding=ROUND_DOWN)
            if self.lot_size > 1:
                qty = (qty // Decimal(self.lot_size)) * Decimal(self.lot_size)
            return int(qty)
        if sizing.kind == "LOT_MULTIPLE":
            lot = Decimal(sizing.lot_size or 1)
            pct = sizing.value / HUNDRED
            alloc = self.cash * pct
            lots = (alloc / (price * lot)).quantize(Decimal("1"), rounding=ROUND_DOWN)
            return int(lots * lot)
        return 0

    def _close_position(self, exit_price, exit_ts, reason):
        """Close the open position and record the trade."""
        if self.position_qty == 0:
            return

        side = self.position_side
        entry_price = self.position_entry_price
        qty = self.position_qty
        entry_ts = self.position_entry_time

        slippage = Decimal(self.dsl.slippage_bps) / TEN_THOUSAND
        if side == Side.BUY:
            exit_price_exec = exit_price * (ONE - slippage)
            gross_pnl = (exit_price_exec - entry_price) * Decimal(qty)
        else:
            exit_price_exec = exit_price * (ONE + slippage)
            gross_pnl = (entry_price - exit_price_exec) * Decimal(qty)

        exit_price_exec = exit_price_exec.quantize(Decimal("0.0001"), rounding=ROUND_DOWN)
        gross_pnl = gross_pnl.quantize(Decimal("0.0001"), rounding=ROUND_DOWN)

        exit_charges = calculate(
            self.schedule,
            Exchange(self.dsl.exchange),
            InstrumentType(self.dsl.instrument_type),
            ProductType(self.dsl.product_type),
            side,
            exit_price_exec,
            qty,
        )
        entry_charges = calculate(
            self.schedule,
            Exchange(self.dsl.exchange),
            InstrumentType(self.dsl.instrument_type),
            ProductType(self.dsl.product_type),
            side,
            entry_price,
            qty,
        )

        total_charges = entry_charges.total_charges + exit_charges.total_charges
        net_pnl = (gross_pnl - total_charges).quantize(Decimal("0.0001"), rounding=ROUND_DOWN)

        trade_value = exit_price_exec * Decimal(qty)
        self.cash += trade_value + net_pnl

        self.trade_no += 1
        direction = TradeDirection.LONG if side == Side.BUY else TradeDirection.SHORT

        self.trades.append(
            TradeLedgerEntry(
                trade_no=self.trade_no,
                direction=direction,
                quantity=qty,
                entry_time=entry_ts,
                entry_price=entry_price,
                exit_time=_to_ist(exit_ts),
                exit_price=exit_price_exec,
                gross_pnl=gross_pnl,
                charges=total_charges,
                net_pnl=net_pnl,
            )
        )

        self.position_qty = 0
        self.position_side = None
        self.position_entry_price = ZERO
        self.position_entry_time = None

    def _record_equity(self, idx, ts, close):
        """Record equity curve point after processing candle."""
        if self.position_qty > 0:
            if self.position_side == Side.BUY:
                unrealized = (close - self.position_entry_price) * Decimal(self.position_qty)
            else:
                unrealized = (self.position_entry_price - close) * Decimal(self.position_qty)
            equity = self.cash + self.position_entry_price * Decimal(self.position_qty) + unrealized
        else:
            equity = self.cash

        if equity > self._peak_equity:
            self._peak_equity = equity
        drawdown = self._peak_equity - equity
        drawdown_pct = (drawdown / self._peak_equity * HUNDRED) if self._peak_equity > 0 else ZERO

        self.equity_points.append(
            {
                "seq": idx,
                "ts": _to_ist(ts),
                "equity": equity,
                "cash": self.cash,
                "drawdown": drawdown,
                "drawdown_pct": drawdown_pct,
            }
        )


def run_backtest(request, candles_df, instrument_symbol, instrument_id,
                 lot_size=1, tick_size=Decimal("0.05"), freeze_quantity=0):
    engine = BacktestEngine(
        request=request,
        candles_df=candles_df,
        instrument_symbol=instrument_symbol,
        instrument_id=instrument_id,
        lot_size=lot_size,
        tick_size=tick_size,
        freeze_quantity=freeze_quantity,
    )
    return engine.run()
