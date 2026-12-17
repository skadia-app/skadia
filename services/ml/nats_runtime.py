"""Shared limits, message helpers, and counters for ML queue consumers."""

import asyncio
import contextlib
import json
import logging
import time
import uuid
from collections import OrderedDict

logger = logging.getLogger("nats_consumer")

MAX_RETRIES = 3
MAX_CONCURRENT_PER_USER = 2
MAX_CONCURRENT_ANALYTICS_PER_USER = 1
MAX_GLOBAL_CONCURRENT = 5
MAX_CONCURRENT_PHOTO_EMBED = 2

# Global semaphore to prevent resource exhaustion under burst load
_global_semaphore = asyncio.Semaphore(MAX_GLOBAL_CONCURRENT)

# Cap and TTL for per-user semaphore maps.
# At 100k+ users, unbounded defaultdicts would accumulate hundreds of thousands
# of Semaphore objects. These constants bound memory: max 10 000 entries, idle
# entries (unused for >1 h) are evicted lazily at access time.
_SEM_MAP_CAP = 10_000
_SEM_MAP_TTL = 3_600  # seconds


class _BoundedSemaphoreMap:
    """OrderedDict-backed map of per-user asyncio.Semaphore objects.

    Eviction strategy (C — lazy TTL + LRU-Cap):
    - Every __getitem__ moves the key to the end (LRU touch) and records the
      current time as the last-access timestamp.
    - After the touch, if the map exceeds *cap* entries, the oldest 50 % of
      entries that are *not* currently acquired are evicted.  Acquired
      semaphores (Semaphore.locked() == True, i.e. value==0) are never evicted —
      evicting an acquired semaphore would leave awaiting coroutines
      permanently blocked.
    - TTL is checked opportunistically during eviction: entries whose last
      access is older than *ttl* seconds are preferred candidates even when the
      map is below *cap*.

    Thread-safety: single asyncio event-loop required; do not access from
    multiple loops.  No asyncio.Lock needed because mutation only happens in
    the single event loop's coroutines.
    """

    def __init__(self, initial_value: int, cap: int = _SEM_MAP_CAP, ttl: float = _SEM_MAP_TTL) -> None:
        self._initial = initial_value
        self._cap = cap
        self._ttl = ttl
        # Maps user_id → (semaphore, last_access_ts)
        self._store: OrderedDict[str, tuple[asyncio.Semaphore, float]] = OrderedDict()

    def __getitem__(self, key: str) -> asyncio.Semaphore:
        now = time.monotonic()
        if key in self._store:
            sem, _ = self._store[key]
            self._store.move_to_end(key)
            self._store[key] = (sem, now)
        else:
            sem = asyncio.Semaphore(self._initial)
            self._store[key] = (sem, now)
            self._store.move_to_end(key)
            self._maybe_evict(now)
        return sem

    def _maybe_evict(self, now: float) -> None:
        """Evict stale / over-cap entries that are not currently acquired.

        Uses the public asyncio.Semaphore.locked() API (stable since Python 3.10)
        rather than the private _value attribute to determine whether a semaphore
        is safe to evict.  A semaphore is evictable when it is not locked
        (i.e. at least one permit is free and no waiter is blocked on it).
        """
        if len(self._store) > 2 * self._cap:
            logger.warning(
                "BoundedSemaphoreMap above 2x cap (%d entries, cap=%d) — possibly leaked semaphores from stuck workers",
                len(self._store),
                self._cap,
            )

        if len(self._store) <= self._cap:
            # Even below cap, evict TTL-expired idle entries to free memory
            # progressively rather than waiting for a burst.
            stale = [k for k, (s, ts) in self._store.items() if (now - ts) > self._ttl and not s.locked()]
            for k in stale:
                del self._store[k]
            return

        # Over cap: evict oldest 50 % of evictable entries.
        target = len(self._store) - self._cap // 2
        evicted = 0
        to_delete = []
        for k, (s, _) in self._store.items():
            if evicted >= target:
                break
            if not s.locked():  # not currently acquired (public API, no _value)
                to_delete.append(k)
                evicted += 1
        for k in to_delete:
            del self._store[k]

    def __len__(self) -> int:
        return len(self._store)

    def __contains__(self, key: object) -> bool:
        return key in self._store


# Per-user semaphores for rate limiting (bounded: max _SEM_MAP_CAP entries).
# Single asyncio event-loop required; do not access from multiple loops.
_user_semaphores = _BoundedSemaphoreMap(MAX_CONCURRENT_PER_USER)

# Per-user analytics semaphores (bounded: max _SEM_MAP_CAP entries).
# Single asyncio event-loop required; do not access from multiple loops.
_analytics_semaphores = _BoundedSemaphoreMap(MAX_CONCURRENT_ANALYTICS_PER_USER)

# Global semaphore for photo embedding (CPU/GPU-bound CLIP inference)
_photo_embed_semaphore = asyncio.Semaphore(MAX_CONCURRENT_PHOTO_EMBED)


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


def _should_give_up(msg) -> bool:
    """Return True on the JetStream delivery that reaches the configured max."""
    num_delivered = getattr(getattr(msg, "metadata", None), "num_delivered", None)
    retry_count = num_delivered if num_delivered is not None else (MAX_RETRIES + 1)
    return retry_count >= MAX_RETRIES


async def _decode_or_ack(msg, label: str) -> "dict | None":
    """Decode JSON from a NATS message. On failure, ack and return None."""
    try:
        return json.loads(msg.data.decode())
    except (json.JSONDecodeError, UnicodeDecodeError):
        logger.error("Invalid %s payload: %s", label, msg.data)
        await msg.ack()
        return None
