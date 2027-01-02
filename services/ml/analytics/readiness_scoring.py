"""Pure readiness eligibility, weighted scoring and source selection."""

from __future__ import annotations

from collections.abc import Callable

from .readiness_types import (
    CRITICAL_FACTORS,
    DFA_BONUS_HIGH,
    DFA_BONUS_LOW,
    MFR_FACTOR_COL,
    RHR_CHANGEPOINT_PENALTY,
    SAMPEN_BONUS,
    STRESS_BONUS,
    WEIGHT_HRV,
    WEIGHT_LOAD,
    WEIGHT_SLEEP,
    FactorInput,
)

# --- Refusal -----------------------------------------------------------------


def _check_refusal(eigen: dict[str, FactorInput], mfr: dict | None) -> tuple[bool, str | None]:
    def has_via_any(key: str) -> bool:
        f = eigen.get(key)
        if f is not None and not f.missing and f.value is not None:
            return True
        if mfr is None:
            return False
        return mfr.get(MFR_FACTOR_COL[key]) is not None

    n = sum(1 for k in CRITICAL_FACTORS if has_via_any(k))
    has_path_a = n >= 2
    has_path_b = mfr is not None and mfr.get("score") is not None
    if has_path_a or has_path_b:
        return False, None
    if all(eigen[k].missing for k in CRITICAL_FACTORS) and mfr is None:
        return True, "no_data"
    return True, "insufficient_factors"


# --- Path-selection helper ---------------------------------------------------


def _eigen_is_complete(eigen: dict[str, FactorInput]) -> bool:
    """Whether all critical eigen-factors are present.

    Used by the auto-best path selector when the user has expressed no
    preference: only when every critical eigen-factor is available do we
    trust Skadia's own composite over the manufacturer's score.
    """
    for k in CRITICAL_FACTORS:
        f = eigen.get(k)
        if f is None or f.missing or f.value is None:
            return False
    return True


# --- Composite ---------------------------------------------------------------


def _score_to_level(score: int) -> str:
    if score < 20:
        return "critical"
    if score < 40:
        return "low"
    if score < 60:
        return "moderate"
    if score < 80:
        return "good"
    return "optimal"


def _compute_composite(
    factors: dict[str, FactorInput],
    *,
    score_to_level: Callable[[int], str],
) -> tuple[int, dict, str]:
    weights = {"hrv_status": WEIGHT_HRV, "sleep": WEIGHT_SLEEP, "training_load": WEIGHT_LOAD}
    weighted_sum = 0.0
    weight_sum = 0.0
    used: dict[str, float] = {}
    for k, w in weights.items():
        f = factors.get(k)
        if f is None or f.missing or f.value is None:
            continue
        weighted_sum += w * float(f.value)
        weight_sum += w
        used[k] = w
    assert weight_sum >= 0.60, "_check_refusal sollte das verhindern"
    score = max(0, min(100, round(weighted_sum / weight_sum)))
    return score, used, score_to_level(score)


# --- Bonus modifiers ---------------------------------------------------------


def _apply_bonus_modifiers(
    *,
    composite_score: int,
    dfa_alpha1: float | None,
    sampen: float | None,
    sampen_median: float | None,
    rhr_changepoint: str | None,
    stress_unusually_high: bool = False,
    path_kind: str,
    manufacturer_in_critical: bool,
) -> tuple[int, str | None]:
    score, sig = composite_score, None
    if path_kind == "A":
        if dfa_alpha1 is not None:
            if dfa_alpha1 > 0.75:
                score += DFA_BONUS_HIGH
            elif dfa_alpha1 < 0.5:
                score += DFA_BONUS_LOW
        if sampen is not None and sampen_median is not None and sampen < sampen_median:
            score += SAMPEN_BONUS
        if stress_unusually_high and not manufacturer_in_critical:
            score += STRESS_BONUS
    if rhr_changepoint == "rhr_changepoint_recent":
        score += RHR_CHANGEPOINT_PENALTY
        sig = "rhr_changepoint_recent"
    return max(0, min(100, score)), sig


# --- Mix ---------------------------------------------------------------------


def _mix_sources(
    eigen: dict[str, FactorInput],
    mfr: dict | None,
    pref: str | None,
) -> dict[str, FactorInput]:
    mfr_map = MFR_FACTOR_COL
    src = (mfr.get("source_type") if mfr else None) or "garmin"
    out: dict[str, FactorInput] = dict(eigen)

    for key, col in mfr_map.items():
        eigen_avail = key in eigen and not eigen[key].missing and eigen[key].value is not None
        mfr_avail = (mfr is not None) and (mfr.get(col) is not None)

        avail: list[str] = []
        if eigen_avail:
            avail.append("skadia")
        if mfr_avail:
            avail.append(src)

        if not eigen_avail and not mfr_avail:
            continue

        # Source selection for each preference:
        # - mfr_only                → use mfr
        # - eigen_only              → use eigen
        # - both, pref=manufacturer → mfr
        # - both, pref=skadia      → eigen
        # - both, pref=None         → eigen (Skadia-first when both complete;
        #   path selector routes incomplete own factors to manufacturer-score
        #   Path B when an overall manufacturer score is available, so reaching
        #   the mix with pref=None means we trust our own per-factor numbers).
        use_mfr = mfr_avail and (not eigen_avail or pref == "manufacturer")
        if use_mfr:
            v = float(mfr[col])
            out[key] = FactorInput(
                key=key,
                value=v,
                raw_value=v,
                source=src,
                available_sources=tuple(avail),
                raw_unit=None,
                stale_hours=None,
                missing=False,
            )
        elif eigen_avail:
            out[key] = eigen[key]._replace(available_sources=tuple(avail))

    return out


def _mfr_to_factors(mfr: dict, eigen: dict[str, FactorInput] | None = None) -> list[dict]:
    """Path-B factor envelope: surface manufacturer sub-factors directly.

    When eigen factors are provided, available_sources is populated per-factor
    so the frontend toggle (f.available_sources?.length >= 2) is visible even
    when the user's preference routes through Path B. Without this, a user with
    full eigen factors + manufacturer score + pref='manufacturer' would see no
    toggle and could never switch back.
    """
    src = mfr.get("source_type") or "garmin"
    factors: list[dict] = []
    weights = {
        "hrv_status": ("hrv_factor_pct", WEIGHT_HRV),
        "sleep": ("sleep_history_factor_pct", WEIGHT_SLEEP),
        "training_load": ("acwr_pct", WEIGHT_LOAD),
    }
    for key, (col, w) in weights.items():
        v = mfr.get(col)
        # Compute available_sources: include 'skadia' when a non-missing eigen
        # factor for this key is present; include the mfr source when mfr provides it.
        avail: list[str] = []
        if eigen is not None:
            ef = eigen.get(key)
            if ef is not None and not ef.missing and ef.value is not None:
                avail.append("skadia")
        if v is not None:
            avail.append(src)
        factors.append(
            {
                "key": key,
                "value": float(v) if v is not None else None,
                "raw_value": float(v) if v is not None else None,
                "raw_unit": "pct",
                "weight": w,
                "source": src,
                "stale_hours": None,
                "missing": v is None,
                "available_sources": avail,
            }
        )
    return factors


def _recovery_time_factor(mfr: dict | None, pref: str | None) -> list[dict]:
    """The recovery the device states, for display next to the other factors.

    It is part of no score, so it has no weight, and there is no own value to
    switch to. Who wants own values only does not get it.
    """
    value = mfr.get("recovery_time_factor_pct") if mfr else None
    if value is None or pref == "skadia":
        return []
    src = mfr.get("source_type") or "garmin"
    return [
        {
            "key": "recovery_time",
            "value": float(value),
            "raw_value": float(value),
            "raw_unit": "pct",
            "weight": None,
            "source": src,
            "stale_hours": None,
            "missing": False,
            "available_sources": [src],
        }
    ]
