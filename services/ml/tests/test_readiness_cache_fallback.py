"""Readiness failure writes must not replace work done after rollback."""

from __future__ import annotations

import asyncio
import json
from collections.abc import Awaitable, Callable
from datetime import timedelta

import asyncpg
import pytest
import pytest_asyncio

from analytics import readiness
from tests.conftest import seed_user

pytestmark = pytest.mark.concurrency


@pytest_asyncio.fixture
async def cache_user(concurrent_pool):
    async with concurrent_pool.acquire() as conn:
        uid = await seed_user(conn)
    try:
        yield uid
    finally:
        async with concurrent_pool.acquire() as conn:
            await conn.execute("DELETE FROM analytics_cache WHERE user_id = $1::uuid", uid)
            await conn.execute("DELETE FROM users WHERE id = $1::uuid", uid)


async def _seed_cache(conn: asyncpg.Connection, uid: str) -> None:
    await conn.execute(
        """
        INSERT INTO analytics_cache (user_id, cache_key, data, computed_at, expires_at)
        VALUES ($1::uuid, 'readiness', '{"score":41}',
                NOW() - INTERVAL '1 day', NOW() - INTERVAL '18 hours')
        """,
        uid,
    )


async def _cache_row(conn: asyncpg.Connection, uid: str) -> dict | None:
    row = await conn.fetchrow(
        """
        SELECT data, computed_at, expires_at FROM analytics_cache
        WHERE user_id = $1::uuid AND cache_key = 'readiness'
        """,
        uid,
    )
    return dict(row) if row is not None else None


def _fail_computation(
    monkeypatch,
    failing_conn: asyncpg.Connection,
    after_rollback: Callable[[], Awaitable[None]] | None = None,
) -> None:
    """Inject a computation failure, retaining real transactions and cache SQL."""
    original_compute = readiness._compute_readiness_locked
    failed = False

    async def compute(conn, uid, **kwargs):
        nonlocal failed
        if conn is failing_conn:
            failed = True
            # A SQL error also puts the transaction into the failed state.
            await conn.execute("SELECT 1 / 0")
        return await original_compute(conn, uid, **kwargs)

    async def timezone(conn, uid):
        if conn is failing_conn and failed and after_rollback is not None:
            # This loader runs after the failed transaction has exited, before
            # the fallback write. The callback orders competing work without sleeps.
            await after_rollback()
        return "UTC"

    async def no_signal(*args):
        return None

    monkeypatch.setattr(readiness, "_compute_readiness_locked", compute)
    monkeypatch.setattr(readiness, "_load_user_timezone", timezone)
    monkeypatch.setattr(readiness, "_ensure_rhr_changepoint_fresh", no_signal)
    monkeypatch.setattr(readiness, "_read_rhr_changepoint_signal", no_signal)


@pytest.mark.parametrize("existing_cache", [False, True])
async def test_failed_readiness_preserves_completed_worker(concurrent_pool, cache_user, monkeypatch, existing_cache):
    async with concurrent_pool.acquire() as failed_conn, concurrent_pool.acquire() as other_conn:
        if existing_cache:
            await _seed_cache(failed_conn, cache_user)
        completed = {}

        async def finish_other_worker():
            completed["result"] = await readiness.compute_readiness(other_conn, cache_user)
            completed["row"] = await _cache_row(other_conn, cache_user)

        _fail_computation(monkeypatch, failed_conn, finish_other_worker)
        result = await readiness.compute_readiness(failed_conn, cache_user)

        assert completed["result"]["written"] is True
        assert completed["result"]["refusal_reason"] == "no_data"
        assert await _cache_row(other_conn, cache_user) == completed["row"]
        assert result["refusal_reason"] == "service_unavailable"
        assert result["written"] is False


@pytest.mark.parametrize("existing_cache", [False, True])
async def test_failed_readiness_skips_cache_while_other_worker_running(
    concurrent_pool, cache_user, monkeypatch, existing_cache
):
    async with concurrent_pool.acquire() as failed_conn, concurrent_pool.acquire() as other_conn:
        if existing_cache:
            await _seed_cache(failed_conn, cache_user)
        before = await _cache_row(failed_conn, cache_user)
        transaction = other_conn.transaction()
        await transaction.start()
        lock_acquired = False

        async def start_other_worker():
            nonlocal lock_acquired
            lock_acquired = await other_conn.fetchval(
                "SELECT pg_try_advisory_xact_lock(hashtextextended('readiness:' || $1, 0))", cache_user
            )

        try:
            _fail_computation(monkeypatch, failed_conn, start_other_worker)
            async with asyncio.timeout(3):
                result = await readiness.compute_readiness(failed_conn, cache_user)
            assert lock_acquired is True
            assert await _cache_row(failed_conn, cache_user) == before
            assert result["refusal_reason"] == "service_unavailable"
            assert result["written"] is False
        finally:
            await transaction.rollback()


@pytest.mark.parametrize("change", ["replace_same_timestamp", "delete"])
async def test_failed_readiness_preserves_intervening_cache_change(concurrent_pool, cache_user, monkeypatch, change):
    async with concurrent_pool.acquire() as failed_conn, concurrent_pool.acquire() as other_conn:
        await _seed_cache(failed_conn, cache_user)
        changed = {}

        async def change_cache():
            if change == "delete":
                await other_conn.execute(
                    "DELETE FROM analytics_cache WHERE user_id = $1::uuid AND cache_key = 'readiness'", cache_user
                )
            else:
                await other_conn.execute(
                    """
                    UPDATE analytics_cache SET data = '{"score":72}'
                    WHERE user_id = $1::uuid AND cache_key = 'readiness'
                    """,
                    cache_user,
                )
            changed["row"] = await _cache_row(other_conn, cache_user)

        _fail_computation(monkeypatch, failed_conn, change_cache)
        await readiness.compute_readiness(failed_conn, cache_user)
        assert await _cache_row(other_conn, cache_user) == changed["row"]


@pytest.mark.parametrize("existing_cache", [False, True])
async def test_failed_readiness_caches_unavailable_without_other_writer(
    concurrent_pool, cache_user, monkeypatch, existing_cache
):
    async with concurrent_pool.acquire() as conn:
        if existing_cache:
            await _seed_cache(conn, cache_user)
        _fail_computation(monkeypatch, conn)
        result = await readiness.compute_readiness(conn, cache_user)
        row = await _cache_row(conn, cache_user)

        assert result["written"] is False
        assert row is not None
        data = json.loads(row["data"])
        assert data["score"] is None
        assert data["refusal_reason"] == "service_unavailable"
        assert data["refused"] is True
        assert data["computed_at"] == row["computed_at"].isoformat().replace("+00:00", "Z")
        assert row["expires_at"] - row["computed_at"] == timedelta(hours=6)
