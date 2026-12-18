"""Tests for tearsheet metrics computation."""

from __future__ import annotations

from datetime import datetime, timezone
from decimal import Decimal

import pytest

from app.schema import TradeDirection, TradeLedgerEntry
from app.tearsheet import compute_tearsheet_metrics


def _make_trade(trade_no, direction, qty, entry_price, exit_price, charges=Decimal("1")):
    gross = (
        (exit_price - entry_price) * Decimal(qty)
        if direction == TradeDirection.LONG
        else (entry_price - exit_price) * Decimal(qty)
    )
    return TradeLedgerEntry(
        trade_no=trade_no,
        direction=direction,
        quantity=qty,
        entry_time=datetime(2026, 12, 17, 9, 30, tzinfo=timezone.utc),
        entry_price=entry_price,
        exit_time=datetime(2026, 12, 17, 10, 0, tzinfo=timezone.utc),
        exit_price=exit_price,
        gross_pnl=gross,
        charges=charges,
        net_pnl=gross - charges,
    )


def _make_equity_point(seq, equity, ts=None):
    if ts is None:
        ts = datetime(2026, 12, 17, 9, 15, tzinfo=timezone.utc)
    return {
        "seq": seq,
        "ts": ts,
        "equity": equity,
        "cash": equity,
        "drawdown": Decimal("0"),
        "drawdown_pct": Decimal("0"),
    }


def test_zero_trades():
    metrics = compute_tearsheet_metrics([], Decimal("100000"), [])
    assert metrics.total_trades == 0
    assert metrics.winning_trades == 0
    assert metrics.losing_trades == 0
    assert metrics.win_rate_pct == Decimal("0")
    assert metrics.profit_factor is None
    assert metrics.total_return == Decimal("0")
    assert metrics.total_return_pct == Decimal("0")
    assert metrics.final_equity == Decimal("100000")
    assert metrics.max_drawdown == Decimal("0")


def test_all_wins():
    trades = [
        _make_trade(1, TradeDirection.LONG, 10, Decimal("100"), Decimal("110")),
        _make_trade(2, TradeDirection.LONG, 10, Decimal("100"), Decimal("105")),
    ]
    equity = [_make_equity_point(0, Decimal("100000")),
              _make_equity_point(1, Decimal("100147"))]
    metrics = compute_tearsheet_metrics(trades, Decimal("100000"), equity)
    assert metrics.winning_trades == 2
    assert metrics.losing_trades == 0
    assert metrics.win_rate_pct == Decimal("100")
    assert metrics.profit_factor is None
    assert metrics.total_trades == 2


def test_all_losses():
    trades = [
        _make_trade(1, TradeDirection.LONG, 10, Decimal("100"), Decimal("90")),
    ]
    equity = [_make_equity_point(0, Decimal("100000")),
              _make_equity_point(1, Decimal("99899"))]
    metrics = compute_tearsheet_metrics(trades, Decimal("100000"), equity)
    assert metrics.winning_trades == 0
    assert metrics.losing_trades == 1
    assert metrics.win_rate_pct == Decimal("0")
    assert metrics.profit_factor == Decimal("0")


def test_mixed_trades():
    trades = [
        _make_trade(1, TradeDirection.LONG, 10, Decimal("100"), Decimal("110")),
        _make_trade(2, TradeDirection.LONG, 10, Decimal("100"), Decimal("90")),
        _make_trade(3, TradeDirection.LONG, 10, Decimal("100"), Decimal("105")),
    ]
    equity = [
        _make_equity_point(0, Decimal("100000")),
        _make_equity_point(1, Decimal("100099")),
        _make_equity_point(2, Decimal("99998")),
        _make_equity_point(3, Decimal("100047")),
    ]
    metrics = compute_tearsheet_metrics(trades, Decimal("100000"), equity)
    assert metrics.total_trades == 3
    assert metrics.winning_trades == 2
    assert metrics.losing_trades == 1
    # 2/3 * 100 = 66.666... rounded to 4dp
    assert metrics.win_rate_pct == Decimal("66.6667")
    assert metrics.profit_factor > 0


def test_max_drawdown_from_equity_curve():
    trades = []
    equity = [
        _make_equity_point(0, Decimal("100000")),
        _make_equity_point(1, Decimal("105000")),
        _make_equity_point(2, Decimal("102000")),
        _make_equity_point(3, Decimal("95000")),
        _make_equity_point(4, Decimal("98000")),
    ]
    metrics = compute_tearsheet_metrics(trades, Decimal("100000"), equity)
    assert metrics.max_drawdown == Decimal("10000")
    # 10000/105000 * 100 = 9.5238... rounded to 4dp
    assert metrics.max_drawdown_pct == Decimal("9.5238")


def test_charges_summed():
    trades = [
        _make_trade(1, TradeDirection.LONG, 10, Decimal("100"), Decimal("110"), charges=Decimal("2")),
        _make_trade(2, TradeDirection.LONG, 10, Decimal("100"), Decimal("90"), charges=Decimal("3")),
    ]
    metrics = compute_tearsheet_metrics(trades, Decimal("100000"), [])
    assert metrics.total_charges == Decimal("5")


def test_expectancy_and_consecutive():
    """Expectancy = mean net P&L; consecutive runs tracked."""
    trades = [
        _make_trade(1, TradeDirection.LONG, 10, Decimal("100"), Decimal("110")),  # win
        _make_trade(2, TradeDirection.LONG, 10, Decimal("100"), Decimal("105")),  # win
        _make_trade(3, TradeDirection.LONG, 10, Decimal("100"), Decimal("90")),   # loss
        _make_trade(4, TradeDirection.LONG, 10, Decimal("100"), Decimal("95")),   # loss
        _make_trade(5, TradeDirection.LONG, 10, Decimal("100"), Decimal("85")),   # loss
    ]
    metrics = compute_tearsheet_metrics(trades, Decimal("100000"), [])
    total_net = sum(t.net_pnl for t in trades)
    assert metrics.expectancy == (total_net / Decimal(5)).quantize(Decimal("0.0001"))
    assert metrics.max_consecutive_wins == 2
    assert metrics.max_consecutive_losses == 3
