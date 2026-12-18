"""Technical indicator computation using Polars (dependency-light, no fragile native builds).

All indicators operate on a Polars DataFrame with columns:
  open, high, low, close, volume, bucket_start (datetime)
and return a DataFrame with additional indicator columns.
"""

from __future__ import annotations

from decimal import Decimal
from typing import Optional

import polars as pl

# Polars expressions for common price columns
CLOSE = pl.col("close")
HIGH = pl.col("high")
LOW = pl.col("low")
OPEN = pl.col("open")
VOLUME = pl.col("volume")
TYPICAL = ((HIGH + LOW + CLOSE) / 3).alias("typical")


def _ema(series: pl.Expr, period: int) -> pl.Expr:
    return series.ewm_mean(span=period, adjust=False).alias(f"ema_{period}")


def _sma(series: pl.Expr, period: int) -> pl.Expr:
    return series.rolling_mean(window_size=period).alias(f"sma_{period}")


def compute_indicators(
    df: pl.DataFrame,
    indicators: list[dict],
) -> pl.DataFrame:
    """Compute a list of indicators on the candle DataFrame.

    Each indicator dict has: kind, period, column, multiplier, fast, slow,
    signal, std_dev (matching IndicatorSpec).
    Returns a DataFrame with indicator columns appended.
    """
    if df.is_empty():
        return df

    # Ensure typical price column exists for VWAP / typical-based indicators
    has_typical = "typical" in df.columns
    if not has_typical:
        df = df.with_columns(TYPICAL)

    exprs: list[pl.Expr] = []

    for ind in indicators:
        kind = ind["kind"]
        col_name = ind.get("column", "close")
        source = pl.col(col_name)

        if kind == "EMA":
            period = ind["period"]
            exprs.append(_ema(source, period))

        elif kind == "SMA":
            period = ind["period"]
            exprs.append(_sma(source, period))

        elif kind == "RSI":
            period = ind["period"]
            delta = source.diff()
            gain = pl.when(delta > 0).then(delta).otherwise(0.0)
            loss = pl.when(delta < 0).then(-delta).otherwise(0.0)
            avg_gain = gain.ewm_mean(alpha=1 / period, adjust=False)
            avg_loss = loss.ewm_mean(alpha=1 / period, adjust=False)
            rs = avg_gain / avg_loss
            rsi = 100 - (100 / (1 + rs))
            exprs.append(rsi.alias(f"rsi_{period}"))

        elif kind == "VWAP":
            # Cumulative VWAP: sum(typical * volume) / sum(volume)
            tp = pl.col("typical")
            vwap = (tp * VOLUME).cum_sum() / VOLUME.cum_sum()
            exprs.append(vwap.alias("vwap"))

        elif kind == "SUPER_TREND":
            period = ind["period"]
            multiplier = float(ind["multiplier"])
            # ATR for SuperTrend
            atr_period = period
            prev_close = CLOSE.shift(1)
            tr = pl.max_horizontal(
                HIGH - LOW,
                (HIGH - prev_close).abs(),
                (LOW - prev_close).abs(),
            )
            atr = tr.ewm_mean(alpha=1 / atr_period, adjust=False)
            hl2 = (HIGH + LOW) / 2
            upper_band = hl2 + (multiplier * atr)
            lower_band = hl2 - (multiplier * atr)

            # SuperTrend iterative computation (cannot be pure vectorized easily)
            # We compute basic bands and then iterate in Python for correctness.
            exprs.append(upper_band.alias("_st_upper"))
            exprs.append(lower_band.alias("_st_lower"))
            exprs.append(atr.alias(f"atr_{period}"))

        elif kind == "ATR":
            period = ind["period"]
            prev_close = CLOSE.shift(1)
            tr = pl.max_horizontal(
                HIGH - LOW,
                (HIGH - prev_close).abs(),
                (LOW - prev_close).abs(),
            )
            exprs.append(tr.ewm_mean(alpha=1 / period, adjust=False).alias(f"atr_{period}"))

        elif kind == "MACD":
            fast = ind["fast"]
            slow = ind["slow"]
            signal = ind["signal"]
            ema_fast = _ema(source, fast)
            ema_slow = _ema(source, slow)
            # We need the macd line and signal; compute macd line first
            # macd = ema_fast - ema_slow; signal = ema(macd, signal)
            # Polars can't easily chain ewm on alias, so we add macd line then signal
            exprs.append(ema_fast)
            exprs.append(ema_slow)

        elif kind == "BOLLINGER_BANDS":
            period = ind["period"]
            std_dev = float(ind["std_dev"])
            sma = _sma(source, period)
            rolling_std = source.rolling_std(window_size=period)
            upper = (sma + (rolling_std * std_dev)).alias("bb_upper")
            lower = (sma - (rolling_std * std_dev)).alias("bb_lower")
            exprs.extend([sma, upper, lower])

    if exprs:
        df = df.with_columns(exprs)

    # Post-process indicators that need iteration (SuperTrend, MACD signal)
    df = _compute_supertrend(df, indicators)
    df = _compute_macd_signal(df, indicators)

    # Drop helper columns
    drop_cols = [c for c in df.columns if c.startswith("_st_")]
    if drop_cols:
        df = df.drop(drop_cols)

    if not has_typical and "typical" in df.columns:
        df = df.drop("typical")

    return df


def _compute_supertrend(df: pl.DataFrame, indicators: list[dict]) -> pl.DataFrame:
    """Iterative SuperTrend computation (Python loop over rows)."""
    st_indicators = [i for i in indicators if i["kind"] == "SUPER_TREND"]
    if not st_indicators:
        return df

    if "_st_upper" not in df.columns or "_st_lower" not in df.columns:
        return df

    # Convert to Python for iterative computation
    upper = df["_st_upper"].to_list()
    lower = df["_st_lower"].to_list()
    atr = df["atr_" + str(st_indicators[0]["period"])].to_list() if f"atr_{st_indicators[0]['period']}" in df.columns else None
    close = df["close"].to_list()

    period = st_indicators[0]["period"]
    multiplier = float(st_indicators[0]["multiplier"])

    n = len(df)
    st = [None] * n
    st_dir = [1] * n  # 1 = uptrend, -1 = downtrend

    # Initialize first valid row
    for i in range(n):
        if upper[i] is None or lower[i] is None:
            continue
        st[i] = lower[i]  # start in uptrend
        st_dir[i] = 1
        break

    start_idx = next((i for i in range(n) if st[i] is not None), 0)

    for i in range(start_idx + 1, n):
        if upper[i] is None or lower[i] is None:
            st[i] = st[i - 1]
            st_dir[i] = st_dir[i - 1]
            continue

        prev_st = st[i - 1]
        prev_dir = st_dir[i - 1]
        curr_close = close[i]

        if prev_dir == 1:
            # Uptrend: ST = max(prev_ST, lower_band)
            new_st = max(prev_st, lower[i])
            if curr_close < new_st:
                # Flip to downtrend
                st[i] = upper[i]
                st_dir[i] = -1
            else:
                st[i] = new_st
                st_dir[i] = 1
        else:
            # Downtrend: ST = min(prev_ST, upper_band)
            new_st = min(prev_st, upper[i])
            if curr_close > new_st:
                # Flip to uptrend
                st[i] = lower[i]
                st_dir[i] = 1
            else:
                st[i] = new_st
                st_dir[i] = -1

    st_col = pl.Series(f"supertrend_{period}_{multiplier}", st)
    dir_col = pl.Series(f"supertrend_dir_{period}_{multiplier}", st_dir)
    df = df.with_columns([st_col, dir_col])
    return df


def _compute_macd_signal(df: pl.DataFrame, indicators: list[dict]) -> pl.DataFrame:
    """Compute MACD signal line after EMA fast/slow are available."""
    macd_indicators = [i for i in indicators if i["kind"] == "MACD"]
    if not macd_indicators:
        return df

    ind = macd_indicators[0]
    fast = ind["fast"]
    slow = ind["slow"]
    signal_period = ind["signal"]

    ema_fast_col = f"ema_{fast}"
    ema_slow_col = f"ema_{slow}"

    if ema_fast_col not in df.columns or ema_slow_col not in df.columns:
        return df

    macd_line = (pl.col(ema_fast_col) - pl.col(ema_slow_col)).alias("macd_line")
    df = df.with_columns([macd_line])

    macd_signal = pl.col("macd_line").ewm_mean(span=signal_period, adjust=False).alias(f"macd_signal_{signal_period}")
    df = df.with_columns([macd_signal])

    macd_hist = (pl.col("macd_line") - pl.col(f"macd_signal_{signal_period}")).alias("macd_histogram")
    df = df.with_columns([macd_hist])
    return df


__all__ = ["compute_indicators", "TYPICAL", "CLOSE", "HIGH", "LOW", "OPEN", "VOLUME"]
