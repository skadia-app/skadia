"""User-scoped readiness input queries and normalization.

Each caller supplies its existing connection and local-day timezone. Loaders
neither acquire connections nor change transaction or advisory-lock ownership.
"""

from __future__ import annotations

import logging
from datetime import UTC, datetime
from zoneinfo import ZoneInfo, ZoneInfoNotFoundError

from .readiness_types import (
    HRV_TODAY_MAX_AGE_H,
    SLEEP_MAX_AGE_H,
    SLEEP_MIN_RECORDED_SECONDS,
    FactorInput,
)

# Preserve the worker's logging category when a stored timezone is invalid.
logger = logging.getLogger(f"{__package__}.readiness")


async def _load_user_timezone(conn, user_id: str) -> str:
    """Return the user's IANA timezone name (e.g. 'Europe/Berlin').

    Falls back to 'UTC' if the row is missing, the timezone column is NULL,
    or the stored value is not a valid IANA zone — preventing a single bad
    row from breaking the entire readiness computation.
    """
    row = await conn.fetchrow(
        "SELECT timezone FROM users WHERE id = $1::uuid",
        user_id,
    )
    tz_name = (row["timezone"] if row and row["timezone"] else None) or "UTC"
    try:
        ZoneInfo(tz_name)  # validate — raises ZoneInfoNotFoundError if bogus
    except (ZoneInfoNotFoundError, KeyError):
        logger.warning(
            "readiness: invalid timezone %r for user %s — falling back to UTC",
            tz_name,
            user_id,
        )
        tz_name = "UTC"
    return tz_name


async def _load_hrv_status(conn, user_id: str, user_tz: str) -> FactorInput:
    """Today's RMSSD, normalized against 60-day baseline (Z-score → 0..100)."""
    # Prefer the latest snapshot on the user's local day. Convert each
    # midnight separately so the range also covers 23- and 25-hour days.
    today_row = await conn.fetchrow(
        """
        SELECT rmssd_ms,
               EXTRACT(EPOCH FROM (NOW() - measured_at_utc)) / 3600.0 AS age_h
          FROM health_snapshots
         WHERE user_id = $1::uuid
           AND rmssd_ms IS NOT NULL
           AND measured_at_utc >= date_trunc('day', NOW(), $2)
           AND measured_at_utc < (((NOW() AT TIME ZONE $2)::date + 1)::timestamp AT TIME ZONE $2)
         ORDER BY measured_at_utc DESC
         LIMIT 1
        """,
        user_id,
        user_tz,
    )
    if today_row is None:
        today_row = await conn.fetchrow(
            """
            SELECT rmssd_ms,
                   EXTRACT(EPOCH FROM (NOW() - ts)) / 3600.0 AS age_h
              FROM health_hrv_night_values
             WHERE user_id = $1::uuid
               AND ts >= date_trunc('day', NOW(), $2)
               AND ts < (((NOW() AT TIME ZONE $2)::date + 1)::timestamp AT TIME ZONE $2)
             ORDER BY ts DESC
             LIMIT 1
            """,
            user_id,
            user_tz,
        )

    if today_row is None or today_row["age_h"] is None:
        return FactorInput(
            key="hrv_status",
            value=None,
            missing=True,
            missing_reason="no_data_today",
            source="skadia",
        )
    if float(today_row["age_h"]) > HRV_TODAY_MAX_AGE_H:
        return FactorInput(
            key="hrv_status",
            value=None,
            missing=True,
            missing_reason="stale",
            source="skadia",
            stale_hours=float(today_row["age_h"]),
        )

    rmssd_today = float(today_row["rmssd_ms"])
    stale_h = float(today_row["age_h"])

    # 60-day baseline — union health_hrv_night_values + health_snapshots so that
    # mobile-import users (snapshots-only) get a baseline too. Day+source dedup:
    # one row per (local-date, source_type) — prevents source-double-counting
    # when both tables ingest the same night via different importers.
    baseline = await conn.fetchrow(
        """
        WITH src AS (
            SELECT (ts AT TIME ZONE $2)::date AS day,
                   source_type,
                   AVG(rmssd_ms) AS rmssd
              FROM health_hrv_night_values
             WHERE user_id = $1::uuid
               AND ts >= (((NOW() AT TIME ZONE $2)::date - 60)::timestamp AT TIME ZONE $2)
               AND ts < date_trunc('day', NOW(), $2)
             GROUP BY day, source_type
            UNION ALL
            SELECT (measured_at_utc AT TIME ZONE $2)::date AS day,
                   source_type,
                   AVG(rmssd_ms) AS rmssd
              FROM health_snapshots
             WHERE user_id = $1::uuid
               AND rmssd_ms IS NOT NULL
               AND measured_at_utc >= (((NOW() AT TIME ZONE $2)::date - 60)::timestamp AT TIME ZONE $2)
               AND measured_at_utc < date_trunc('day', NOW(), $2)
             GROUP BY day, source_type
        )
        SELECT AVG(rmssd) AS mean,
               STDDEV_SAMP(rmssd) AS sd,
               COUNT(*) AS n
          FROM src
        """,
        user_id,
        user_tz,
    )
    if (
        baseline is None
        or baseline["n"] is None
        or int(baseline["n"]) < 7
        or baseline["mean"] is None
        or baseline["sd"] is None
        or float(baseline["sd"]) <= 0
    ):
        return FactorInput(
            key="hrv_status",
            value=None,
            missing=True,
            missing_reason="no_baseline",
            source="skadia",
            raw_value=rmssd_today,
            raw_unit="ms",
            stale_hours=stale_h,
        )

    z = (rmssd_today - float(baseline["mean"])) / float(baseline["sd"])
    z = max(-2.0, min(2.0, z))
    # Map [-2, +2] → [0, 100]
    sub_score = (z + 2.0) / 4.0 * 100.0
    return FactorInput(
        key="hrv_status",
        value=float(sub_score),
        raw_value=rmssd_today,
        raw_unit="ms",
        source="skadia",
        stale_hours=stale_h,
        missing=False,
    )


async def _load_sleep_factor(conn, user_id: str, user_tz: str) -> FactorInput:
    """Most-recent health_sleep with score_overall NOT NULL, ≤36h, ≥4h recorded."""
    row = await conn.fetchrow(
        """
        SELECT calendar_date,
               score_overall,
               COALESCE(deep_seconds, 0)
                 + COALESCE(light_seconds, 0)
                 + COALESCE(rem_seconds, 0) AS recorded_s,
               sleep_end_utc,
               EXTRACT(EPOCH FROM (NOW() - sleep_end_utc)) / 3600.0 AS age_h
          FROM health_sleep
         WHERE user_id = $1::uuid
           AND score_overall IS NOT NULL
           AND calendar_date <= (NOW() AT TIME ZONE $2)::date
         ORDER BY calendar_date DESC, sleep_end_utc DESC
         LIMIT 1
        """,
        user_id,
        user_tz,
    )
    if row is None:
        return FactorInput(
            key="sleep",
            value=None,
            missing=True,
            missing_reason="no_data",
            source="skadia",
        )

    recorded_s = int(row["recorded_s"] or 0)
    age_h = float(row["age_h"]) if row["age_h"] is not None else None

    if recorded_s < SLEEP_MIN_RECORDED_SECONDS:
        # Recording exists but is below the minimum quality threshold → treat as stale.
        return FactorInput(
            key="sleep",
            value=None,
            missing=True,
            missing_reason="stale",
            source="skadia",
            stale_hours=age_h,
        )
    if age_h is None or age_h > SLEEP_MAX_AGE_H:
        return FactorInput(
            key="sleep",
            value=None,
            missing=True,
            missing_reason="stale",
            source="skadia",
            stale_hours=age_h,
        )

    score = float(row["score_overall"])
    return FactorInput(
        key="sleep",
        value=max(0.0, min(100.0, score)),
        raw_value=score,
        raw_unit="score",
        source="skadia",
        stale_hours=age_h,
        missing=False,
    )


async def _load_training_load_factor(conn, user_id: str, user_tz: str) -> FactorInput:
    """pmc_daily.acwr_ra for today, sport_group='__combined__'."""
    row = await conn.fetchrow(
        """
        SELECT acwr_ra
          FROM pmc_daily
         WHERE user_id = $1::uuid
           AND date = (NOW() AT TIME ZONE $2)::date
           AND sport_group = '__combined__'
        """,
        user_id,
        user_tz,
    )
    if row is None or row["acwr_ra"] is None:
        return FactorInput(
            key="training_load",
            value=None,
            missing=True,
            missing_reason="no_data",
            source="skadia",
        )
    acwr = float(row["acwr_ra"])
    if acwr == 0.0:
        # PMC convention: acwr_ra=0 → insufficient training-day history
        return FactorInput(
            key="training_load",
            value=None,
            missing=True,
            missing_reason="no_baseline",
            source="skadia",
            raw_value=acwr,
            raw_unit="ratio",
        )

    # Mapping: 0.8–1.3 → 100; <0.8 → linear 60→100 (at 0.0..0.8); >1.3 → linear 100→0 (1.3..2.0)
    if 0.8 <= acwr <= 1.3:
        sub = 100.0
    elif acwr < 0.8:
        # 0.0 → 60, 0.8 → 100
        sub = 60.0 + (acwr / 0.8) * 40.0
    else:
        # 1.3 → 100, 2.0 → 0
        if acwr >= 2.0:
            sub = 0.0
        else:
            sub = 100.0 - ((acwr - 1.3) / 0.7) * 100.0

    sub = max(0.0, min(100.0, sub))
    return FactorInput(
        key="training_load",
        value=float(sub),
        raw_value=acwr,
        raw_unit="ratio",
        source="skadia",
        missing=False,
    )


async def _load_manufacturer_factors(conn, user_id: str, user_tz: str) -> dict | None:
    """health_readiness_scores for today.

    Returns the row when ANY relevant field is non-null (score, level, or any
    of the per-factor pct columns). Path-B eligibility is decided downstream
    via `mfr['score'] is not None` — this loader must not silently discard
    partial rows that still carry usable per-factor data for Path A's mix.
    """
    row = await conn.fetchrow(
        """
        SELECT score, level,
               hrv_factor_pct, sleep_history_factor_pct,
               stress_history_factor_pct, recovery_time_factor_pct,
               acwr_pct, source_type
          FROM health_readiness_scores
         WHERE user_id = $1::uuid
           AND calendar_date = (NOW() AT TIME ZONE $2)::date
           AND (
                score IS NOT NULL
             OR level IS NOT NULL
             OR hrv_factor_pct IS NOT NULL
             OR sleep_history_factor_pct IS NOT NULL
             OR stress_history_factor_pct IS NOT NULL
             OR recovery_time_factor_pct IS NOT NULL
             OR acwr_pct IS NOT NULL
           )
        """,
        user_id,
        user_tz,
    )
    if row is None:
        return None
    return {
        "score": int(row["score"]) if row["score"] is not None else None,
        "level": row["level"],
        "hrv_factor_pct": float(row["hrv_factor_pct"]) if row["hrv_factor_pct"] is not None else None,
        "sleep_history_factor_pct": float(row["sleep_history_factor_pct"])
        if row["sleep_history_factor_pct"] is not None
        else None,
        "stress_history_factor_pct": float(row["stress_history_factor_pct"])
        if row["stress_history_factor_pct"] is not None
        else None,
        "recovery_time_factor_pct": float(row["recovery_time_factor_pct"])
        if row["recovery_time_factor_pct"] is not None
        else None,
        "acwr_pct": float(row["acwr_pct"]) if row["acwr_pct"] is not None else None,
        "source_type": row["source_type"] or "garmin",
    }


async def _load_dfa_alpha1(conn, user_id: str, user_tz: str) -> float | None:
    row = await conn.fetchrow(
        """
        SELECT value_num
          FROM user_daily_features
         WHERE user_id = $1::uuid
           AND feature_key = 'hrv.HRV_DFA_alpha1'
           AND date = (NOW() AT TIME ZONE $2)::date
           AND value_num IS NOT NULL
         ORDER BY computed_at DESC NULLS LAST
         LIMIT 1
        """,
        user_id,
        user_tz,
    )
    return float(row["value_num"]) if row else None


async def _load_sample_entropy(conn, user_id: str, user_tz: str) -> tuple[float | None, float | None]:
    """Returns (today_value, 30d_median)."""
    today = await conn.fetchrow(
        """
        SELECT value_num
          FROM user_daily_features
         WHERE user_id = $1::uuid
           AND feature_key = 'hrv.HRV_SampEn'
           AND date = (NOW() AT TIME ZONE $2)::date
           AND value_num IS NOT NULL
         ORDER BY computed_at DESC NULLS LAST
         LIMIT 1
        """,
        user_id,
        user_tz,
    )
    today_v = float(today["value_num"]) if today else None

    median_row = await conn.fetchrow(
        """
        SELECT percentile_cont(0.5) WITHIN GROUP (ORDER BY value_num) AS med
          FROM user_daily_features
         WHERE user_id = $1::uuid
           AND feature_key = 'hrv.HRV_SampEn'
           AND date >= ((NOW() AT TIME ZONE $2)::date - INTERVAL '30 days')
           AND date < (NOW() AT TIME ZONE $2)::date
           AND value_num IS NOT NULL
        """,
        user_id,
        user_tz,
    )
    med = float(median_row["med"]) if median_row and median_row["med"] is not None else None
    return today_v, med


async def _hrv_baseline_days_geq(conn, user_id: str, days: int, user_tz: str) -> bool:
    # Counts distinct local calendar days across the same union as the HRV
    # baseline mean/sd query so mobile-import users with snapshots-only data
    # qualify for `confidence='high'`.
    row = await conn.fetchrow(
        """
        SELECT COUNT(*) AS n FROM (
            SELECT (ts AT TIME ZONE $3)::date AS day
              FROM health_hrv_night_values
             WHERE user_id = $1::uuid
               AND ts >= (((NOW() AT TIME ZONE $3)::date - $2::int)::timestamp AT TIME ZONE $3)
            UNION
            SELECT (measured_at_utc AT TIME ZONE $3)::date AS day
              FROM health_snapshots
             WHERE user_id = $1::uuid
               AND rmssd_ms IS NOT NULL
               AND measured_at_utc >= (((NOW() AT TIME ZONE $3)::date - $2::int)::timestamp AT TIME ZONE $3)
        ) d
        """,
        user_id,
        days,
        user_tz,
    )
    return row is not None and row["n"] is not None and int(row["n"]) >= days


async def _acwr_history_days_geq(conn, user_id: str, days: int, user_tz: str) -> bool:
    row = await conn.fetchrow(
        """
        SELECT COUNT(*) AS n
          FROM pmc_daily
         WHERE user_id = $1::uuid
           AND sport_group = '__combined__'
           AND date >= ((NOW() AT TIME ZONE $3)::date - ($2::int || ' days')::interval)
           AND acwr_ra IS NOT NULL AND acwr_ra <> 0
        """,
        user_id,
        days,
        user_tz,
    )
    return row is not None and row["n"] is not None and int(row["n"]) >= days


async def _read_pref(conn, user_id: str) -> tuple[str | None, str | None]:
    """Returns (preferred_source, updated_at_iso). (None, None) if no row."""
    row = await conn.fetchrow(
        """
        SELECT preferred_source, updated_at
          FROM user_readiness_preferences
         WHERE user_id = $1::uuid
        """,
        user_id,
    )
    if row is None:
        return None, None
    pref = row["preferred_source"]
    upd = row["updated_at"]
    if isinstance(upd, datetime):
        if upd.tzinfo is None:
            upd = upd.replace(tzinfo=UTC)
        upd_iso = upd.astimezone(UTC).isoformat().replace("+00:00", "Z")
    else:
        upd_iso = str(upd) if upd is not None else None
    return pref, upd_iso
