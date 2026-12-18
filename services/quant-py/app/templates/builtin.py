"""Built-in strategy templates for quant-py.

Each template returns a StrategyDSL dict that can be validated and used
in a backtest request.
"""

from __future__ import annotations

from decimal import Decimal

from ..schema import StrategyDSL


def ema_crossover() -> StrategyDSL:
    """EMA Crossover: Buy when fast EMA crosses above slow EMA; sell on reverse."""
    return StrategyDSL(
        name="ema_crossover",
        instrument_type="EQ",
        product_type="MIS",
        exchange="NSE",
        timeframe="15m",
        indicators=[
            {"kind": "EMA", "period": 20, "column": "close"},
            {"kind": "EMA", "period": 50, "column": "close"},
        ],
        entry_conditions=[
            {"kind": "CROSSES_ABOVE", "left": "ema_20", "right": "ema_50"},
        ],
        exit_conditions=[
            {"kind": "CROSSES_BELOW", "left": "ema_20", "right": "ema_50"},
        ],
        exits={
            "stop_loss_pct": Decimal("2.0"),
            "target_pct": Decimal("4.0"),
        },
        position_sizing={"kind": "PCT_CAPITAL", "value": Decimal("10")},
        slippage_bps=5,
        mis_square_off=True,
    )


def supertrend_trend() -> StrategyDSL:
    """SuperTrend Trend Follow: Buy when price crosses above SuperTrend (uptrend); sell on flip."""
    return StrategyDSL(
        name="supertrend_trend",
        instrument_type="EQ",
        product_type="MIS",
        exchange="NSE",
        timeframe="15m",
        indicators=[
            {"kind": "SUPER_TREND", "period": 10, "multiplier": Decimal("3.0")},
        ],
        entry_conditions=[
            {"kind": "GT", "left": "close", "right": "supertrend_10_3.0", "value": None},
        ],
        exit_conditions=[
            {"kind": "LT", "left": "close", "right": "supertrend_10_3.0", "value": None},
        ],
        exits={
            "stop_loss_pct": Decimal("1.5"),
            "target_pct": Decimal("3.0"),
            "trailing_sl_pct": Decimal("1.0"),
        },
        position_sizing={"kind": "PCT_CAPITAL", "value": Decimal("15")},
        slippage_bps=5,
        mis_square_off=True,
    )


def vwap_rsi_reversion() -> StrategyDSL:
    """VWAP + RSI Mean Reversion: Buy when price below VWAP and RSI oversold; sell on reverse."""
    return StrategyDSL(
        name="vwap_rsi_reversion",
        instrument_type="EQ",
        product_type="MIS",
        exchange="NSE",
        timeframe="5m",
        indicators=[
            {"kind": "VWAP"},
            {"kind": "RSI", "period": 14},
        ],
        entry_conditions=[
            {"kind": "LT", "left": "close", "right": "vwap"},
            {"kind": "LT", "left": "rsi_14", "right": "", "value": Decimal("30")},
        ],
        exit_conditions=[
            {"kind": "GT", "left": "close", "right": "vwap"},
        ],
        exits={
            "stop_loss_pct": Decimal("1.0"),
            "target_pct": Decimal("2.0"),
        },
        position_sizing={"kind": "FIXED_QTY", "value": Decimal("10")},
        slippage_bps=5,
        mis_square_off=True,
    )


BUILTIN_TEMPLATES = {
    "ema_crossover": ema_crossover,
    "supertrend_trend": supertrend_trend,
    "vwap_rsi_reversion": vwap_rsi_reversion,
}


def get_template(name: str) -> StrategyDSL:
    if name not in BUILTIN_TEMPLATES:
        raise KeyError(f"unknown template: {name}. Available: {list(BUILTIN_TEMPLATES)}")
    return BUILTIN_TEMPLATES[name]()
