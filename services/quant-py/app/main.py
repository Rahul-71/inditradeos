"""quant-py FastAPI application."""

from __future__ import annotations

from contextlib import asynccontextmanager
from fastapi import Depends, FastAPI
from fastapi.responses import JSONResponse

from .api import backtests, strategies
from .config import Config
from .db import close_pool, create_pool, get_pool


@asynccontextmanager
async def lifespan(app: FastAPI):
    cfg = Config.from_env()
    await create_pool(cfg.database_url)
    yield
    await close_pool()


app = FastAPI(
    title="quant-py",
    description="IndiTradeOS backtesting and tearsheet service",
    version="0.1.0",
    lifespan=lifespan,
)

app.include_router(backtests.router)
app.include_router(strategies.router)


@app.get("/healthz")
async def healthz():
    """Liveness probe."""
    return {"status": "ok"}


@app.get("/readyz")
async def readyz(pool=Depends(get_pool)):
    """Readiness probe — checks database connectivity."""
    try:
        async with pool.acquire() as conn:
            await conn.fetchval("SELECT 1")
        return {"status": "ready", "database": "connected"}
    except Exception as exc:
        return JSONResponse(status_code=503, content={"status": "not ready", "error": str(exc)})
