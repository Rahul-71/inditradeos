"""Pydantic v2 schemas for quant-py: strategy DSL, backtest requests, tearsheet responses."""

from __future__ import annotations

from datetime import date, datetime
from decimal import Decimal
from enum import Enum
from typing import Any, Literal, Optional

from pydantic import BaseModel, ConfigDict, Field, field_validator, model_validator


# ---------------------------------------------------------------------------
# Canonical enums (match oms-go schema exactly)
# ---------------------------------------------------------------------------

class Exchange(str, Enum):
    NSE = "NSE"
    BSE = "BSE"
    NFO = "NFO"
    MCX = "MCX"


class InstrumentType(str, Enum):
    EQ = "EQ"
    IDX = "IDX"
    FUT = "FUT"
    CE = "CE"
    PE = "PE"


class ProductType(str, Enum):
    MIS = "MIS"
    CNC = "CNC"
    NRML = "NRML"


class Side(str, Enum):
    BUY = "BUY"
    SELL = "SELL"


class TradeDirection(str, Enum):
    LONG = "LONG"
    SHORT = "SHORT"


class BacktestStatus(str, Enum):
    QUEUED = "QUEUED"
    RUNNING = "RUNNING"
    COMPLETED = "COMPLETED"
    FAILED = "FAILED"
    CANCELLED = "CANCELLED"


class OrderType(str, Enum):
    MARKET = "MARKET"
    LIMIT = "LIMIT"
    SL = "SL"
    SL_M = "SL-M"


# ---------------------------------------------------------------------------
# Strategy DSL
# ---------------------------------------------------------------------------


class IndicatorSpec(BaseModel):
    """A single indicator computation."""
    model_config = ConfigDict(frozen=True)

    kind: Literal["EMA", "SMA", "RSI", "VWAP", "SUPER_TREND", "ATR", "MACD", "BOLLINGER_BANDS"]
    period: Optional[int] = Field(default=None, gt=0)
    column: Literal["close", "high", "low", "open", "typical"] = "close"
    # SuperTrend-specific
    multiplier: Optional[Decimal] = Field(default=None, gt=0)
    # MACD-specific
    fast: Optional[int] = Field(default=None, gt=0)
    slow: Optional[int] = Field(default=None, gt=0)
    signal: Optional[int] = Field(default=None, gt=0)
    # Bollinger Bands-specific
    std_dev: Optional[Decimal] = Field(default=None, gt=0)

    @model_validator(mode="after")
    def _validate_params(self) -> "IndicatorSpec":
        if self.kind == "SUPER_TREND" and (self.period is None or self.multiplier is None):
            raise ValueError("SUPER_TREND requires period and multiplier")
        if self.kind == "MACD" and (self.fast is None or self.slow is None or self.signal is None):
            raise ValueError("MACD requires fast, slow, and signal")
        if self.kind == "BOLLINGER_BANDS" and (self.period is None or self.std_dev is None):
            raise ValueError("BOLLINGER_BANDS requires period and std_dev")
        if self.kind in ("EMA", "SMA", "RSI", "ATR") and self.period is None:
            raise ValueError(f"{self.kind} requires period")
        if self.kind == "VWAP" and self.period is not None:
            raise ValueError("VWAP does not take a period")
        return self


class ConditionSpec(BaseModel):
    """A trading condition evaluated on indicator values."""
    model_config = ConfigDict(frozen=True)

    kind: Literal["CROSSES_ABOVE", "CROSSES_BELOW", "GT", "LT", "GTE", "LTE"]
    left: str  # indicator name or "close" / "open" / "high" / "low"
    right: str  # indicator name or numeric literal or "close" / etc.
    value: Optional[Decimal] = None  # if right is a literal, use this instead

    @model_validator(mode="after")
    def _validate(self) -> "ConditionSpec":
        if self.kind in ("GT", "LT", "GTE", "LTE"):
            if self.value is None and not self.right:
                raise ValueError(f"{self.kind} requires a numeric value or right reference")
        return self


class ExitSpec(BaseModel):
    """Stop-loss / target / trailing stop specification."""
    model_config = ConfigDict(frozen=True)

    stop_loss_pct: Optional[Decimal] = Field(default=None, gt=0)
    target_pct: Optional[Decimal] = Field(default=None, gt=0)
    trailing_sl_pct: Optional[Decimal] = Field(default=None, gt=0)


class PositionSizingSpec(BaseModel):
    """Position sizing rule."""
    model_config = ConfigDict(frozen=True)

    kind: Literal["FIXED_QTY", "PCT_CAPITAL", "LOT_MULTIPLE"]
    value: Decimal = Field(gt=0)
    lot_size: Optional[int] = Field(default=None, gt=0)  # required for LOT_MULTIPLE

    @model_validator(mode="after")
    def _validate(self) -> "PositionSizingSpec":
        if self.kind == "LOT_MULTIPLE" and self.lot_size is None:
            raise ValueError("LOT_MULTIPLE requires lot_size")
        return self


class StrategyDSL(BaseModel):
    """Declarative strategy definition."""
    model_config = ConfigDict(frozen=True)

    name: str = Field(min_length=1, max_length=120)
    instrument_type: InstrumentType
    product_type: ProductType
    exchange: Exchange
    timeframe: str  # e.g. "1m", "5m", "15m", "1h", "1d"
    indicators: list[IndicatorSpec] = Field(default_factory=list)
    entry_conditions: list[ConditionSpec] = Field(default_factory=list)
    exit_conditions: list[ConditionSpec] = Field(default_factory=list)
    exits: Optional[ExitSpec] = None
    position_sizing: PositionSizingSpec
    slippage_bps: int = Field(default=5, ge=0, le=1000)
    mis_square_off: bool = True  # auto square-off MIS at 15:15 IST


# ---------------------------------------------------------------------------
# Backtest request / response
# ---------------------------------------------------------------------------


class BacktestRequest(BaseModel):
    name: str = Field(min_length=1, max_length=120)
    strategy_id: Optional[str] = None  # UUID reference to strategies table
    instrument_id: int = Field(gt=0)
    timeframe: str
    start_date: date
    end_date: date
    initial_capital: Decimal = Field(gt=0)
    strategy_dsl: StrategyDSL
    idempotency_key: Optional[str] = Field(default=None, max_length=120)

    @field_validator("end_date")
    @classmethod
    def _end_after_start(cls, v: date, info: Any) -> date:
        if "start_date" in info.data and v < info.data["start_date"]:
            raise ValueError("end_date must be >= start_date")
        return v


class TradeLedgerEntry(BaseModel):
    trade_no: int
    direction: TradeDirection
    quantity: int
    entry_time: datetime
    entry_price: Decimal
    exit_time: datetime
    exit_price: Decimal
    gross_pnl: Decimal
    charges: Decimal
    net_pnl: Decimal


class EquityPoint(BaseModel):
    seq: int
    ts: datetime
    equity: Decimal
    cash: Decimal
    drawdown: Decimal
    drawdown_pct: Decimal


class TearsheetMetrics(BaseModel):
    total_return: Decimal
    total_return_pct: Decimal
    cagr_pct: Optional[Decimal]
    sharpe: Optional[Decimal]
    sortino: Optional[Decimal]
    max_drawdown: Decimal
    max_drawdown_pct: Decimal
    win_rate_pct: Decimal
    profit_factor: Optional[Decimal]
    total_trades: int
    winning_trades: int
    losing_trades: int
    total_charges: Decimal
    final_equity: Decimal
    # Extended tearsheet fields (returned by the API; not all persisted).
    expectancy: Optional[Decimal] = None
    calmar: Optional[Decimal] = None
    max_consecutive_wins: int = 0
    max_consecutive_losses: int = 0


class BacktestResponse(BaseModel):
    run_id: str
    status: BacktestStatus
    metrics: TearsheetMetrics
    equity_curve: list[EquityPoint]
    trades: list[TradeLedgerEntry]


# ---------------------------------------------------------------------------
# Strategy validation / Pine parse
# ---------------------------------------------------------------------------


class StrategyValidateRequest(BaseModel):
    strategy_dsl: StrategyDSL


class StrategyValidateResponse(BaseModel):
    valid: bool
    errors: list[str] = Field(default_factory=list)
    warnings: list[str] = Field(default_factory=list)


class PineParseRequest(BaseModel):
    pine_script: str


class PineParseResponse(BaseModel):
    strategy_dsl: Optional[StrategyDSL] = None
    warnings: list[str] = Field(default_factory=list)
    unsupported: list[str] = Field(default_factory=list)


# Rebuild all models with forward references (required by `from __future__ import annotations`)
IndicatorSpec.model_rebuild()
ConditionSpec.model_rebuild()
ExitSpec.model_rebuild()
PositionSizingSpec.model_rebuild()
StrategyDSL.model_rebuild()
StrategyValidateRequest.model_rebuild()
PineParseResponse.model_rebuild()
BacktestResponse.model_rebuild()
