"""Tests for Indian statutory charge model — parity with oms-go."""

from __future__ import annotations

from decimal import Decimal

import pytest

from app.charges import (
    FeeSchedule,
    calculate,
    default_indian_fee_schedule,
)


def test_mis_buy_equity_nse(fee_schedule):
    """MIS buy: brokerage=min(20, 0.03%), no STT on buy, stamp on buy."""
    c = calculate(fee_schedule, "NSE", "EQ", "MIS", "BUY", Decimal("100"), 10)
    assert c.brokerage == Decimal("0.3000")
    assert c.stt_ctt == Decimal("0.0000")
    assert c.exchange_txn == Decimal("0.0297")
    assert c.sebi_fee == Decimal("0.0010")
    assert c.gst == Decimal("0.0595")
    assert c.stamp_duty == Decimal("0.0300")
    assert c.total_charges == Decimal("0.4202")


def test_mis_sell_equity_nse(fee_schedule):
    """MIS sell: STT on sell, no stamp on sell."""
    c = calculate(fee_schedule, "NSE", "EQ", "MIS", "SELL", Decimal("105"), 10)
    assert c.brokerage == Decimal("0.3150")
    assert c.stt_ctt == Decimal("0.2625")
    assert c.stamp_duty == Decimal("0.0000")
    assert c.total_charges == Decimal("0.6723")


def test_cnc_buy_equity_nse(fee_schedule):
    """CNC buy: zero brokerage, STT 0.1% both sides, stamp 0.015% buy."""
    c = calculate(fee_schedule, "NSE", "EQ", "CNC", "BUY", Decimal("100"), 10)
    assert c.brokerage == Decimal("0.0000")
    assert c.stt_ctt == Decimal("1.0000")
    assert c.stamp_duty == Decimal("0.1500")
    assert c.total_charges == Decimal("1.1862")


def test_cnc_sell_equity_nse(fee_schedule):
    """CNC sell: STT 0.1% on sell, no stamp."""
    c = calculate(fee_schedule, "NSE", "EQ", "CNC", "SELL", Decimal("105"), 10)
    assert c.brokerage == Decimal("0.0000")
    assert c.stt_ctt == Decimal("1.0500")
    assert c.stamp_duty == Decimal("0.0000")
    # total = 1.05 + 0.0312 + 0.0011 + 0.0058 = 1.0881
    assert c.total_charges == Decimal("1.0881")


def test_nse_futures_sell(fee_schedule):
    """NSE FUT sell: ₹20 flat brokerage, STT 0.02% on sell."""
    c = calculate(
        fee_schedule, "NFO", "FUT", "NRML", "SELL", Decimal("25000"), 50
    )
    assert c.brokerage == Decimal("20.0000")
    assert c.stt_ctt == Decimal("250.0000")
    assert c.stamp_duty == Decimal("0.0000")


def test_nse_options_buy(fee_schedule):
    """NSE CE buy: ₹20 flat, stamp 0.003% buy, no STT on buy."""
    c = calculate(
        fee_schedule, "NFO", "CE", "NRML", "BUY", Decimal("120"), 50
    )
    assert c.brokerage == Decimal("20.0000")
    assert c.stt_ctt == Decimal("0.0000")
    assert c.stamp_duty == Decimal("0.1800")


def test_charges_round_to_4dp(fee_schedule):
    """All charge components must be rounded to 4 decimal places."""
    c = calculate(fee_schedule, "NSE", "EQ", "MIS", "BUY", Decimal("33.3333"), 3)
    for field in ("brokerage", "stt_ctt", "exchange_txn", "sebi_fee", "gst", "stamp_duty", "total_charges"):
        val = getattr(c, field)
        s = str(val)
        if "." in s:
            decimal_places = len(s.split(".")[1])
            assert decimal_places <= 4, f"{field}={val} has >4 decimal places"


def test_gst_on_brokerage_txn_sebi_base(fee_schedule):
    """GST is computed on (brokerage + exchange_txn + sebi), not on STT/stamp."""
    c = calculate(fee_schedule, "NSE", "EQ", "MIS", "BUY", Decimal("100"), 10)
    gst_base = c.brokerage + c.exchange_txn + c.sebi_fee
    expected_gst = (gst_base * Decimal("0.18")).quantize(Decimal("0.0001"))
    assert c.gst == expected_gst


def test_brokerage_min_flat_vs_pct(fee_schedule):
    """Brokerage is min(flat, turnover * rate)."""
    schedule = fee_schedule
    c1 = calculate(schedule, "NSE", "EQ", "MIS", "BUY", Decimal("100"), 1)
    assert c1.brokerage == Decimal("0.0300")

    c2 = calculate(schedule, "NSE", "EQ", "MIS", "BUY", Decimal("100000"), 100)
    assert c2.brokerage == Decimal("20.0000")


def test_zero_quantity_rejected(fee_schedule):
    with pytest.raises(ValueError):
        calculate(fee_schedule, "NSE", "EQ", "MIS", "BUY", Decimal("100"), 0)


def test_zero_price_rejected(fee_schedule):
    with pytest.raises(ValueError):
        calculate(fee_schedule, "NSE", "EQ", "MIS", "BUY", Decimal("0"), 10)


def test_unsupported_exchange(fee_schedule):
    with pytest.raises(ValueError):
        calculate(fee_schedule, "NSE", "FUT", "NRML", "BUY", Decimal("100"), 10)


def test_total_charges_equals_sum_of_components(fee_schedule):
    c = calculate(fee_schedule, "NSE", "EQ", "MIS", "SELL", Decimal("105"), 10)
    expected = (
        c.brokerage + c.stt_ctt + c.exchange_txn + c.sebi_fee + c.gst + c.stamp_duty
    )
    assert c.total_charges == expected
