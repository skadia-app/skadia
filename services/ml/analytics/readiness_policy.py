"""Readiness confidence and schema-stable response policy."""

from __future__ import annotations

from collections.abc import Awaitable, Callable
from datetime import UTC, datetime
from typing import Any

from .readiness_types import (
    ACWR_HISTORY_MIN_DAYS,
    CRITICAL_FACTORS,
    HRV_BASELINE_MIN_DAYS,
    MISSING_REASONS,
    FactorInput,
)


async def _derive_confidence(
    conn,
    user_id: str,
    *,
    factors: dict[str, FactorInput],
    path_kind: str,
    user_tz: str,
    hrv_baseline_days_geq: Callable[[Any, str, int, str], Awaitable[bool]],
    acwr_history_days_geq: Callable[[Any, str, int, str], Awaitable[bool]],
) -> str:
    if path_kind == "B":
        return "medium"

    available = [
        k for k in CRITICAL_FACTORS if k in factors and not factors[k].missing and factors[k].value is not None
    ]
    n = len(available)
    if n == 0:
        return "low"

    # Stale check: any factor >24h fresh-but-below-48h hint → 'low'
    any_24_48h_stale = any(
        factors[k].stale_hours is not None and factors[k].stale_hours > 24.0
        for k in available
        if factors[k].stale_hours is not None
    )

    # History thresholds (only relevant for `high`)
    if n == 3 and not any_24_48h_stale:
        baseline_ok = await hrv_baseline_days_geq(conn, user_id, HRV_BASELINE_MIN_DAYS, user_tz)
        acwr_ok = await acwr_history_days_geq(conn, user_id, ACWR_HISTORY_MIN_DAYS, user_tz)
        if baseline_ok and acwr_ok:
            return "high"
        return "medium"

    if n >= 2:
        return "low" if any_24_48h_stale else "medium"
    return "low"


def _derive_recommendation_code(level: str, confidence: str, signal_modifier: str | None) -> str:
    return f"{level}_{confidence}_{signal_modifier or 'normal'}"


def _refused_envelope(
    *,
    refusal_reason: str,
    data_window_end: str,
    preferences_version: str | None,
    factors_eigen: dict[str, FactorInput],
    mfr: dict | None,
    now_utc: datetime | None = None,
) -> dict:
    """Schema-stable refused envelope.

    `now_utc` lets callers thread the same UTC timestamp into the JSON envelope
    and the cache row's `computed_at` column. Defaults to a fresh
    `datetime.now(timezone.utc)` when omitted.
    """
    factor_list: list[dict] = []
    for k in CRITICAL_FACTORS:
        f = factors_eigen.get(k)
        factor_list.append(
            {
                "key": k,
                "value": None if (f is None or f.missing) else f.value,
                "raw_value": None if f is None else f.raw_value,
                "raw_unit": None if f is None else f.raw_unit,
                "weight": None,
                "source": None if f is None else f.source,
                "stale_hours": None if f is None else f.stale_hours,
                "missing": True if f is None else f.missing,
            }
        )

    return {
        "score": None,
        "level": None,
        "computed_at": (now_utc or datetime.now(UTC)).isoformat().replace("+00:00", "Z"),
        "data_window_end": data_window_end,
        "preferences_version": preferences_version,
        "confidence": None,
        "refused": True,
        "refusal_reason": refusal_reason,
        "factors": factor_list,
        "missing_factors": [
            {
                "key": k,
                "reason": (
                    factors_eigen[k].missing_reason
                    if factors_eigen.get(k) is not None and factors_eigen[k].missing_reason
                    else MISSING_REASONS[0]  # "no_data" fallback
                ),
                "last_seen_at": None,
            }
            for k in CRITICAL_FACTORS
            if factors_eigen.get(k) is None or factors_eigen[k].missing
        ],
        "recommendation_code": None,
        "signal_modifier": None,
    }


def _mixed_factors_to_output(mixed: dict[str, FactorInput], used_weights: dict[str, float]) -> list[dict]:
    factors_out = []
    for k in CRITICAL_FACTORS:
        f = mixed.get(k)
        if f is None or f.missing or f.value is None:
            factors_out.append(
                {
                    "key": k,
                    "value": None,
                    "missing": True,
                    "weight": None,
                    "source": None,
                    "raw_value": None,
                    "raw_unit": None,
                    "stale_hours": None,
                }
            )
        else:
            factors_out.append(
                {
                    "key": k,
                    "value": float(f.value),
                    "raw_value": f.raw_value,
                    "raw_unit": f.raw_unit,
                    "weight": used_weights.get(k),
                    "source": f.source,
                    "stale_hours": f.stale_hours,
                    "missing": False,
                    "available_sources": list(f.available_sources),
                }
            )
    return factors_out


def _missing_factors(used_mix: dict[str, FactorInput], path_kind: str) -> list[dict]:
    missing_factors = [
        {
            "key": k,
            "reason": (
                used_mix[k].missing_reason
                if used_mix.get(k) is not None and used_mix[k].missing_reason
                else MISSING_REASONS[3]  # "no_data_today" default for Path-A missing
            ),
            "last_seen_at": None,
        }
        for k in CRITICAL_FACTORS
        if (used_mix.get(k) is None or used_mix[k].missing) and path_kind == "A"
    ]
    return missing_factors
