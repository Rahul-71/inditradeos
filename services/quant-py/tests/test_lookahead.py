"""Explicit zero-lookahead tests: a signal on candle t must fill at t+1 open."""

from __future__ import annotations

from datetime import date, datetime, timedelta, timezone
from decimal import Decimal

import polars as pl
import pytest

from app.engine import BacktestEngine
from app.schema import BacktestRequest, StrategyDSL


def _candles(rows):
    """rows: list of (open, high, low, close)."""
    base = datetime(2026, 12, 17, 9, 15, tzinfo=timezone.utc)
    return pl.DataFrame(
        [
            {
                "bucket_start": base + timedelta(minutes=i),
                "open": o,
                "high": h,
                "low": l,
                "close": c,
                "volume": 1000,
            }
            for i, (o, h, l, c) in enumerate(rows)
        ]
    )


def _request(slippage_bps=0, exits=None):
    dsl = StrategyDSL(
        name="lookahead",
        instrument_type="EQ",
        product_type="CNC",  # no MIS square-off interference
        exchange="NSE",
        timeframe="1m",
        indicators=[],
        entry_conditions=[{"kind": "GT", "left": "close", "right": "", "value": Decimal("0")}],
        exits=exits,
        position_sizing={"kind": "FIXED_QTY", "value": 1},
        slippage_bps=slippage_bps,
        mis_square_off=False,
    )
    return BacktestRequest(
        name="lookahead",
        instrument_id=1,
        timeframe="1m",
        start_date=date(2026, 12, 17),
        end_date=date(2026, 12, 17),
        initial_capital=Decimal("100000"),
        strategy_dsl=dsl,
    )


def test_entry_fills_at_next_candle_open_not_signal_close():
    """Signal on candle 0 close -> entry at candle 1 open (101), never candle 0 close (100.4)."""
    df = _candles(
        [
            (100.0, 100.5, 99.5, 100.4),  # candle 0: signal here (close 100.4)
            (101.0, 101.5, 100.5, 101.2),  # candle 1: entry at open 101.0
            (102.0, 102.5, 101.5, 102.2),
            (103.0, 103.5, 102.5, 103.2),
        ]
    )
    engine = BacktestEngine(_request(), df, "TEST", 1)
    trades, _ = engine.run()
    assert len(trades) == 1
    t = trades[0]
    assert t.entry_price == Decimal("101.0000"), f"entry must be candle 1 open, got {t.entry_price}"
    assert t.entry_price != Decimal("100.4000"), "must not fill at signal candle close"


def test_slippage_applied_to_next_open():
    """5 bps slippage on a buy adds to the next open: 100 * (1 + 0.0005) = 100.05."""
    df = _candles(
        [
            (100.0, 100.5, 99.5, 100.4),
            (100.0, 100.5, 99.5, 100.2),  # entry at open 100 with 5 bps slippage
            (100.0, 100.5, 99.5, 100.2),
        ]
    )
    engine = BacktestEngine(_request(slippage_bps=5), df, "TEST", 1)
    trades, _ = engine.run()
    assert len(trades) == 1
    assert trades[0].entry_price == Decimal("100.0500"), trades[0].entry_price


def test_intrabar_sl_wins_when_both_touched():
    """Both SL and target inside one candle -> SL exit (conservative)."""
    # Entry at candle 1 open = 100. SL 2% -> 98, target 4% -> 104.
    # Candle 2 range 97..105 touches both; SL must win.
    df = _candles(
        [
            (100.0, 100.2, 99.8, 100.0),
            (100.0, 100.2, 99.8, 100.0),
            (100.0, 105.0, 97.0, 100.0),  # both SL and target hit
        ]
    )
    engine = BacktestEngine(
        _request(exits={"stop_loss_pct": Decimal("2"), "target_pct": Decimal("4")}), df, "TEST", 1
    )
    trades, _ = engine.run()
    assert len(trades) == 1
    t = trades[0]
    assert t.exit_price == Decimal("98.0000"), f"SL must win, got exit {t.exit_price}"
    assert t.net_pnl < 0


def test_target_only_hit_exits_at_target():
    """Candle touches target but not SL -> target exit."""
    df = _candles(
        [
            (100.0, 100.2, 99.8, 100.0),
            (100.0, 100.2, 99.8, 100.0),
            (100.0, 105.0, 99.5, 100.0),  # only target (104) touched
        ]
    )
    engine = BacktestEngine(
        _request(exits={"stop_loss_pct": Decimal("2"), "target_pct": Decimal("4")}), df, "TEST", 1
    )
    trades, _ = engine.run()
    assert len(trades) == 1
    assert trades[0].exit_price == Decimal("104.0000"), trades[0].exit_price
    assert trades[0].net_pnl > 0
