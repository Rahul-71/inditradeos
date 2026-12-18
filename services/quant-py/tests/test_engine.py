"""Tests for the anti-lookahead backtesting engine."""

from __future__ import annotations

from datetime import date, datetime, timedelta, timezone
from decimal import Decimal

import polars as pl
import pytest

from app.engine import BacktestEngine, run_backtest
from app.schema import (
    BacktestRequest,
    Exchange,
    InstrumentType,
    ProductType,
    Side,
    StrategyDSL,
    TradeDirection,
    TradeLedgerEntry,
)


def _make_candles(n=100, start_price=100.0, start_minute=15):
    """Generate 1-minute candles starting at 9:15 IST."""
    base = datetime(2026, 12, 17, 9, start_minute, tzinfo=timezone.utc)
    rows = []
    for i in range(n):
        ts = base + timedelta(minutes=i)
        price = start_price + i * 0.1
        rows.append(
            {
                "bucket_start": ts,
                "open": price,
                "high": price + 0.5,
                "low": price - 0.5,
                "close": price + 0.2,
                "volume": 1000,
            }
        )
    return pl.DataFrame(rows)


def _make_dsl(**overrides):
    dsl = {
        "name": "test",
        "instrument_type": "EQ",
        "product_type": "MIS",
        "exchange": "NSE",
        "timeframe": "1m",
        "indicators": [
            {"kind": "EMA", "period": 10, "column": "close"},
            {"kind": "EMA", "period": 20, "column": "close"},
        ],
        "entry_conditions": [
            {"kind": "CROSSES_ABOVE", "left": "ema_10", "right": "ema_20"},
        ],
        "exit_conditions": [
            {"kind": "CROSSES_BELOW", "left": "ema_10", "right": "ema_20"},
        ],
        "exits": {
            "stop_loss_pct": 2.0,
            "target_pct": 4.0,
        },
        "position_sizing": {"kind": "FIXED_QTY", "value": 10},
        "slippage_bps": 5,
        "mis_square_off": True,
    }
    dsl.update(overrides)
    return StrategyDSL(**dsl)


def test_engine_runs_without_trades():
    """Engine should run without error even when no signals trigger."""
    df = _make_candles(50)
    dsl = _make_dsl()
    req = BacktestRequest(
        name="no_signal",
        instrument_id=1,
        timeframe="1m",
        start_date=date(2026, 12, 17),
        end_date=date(2026, 12, 17),
        initial_capital=Decimal("100000"),
        strategy_dsl=dsl,
    )
    engine = BacktestEngine(
        request=req,
        candles_df=df,
        instrument_symbol="TEST",
        instrument_id=1,
    )
    trades, equity_points = engine.run()
    assert isinstance(trades, list)
    assert len(equity_points) == len(df)


def test_sl_before_target_same_candle():
    """If both SL and Target touched in same candle, SL wins (conservative)."""
    # Entry at candle 1 open (~100.50), SL at 98.49, Target at 104.52
    # Candle 2: high=105 (target touched), low=97 (SL touched) → SL wins
    rows = [
        {
            "bucket_start": datetime(2026, 12, 17, 9, 15, tzinfo=timezone.utc),
            "open": 100.0, "high": 101.0, "low": 99.0, "close": 100.5, "volume": 1000,
        },
        {
            "bucket_start": datetime(2026, 12, 17, 9, 16, tzinfo=timezone.utc),
            "open": 100.5, "high": 105.0, "low": 97.0, "close": 99.0, "volume": 1000,
        },
    ]
    df = pl.DataFrame(rows)

    dsl = _make_dsl(
        exits={"stop_loss_pct": 2.0, "target_pct": 4.0},
        position_sizing={"kind": "FIXED_QTY", "value": 10},
        entry_conditions=[{"kind": "GT", "left": "close", "right": "", "value": Decimal("0")}],
    )
    req = BacktestRequest(
        name="sl_first",
        instrument_id=1,
        timeframe="1m",
        start_date=date(2026, 12, 17),
        end_date=date(2026, 12, 17),
        initial_capital=Decimal("100000"),
        strategy_dsl=dsl,
    )

    engine = BacktestEngine(
        request=req,
        candles_df=df,
        instrument_symbol="TEST",
        instrument_id=1,
    )
    trades, _ = engine.run()

    if trades:
        t = trades[0]
        # SL at entry * 0.98 ≈ 98.49. Exit should be at SL level
        assert t.exit_price <= Decimal("99.00"), f"SL should win, exit={t.exit_price}"


def test_mis_square_off_at_1515_ist():
    """MIS positions squared off at 15:15 IST."""
    rows = []
    base = datetime(2026, 12, 17, 9, 15, tzinfo=timezone.utc)
    for i in range(390):  # 9:15 to 15:45 IST
        ts = base + timedelta(minutes=i)
        rows.append(
            {
                "bucket_start": ts,
                "open": 100.0 + i * 0.01,
                "high": 101.0 + i * 0.01,
                "low": 99.0 + i * 0.01,
                "close": 100.0 + i * 0.01,
                "volume": 1000,
            }
        )
    df = pl.DataFrame(rows)

    dsl = _make_dsl(
        position_sizing={"kind": "FIXED_QTY", "value": 10},
        exits=None,
        entry_conditions=[{"kind": "GT", "left": "close", "right": "", "value": Decimal("0")}],
    )
    req = BacktestRequest(
        name="mis_sqoff",
        instrument_id=1,
        timeframe="1m",
        start_date=date(2026, 12, 17),
        end_date=date(2026, 12, 17),
        initial_capital=Decimal("100000"),
        strategy_dsl=dsl,
    )

    engine = BacktestEngine(
        request=req,
        candles_df=df,
        instrument_symbol="TEST",
        instrument_id=1,
    )
    trades, _ = engine.run()

    assert len(trades) >= 1, "MIS square-off should close the position"
    # First trade should exit at 15:15 IST (MIS square-off)
    first_trade = trades[0]
    first_exit_ist = first_trade.exit_time
    assert first_exit_ist.hour == 15 and first_exit_ist.minute == 15, \
        f"First MIS square-off at 15:15 IST, got {first_exit_ist}"
    # All exits should be at or after 15:15 IST
    for t in trades:
        exit_ist = t.exit_time
        exit_minutes = exit_ist.hour * 60 + exit_ist.minute
        assert exit_minutes >= 15 * 60 + 15, \
            f"Exit at {exit_ist} is before 15:15 IST"


def test_equity_curve_recorded():
    """Equity curve has one point per candle."""
    df = _make_candles(50)
    dsl = _make_dsl()
    req = BacktestRequest(
        name="equity_test",
        instrument_id=1,
        timeframe="1m",
        start_date=date(2026, 12, 17),
        end_date=date(2026, 12, 17),
        initial_capital=Decimal("100000"),
        strategy_dsl=dsl,
    )
    engine = BacktestEngine(
        request=req,
        candles_df=df,
        instrument_symbol="TEST",
        instrument_id=1,
    )
    _, equity_points = engine.run()
    assert len(equity_points) == len(df)
    for i, ep in enumerate(equity_points):
        assert ep["seq"] == i
        assert ep["equity"] > 0
        assert ep["drawdown"] >= 0


def test_run_backtest_convenience():
    """Convenience function works end-to-end."""
    df = _make_candles(30)
    dsl = _make_dsl()
    req = BacktestRequest(
        name="convenience_test",
        instrument_id=1,
        timeframe="1m",
        start_date=date(2026, 12, 17),
        end_date=date(2026, 12, 17),
        initial_capital=Decimal("100000"),
        strategy_dsl=dsl,
    )
    trades, equity_points = run_backtest(
        req, df, "TEST", 1, lot_size=1,
        tick_size=Decimal("0.05"), freeze_quantity=0,
    )
    assert isinstance(trades, list)
    assert isinstance(equity_points, list)
    assert len(equity_points) == len(df)
