"""Feature engineering using TSFEL.

Extracts ~65 statistical/spectral/fractal features from activity_streams.
Writes to user_daily_features with feature_key prefix 'tsfel.'.
"""

import asyncio
import json
import logging
from datetime import date
from uuid import UUID

import numpy as np
import tsfel

logger = logging.getLogger(__name__)

# TSFEL config: statistical + temporal features (no spectral for irregular data)
TSFEL_CONFIG = tsfel.get_features_by_domain("statistical")


def fill_power(times: list, watts: list, merged: bool) -> list:
    """Return the power a recording stands for, like activityutil.FillPower of the API.

    Rows of one time share the highest value. A recording that never rises above
    0 W has no power. Earlier imports dropped zeros: without a single recorded
    zero a missing value is 0 W, except in a merged activity.
    """
    by_time: dict = {}
    for time, value in zip(times, watts, strict=True):
        if value is not None and value >= 0:
            by_time[time] = max(value, by_time.get(time, 0))
    if not any(by_time.values()):
        return [None] * len(watts)
    missing = None if merged or 0 in by_time.values() else 0
    return [by_time.get(time, missing) for time in times]


async def compute_activity_features(
    pool,
    user_id: UUID,
    activity_id: UUID,
    activity_date: date,
) -> dict:
    """Extract TSFEL features from activity streams."""
    rows = await pool.fetch(
        """
        SELECT s.time, s.heart_rate, s.speed_ms, s.power_w, s.altitude_m,
               -- Earlier FIT imports dropped zeros: read all recordings alike.
               NULLIF(s.cadence, 0) AS cadence,
               COALESCE(a.source, '') = 'fusion' AS merged
        FROM activity_streams s
        JOIN activities a ON a.id = s.activity_id
        WHERE s.activity_id = $1
        ORDER BY s.time
        """,
        activity_id,
    )

    if not rows or len(rows) < 50:
        return {}

    import pandas as pd

    # Build DataFrame from available columns
    columns = {col: [r[col] for r in rows] for col in ["heart_rate", "speed_ms", "cadence", "power_w", "altitude_m"]}
    columns["power_w"] = fill_power([r["time"] for r in rows], columns["power_w"], rows[0]["merged"])
    data = {}
    for col, values in columns.items():
        if sum(v is not None for v in values) > len(rows) * 0.3:  # Need at least 30% coverage
            arr = np.array([v if v is not None else np.nan for v in values], dtype=np.float64)
            # Forward fill NaN
            mask = np.isnan(arr)
            if mask.any():
                idx = np.where(~mask, np.arange(len(arr)), 0)
                np.maximum.accumulate(idx, out=idx)
                arr = arr[idx]
            data[col] = arr

    if not data:
        return {}

    df = pd.DataFrame(data)

    try:
        # CPU-bound; keep it off the event loop.
        features = await asyncio.to_thread(tsfel.time_series_features_extractor, TSFEL_CONFIG, df, fs=1, verbose=0)
        feature_dict = features.iloc[0].to_dict()
    except Exception as e:
        logger.warning("TSFEL failed for activity %s: %s", activity_id, e)
        return {}

    # Store features
    clean_features = {}
    async with pool.acquire() as conn:
        for key, value in feature_dict.items():
            if isinstance(value, (int, float)) and np.isfinite(value):
                clean_key = key.replace(" ", "_").lower()
                clean_features[clean_key] = round(float(value), 6)
                await conn.execute(
                    """
                    INSERT INTO user_daily_features (user_id, date, activity_id, feature_key, value_num, computed_at)
                    VALUES ($1, $2, $3, $4, $5, NOW())
                    ON CONFLICT (user_id, date, feature_key, activity_id)
                    DO UPDATE SET value_num = $5, computed_at = NOW()
                    """,
                    user_id,
                    activity_date,
                    activity_id,
                    f"tsfel.{clean_key}",
                    float(value),
                )

        # Also store as compact blob
        await conn.execute(
            """
            INSERT INTO user_daily_features (user_id, date, activity_id, feature_key, value_json, computed_at)
            VALUES ($1, $2, $3, 'tsfel.full_blob', $4::jsonb, NOW())
            ON CONFLICT (user_id, date, feature_key, activity_id)
            DO UPDATE SET value_json = $4::jsonb, computed_at = NOW()
            """,
            user_id,
            activity_date,
            activity_id,
            json.dumps(clean_features),
        )

    return clean_features
