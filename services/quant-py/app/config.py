"""Configuration for quant-py. All settings come from environment variables only."""

from __future__ import annotations

import os
from dataclasses import dataclass


@dataclass(frozen=True)
class Config:
    database_url: str
    app_host: str
    app_port: int
    log_level: str

    @classmethod
    def from_env(cls) -> "Config":
        return cls(
            database_url=os.getenv(
                "QUANT_PY_DATABASE_URL",
                "postgres://inditrade:testpass@127.0.0.1:55432/inditrade?sslmode=disable",
            ),
            app_host=os.getenv("QUANT_PY_HOST", "0.0.0.0"),
            app_port=int(os.getenv("QUANT_PY_PORT", "8000")),
            log_level=os.getenv("QUANT_PY_LOG_LEVEL", "INFO"),
        )


# Default slippage in basis points (0.05% = 5 bps)
DEFAULT_SLIPPAGE_BPS = 5

# IST timezone key
IST_TZ = "Asia/Kolkata"

# MIS intraday square-off time (IST)
MIS_SQUARE_OFF_TIME = "15:15"
