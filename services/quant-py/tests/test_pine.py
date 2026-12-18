"""Tests for Pine Script to DSL parser."""

from __future__ import annotations

from app.pine import parse_pine


def test_parse_ema_crossover():
    script = """strategy("EMA Cross", overlay=true)
fast = ta.ema(close, 10)
slow = ta.ema(close, 20)
if ta.crossover(fast, slow)
    strategy.entry("Long", strategy.long)
if ta.crossunder(fast, slow)
    strategy.close("Long")"""
    resp = parse_pine(script)
    assert resp.strategy_dsl is not None
    dsl = resp.strategy_dsl
    assert dsl.name == "pine_converted"
    assert any(i.kind == "EMA" for i in dsl.indicators)
    assert any(c.kind == "CROSSES_ABOVE" for c in dsl.entry_conditions)
    assert any(c.kind == "CROSSES_BELOW" for c in dsl.exit_conditions)


def test_parse_rsi():
    script = """strategy("RSI", overlay=true)
rsi = ta.rsi(close, 14)
if rsi < 30
    strategy.entry("Long", strategy.long)"""
    resp = parse_pine(script)
    assert resp.strategy_dsl is not None
    dsl = resp.strategy_dsl
    assert any(i.kind == "RSI" for i in dsl.indicators)
    assert any(c.kind == "LT" for c in dsl.entry_conditions)


def test_parse_vwap():
    script = """strategy("VWAP", overlay=true)
v = ta.vwap()
if close < v
    strategy.entry("Long", strategy.long)"""
    resp = parse_pine(script)
    assert resp.strategy_dsl is not None
    dsl = resp.strategy_dsl
    assert any(i.kind == "VWAP" for i in dsl.indicators)


def test_parse_unsupported_security():
    script = """strategy("Security", overlay=true)
s = request.security(syminfo.tickerid, "D", close)
if close > s
    strategy.entry("Long", strategy.long)"""
    resp = parse_pine(script)
    assert resp.strategy_dsl is not None
    assert any("request.security" in u for u in resp.unsupported)


def test_parse_empty():
    resp = parse_pine("")
    assert resp.strategy_dsl is None
    assert len(resp.warnings) > 0


def test_parse_no_indicators():
    script = """strategy("NoInd", overlay=true)
if close > 100
    strategy.entry("Long", strategy.long)"""
    resp = parse_pine(script)
    assert resp.strategy_dsl is not None
    assert any("No recognized indicators" in w for w in resp.warnings)
