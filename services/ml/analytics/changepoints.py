"""Changepoint detection using ruptures PELT algorithm.

Detects significant changes in HR, HRV, CTL time series.
Results stored in analytics_cache as JSONB.
"""

import asyncio
import json
import logging
from datetime import datetime, timedelta
from uuid import UUID
from zoneinfo import ZoneInfo

import numpy as np
import ruptures as rpt

from .readiness_loaders import _load_user_timezone

logger = logging.getLogger(__name__)

MIN_POINTS = 30


def _pelt_breakpoints(values: np.ndarray) -> list[int]:
    algo = rpt.Pelt(model="rbf", min_size=7).fit(values)
    penalty = 3 * np.log(len(values))
    return algo.predict(pen=penalty)


async def detect_changepoints(
    pool,
    user_id: UUID,
    metric: str = "hrv_rmssd",
    lookback_days: int = 180,
) -> list[dict]:
    """Detect changepoints in a user's time series."""
    zone = await _load_user_timezone(pool, user_id)
    today = datetime.now(ZoneInfo(zone)).date()
    since = today - timedelta(days=lookback_days)

    if metric == "hrv_rmssd":
        rows = await pool.fetch(
            """
            SELECT calendar_date AS date, rmssd_ms AS value_num
            FROM health_hrv_days($1::uuid, $2::date, $3::date, $4)
            WHERE rmssd_ms IS NOT NULL
            ORDER BY calendar_date
            """,
            user_id,
            since,
            today,
            zone,
        )
    elif metric == "resting_hr":
        rows = await pool.fetch(
            """
            SELECT calendar_date AS date, resting_heart_rate AS value_num
            FROM health_daily_summary
            WHERE user_id = $1 AND calendar_date >= $2
              AND resting_heart_rate IS NOT NULL
            ORDER BY calendar_date
            """,
            user_id,
            since,
        )
    elif metric == "ctl":
        rows = await pool.fetch(
            """
            SELECT date, ctl AS value_num FROM pmc_daily
            WHERE user_id = $1 AND date BETWEEN $2 AND $3 AND sport_group = '__combined__' AND ctl IS NOT NULL
            ORDER BY date
            """,
            user_id,
            since,
            today,  # the stored curve goes on for 90 days without training
        )
    else:
        logger.warning("Unknown metric: %s", metric)
        return []

    if not rows or len(rows) < MIN_POINTS:
        return []

    dates = [r["date"] for r in rows]
    values = np.array([float(r["value_num"]) for r in rows])

    try:
        # CPU-bound; keep it off the event loop.
        breakpoints = await asyncio.to_thread(_pelt_breakpoints, values)
    except Exception as e:
        logger.warning("ruptures PELT failed for %s/%s: %s", user_id, metric, e)
        return []

    changepoints = []
    for bp in breakpoints[:-1]:
        if bp >= len(dates):
            continue

        before = values[max(0, bp - 14) : bp]
        after = values[bp : min(len(values), bp + 14)]

        if len(before) > 0 and len(after) > 0:
            magnitude = float(np.mean(after) - np.mean(before))
            changepoints.append(
                {
                    "date": dates[bp].isoformat(),
                    "index": bp,
                    "magnitude": round(magnitude, 2),
                    "direction": "up" if magnitude > 0 else "down",
                    "before_mean": round(float(np.mean(before)), 2),
                    "after_mean": round(float(np.mean(after)), 2),
                }
            )

    # Store in analytics_cache
    # 7-day TTL — matches the readiness-worker stale-recompute threshold.
    await pool.execute(
        """
        INSERT INTO analytics_cache (user_id, cache_key, data, computed_at, expires_at)
        VALUES ($1, $2, $3::jsonb, NOW(), NOW() + INTERVAL '7 days')
        ON CONFLICT (user_id, cache_key)
        DO UPDATE SET data = $3::jsonb, computed_at = NOW(),
                      expires_at = NOW() + INTERVAL '7 days'
        """,
        user_id,
        f"changepoints.{metric}",
        json.dumps(changepoints),
    )

    return changepoints
