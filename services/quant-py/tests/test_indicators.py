"""Tests for technical indicator computation."""

from __future__ import annotations

from decimal import Decimal
from datetime import datetime, timedelta, timezone

import polars as pl
import pytest

from app.indicators import compute_indicators


def _sample_df(n=50, start_price=100.0):
    base = datetime(2026, 12, 17, 9, 15, tzinfo=timezone.utc)
    rows = []
    for i in range(n):
        ts = base + timedelta(minutes=i)
        price = start_price + i * 0.2
        rows.append(
            {
                "bucket_start": ts,
                "open": price,
                "high": price + 0.5,
                "low": price - 0.5,
                "close": price + 0.1,
                "volume": 1000,
            }
        )
    return pl.DataFrame(rows)


def test_ema_computation():
    df = _sample_df()
    result = compute_indicators(df, [{"kind": "EMA", "period": 10, "column": "close"}])
    assert "ema_10" in result.columns
    assert len(result) == len(df)


def test_sma_computation():
    df = _sample_df()
    result = compute_indicators(df, [{"kind": "SMA", "period": 10, "column": "close"}])
    assert "sma_10" in result.columns
    # First 9 rows should be null (rolling mean needs 10 values)
    assert result["sma_10"].null_count() >= 9


def test_rsi_computation():
    df = _sample_df()
    result = compute_indicators(df, [{"kind": "RSI", "period": 14, "column": "close"}])
    assert "rsi_14" in result.columns
    valid_rsi = result["rsi_14"].drop_nulls()
    if len(valid_rsi) > 0:
        assert valid_rsi.min() >= 0
        assert valid_rsi.max() <= 100


def test_vwap_computation():
    df = _sample_df()
    result = compute_indicators(df, [{"kind": "VWAP"}])
    assert "vwap" in result.columns


def test_atr_computation():
    df = _sample_df()
    result = compute_indicators(df, [{"kind": "ATR", "period": 14, "column": "close"}])
    assert "atr_14" in result.columns


def test_supertrend_computation():
    df = _sample_df()
    result = compute_indicators(
        df, [{"kind": "SUPER_TREND", "period": 10, "multiplier": Decimal("3.0")}]
    )
    st_cols = [c for c in result.columns if "supertrend" in c]
    assert len(st_cols) >= 1


def test_macd_computation():
    df = _sample_df()
    result = compute_indicators(
        df, [{"kind": "MACD", "fast": 12, "slow": 26, "signal": 9, "column": "close"}]
    )
    assert "macd_line" in result.columns
    assert "macd_signal_9" in result.columns
    assert "macd_histogram" in result.columns


def test_bollinger_bands_computation():
    df = _sample_df()
    result = compute_indicators(
        df, [{"kind": "BOLLINGER_BANDS", "period": 20, "std_dev": Decimal("2.0")}]
    )
    assert "bb_upper" in result.columns
    assert "bb_lower" in result.columns


def test_empty_dataframe():
    df = pl.DataFrame()
    result = compute_indicators(df, [{"kind": "EMA", "period": 10}])
    assert len(result) == 0
