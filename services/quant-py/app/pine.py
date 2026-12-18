"""Pine Script v5 to StrategyDSL parser.

Maps common Pine indicator/crossover patterns into the DSL. Returns explicit
warnings for unsupported Pine features. This is a best-effort helper — complex
Pine scripts will need manual DSL authoring.
"""

from __future__ import annotations

import re
from decimal import Decimal
from typing import Optional

from .schema import PineParseResponse, StrategyDSL


def parse_pine(pine_script: str) -> PineParseResponse:
    """Parse a Pine Script v5 snippet into a StrategyDSL.

    Supports a limited subset:
      - strategy() declaration
      - ta.ema / ta.sma / ta.rsi / ta.vwap / ta.atr / ta.supertrend
      - ta.crossover / ta.crossunder
      - close > / < / >= / <= indicator
      - strategy.entry / strategy.close
      - sl / tp parameters
    """
    warnings: list[str] = []
    unsupported: list[str] = []

    script = pine_script.strip()
    if not script:
        return PineParseResponse(
            warnings=["Empty Pine script"],
            unsupported=["entire script"],
        )

    # Detect strategy declaration
    _ = _extract_strategy_decl(script, warnings, unsupported)

    # Detect indicators used
    indicators: list[dict] = []
    if _has(script, "ta.ema"):
        fast_match = re.search(r"ta\.ema\([^,)]+,\s*(\d+)", script)
        slow_match = re.search(r"ta\.ema\([^,)]+,\s*(\d+)", script)
        # Simple: detect two EMAs
        ema_periods = re.findall(r"ta\.ema\([^,)]+,\s*(\d+)", script)
        if len(ema_periods) >= 2:
            periods = sorted(set(int(p) for p in ema_periods))
            indicators.append({"kind": "EMA", "period": periods[0], "column": "close"})
            indicators.append({"kind": "EMA", "period": periods[1], "column": "close"})
        elif len(ema_periods) == 1:
            indicators.append({"kind": "EMA", "period": int(ema_periods[0]), "column": "close"})
            warnings.append("Only one EMA detected; EMA crossover needs two")

    if _has(script, "ta.sma"):
        sma_periods = re.findall(r"ta\.sma\([^,)]+,\s*(\d+)", script)
        for p in sorted(set(int(x) for x in sma_periods))[:2]:
            indicators.append({"kind": "SMA", "period": p, "column": "close"})

    if _has(script, "ta.rsi"):
        rsi_match = re.search(r"ta\.rsi\([^,)]+,\s*(\d+)", script)
        if rsi_match:
            indicators.append({"kind": "RSI", "period": int(rsi_match.group(1))})

    if _has(script, "ta.vwap"):
        indicators.append({"kind": "VWAP"})

    if _has(script, "ta.supertrend"):
        st_match = re.search(r"ta\.supertrend\([^,)]+,\s*([\d.]+),\s*([\d.]+)", script)
        if st_match:
            indicators.append({
                "kind": "SUPER_TREND",
                "period": 10,
                "multiplier": float(st_match.group(2)),
            })
        else:
            indicators.append({"kind": "SUPER_TREND", "period": 10, "multiplier": 3.0})
            warnings.append("SuperTrend detected without clear params; using defaults")

    if _has(script, "ta.atr"):
        atr_match = re.search(r"ta\.atr\([^,)]+,\s*(\d+)", script)
        if atr_match:
            indicators.append({"kind": "ATR", "period": int(atr_match.group(1))})

    # Build entry conditions from crossover/crossunder
    entry_conditions: list[dict] = []
    exit_conditions: list[dict] = []

    # ta.crossover(fast, slow)
    crossovers = re.findall(r"ta\.crossover\(([^,)]+),\s*([^)]+)\)", script)
    for left, right in crossovers:
        left = left.strip()
        right = right.strip()
        entry_conditions.append({"kind": "CROSSES_ABOVE", "left": left, "right": right})

    # ta.crossunder(fast, slow)
    crossunders = re.findall(r"ta\.crossunder\(([^,)]+),\s*([^)]+)\)", script)
    for left, right in crossunders:
        left = left.strip()
        right = right.strip()
        exit_conditions.append({"kind": "CROSSES_BELOW", "left": left, "right": right})

    # close > indicator / close < indicator patterns
    close_gt = re.findall(r"close\s*>\s*([a-zA-Z_][a-zA-Z0-9_.]*)", script)
    for ref in close_gt:
        if ref not in [c["left"] for c in entry_conditions]:
            entry_conditions.append({"kind": "GT", "left": "close", "right": ref})

    close_lt = re.findall(r"close\s*<\s*([a-zA-Z_][a-zA-Z0-9_.]*)", script)
    for ref in close_lt:
        if ref not in [c["left"] for c in exit_conditions]:
            exit_conditions.append({"kind": "LT", "left": "close", "right": ref})

    # indicator < number / indicator > number patterns (e.g., rsi < 30)
    ind_lt = re.findall(r"([a-zA-Z_][a-zA-Z0-9_]*)\s*<\s*(\d+(?:\.\d+)?)", script)
    for left, val in ind_lt:
        if left not in ["close", "open", "high", "low", "if", "then", "else"]:
            entry_conditions.append({"kind": "LT", "left": left, "right": "", "value": Decimal(val)})

    ind_gt = re.findall(r"([a-zA-Z_][a-zA-Z0-9_]*)\s*>\s*(\d+(?:\.\d+)?)", script)
    for left, val in ind_gt:
        if left not in ["close", "open", "high", "low", "if", "then", "else"]:
            entry_conditions.append({"kind": "GT", "left": left, "right": "", "value": Decimal(val)})

    # Detect SL/TP
    stop_loss_pct = None
    target_pct = None
    sl_match = re.search(r"(?:stop_loss|sl|stoploss)\s*=\s*([\d.]+)", script, re.IGNORECASE)
    tp_match = re.search(r"(?:take_profit|tp|target)\s*=\s*([\d.]+)", script, re.IGNORECASE)
    if sl_match:
        stop_loss_pct = float(sl_match.group(1))
    if tp_match:
        target_pct = float(tp_match.group(1))

    # Detect position sizing
    position_sizing = {"kind": "FIXED_QTY", "value": 1}
    qty_match = re.search(r"(?:qty|quantity)\s*=\s*(\d+)", script, re.IGNORECASE)
    if qty_match:
        position_sizing = {"kind": "FIXED_QTY", "value": int(qty_match.group(1))}

    # Detect timeframe
    timeframe = "15m"
    tf_match = re.search(r"timeframe\s*=\s*['\"]([^'\"]+)['\"]", script)
    if tf_match:
        timeframe = tf_match.group(1)

    # Detect unsupported features
    if _has(script, "request.security"):
        unsupported.append("request.security (multi-timeframe data)")
    if _has(script, "strategy.opentrades"):
        unsupported.append("strategy.opentrades")
    if _has(script, "input.source") and not _has(script, "input.string"):
        warnings.append("Custom source inputs not fully supported")

    if not indicators:
        warnings.append("No recognized indicators found; DSL may be incomplete")
    if not entry_conditions:
        warnings.append("No entry conditions detected")

    exits = None
    if stop_loss_pct is not None or target_pct is not None:
        exits = {}
        if stop_loss_pct is not None:
            exits["stop_loss_pct"] = stop_loss_pct
        if target_pct is not None:
            exits["target_pct"] = target_pct

    dsl = StrategyDSL(
        name="pine_converted",
        instrument_type="EQ",
        product_type="MIS",
        exchange="NSE",
        timeframe=timeframe,
        indicators=indicators,
        entry_conditions=entry_conditions,
        exit_conditions=exit_conditions,
        exits=exits,
        position_sizing=position_sizing,
        slippage_bps=5,
        mis_square_off=True,
    )

    return PineParseResponse(strategy_dsl=dsl, warnings=warnings, unsupported=unsupported)


def _has(script: str, pattern: str) -> bool:
    return pattern.lower() in script.lower()


def _extract_strategy_decl(script: str, warnings: list[str], unsupported: list[str]):
    """Best-effort extraction of strategy() parameters."""
    if not _has(script, "strategy("):
        warnings.append("No strategy() declaration found")
        return
    # Extract title
    title_match = re.search(r"title\s*=\s*['\"]([^'\"]+)['\"]", script)
    if title_match:
        # Could set DSL name
        pass
