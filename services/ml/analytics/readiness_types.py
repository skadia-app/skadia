"""Shared factor inputs and scoring thresholds for daily readiness."""

from __future__ import annotations

from dataclasses import dataclass, replace

# --- Constants ---------------------------------------------------------------

CACHE_TTL_HOURS = 6
WEIGHT_SLEEP, WEIGHT_HRV, WEIGHT_LOAD = 0.40, 0.30, 0.30
HRV_TODAY_MAX_AGE_H = 48
SLEEP_MAX_AGE_H = 36
DFA_BONUS_HIGH, DFA_BONUS_LOW = +3, -3  # >0.75 / <0.5
SAMPEN_BONUS = -2
RHR_CHANGEPOINT_PENALTY = -5
STRESS_BONUS = -3

CRITICAL_FACTORS = ("hrv_status", "sleep", "training_load")
MFR_FACTOR_COL = {
    "hrv_status": "hrv_factor_pct",
    "sleep": "sleep_history_factor_pct",
    "training_load": "acwr_pct",
}

# Sleep minimum recorded duration (health_sleep_seconds ≥ 4h)
SLEEP_MIN_RECORDED_SECONDS = 4 * 3600

# Canonical set of reason strings used in missing_factors entries.
# "no_data"      — factor was never available (no historical data at all)
# "stale"        — factor data exists but is older than the allowed max age
# "no_baseline"  — raw measurement exists but baseline (60d HRV / 28d ACWR) is insufficient
# "no_data_today"— factor data from prior days exists, but nothing recorded today
MISSING_REASONS = ("no_data", "stale", "no_baseline", "no_data_today")

# Baseline / history window thresholds for confidence
HRV_BASELINE_MIN_DAYS = 60
ACWR_HISTORY_MIN_DAYS = 28


# --- Data class --------------------------------------------------------------


@dataclass(frozen=True)
class FactorInput:
    key: str
    value: float | None  # 0..100 sub-score, None if missing
    raw_value: float | None = None  # Original measurement (for UI detail)
    raw_unit: str | None = None
    source: str | None = None  # 'skadia', 'garmin', 'manual_override', ...
    stale_hours: float | None = None
    missing: bool = False
    missing_reason: str | None = None  # one of MISSING_REASONS when missing=True
    available_sources: tuple[str, ...] = ()

    def _replace(self, **kw):  # mimic NamedTuple._replace
        return replace(self, **kw)
