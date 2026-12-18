"""Tearsheet metrics computation in exact decimal arithmetic."""

from __future__ import annotations

from decimal import Decimal, ROUND_HALF_UP
from typing import Optional

from .schema import TearsheetMetrics, TradeLedgerEntry

ZERO = Decimal("0")
ONE = Decimal("1")
HUNDRED = Decimal("100")
FOUR_PLACES = Decimal("0.0001")


def _round4(v: Decimal) -> Decimal:
    return v.quantize(FOUR_PLACES, rounding=ROUND_HALF_UP)


def compute_tearsheet_metrics(
    trades: list[TradeLedgerEntry],
    initial_capital: Decimal,
    equity_curve: list[dict],
) -> TearsheetMetrics:
    """Compute all tearsheet metrics from trade ledger and equity curve.

    Uses exact Decimal arithmetic throughout.
    """
    total_trades = len(trades)
    winning_trades = sum(1 for t in trades if t.net_pnl > 0)
    losing_trades = sum(1 for t in trades if t.net_pnl < 0)

    gross_pnl = sum((t.gross_pnl for t in trades), ZERO)
    total_charges = sum((t.charges for t in trades), ZERO)
    net_pnl = sum((t.net_pnl for t in trades), ZERO)

    final_equity = initial_capital + net_pnl
    total_return = net_pnl
    total_return_pct = (net_pnl / initial_capital * HUNDRED) if initial_capital > 0 else ZERO

    # Win rate
    win_rate_pct = (
        _round4(Decimal(winning_trades) / Decimal(total_trades) * HUNDRED)
        if total_trades > 0
        else ZERO
    )

    # Profit factor: gross profit / gross loss
    gross_profit = sum((t.net_pnl for t in trades if t.net_pnl > 0), ZERO)
    gross_loss = abs(sum((t.net_pnl for t in trades if t.net_pnl < 0), ZERO))
    profit_factor = (gross_profit / gross_loss) if gross_loss > 0 else None

    # Expectancy: average net P&L per trade
    expectancy = (net_pnl / Decimal(total_trades)) if total_trades > 0 else ZERO

    # Max drawdown from equity curve
    max_drawdown = ZERO
    max_drawdown_pct = ZERO
    peak = ZERO
    for point in equity_curve:
        equity = point["equity"]
        if equity > peak:
            peak = equity
        dd = peak - equity
        if dd > max_drawdown:
            max_drawdown = dd
        if peak > 0:
            dd_pct = _round4(dd / peak * HUNDRED)
            if dd_pct > max_drawdown_pct:
                max_drawdown_pct = dd_pct

    # Sharpe ratio: mean return / std dev of returns * sqrt(periods)
    # Using simple trade-level returns
    returns: list[Decimal] = []
    for t in trades:
        ret = t.net_pnl / initial_capital if initial_capital > 0 else ZERO
        returns.append(ret)

    sharpe = _sharpe_ratio(returns) if returns else None
    sortino = _sortino_ratio(returns) if returns else None

    # CAGR
    cagr_pct = _cagr(
        initial_capital, final_equity,
        equity_curve[0]["ts"] if equity_curve else None,
        equity_curve[-1]["ts"] if equity_curve else None,
    )

    # Max consecutive wins/losses
    max_consec_wins = _max_consecutive(trades, lambda t: t.net_pnl > 0)
    max_consec_losses = _max_consecutive(trades, lambda t: t.net_pnl < 0)

    # Calmar ratio: annualized return / max drawdown (as fraction).
    calmar = None
    if cagr_pct is not None and max_drawdown_pct > 0:
        calmar = cagr_pct / max_drawdown_pct
    elif max_drawdown > 0 and total_return_pct != 0:
        calmar = total_return_pct / max_drawdown_pct if max_drawdown_pct > 0 else None

    return TearsheetMetrics(
        total_return=total_return,
        total_return_pct=total_return_pct,
        cagr_pct=cagr_pct,
        sharpe=sharpe,
        sortino=sortino,
        max_drawdown=max_drawdown,
        max_drawdown_pct=max_drawdown_pct,
        win_rate_pct=win_rate_pct,
        profit_factor=profit_factor,
        total_trades=total_trades,
        winning_trades=winning_trades,
        losing_trades=losing_trades,
        total_charges=total_charges,
        final_equity=final_equity,
        expectancy=expectancy,
        calmar=calmar,
        max_consecutive_wins=max_consec_wins,
        max_consecutive_losses=max_consec_losses,
    )


def _sharpe_ratio(returns: list[Decimal]) -> Optional[Decimal]:
    if not returns:
        return None
    n = len(returns)
    mean = sum(returns, ZERO) / Decimal(n)
    variance = sum((r - mean) ** 2 for r in returns) / Decimal(n)
    if variance == 0:
        return None
    std = variance.sqrt()
    # Annualize assuming ~252 trading days * 6.5 hours / timeframe
    # Simplified: use sqrt(252) for daily returns
    sharpe = mean / std * Decimal("15.8745")  # sqrt(252)
    return sharpe


def _sortino_ratio(returns: list[Decimal]) -> Optional[Decimal]:
    if not returns:
        return None
    n = len(returns)
    mean = sum(returns, ZERO) / Decimal(n)
    downside = [r for r in returns if r < 0]
    if not downside:
        return None
    downside_var = sum(r ** 2 for r in downside) / Decimal(n)
    if downside_var == 0:
        return None
    downside_std = downside_var.sqrt()
    sortino = mean / downside_std * Decimal("15.8745")
    return sortino


def _cagr(
    initial: Decimal,
    final: Decimal,
    start_ts: Optional[str],
    end_ts: Optional[str],
) -> Optional[Decimal]:
    if initial <= 0 or final <= 0 or not start_ts or not end_ts:
        return None
    from datetime import datetime

    start = datetime.fromisoformat(str(start_ts).replace("Z", "+00:00"))
    end = datetime.fromisoformat(str(end_ts).replace("Z", "+00:00"))
    years = (end - start).total_seconds() / (365.25 * 24 * 3600)
    if years <= 0:
        return None
    cagr = (final / initial) ** (Decimal(1) / Decimal(years)) - ONE
    return cagr * HUNDRED


def _max_consecutive(trades: list[TradeLedgerEntry], condition) -> int:
    max_run = 0
    current = 0
    for t in trades:
        if condition(t):
            current += 1
            max_run = max(max_run, current)
        else:
            current = 0
    return max_run


def extended_fields(
    trades: list[TradeLedgerEntry],
    equity_curve: list[dict],
    initial_capital: Decimal,
) -> dict:
    """Recompute the non-persisted tearsheet fields for a stored run."""
    m = compute_tearsheet_metrics(trades, initial_capital, equity_curve)
    return {
        "expectancy": m.expectancy,
        "calmar": m.calmar,
        "max_consecutive_wins": m.max_consecutive_wins,
        "max_consecutive_losses": m.max_consecutive_losses,
    }
