"""Tests for Strategy DSL validation."""

from __future__ import annotations

from decimal import Decimal

import pytest
from pydantic import ValidationError

from app.dsl import validate_dsl
from app.schema import StrategyDSL


def _minimal_dsl(**overrides):
    dsl = {
        "name": "test",
        "instrument_type": "EQ",
        "product_type": "MIS",
        "exchange": "NSE",
        "timeframe": "1m",
        "indicators": [{"kind": "EMA", "period": 10}],
        "entry_conditions": [{"kind": "GT", "left": "close", "right": "ema_10"}],
        "position_sizing": {"kind": "FIXED_QTY", "value": 10},
    }
    dsl.update(overrides)
    return StrategyDSL(**dsl)


def test_valid_dsl():
    dsl = _minimal_dsl()
    valid, errors, warnings = validate_dsl(dsl)
    assert valid
    assert errors == []


def test_no_entry_conditions_warns():
    dsl = _minimal_dsl(entry_conditions=[])
    valid, errors, warnings = validate_dsl(dsl)
    assert valid
    assert any("no entry conditions" in w for w in warnings)


def test_no_exit_conditions_warns():
    dsl = _minimal_dsl(exits=None, exit_conditions=[])
    valid, errors, warnings = validate_dsl(dsl)
    assert valid
    assert any("no exit conditions" in w for w in warnings)


def test_duplicate_indicator_warns():
    dsl = _minimal_dsl(
        indicators=[
            {"kind": "EMA", "period": 10},
            {"kind": "EMA", "period": 10},
        ]
    )
    valid, errors, warnings = validate_dsl(dsl)
    assert valid
    assert any("duplicate" in w for w in warnings)


def test_macd_requires_signal():
    """MACD without signal period fails Pydantic validation."""
    with pytest.raises(ValidationError):
        StrategyDSL(
            name="test",
            instrument_type="EQ",
            product_type="MIS",
            exchange="NSE",
            timeframe="1m",
            indicators=[{"kind": "MACD", "fast": 12, "slow": 26}],
            entry_conditions=[],
            position_sizing={"kind": "FIXED_QTY", "value": 10},
        )


def test_bb_requires_std_dev():
    """BOLLINGER_BANDS without std_dev fails Pydantic validation."""
    with pytest.raises(ValidationError):
        StrategyDSL(
            name="test",
            instrument_type="EQ",
            product_type="MIS",
            exchange="NSE",
            timeframe="1m",
            indicators=[{"kind": "BOLLINGER_BANDS", "period": 20}],
            entry_conditions=[],
            position_sizing={"kind": "FIXED_QTY", "value": 10},
        )


def test_lot_multiple_requires_lot_size():
    """LOT_MULTIPLE without lot_size fails Pydantic validation."""
    with pytest.raises(ValidationError):
        StrategyDSL(
            name="test",
            instrument_type="EQ",
            product_type="MIS",
            exchange="NSE",
            timeframe="1m",
            indicators=[],
            entry_conditions=[],
            position_sizing={"kind": "LOT_MULTIPLE", "value": Decimal("10")},
        )


def test_lot_multiple_with_lot_size_valid():
    """LOT_MULTIPLE with lot_size is valid."""
    dsl = StrategyDSL(
        name="test",
        instrument_type="EQ",
        product_type="MIS",
        exchange="NSE",
        timeframe="1m",
        indicators=[],
        entry_conditions=[],
        position_sizing={"kind": "LOT_MULTIPLE", "value": Decimal("10"), "lot_size": 50},
    )
    valid, errors, warnings = validate_dsl(dsl)
    assert valid
