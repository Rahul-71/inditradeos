"""Database connection pool for quant-py using asyncpg."""

from __future__ import annotations

import os
from typing import Optional

import asyncpg

_pool: Optional[asyncpg.Pool] = None


async def create_pool(database_url: Optional[str] = None) -> asyncpg.Pool:
    """Create and store the global asyncpg pool."""
    global _pool
    if database_url is None:
        database_url = os.getenv(
            "QUANT_PY_DATABASE_URL",
            "postgres://inditrade:testpass@127.0.0.1:55432/inditrade?sslmode=disable",
        )
    _pool = await asyncpg.create_pool(database_url, min_size=2, max_size=10)
    return _pool


async def get_pool() -> asyncpg.Pool:
    """Return the global pool, creating it if needed."""
    global _pool
    if _pool is None:
        _pool = await create_pool()
    return _pool


async def close_pool() -> None:
    """Close the global pool."""
    global _pool
    if _pool is not None:
        await _pool.close()
        _pool = None
