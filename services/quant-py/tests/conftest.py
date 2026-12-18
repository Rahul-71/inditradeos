"""Pytest configuration and shared fixtures for quant-py tests."""

from __future__ import annotations

from datetime import date, datetime, timezone

import polars as pl
import pytest
from decimal import Decimal

from app.charges import default_indian_fee_schedule, calculate
from app.schema import (
    BacktestRequest,
    Exchange,
    InstrumentType,
    ProductType,
    Side,
    StrategyDSL,
)


@pytest.fixture
def fee_schedule():
    return default_indian_fee_schedule()


@pytest.fixture
def sample_candles():
    """Generate a small set of 1-minute candles for testing."""
    rows = []
    base = datetime(2026, 12, 17, 9, 15, tzinfo=timezone.utc)
    price = 100.0
    for i in range(100):
        o = price + (i % 5) * 0.1
        h = o + 0.5
        l = o - 0.5
        c = o + 0.2
        rows.append(
            {
                "bucket_start": base.replace(minute=base.minute + i),
                "open": o,
                "high": h,
                "low": l,
                "close": c,
                "volume": 1000 + i * 10,
            }
        )
    return pl.DataFrame(rows)


@pytest.fixture
def trending_candles():
    """Candles with a clear uptrend for EMA crossover testing."""
    rows = []
    base = datetime(2026, 12, 17, 9, 15, tzinfo=timezone.utc)
    price = 100.0
    for i in range(200):
        # Steady uptrend with some noise
        price = 100.0 + i * 0.5 + (i % 3) * 0.2
        o = price
        h = price + 1.0
        l = price - 1.0
        c = price + 0.5
        rows.append(
            {
                "bucket_start": base.replace(minute=base.minute + i),
                "open": o,
                "high": h,
                "low": l,
                "close": c,
                "volume": 1000,
            }
        )
    return pl.DataFrame(rows)


@pytest.fixture
def sample_dsl():
    return StrategyDSL(
        name="test_strategy",
        instrument_type=InstrumentType.EQ,
        product_type=ProductType.MIS,
        exchange=Exchange.NSE,
        timeframe="1m",
        indicators=[
            {"kind": "EMA", "period": 10, "column": "close"},
            {"kind": "EMA", "period": 20, "column": "close"},
        ],
        entry_conditions=[
            {"kind": "CROSSES_ABOVE", "left": "ema_10", "right": "ema_20"},
        ],
        exit_conditions=[
            {"kind": "CROSSES_BELOW", "left": "ema_10", "right": "ema_20"},
        ],
        exits={
            "stop_loss_pct": Decimal("2.0"),
            "target_pct": Decimal("4.0"),
        },
        position_sizing={"kind": "FIXED_QTY", "value": 10},
        slippage_bps=5,
        mis_square_off=True,
    )


@pytest.fixture
def sample_request(sample_dsl):
    return BacktestRequest(
        name="test_backtest",
        instrument_id=1,
        timeframe="1m",
        start_date=date(2026, 12, 17),
        end_date=date(2026, 12, 17),
        initial_capital=Decimal("100000"),
        strategy_dsl=sample_dsl,
    )
