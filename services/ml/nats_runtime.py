"""Shared limits, message helpers, and counters for ML queue consumers."""

import asyncio
import contextlib
import json
import logging
import time
import uuid
from collections import OrderedDict
from collections.abc import AsyncIterator, Awaitable
from typing import Any

logger = logging.getLogger("nats_consumer")

MAX_RETRIES = 3

# Pause before a message returned at shutdown is delivered again. Without it,
# a few quick restarts would use up MAX_RETRIES within seconds.
RETURN_DELAY_SECONDS = 30

# Soft cap and idle TTL for per-user semaphore maps.
# On insertion, prune idle entries while retaining active holders and waiters.
# Busy entries may keep the map above the soft cap.
_SEM_MAP_CAP = 10_000
_SEM_MAP_TTL = 3_600  # seconds


class _UsageTrackedSemaphore(asyncio.BoundedSemaphore):
    """Count both holders and waiters without relying on asyncio internals."""

    def __init__(self, value: int) -> None:
        super().__init__(value)
        self._users = 0

    @property
    def idle(self) -> bool:
        return self._users == 0

    async def acquire(self) -> bool:
        self._users += 1
        try:
            return await super().acquire()
        except BaseException:
            self._users -= 1
            raise

    def release(self) -> None:
        super().release()
        self._users -= 1


class _BoundedSemaphoreMap:
    """OrderedDict-backed map of per-user asyncio.Semaphore objects.

    Eviction strategy (C — lazy TTL + LRU-Cap):
    - Every __getitem__ moves the key to the end (LRU touch) and records the
      current time as the last-access timestamp.
    - Inserting a new key triggers eviction. Above *cap*, remove the oldest
      idle entries toward *cap* // 2 total retained entries, where possible.
      Holders, waiters and the newly returned entry are retained, so the cap
      is not a hard limit. Partial acquisition remains active until release.
    - At or below *cap*, insertion removes idle entries whose last access is
      older than *ttl* seconds.

    Thread-safety: single asyncio event-loop required; do not access from
    multiple loops. Callers must acquire the returned semaphore without an
    intervening await, so eviction cannot run between lookup and acquisition.
    """

    def __init__(self, initial_value: int, cap: int = _SEM_MAP_CAP, ttl: float = _SEM_MAP_TTL) -> None:
        self._initial = initial_value
        self._cap = cap
        self._ttl = ttl
        # Maps user_id → (semaphore, last_access_ts)
        self._store: OrderedDict[str, tuple[_UsageTrackedSemaphore, float]] = OrderedDict()

    def __getitem__(self, key: str) -> asyncio.Semaphore:
        now = time.monotonic()
        if key in self._store:
            sem, _ = self._store[key]
            self._store.move_to_end(key)
            self._store[key] = (sem, now)
        else:
            sem = _UsageTrackedSemaphore(self._initial)
            self._store[key] = (sem, now)
            self._store.move_to_end(key)
            self._maybe_evict(now, protected_key=key)
        return sem

    def _maybe_evict(self, now: float, protected_key: str | None = None) -> None:
        """Evict only unused entries, preserving pending and partial acquisitions."""
        if len(self._store) > 2 * self._cap:
            logger.warning(
                "BoundedSemaphoreMap above 2x cap (%d entries, cap=%d) — possibly leaked semaphores from stuck workers",
                len(self._store),
                self._cap,
            )

        if len(self._store) <= self._cap:
            # Even below cap, evict TTL-expired idle entries to free memory
            # progressively rather than waiting for a burst.
            stale = [
                k for k, (s, ts) in self._store.items() if k != protected_key and (now - ts) > self._ttl and s.idle
            ]
            for k in stale:
                del self._store[k]
            return

        # Over cap: aim for cap // 2 total retained entries, skipping busy entries.
        target = len(self._store) - self._cap // 2
        evicted = 0
        to_delete = []
        for k, (s, _) in self._store.items():
            if evicted >= target:
                break
            if k != protected_key and s.idle:
                to_delete.append(k)
                evicted += 1
        for k in to_delete:
            del self._store[k]

    def __len__(self) -> int:
        return len(self._store)

    def __contains__(self, key: object) -> bool:
        return key in self._store


# Metrics counters
_metrics = {
    "active_tasks": 0,
    "processed_total": 0,
    "errors_total": 0,
    "clustering_errors_total": 0,
}


def get_metrics() -> dict:
    return dict(_metrics)


def _valid_uuid(value: object) -> str | None:
    try:
        parsed = uuid.UUID(str(value))
    except (TypeError, ValueError, AttributeError):
        return None
    return str(parsed)


@contextlib.contextmanager
def _track_active():
    """Increment active_tasks on entry and decrement on exit (always)."""
    _metrics["active_tasks"] += 1
    try:
        yield
    finally:
        _metrics["active_tasks"] -= 1


def delivery_count(msg: Any) -> int:
    num_delivered = getattr(getattr(msg, "metadata", None), "num_delivered", None)
    return num_delivered if num_delivered is not None else MAX_RETRIES + 1


def _should_give_up(msg) -> bool:
    """Return True on the JetStream delivery that reaches the configured max."""
    return delivery_count(msg) >= MAX_RETRIES


def is_settled(msg: Any) -> bool:
    """Return whether the message was acknowledged or returned."""
    return getattr(msg, "is_acked", False)


async def _decode_or_ack(msg, label: str) -> "dict | None":
    """Decode JSON from a NATS message. On failure, ack and return None."""
    try:
        return json.loads(msg.data.decode())
    except (json.JSONDecodeError, UnicodeDecodeError):
        logger.error("Invalid %s payload: %s", label, msg.data)
        await msg.ack()
        return None


@contextlib.asynccontextmanager
async def _in_progress_heartbeat(msg: Any, interval_seconds: float) -> AsyncIterator[None]:
    """Renew the JetStream delivery until the message is settled or the block ends.

    Renewing a returned message would replace the delay of its return.
    """
    heartbeat = getattr(msg, "in_progress", None)
    if heartbeat is None:
        yield
        return
    done = asyncio.Event()

    async def pulse() -> None:
        while not done.is_set():
            try:
                await asyncio.wait_for(done.wait(), timeout=interval_seconds)
            except TimeoutError:
                if is_settled(msg):
                    return
                try:
                    await heartbeat()
                except Exception as exc:
                    logger.warning("in-progress heartbeat failed: %s", exc)

    task = asyncio.create_task(pulse())
    try:
        yield
    finally:
        done.set()
        task.cancel()
        with contextlib.suppress(asyncio.CancelledError):
            await task


async def run_with_in_progress_heartbeat(
    msg: Any,
    awaitable: Awaitable[Any],
    timeout_seconds: float | None,
    interval_seconds: float,
) -> Any:
    """Renew JetStream delivery; None delegates deadlines to the work itself."""
    async with _in_progress_heartbeat(msg, interval_seconds):
        return await asyncio.wait_for(awaitable, timeout=timeout_seconds)


@contextlib.asynccontextmanager
async def job_slots(
    msg: Any,
    heartbeat_seconds: float,
    user_semaphores: _BoundedSemaphoreMap,
    user_id: str,
    *others: asyncio.Semaphore,
) -> AsyncIterator[None]:
    """Wait for the slot of the user, then for the *others* in order.

    Pass the semaphore shared by all consumers last, so that a waiting job
    never holds one of its slots. As long as every consumer keeps this order,
    waiting jobs cannot deadlock.

    The heartbeat covers the wait as well. Otherwise the message would be
    delivered again while it waits and run out of deliveries.
    """
    async with _in_progress_heartbeat(msg, heartbeat_seconds), contextlib.AsyncExitStack() as held:
        await held.enter_async_context(user_semaphores[user_id])
        for semaphore in others:
            await held.enter_async_context(semaphore)
        yield
