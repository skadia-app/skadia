"""Readiness-specific refresh and interpretation of the resting-HR cache.

The worker controls when refresh is allowed and supplies detector, clock and
interpretation callbacks, keeping refresh work outside its readiness transaction.
"""

from __future__ import annotations

import json
import logging
from collections.abc import Awaitable, Callable
from datetime import datetime
from typing import Any
from zoneinfo import ZoneInfo


async def _ensure_rhr_changepoint_fresh(
    conn,
    user_id: str,
    *,
    detector: Callable[[Any, str, str], Awaitable[list[dict]]],
    logger: logging.Logger,
) -> None:
    """Refresh analytics_cache cache_key='changepoints.resting_hr' if stale.

    Runs outside the readiness compute transaction so the
    detect_changepoints work — which can run for seconds on a long
    resting_hr series — does not extend the readiness write tx and the
    advisory lock window. Caller invokes this BEFORE opening the readiness
    transaction in its own short-lived tx.
    """
    row = await conn.fetchrow(
        """
        SELECT computed_at,
               EXTRACT(EPOCH FROM (NOW() - computed_at)) / 3600.0 AS age_h
          FROM analytics_cache
         WHERE user_id = $1::uuid
           AND cache_key = 'changepoints.resting_hr'
        """,
        user_id,
    )
    needs_recompute = (
        row is None or row["computed_at"] is None or (row["age_h"] is not None and float(row["age_h"]) > 24.0)
    )
    if not needs_recompute:
        return

    try:
        cps = await detector(conn, user_id, "resting_hr")
        async with conn.transaction():
            await conn.execute(
                """
                INSERT INTO analytics_cache (user_id, cache_key, data, computed_at)
                VALUES ($1::uuid, 'changepoints.resting_hr', $2::jsonb, NOW())
                ON CONFLICT (user_id, cache_key) DO UPDATE
                SET data = EXCLUDED.data, computed_at = EXCLUDED.computed_at
                """,
                user_id,
                json.dumps(cps),
            )
    except Exception as exc:  # pragma: no cover — defensive
        logger.warning("rhr changepoint auto-trigger failed for %s: %s", user_id, exc)


def _interpret_rhr_changepoint(
    data: Any,
    user_tz: str,
    *,
    clock: type[datetime],
    logger: logging.Logger,
) -> str | None:
    """Pure interpretation of cached changepoint data → signal string."""
    if isinstance(data, str):
        try:
            data = json.loads(data)
        except json.JSONDecodeError:
            return None
    if not isinstance(data, list) or not data:
        return None

    # Newest changepoint date
    latest_iso = None
    for cp in data:
        if not isinstance(cp, dict):
            continue
        d = cp.get("date") or cp.get("changepoint_date")
        if d and (latest_iso is None or d > latest_iso):
            latest_iso = d
    if latest_iso is None:
        return None
    try:
        # Accept both 'YYYY-MM-DD' and full datetime ISO strings.
        latest = clock.fromisoformat(latest_iso).date()
    except (ValueError, TypeError) as exc:
        logger.warning("rhr changepoint date parse failed for %r: %s", latest_iso, exc)
        return None
    user_today = clock.now(ZoneInfo(user_tz)).date()
    if (user_today - latest).days < 7:
        return "rhr_changepoint_recent"
    return None


async def _read_rhr_changepoint_signal(
    conn,
    user_id: str,
    user_tz: str,
    *,
    interpret: Callable[[Any, str], str | None],
) -> str | None:
    """Read-only signal lookup — assumes the cache has already been refreshed
    by `_ensure_rhr_changepoint_fresh`. Safe inside the readiness tx."""
    row = await conn.fetchrow(
        """
        SELECT data
          FROM analytics_cache
         WHERE user_id = $1::uuid
           AND cache_key = 'changepoints.resting_hr'
        """,
        user_id,
    )
    if row is None or row["data"] is None:
        return None
    return interpret(row["data"], user_tz)
