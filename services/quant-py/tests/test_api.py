"""FastAPI integration tests for quant-py.

Requires a running TimescaleDB container on port 55432 with schema applied.
Set QUANT_PY_DATABASE_URL to point at it.
"""

from __future__ import annotations

import uuid

from datetime import datetime, timedelta, timezone
from decimal import Decimal

import pytest
from httpx import ASGITransport, AsyncClient

from app.main import app
from app.db import create_pool, close_pool, get_pool

TEST_DATABASE_URL = "postgres://inditrade:testpass@127.0.0.1:55432/inditrade?sslmode=disable"


@pytest.fixture
async def db_pool():
    """Create a pool for each test (on the test's event loop)."""
    await create_pool(TEST_DATABASE_URL)
    yield
    await close_pool()


@pytest.fixture
async def client():
    """Async HTTP client against the FastAPI app."""
    transport = ASGITransport(app=app)
    async with AsyncClient(transport=transport, base_url="http://test") as ac:
        yield ac


@pytest.fixture
async def seed_instrument(db_pool):
    """Seed a test user, instrument, and candles. Returns (user_id, instrument_id)."""
    p = await get_pool()
    async with p.acquire() as conn:
        user_id = await conn.fetchval(
            """
            INSERT INTO users (id, email, password_hash)
            VALUES ($1::uuid, 'test@quant.py', 'x')
            ON CONFLICT (id) DO NOTHING
            RETURNING id
            """,
            "00000000-0000-0000-0000-000000000001",
        )
        if user_id is None:
            user_id = "00000000-0000-0000-0000-000000000001"

        inst_id = await conn.fetchval(
            """
            INSERT INTO instruments (exchange, tradingsymbol, instrument_type, lot_size, tick_size, freeze_quantity)
            VALUES ('NSE', 'TESTEQ', 'EQ', 1, 0.0500, 0)
            ON CONFLICT (exchange, tradingsymbol) DO NOTHING
            RETURNING id
            """
        )
        if inst_id is None:
            inst_id = await conn.fetchval(
                "SELECT id FROM instruments WHERE exchange = 'NSE' AND tradingsymbol = 'TESTEQ'"
            )
        # Seed some 1-minute candles
        base = datetime(2026, 12, 17, 9, 15, tzinfo=timezone.utc)
        rows = []
        for i in range(100):
            ts = base + timedelta(minutes=i)
            price = 100.0 + i * 0.1
            rows.append((inst_id, '1m', ts, price, price + 0.5, price - 0.5, price + 0.2, 1000, 1000 * price, 0, 'oms-go'))
        await conn.executemany(
            """
            INSERT INTO candles (instrument_id, timeframe, bucket_start, open, high, low, close, volume, turnover, open_interest, source)
            VALUES ($1, $2::candle_timeframe, $3, $4, $5, $6, $7, $8, $9, $10, $11)
            ON CONFLICT DO NOTHING
            """,
            rows,
        )
    return user_id, inst_id


@pytest.mark.asyncio
async def test_healthz(client):
    resp = await client.get("/healthz")
    assert resp.status_code == 200
    assert resp.json()["status"] == "ok"


@pytest.mark.asyncio
async def test_readyz(client, db_pool):
    resp = await client.get("/readyz")
    assert resp.status_code == 200
    assert resp.json()["status"] == "ready"


@pytest.mark.asyncio
async def test_validate_strategy(client):
    dsl = {
        "name": "test_strategy",
        "instrument_type": "EQ",
        "product_type": "MIS",
        "exchange": "NSE",
        "timeframe": "1m",
        "indicators": [{"kind": "EMA", "period": 10}],
        "entry_conditions": [{"kind": "GT", "left": "close", "right": "ema_10"}],
        "position_sizing": {"kind": "FIXED_QTY", "value": 10},
    }
    resp = await client.post("/v1/strategies/validate", json={"strategy_dsl": dsl})
    assert resp.status_code == 200
    data = resp.json()
    assert data["valid"] is True


@pytest.mark.asyncio
async def test_parse_pine(client):
    script = """strategy("EMA Cross", overlay=true)
fast = ta.ema(close, 10)
slow = ta.ema(close, 20)
if ta.crossover(fast, slow)
    strategy.entry("Long", strategy.long)"""
    resp = await client.post("/v1/strategies/parse-pine", json={"pine_script": script})
    assert resp.status_code == 200
    data = resp.json()
    assert data["strategy_dsl"] is not None
    assert data["strategy_dsl"]["name"] == "pine_converted"


@pytest.mark.asyncio
async def test_list_templates(client):
    resp = await client.get("/v1/strategies/templates")
    assert resp.status_code == 200
    data = resp.json()
    assert "templates" in data
    assert "ema_crossover" in data["templates"]
    assert "supertrend_trend" in data["templates"]
    assert "vwap_rsi_reversion" in data["templates"]


@pytest.mark.asyncio
async def test_get_template(client):
    resp = await client.get("/v1/strategies/templates/ema_crossover")
    assert resp.status_code == 200
    data = resp.json()
    assert data["name"] == "ema_crossover"


@pytest.mark.asyncio
async def test_submit_and_get_backtest(client, seed_instrument):
    user_id, inst_id = seed_instrument
    dsl = {
        "name": "api_test_strategy",
        "instrument_type": "EQ",
        "product_type": "MIS",
        "exchange": "NSE",
        "timeframe": "1m",
        "indicators": [
            {"kind": "EMA", "period": 10, "column": "close"},
            {"kind": "EMA", "period": 20, "column": "close"},
        ],
        "entry_conditions": [
            {"kind": "CROSSES_ABOVE", "left": "ema_10", "right": "ema_20"},
        ],
        "exit_conditions": [
            {"kind": "CROSSES_BELOW", "left": "ema_10", "right": "ema_20"},
        ],
        "exits": {
            "stop_loss_pct": 2.0,
            "target_pct": 4.0,
        },
        "position_sizing": {"kind": "FIXED_QTY", "value": 10},
        "slippage_bps": 5,
        "mis_square_off": True,
    }
    idem_key = f"api-test-{uuid.uuid4()}"
    req = {
        "user_id": user_id,
        "name": "api_backtest",
        "strategy_dsl": dsl,
        "instrument_id": inst_id,
        "timeframe": "1m",
        "start_date": "2026-12-17",
        "end_date": "2026-12-17",
        "initial_capital": "100000",
        "idempotency_key": idem_key,
    }
    resp = await client.post("/v1/backtests", json=req)
    assert resp.status_code == 201, f"Expected 201, got {resp.status_code}: {resp.text}"
    data = resp.json()
    assert data["status"] == "COMPLETED"
    assert data["run_id"] is not None
    assert data["metrics"] is not None
    assert data["metrics"]["total_trades"] >= 0
    assert Decimal(data["metrics"]["final_equity"]) > 0
    assert len(data["equity_curve"]) > 0

    # Idempotency: same key returns the same run
    resp2 = await client.post("/v1/backtests", json=req)
    assert resp2.status_code == 201
    assert resp2.json()["run_id"] == data["run_id"]

    # Get the backtest result
    run_id = data["run_id"]
    resp3 = await client.get(f"/v1/backtests/{run_id}")
    assert resp3.status_code == 200
    data3 = resp3.json()
    assert data3["run_id"] == run_id
    assert data3["status"] == "COMPLETED"
    assert data3["metrics"]["total_trades"] == data["metrics"]["total_trades"]
