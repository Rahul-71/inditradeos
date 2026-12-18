"""Indian statutory charge model — exact parity with oms-go `broker.FeeSchedule`.

Every monetary component is rounded half-away-from-zero to 4 decimal places
before summation. GST is computed on the rounded brokerage + txn + SEBI base.

Rates are fractional (0.001 = 0.1%), never floating point.
"""

from __future__ import annotations

from dataclasses import dataclass
from decimal import Decimal, ROUND_HALF_UP

from .schema import Exchange, InstrumentType, ProductType, Side

ZERO = Decimal("0")
FOUR_PLACES = Decimal("0.0001")

SEBI_RATE = Decimal("0.000001")  # 0.0001% = ₹10/crore
GST_RATE = Decimal("0.18")  # 18%


def round_money(v: Decimal) -> Decimal:
    """Round half-away-from-zero to 4 decimal places (matches Go shopspring/decimal.Round(4))."""
    return v.quantize(FOUR_PLACES, rounding=ROUND_HALF_UP)


@dataclass(frozen=True)
class FeeRates:
    brokerage_flat: Decimal
    brokerage_rate: Decimal
    stt_buy: Decimal
    stt_sell: Decimal
    exchange_rate: Decimal
    sebi_rate: Decimal
    gst_rate: Decimal
    stamp_buy: Decimal


@dataclass(frozen=True)
class Charges:
    brokerage: Decimal
    stt_ctt: Decimal
    exchange_txn: Decimal
    sebi_fee: Decimal
    gst: Decimal
    stamp_duty: Decimal
    total_charges: Decimal


@dataclass(frozen=True)
class FeeSchedule:
    equity_delivery_nse: FeeRates
    equity_delivery_bse: FeeRates
    equity_intraday_nse: FeeRates
    equity_intraday_bse: FeeRates
    nse_futures: FeeRates
    nse_options: FeeRates
    mcx_futures: FeeRates
    mcx_options: FeeRates

    def rates_for(
        self, exchange: Exchange, inst_type: InstrumentType, product: ProductType
    ) -> FeeRates:
        if exchange == Exchange.NSE:
            if inst_type != InstrumentType.EQ:
                raise ValueError("NSE only supports EQ in quant-py backtester")
            if product == ProductType.MIS:
                return self.equity_intraday_nse
            if product in (ProductType.CNC, ProductType.NRML):
                return self.equity_delivery_nse
        elif exchange == Exchange.BSE:
            if inst_type != InstrumentType.EQ:
                raise ValueError("BSE only supports EQ in quant-py backtester")
            if product == ProductType.MIS:
                return self.equity_intraday_bse
            if product in (ProductType.CNC, ProductType.NRML):
                return self.equity_delivery_bse
        elif exchange == Exchange.NFO:
            if inst_type == InstrumentType.FUT:
                return self.nse_futures
            if inst_type in (InstrumentType.CE, InstrumentType.PE):
                return self.nse_options
        elif exchange == Exchange.MCX:
            if inst_type == InstrumentType.FUT:
                return self.mcx_futures
            if inst_type in (InstrumentType.CE, InstrumentType.PE):
                return self.mcx_options
        raise ValueError(
            f"unsupported exchange={exchange} instrument={inst_type} product={product}"
        )


def default_indian_fee_schedule() -> FeeSchedule:
    """Return the discount-broker statutory schedule used by PaperBroker."""

    def equity(exchange_txn: str, intraday: bool) -> FeeRates:
        if intraday:
            return FeeRates(
                brokerage_flat=Decimal("20"),
                brokerage_rate=Decimal("0.0003"),
                stt_buy=ZERO,
                stt_sell=Decimal("0.00025"),
                exchange_rate=Decimal(exchange_txn),
                sebi_rate=SEBI_RATE,
                gst_rate=GST_RATE,
                stamp_buy=Decimal("0.00003"),
            )
        return FeeRates(
            brokerage_flat=ZERO,
            brokerage_rate=ZERO,
            stt_buy=Decimal("0.001"),
            stt_sell=Decimal("0.001"),
            exchange_rate=Decimal(exchange_txn),
            sebi_rate=SEBI_RATE,
            gst_rate=GST_RATE,
            stamp_buy=Decimal("0.00015"),
        )

    return FeeSchedule(
        equity_delivery_nse=equity("0.0000297", False),
        equity_delivery_bse=equity("0.0000375", False),
        equity_intraday_nse=equity("0.0000297", True),
        equity_intraday_bse=equity("0.0000375", True),
        nse_futures=FeeRates(
            brokerage_flat=Decimal("20"),
            brokerage_rate=ZERO,
            stt_buy=ZERO,
            stt_sell=Decimal("0.0002"),
            exchange_rate=Decimal("0.0000173"),
            sebi_rate=SEBI_RATE,
            gst_rate=GST_RATE,
            stamp_buy=Decimal("0.00002"),
        ),
        nse_options=FeeRates(
            brokerage_flat=Decimal("20"),
            brokerage_rate=ZERO,
            stt_buy=ZERO,
            stt_sell=Decimal("0.001"),
            exchange_rate=Decimal("0.0003503"),
            sebi_rate=SEBI_RATE,
            gst_rate=GST_RATE,
            stamp_buy=Decimal("0.00003"),
        ),
        mcx_futures=FeeRates(
            brokerage_flat=Decimal("20"),
            brokerage_rate=ZERO,
            stt_buy=ZERO,
            stt_sell=Decimal("0.0001"),
            exchange_rate=Decimal("0.000026"),
            sebi_rate=SEBI_RATE,
            gst_rate=GST_RATE,
            stamp_buy=Decimal("0.00002"),
        ),
        mcx_options=FeeRates(
            brokerage_flat=Decimal("20"),
            brokerage_rate=ZERO,
            stt_buy=ZERO,
            stt_sell=Decimal("0.0005"),
            exchange_rate=Decimal("0.000418"),
            sebi_rate=SEBI_RATE,
            gst_rate=GST_RATE,
            stamp_buy=Decimal("0.00003"),
        ),
    )


def calculate(
    schedule: FeeSchedule,
    exchange: Exchange,
    inst_type: InstrumentType,
    product: ProductType,
    side: Side,
    price: Decimal,
    quantity: int,
) -> Charges:
    """Compute the statutory charge breakdown for a fill at price and quantity.

    Turnover = price * quantity (for options, the premium value).
    """
    if side not in (Side.BUY, Side.SELL):
        raise ValueError(f"invalid side {side}")
    if price <= 0:
        raise ValueError("price must be positive")
    if quantity <= 0:
        raise ValueError("quantity must be positive")

    rates = schedule.rates_for(exchange, inst_type, product)
    _validate_rates(rates)

    turnover = price * Decimal(quantity)

    # Brokerage: min(flat, turnover * rate); zero if both flat and rate are zero.
    raw_brokerage = rates.brokerage_flat
    if rates.brokerage_rate > 0:
        pct = turnover * rates.brokerage_rate
        if raw_brokerage.is_zero() or pct < raw_brokerage:
            raw_brokerage = pct
    brokerage = round_money(raw_brokerage)

    # STT: buy side uses STTBuy, sell side uses STTSell. Stamp: buy only.
    stt_rate = rates.stt_buy
    stamp_rate = rates.stamp_buy
    if side == Side.SELL:
        stt_rate = rates.stt_sell
        stamp_rate = ZERO

    stt = round_money(turnover * stt_rate)
    exchange_txn = round_money(turnover * rates.exchange_rate)
    sebi = round_money(turnover * rates.sebi_rate)

    gst_base = brokerage + exchange_txn + sebi
    gst = round_money(gst_base * rates.gst_rate)
    stamp = round_money(turnover * stamp_rate)

    total = brokerage + stt + exchange_txn + sebi + gst + stamp

    return Charges(
        brokerage=brokerage,
        stt_ctt=stt,
        exchange_txn=exchange_txn,
        sebi_fee=sebi,
        gst=gst,
        stamp_duty=stamp,
        total_charges=total,
    )


def _validate_rates(r: FeeRates) -> None:
    for v in (
        r.brokerage_flat,
        r.brokerage_rate,
        r.stt_buy,
        r.stt_sell,
        r.exchange_rate,
        r.sebi_rate,
        r.gst_rate,
        r.stamp_buy,
    ):
        if v < 0:
            raise ValueError("fee rates must be non-negative")
