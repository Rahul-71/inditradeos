"""Backtest API routes: submit, list, get results."""

from __future__ import annotations

from decimal import Decimal
from typing import Any, Optional
from uuid import uuid4

import json

from fastapi import APIRouter, Depends, HTTPException, Query
from pydantic import BaseModel

from ..charges import default_indian_fee_schedule
from ..db import get_pool
from ..engine import run_backtest
from ..schema import (
    BacktestRequest,
    BacktestResponse,
    BacktestStatus,
    EquityPoint,
    TearsheetMetrics,
    TradeLedgerEntry,
)
from ..tearsheet import compute_tearsheet_metrics, extended_fields

router = APIRouter(prefix="/v1/backtests", tags=["backtests"])


class BacktestSubmitRequest(BaseModel):
    user_id: str
    name: str
    strategy_dsl: dict
    instrument_id: int
    timeframe: str
    start_date: str
    end_date: str
    initial_capital: Decimal
    idempotency_key: Optional[str] = None


@router.post("", response_model=BacktestResponse, status_code=201)
async def submit_backtest(req: BacktestSubmitRequest, pool=Depends(get_pool)):
    """Submit a new backtest run and execute it synchronously."""
    from datetime import date, datetime, timedelta, timezone

    from ..schema import StrategyDSL

    # Validate DSL
    try:
        dsl = StrategyDSL(**req.strategy_dsl)
    except Exception as exc:
        raise HTTPException(status_code=400, detail=f"Invalid strategy DSL: {exc}")

    idempotency_key = req.idempotency_key or str(uuid4())

    # Idempotency check
    existing = await pool.fetchrow(
        "SELECT id, status FROM backtest_runs WHERE user_id = $1 AND idempotency_key = $2",
        req.user_id,
        idempotency_key,
    )
    if existing:
        # Replay: return the stored results instead of re-running.
        return await _load_response(pool, existing["id"])
    run_id = uuid4()
    await pool.execute(
        """
        INSERT INTO backtest_runs (
            id, user_id, name, status, instrument_id, timeframe,
            start_date, end_date, initial_capital, params, idempotency_key
        ) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
        """,
        run_id,
        req.user_id,
        req.name,
        BacktestStatus.RUNNING,
        req.instrument_id,
        req.timeframe,
        date.fromisoformat(req.start_date),
        date.fromisoformat(req.end_date),
        req.initial_capital,
        json.dumps({"strategy_dsl": req.strategy_dsl}),
        idempotency_key,
    )

    try:
        # Load candles from TimescaleDB
        import polars as pl

        rows = await pool.fetch(
            """
            SELECT bucket_start, open, high, low, close, volume
            FROM candles
            WHERE instrument_id = $1 AND timeframe = $2::candle_timeframe
              AND bucket_start >= $3 AND bucket_start <= $4
            ORDER BY bucket_start ASC
            """,
            req.instrument_id,
            req.timeframe,
            datetime.fromisoformat(req.start_date).replace(tzinfo=timezone.utc),
            datetime.fromisoformat(req.end_date).replace(tzinfo=timezone.utc) + timedelta(days=1),
        )

        if not rows:
            raise HTTPException(
                status_code=404,
                detail="No candle data found for the given instrument/timeframe/date range",
            )

        df = pl.DataFrame(
            [
                {
                    "bucket_start": r["bucket_start"],
                    "open": float(r["open"]),
                    "high": float(r["high"]),
                    "low": float(r["low"]),
                    "close": float(r["close"]),
                    "volume": float(r["volume"]),
                }
                for r in rows
            ]
        )

        # Get instrument details
        inst = await pool.fetchrow(
            "SELECT tradingsymbol, lot_size, tick_size, freeze_quantity FROM instruments WHERE id = $1",
            req.instrument_id,
        )
        symbol = inst["tradingsymbol"] if inst else "UNKNOWN"
        lot_size = inst["lot_size"] if inst else 1
        tick_size = Decimal(str(inst["tick_size"])) if inst else Decimal("0.05")
        freeze_qty = inst["freeze_quantity"] if inst else 0

        # Build request object
        from datetime import date as _date

        bt_req = BacktestRequest(
            name=req.name,
            instrument_id=req.instrument_id,
            timeframe=req.timeframe,
            start_date=_date.fromisoformat(req.start_date),
            end_date=_date.fromisoformat(req.end_date),
            initial_capital=req.initial_capital,
            strategy_dsl=dsl,
            idempotency_key=idempotency_key,
        )

        # Run backtest
        trades, equity_points = run_backtest(
            bt_req,
            df,
            symbol,
            req.instrument_id,
            lot_size=lot_size,
            tick_size=tick_size,
            freeze_quantity=freeze_qty,
        )

        # Compute metrics
        metrics = compute_tearsheet_metrics(
            trades,
            req.initial_capital,
            equity_points,
        )

        # Persist metrics
        await pool.execute(
            """
            INSERT INTO backtest_metrics (
                run_id, total_return, total_return_pct, cagr_pct, sharpe, sortino,
                max_drawdown, max_drawdown_pct, win_rate_pct, profit_factor,
                total_trades, winning_trades, losing_trades, total_charges, final_equity
            ) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)
            """,
            run_id,
            metrics.total_return,
            metrics.total_return_pct,
            metrics.cagr_pct,
            metrics.sharpe,
            metrics.sortino,
            metrics.max_drawdown,
            metrics.max_drawdown_pct,
            metrics.win_rate_pct,
            metrics.profit_factor,
            metrics.total_trades,
            metrics.winning_trades,
            metrics.losing_trades,
            metrics.total_charges,
            metrics.final_equity,
        )

        # Persist equity points
        for ep in equity_points:
            await pool.execute(
                """
                INSERT INTO backtest_equity_points (run_id, seq, ts, equity, cash, drawdown, drawdown_pct)
                VALUES ($1, $2, $3, $4, $5, $6, $7)
                """,
                run_id,
                ep["seq"],
                ep["ts"],
                ep["equity"],
                ep["cash"],
                ep["drawdown"],
                ep["drawdown_pct"],
            )

        # Persist trades
        for t in trades:
            await pool.execute(
                """
                INSERT INTO backtest_trades (
                    run_id, trade_no, instrument_id, symbol, direction,
                    quantity, entry_time, entry_price, exit_time, exit_price,
                    gross_pnl, charges, net_pnl, notes
                ) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)
                """,
                run_id,
                t.trade_no,
                req.instrument_id,
                symbol,
                t.direction.value,
                t.quantity,
                t.entry_time,
                t.entry_price,
                t.exit_time,
                t.exit_price,
                t.gross_pnl,
                t.charges,
                t.net_pnl,
                None,
            )

        # Mark run complete
        await pool.execute(
            "UPDATE backtest_runs SET status = $1, finished_at = now() WHERE id = $2",
            BacktestStatus.COMPLETED,
            run_id,
        )

        return BacktestResponse(
            run_id=str(run_id),
            status=BacktestStatus.COMPLETED,
            metrics=metrics,
            equity_curve=[EquityPoint(**ep) for ep in equity_points],
            trades=trades,
        )

    except HTTPException:
        await pool.execute(
            "UPDATE backtest_runs SET status = $1, error_message = $2 WHERE id = $3",
            BacktestStatus.FAILED,
            "No candle data",
            run_id,
        )
        raise
    except Exception as exc:
        await pool.execute(
            "UPDATE backtest_runs SET status = $1, error_message = $2 WHERE id = $3",
            BacktestStatus.FAILED,
            str(exc)[:500],
            run_id,
        )
        raise HTTPException(status_code=500, detail=str(exc))


@router.get("", response_model=list[dict])
async def list_backtests(
    pool=Depends(get_pool),
    limit: int = Query(50, ge=1, le=500),
    offset: int = Query(0, ge=0),
):
    """List recent backtest runs."""
    rows = await pool.fetch(
        """
        SELECT id, name, status, instrument_id, timeframe, start_date, end_date,
               initial_capital, queued_at, started_at, finished_at, error_message
        FROM backtest_runs
        ORDER BY created_at DESC
        LIMIT $1 OFFSET $2
        """,
        limit,
        offset,
    )
    return [dict(r) for r in rows]


@router.get("/{run_id}", response_model=BacktestResponse)
async def get_backtest(run_id: str, pool=Depends(get_pool)):
    """Get a backtest run's results."""
    from uuid import UUID

    try:
        run_uuid = UUID(run_id)
    except ValueError:
        raise HTTPException(status_code=400, detail="Invalid run_id")
    return await _load_response(pool, run_uuid)


async def _load_response(pool, run_uuid) -> BacktestResponse:
    """Load a run and its stored metrics/equity/trades as a response."""
    run = await pool.fetchrow("SELECT * FROM backtest_runs WHERE id = $1", run_uuid)
    if not run:
        raise HTTPException(status_code=404, detail="Backtest not found")

    metrics_row = await pool.fetchrow(
        "SELECT * FROM backtest_metrics WHERE run_id = $1", run_uuid
    )
    equity_rows = await pool.fetch(
        "SELECT seq, ts, equity, cash, drawdown, drawdown_pct FROM backtest_equity_points WHERE run_id = $1 ORDER BY seq",
        run_uuid,
    )
    trade_rows = await pool.fetch(
        "SELECT trade_no, direction, quantity, entry_time, entry_price, exit_time, exit_price, gross_pnl, charges, net_pnl FROM backtest_trades WHERE run_id = $1 ORDER BY trade_no",
        run_uuid,
    )

    if metrics_row is None:
        # Run is still queued/running or failed; return an empty tearsheet.
        raise HTTPException(
            status_code=409,
            detail=f"Backtest {run_uuid} has no results yet (status={run['status']})",
        )

    equity_curve = [EquityPoint(**dict(r)) for r in equity_rows]
    trades = [
        TradeLedgerEntry(
            trade_no=r["trade_no"],
            direction=r["direction"],
            quantity=r["quantity"],
            entry_time=r["entry_time"],
            entry_price=r["entry_price"],
            exit_time=r["exit_time"],
            exit_price=r["exit_price"],
            gross_pnl=r["gross_pnl"],
            charges=r["charges"],
            net_pnl=r["net_pnl"],
        )
        for r in trade_rows
    ]
    extras = extended_fields(
        trades, [e.model_dump() for e in equity_curve], run["initial_capital"]
    )
    metrics = TearsheetMetrics(
        total_return=metrics_row["total_return"],
        total_return_pct=metrics_row["total_return_pct"],
        cagr_pct=metrics_row["cagr_pct"],
        sharpe=metrics_row["sharpe"],
        sortino=metrics_row["sortino"],
        max_drawdown=metrics_row["max_drawdown"],
        max_drawdown_pct=metrics_row["max_drawdown_pct"],
        win_rate_pct=metrics_row["win_rate_pct"],
        profit_factor=metrics_row["profit_factor"],
        total_trades=metrics_row["total_trades"],
        winning_trades=metrics_row["winning_trades"],
        losing_trades=metrics_row["losing_trades"],
        total_charges=metrics_row["total_charges"],
        final_equity=metrics_row["final_equity"],
        **_extras_kwargs(extras),
    )

    return BacktestResponse(
        run_id=str(run["id"]),
        status=run["status"],
        metrics=metrics,
        equity_curve=equity_curve,
        trades=trades,
    )


def _extras_kwargs(extras: dict) -> dict:
    """Pass only the extra TearsheetMetrics fields that exist."""
    return {
        k: extras[k]
        for k in ("expectancy", "calmar", "max_consecutive_wins", "max_consecutive_losses")
        if k in extras
    }
