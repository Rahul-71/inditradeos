"""Strategy API routes: validate DSL, parse Pine."""

from __future__ import annotations

from fastapi import APIRouter, HTTPException

from ..dsl import validate_dsl
from ..pine import parse_pine
from ..schema import (
    PineParseRequest,
    PineParseResponse,
    StrategyDSL,
    StrategyValidateRequest,
    StrategyValidateResponse,
)
from ..templates.builtin import BUILTIN_TEMPLATES, get_template

router = APIRouter(prefix="/v1/strategies", tags=["strategies"])


@router.post("/validate", response_model=StrategyValidateResponse)
async def validate_strategy(req: StrategyValidateRequest):
    """Validate a strategy DSL. Returns valid/errors/warnings."""
    valid, errors, warnings = validate_dsl(req.strategy_dsl)
    return StrategyValidateResponse(valid=valid, errors=errors, warnings=warnings)


@router.post("/parse-pine", response_model=PineParseResponse)
async def parse_pine_script(req: PineParseRequest):
    """Parse a Pine Script v5 snippet into a StrategyDSL."""
    try:
        return parse_pine(req.pine_script)
    except Exception as exc:
        raise HTTPException(status_code=400, detail=f"Pine parse failed: {exc}")


@router.get("/templates")
async def list_templates():
    """List built-in strategy templates."""
    return {"templates": list(BUILTIN_TEMPLATES.keys())}


@router.get("/templates/{name}", response_model=StrategyDSL)
async def get_template_endpoint(name: str):
    """Get a built-in strategy template by name."""
    try:
        return get_template(name)
    except KeyError:
        raise HTTPException(status_code=404, detail=f"Template '{name}' not found")
