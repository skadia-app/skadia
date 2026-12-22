"""Feature engineering using TSFEL.

Extracts ~65 statistical/spectral/fractal features from activity_streams.
Writes to user_daily_features with feature_key prefix 'tsfel.'.
"""

import asyncio
import json
import logging
from datetime import date, datetime, timedelta
from uuid import UUID

import numpy as np
import tsfel

logger = logging.getLogger(__name__)

# TSFEL config: statistical + temporal features (no spectral for irregular data)
TSFEL_CONFIG = tsfel.get_features_by_domain("statistical")

# Sports on foot, where a foot pod can measure: sport.OnFoot of the API.
ON_FOOT_SPORTS = [
    "running",
    "walking",
    "hiking",
    "mountaineering",
    "snowshoeing",
    "floor_climbing",
    "geocaching",
]


def _power_channel(times: list[datetime], watts: list) -> dict:
    """Map each time to its highest valid value; empty without a value above 0 W."""
    by_time: dict = {}
    for time, value in zip(times, watts, strict=True):
        if value is not None and 0 <= value <= 32767:
            by_time[time] = max(value, by_time.get(time, 0))
    return by_time if any(by_time.values()) else {}


def _covered(channel: dict, end: datetime) -> timedelta:
    """Return the time with a value: a sample holds until the next one, at most 10 s."""
    if not channel:
        return timedelta()
    following = [*list(channel)[1:], end + timedelta(seconds=1)]
    gaps = (later - time for time, later in zip(channel, following, strict=True))
    return sum((min(gap, timedelta(seconds=10)) for gap in gaps), timedelta())


def fill_power(times: list[datetime], watts: list, developer: list, *, merged: bool, on_foot: bool) -> list:
    """Return the power a recording stands for, like activityutil.FillPower of the API.

    Rows of one time share the highest value. A recording that never rises above
    0 W has no power. Earlier imports dropped zeros: without a single recorded
    zero a missing value is 0 W, except in a merged activity.

    developer is a second power channel, such as a foot pod. It applies to the
    whole recording on foot, otherwise the device does. A channel that covers less
    than half of the recording gives way if the other one covers more.
    """
    device = _power_channel(times, watts)
    second = _power_channel(times, developer)
    if second:
        recorded, device_time, second_time = (_covered(c, times[-1]) for c in (dict.fromkeys(times, 0), device, second))
        if on_foot:
            second_applies = 2 * second_time >= recorded or second_time >= device_time
        else:
            second_applies = 2 * device_time < recorded and device_time < second_time
        if second_applies:
            return [int(second[time] + 0.5) if time in second else None for time in times]
    missing = 0 if device and not merged and 0 not in device.values() else None
    return [device.get(time, missing) for time in times]


async def compute_activity_features(
    pool,
    user_id: UUID,
    activity_id: UUID,
    activity_date: date,
) -> dict:
    """Extract TSFEL features from the part of the streams that trims and splits leave."""
    rows = await pool.fetch(
        """
        SELECT s.time, s.heart_rate, s.speed_ms, s.power_w, s.altitude_m,
               -- Earlier FIT imports dropped zeros: read all recordings alike.
               NULLIF(s.cadence, 0) AS cadence,
               CASE WHEN jsonb_typeof(s.developer_fields->'Power') = 'number'
                    THEN (s.developer_fields->>'Power')::float8 END AS developer_power_w,
               COALESCE(a.source, '') = 'fusion' AS merged,
               COALESCE(a.sport_type = ANY($2::text[]), false) AS on_foot,
               s.time >= a.started_at AND (a.ended_at IS NULL
                   OR a.ended_at > a.started_at AND s.time <= a.ended_at) AS in_window
        FROM activity_streams s
        JOIN activities a ON a.id = s.activity_id
        WHERE s.activity_id = $1
        ORDER BY s.time
        """,
        activity_id,
        ON_FOOT_SPORTS,
    )

    # A stored window that holds no sample hides nothing, like in the API.
    rows = [r for r in rows if r["in_window"]] or rows
    if len(rows) < 50:
        return {}

    import pandas as pd

    # Build DataFrame from available columns
    columns = {col: [r[col] for r in rows] for col in ["heart_rate", "speed_ms", "cadence", "power_w", "altitude_m"]}
    columns["power_w"] = fill_power(
        [r["time"] for r in rows],
        columns["power_w"],
        [r["developer_power_w"] for r in rows],
        merged=rows[0]["merged"],
        on_foot=rows[0]["on_foot"],
    )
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
