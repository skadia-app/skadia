"""Analytics recomputation and cache persistence for queue messages."""

import asyncio
import json
import logging
from collections.abc import Awaitable, Callable
from typing import Any

import nats

from nats_runtime import (
    MAX_RETRIES,
    RETURN_DELAY_SECONDS,
    _BoundedSemaphoreMap,
    _decode_or_ack,
    _metrics,
    _should_give_up,
    _track_active,
    job_slots,
)

logger = logging.getLogger("nats_consumer")

MAX_CONCURRENT_ANALYTICS_PER_USER = 1
ANALYTICS_HEARTBEAT_SECONDS = 60

# The heartbeat would renew the delivery of a stuck job forever. A computation
# normally takes seconds; allow as long as a delivery lasts without renewal
# (ack_wait in nats_consumer.py). A clustering thread cannot be cancelled. It
# ends by itself and its result is dropped, as only the task writes to the
# database, but until then it uses the CPU without holding a slot.
ANALYTICS_WORK_TIMEOUT_SECONDS = 300
ANALYTICS_CONNECTION_TIMEOUT_SECONDS = 30

# Per-user analytics semaphores (bounded: max _SEM_MAP_CAP entries).
# Single asyncio event-loop required; do not access from multiple loops.
_analytics_semaphores = _BoundedSemaphoreMap(MAX_CONCURRENT_ANALYTICS_PER_USER)


class _JetStreamAnalyticsPublisher:
    """Thin wrapper around the JetStream context that exposes the
    `publish_analytics_invalidate` contract expected by self-writing
    analytics modules (e.g. readiness pref-race re-publish).
    """

    __slots__ = ("_js",)

    def __init__(self, js):
        self._js = js

    async def publish_analytics_invalidate(self, user_id: str) -> None:
        await self._js.publish(
            "skadia.analytics.invalidate",
            json.dumps({"user_id": user_id}).encode(),
        )


async def _return_analytics_message(msg: Any) -> None:
    """Return a message whose handler was cancelled, or give up after the last delivery."""
    if _should_give_up(msg):
        logger.error("Shutdown ended the last delivery of an analytics message, giving up")
        await msg.ack()
    else:
        await msg.nak(delay=RETURN_DELAY_SECONDS)


async def _process_analytics_message(
    msg: Any,
    nc: nats.NATS,
    publisher: Any = None,
    *,
    get_pool: Callable[..., Awaitable[Any]],
    cluster_activities: Callable[..., Awaitable[Any]],
    handle_readiness_message: Callable[..., Awaitable[Any]],
    shared_semaphore: asyncio.Semaphore,
) -> None:
    """Recompute all analytics modules for a user's invalidation event.

    Cache each result while isolating individual module failures.

    `publisher` is injected for self-writing modules (readiness uses it for
    pref-race re-publish). When omitted, a default JetStream publisher is
    derived from `nc` — kept overridable so tests can substitute a fake.

    The caller must not hold a slot of *shared_semaphore*.
    """
    data = await _decode_or_ack(msg, "analytics")
    if data is None:
        return

    user_id = data.get("user_id", "")
    if not user_id:
        logger.error("analytics: missing user_id in message")
        await msg.ack()
        return

    if publisher is None:
        publisher = _JetStreamAnalyticsPublisher(nc.jetstream())

    # At most one concurrent analytics job per user.
    async with job_slots(msg, ANALYTICS_HEARTBEAT_SECONDS, _analytics_semaphores, user_id, shared_semaphore):
        with _track_active():
            try:
                pool = await get_pool()

                # Acquire a single connection for all analytics modules
                # to avoid exhausting the pool (previously up to 9 connections)
                async with (
                    asyncio.timeout(ANALYTICS_WORK_TIMEOUT_SECONDS),
                    pool.acquire(timeout=ANALYTICS_CONNECTION_TIMEOUT_SECONDS) as conn,
                ):
                    # Each tuple: (cache_key, module_fn, self_writes)
                    # self_writes=True means the module wrote analytics_cache
                    # itself (in its own transaction); caller MUST NOT
                    # _upsert_analytics_cache afterwards.
                    modules = [
                        ("clusters", cluster_activities, False),
                        ("readiness", handle_readiness_message, True),
                    ]

                    # Flag set by any self-writing module that requests a NAK
                    # (e.g. readiness already_running — another worker holds the
                    # lock; redelivery after 2 s lets the lock-holder finish).
                    nak_delay: int | None = None

                    failed_modules: list[str] = []
                    for cache_key, module_fn, self_writes in modules:
                        try:
                            if self_writes:
                                mod_result = await module_fn(conn, user_id, publisher)
                                # already_running: another compute is in flight.
                                # NAK so this message is redelivered once the
                                # lock-holder has committed. 2 s is intentional:
                                # readiness compute is typically <1 s; 2 s gives
                                # enough headroom without overloading the queue.
                                if (
                                    isinstance(mod_result, dict)
                                    and mod_result.get("refusal_reason") == "already_running"
                                ):
                                    nak_delay = 2
                            else:
                                result = await module_fn(conn, user_id)
                                await _upsert_analytics_cache(conn, user_id, cache_key, result)
                            logger.debug("analytics: computed %s for user %s", cache_key, user_id)
                        except Exception as e:
                            failed_modules.append(cache_key)
                            logger.error(
                                "analytics: module %r failed for user %s: %s",
                                cache_key,
                                user_id,
                                e,
                            )

                if failed_modules:
                    _metrics["errors_total"] += 1
                    if "clusters" in failed_modules:
                        _metrics["clustering_errors_total"] += 1
                    logger.error("analytics: incomplete recompute", extra={"failed_modules": failed_modules})

                if nak_delay is not None:
                    logger.debug(
                        "analytics: readiness already_running for user %s — NAK delay=%ds",
                        user_id,
                        nak_delay,
                    )
                    await msg.nak(delay=nak_delay)
                    return

                await msg.ack()
                if failed_modules:
                    return
                _metrics["processed_total"] += 1
                logger.info("analytics: recomputed all modules for user %s", user_id)
            except Exception as e:
                logger.error("analytics: fatal error for user %s: %r", user_id, e)
                _metrics["errors_total"] += 1

                if _should_give_up(msg):
                    logger.error(
                        "analytics: max retries (%d) reached for user %s, giving up",
                        MAX_RETRIES,
                        user_id,
                    )
                    await msg.ack()
                else:
                    await msg.nak(delay=60)


async def _upsert_analytics_cache(conn, user_id: str, cache_key: str, result) -> None:
    """Upsert one analytics result into the shared cache."""
    await conn.execute(
        """
        INSERT INTO analytics_cache (user_id, cache_key, computed_at, data)
        VALUES ($1, $2, NOW(), $3::jsonb)
        ON CONFLICT (user_id, cache_key) DO UPDATE
        SET data = EXCLUDED.data, computed_at = EXCLUDED.computed_at
        """,
        user_id,
        cache_key,
        json.dumps(result),
    )
