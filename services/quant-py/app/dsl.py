"""Strategy DSL validation. Validates a StrategyDSL and returns errors/warnings."""

from __future__ import annotations

from typing import Any

from .schema import ExitSpec, PositionSizingSpec, StrategyDSL


def validate_dsl(dsl: StrategyDSL) -> tuple[bool, list[str], list[str]]:
    """Validate the DSL. Returns (valid, errors, warnings)."""
    errors: list[str] = []
    warnings: list[str] = []

    defined_indicators: set[str] = set()

    # --- Validate indicators ---
    for i, ind in enumerate(dsl.indicators):
        prefix = f"indicator[{i}]"
        if not hasattr(ind, "kind"):
            errors.append(f"{prefix}: missing kind")
            continue

        # Check for duplicate indicator names (kind + period)
        key = f"{ind.kind.lower()}_{ind.period or 'default'}"
        if key in defined_indicators:
            warnings.append(f"{prefix}: duplicate indicator '{key}'")
        defined_indicators.add(key)

        # Kind-specific validation
        if ind.kind == "SUPER_TREND":
            if ind.multiplier is None or ind.multiplier <= 0:
                errors.append(f"{prefix}: SUPER_TREND requires multiplier > 0")
        if ind.kind == "MACD":
            if ind.fast is None or ind.slow is None or ind.fast >= ind.slow:
                errors.append(f"{prefix}: MACD requires fast < slow")
        if ind.kind == "BOLLINGER_BANDS":
            if ind.std_dev is None or ind.std_dev <= 0:
                errors.append(f"{prefix}: BOLLINGER_BANDS requires std_dev > 0")

    # --- Validate entry conditions reference defined indicators ---
    for i, cond in enumerate(dsl.entry_conditions):
        prefix = f"entry_condition[{i}]"
        _validate_condition(cond, defined_indicators, prefix, errors, warnings)

    # --- Validate exit conditions ---
    for i, cond in enumerate(dsl.exit_conditions):
        prefix = f"exit_condition[{i}]"
        _validate_condition(cond, defined_indicators, prefix, errors, warnings)

    # --- Validate exits ---
    if dsl.exits is not None:
        if dsl.exits.stop_loss_pct is None and dsl.exits.target_pct is None and dsl.exits.trailing_sl_pct is None:
            warnings.append("exits: no stop_loss_pct, target_pct, or trailing_sl_pct defined")

    # --- Validate position sizing ---
    if dsl.position_sizing.kind == "LOT_MULTIPLE" and dsl.position_sizing.lot_size is None:
        errors.append("position_sizing: LOT_MULTIPLE requires lot_size")

    # --- Warnings ---
    if not dsl.entry_conditions:
        warnings.append("no entry conditions defined — strategy will never enter")
    if not dsl.exit_conditions and dsl.exits is None:
        warnings.append("no exit conditions or SL/target defined — positions may never close")
    if dsl.product_type == "MIS" and not dsl.mis_square_off:
        warnings.append("MIS product with mis_square_off=False — positions may carry overnight")

    valid = len(errors) == 0
    return valid, errors, warnings


def _validate_condition(
    cond: Any,
    defined_indicators: set[str],
    prefix: str,
    errors: list[str],
    warnings: list[str],
) -> None:
    if not hasattr(cond, "kind") or not hasattr(cond, "left") or not hasattr(cond, "right"):
        errors.append(f"{prefix}: missing kind/left/right")
        return

    if cond.kind in ("GT", "LT", "GTE", "LTE") and cond.value is None and not cond.right:
        errors.append(f"{prefix}: {cond.kind} requires a numeric value")
        return

    # Warn if left/right references are not recognized — actual validation
    # happens at runtime during indicator computation.
    valid_columns = {"close", "open", "high", "low", "typical"}
    for side_name, side_val in (("left", cond.left), ("right", cond.right)):
        if not side_val:
            continue
        if side_val not in valid_columns and side_val not in defined_indicators:
            try:
                float(side_val)
            except (ValueError, TypeError):
                warnings.append(
                    f"{prefix}: {side_name} '{side_val}' not matched to a defined indicator"
                )
