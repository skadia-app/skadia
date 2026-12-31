"""Photo embedding lifecycle regressions using real PostgreSQL and synthetic photos."""

from __future__ import annotations

import asyncio
import importlib
import json
import os
import sys
import types
import uuid
from collections.abc import AsyncIterator
from contextlib import asynccontextmanager, nullcontext
from pathlib import Path

import asyncpg
import pytest
import pytest_asyncio

# S3 is injected in these lifecycle tests; a minimal local Python runtime may
# lack this optional storage client, matching test_nats_consumer's convention.
try:
    importlib.import_module("aioboto3")
except ImportError:
    sys.modules.setdefault("aioboto3", types.ModuleType("aioboto3"))

import nats_photo
import nats_photo_state
from db import ACTIVE_FILE_SQL
from nats_runtime import MAX_RETRIES, get_metrics
from tests.conftest import seed_user
from tests.service_login import SETTINGS, ServiceConnection


class Message:
    def __init__(self, photo: dict, delivery: int = 1):
        self.data = json.dumps(photo).encode()
        self.metadata = types.SimpleNamespace(num_delivered=delivery)
        self.acked = 0
        self.naked = 0

    async def ack(self) -> None:
        self.acked += 1

    async def nak(self, delay: int = 0) -> None:
        self.naked += 1

    async def in_progress(self) -> None:
        pass


class Publisher:
    def __init__(self):
        self.photos: list[dict] = []

    pending = 0
    # A busy worker must not keep the next batch waiting.
    ack_pending = nats_photo.MAX_BUSY_DELIVERIES

    async def consumer_info(self) -> types.SimpleNamespace:
        return types.SimpleNamespace(num_pending=self.pending, num_ack_pending=self.ack_pending)

    async def publish(self, subject: str, payload: bytes) -> None:
        assert subject == "skadia.photo.embed"
        self.photos.append(json.loads(payload))


@pytest_asyncio.fixture
async def photo_users(concurrent_pool: asyncpg.Pool) -> AsyncIterator[tuple[asyncpg.Pool, list[str]]]:
    users: list[str] = []
    async with concurrent_pool.acquire() as conn:
        for _ in range(2):
            user = await seed_user(conn)
            users.append(user)
            await conn.execute(
                "INSERT INTO user_enrichment_settings (user_id) VALUES ($1) ON CONFLICT DO NOTHING", user
            )
    try:
        yield concurrent_pool, users
    finally:
        async with concurrent_pool.acquire() as conn:
            await conn.execute("DELETE FROM background_jobs WHERE user_id = ANY($1::text[])", users)
            await conn.execute("DELETE FROM users WHERE id = ANY($1::uuid[])", users)


async def add_photo(pool: asyncpg.Pool, user: str, *, activity: str | None = None, active: bool = True) -> dict:
    photo, file_id = str(uuid.uuid4()), str(uuid.uuid4())
    async with pool.acquire() as conn:
        await conn.execute(
            """INSERT INTO user_files
               (id,user_id,file_type,storage_backend,storage_path,content_type,file_name,size_bytes,status)
               VALUES ($1,$2,'media','local',$3,'image/jpeg','synthetic photo',4,$4)""",
            file_id,
            user,
            f"synthetic/{file_id}.jpg",
            "active" if active else "archived",
        )
        await conn.execute(
            """INSERT INTO activity_photos
               (id,user_id,activity_id,file_id,original_filename,content_type,file_size_bytes)
               VALUES ($1,$2,$3,$4,'synthetic photo','image/jpeg',4)""",
            photo,
            user,
            activity,
            file_id,
        )
    return {"photo_id": photo, "user_id": user, "file_id": file_id}


async def enabled(*args) -> bool:
    return False


async def ready() -> tuple[bool, dict]:
    return True, {}


async def process(pool: asyncpg.Pool, photo: dict, download, *, delivery: int = 1) -> Message:
    msg = Message(photo, delivery)
    await nats_photo._process_photo_embed(
        msg,
        pool,
        None,
        download_user_file=download,
        _stop_if_full_processing_unavailable=enabled,
        max_image_bytes=1024,
        max_video_bytes=2048,
    )
    return msg


def end_catch_up_after_one_pass(patch) -> None:
    async def stop(seconds: int) -> None:
        assert seconds == 60
        raise asyncio.CancelledError()

    patch.setattr(nats_photo.asyncio, "sleep", stop)


async def scan(pool: asyncpg.Pool, monkeypatch) -> list[dict]:
    """Run an ordinary pass between scheduled retries."""

    async def no_scheduled_retries(conn: asyncpg.Connection) -> set[str]:
        return set()

    publisher = Publisher()
    with monkeypatch.context() as patch:
        patch.setattr(nats_photo, "list_failed_accounts", no_scheduled_retries)
        end_catch_up_after_one_pass(patch)
        with pytest.raises(asyncio.CancelledError):
            await nats_photo._catchup_missing_embeddings(
                pool,
                publisher,
                publisher,
                _full_only_processing_disabled=lambda: False,
                _storage_read_ready_for_full_processing=ready,
            )
    return publisher.photos


async def start_workers(pools: list[asyncpg.Pool], monkeypatch) -> None:
    """Start one worker per pool at the same time, up to the end of its first catch-up pass."""
    # A minimal local runtime may lack its clients; CI rejects a skipped case.
    nats_consumer = pytest.importorskip("nats_consumer")

    class Stream(Publisher):
        async def find_stream_name_by_subject(self, subject: str) -> str:
            return "synthetic"

        async def pull_subscribe(self, *args, **kwargs) -> object:
            return self if args[0] == "skadia.photo.embed" else object()

    async def no_messages(*args, **kwargs) -> None:
        pass

    unused = iter(pools)

    async def next_pool() -> asyncpg.Pool:
        return next(unused)

    async def start() -> None:
        for task in await nats_consumer.start_consumers(types.SimpleNamespace(jetstream=Stream)):
            await asyncio.gather(task, return_exceptions=True)

    # A pass logs its errors and carries on, so a failed one would look finished.
    failures: list[tuple] = []
    with monkeypatch.context() as patch:
        end_catch_up_after_one_pass(patch)
        patch.setattr(nats_photo.logger, "warning", lambda *args: failures.append(args))
        patch.setattr(nats_consumer, "get_pool", next_pool)
        patch.setattr(nats_consumer, "_pull_loop", no_messages)
        patch.setattr(nats_consumer, "_full_only_processing_disabled", lambda: False)
        patch.setattr(nats_consumer, "_storage_read_ready_for_full_processing", ready)
        await asyncio.gather(*(start() for _ in pools))
    assert failures == []


async def failing_download(*args, **kwargs) -> bytes:
    raise RuntimeError("synthetic unavailable image")


async def successful_download(*args, **kwargs) -> bytes:
    return b"synthetic-image"


@pytest.fixture(autouse=True)
def synthetic_embeddings(monkeypatch):
    async def embed(*args, **kwargs) -> list[float]:
        return [0.1] * 1152

    from models import clip

    monkeypatch.setattr(clip, "embed_image", embed)
    monkeypatch.setattr(clip, "embed_video_bytes", embed)
    monkeypatch.setattr(
        nats_photo, "image_model", types.SimpleNamespace(photo=nullcontext, accepting=True, request=lambda: None)
    )


@pytest.mark.asyncio
async def test_login_of_the_service_writes_an_embedding_on_a_fresh_connection(photo_users, service_url):
    """The driver changes a setting when a new connection first meets the vector type."""
    pool, users = photo_users
    photo = await add_photo(pool, users[0])
    async with asyncpg.create_pool(service_url, min_size=1, max_size=1) as fresh:
        assert (await process(fresh, photo, successful_download)).acked == 1
    async with pool.acquire() as conn:
        assert await conn.fetchval(
            "SELECT clip_embedding IS NOT NULL FROM activity_photos WHERE id=$1", photo["photo_id"]
        )


@pytest.mark.asyncio
async def test_last_failure_keeps_sibling_runnable_and_finishes_after_mixed_outcomes(photo_users, monkeypatch):
    pool, users = photo_users
    async with pool.acquire() as conn:
        activity = await conn.fetchval(
            "INSERT INTO activities (user_id,title,sport_type,started_at) VALUES ($1,'Synthetic ride','cycling',now()) RETURNING id",
            users[0],
        )
    failed = await add_photo(pool, users[0], activity=str(activity))
    sibling = await add_photo(pool, users[0], activity=str(activity))
    await add_photo(pool, users[0], active=False)
    await scan(pool, monkeypatch)
    msg = await process(pool, failed, failing_download, delivery=MAX_RETRIES)
    assert msg.acked == 1
    selected = await scan(pool, monkeypatch)
    assert [row for row in selected if row["user_id"] == users[0]] == [
        {**sibling, "content_type": "image/jpeg", "video_clip_frames": 4}
    ]
    async with pool.acquire() as conn:
        progress = await conn.fetchrow(
            "SELECT status,progress_current,progress_total FROM background_jobs WHERE user_id=$1 AND job_type='photo_clip_embed'",
            users[0],
        )
    # The archived photo and terminal failure are settled. The valid sibling
    # is still pending, so the job remains running.
    assert progress is not None
    assert (progress["status"], progress["progress_current"], progress["progress_total"]) == ("running", 2, 3)
    success = await process(pool, sibling, successful_download)
    assert success.acked == 1
    for _ in range(2):
        assert not [row for row in await scan(pool, monkeypatch) if row["user_id"] == users[0]]
    async with pool.acquire() as conn:
        jobs = await conn.fetch(
            "SELECT status,progress_current,progress_total,error,metadata FROM background_jobs WHERE user_id=$1 AND job_type='photo_clip_embed'",
            users[0],
        )
    assert len(jobs) == 1
    job = jobs[0]
    assert (job["status"], job["progress_current"], job["progress_total"]) == ("failed", 3, 3)
    assert job["error"]
    assert json.loads(job["metadata"])["params"] == {"succeeded": 1, "failed": 1, "skipped": 1}


@pytest.mark.asyncio
async def test_claimed_photo_source_is_skipped(photo_users, monkeypatch):
    pool, users = photo_users
    await add_photo(pool, users[0])
    pending = await add_photo(pool, users[1])
    async with pool.acquire() as conn:
        await conn.execute(
            "UPDATE users SET is_active=false, deleted_at=now(), purge_started_at=now() WHERE id=$1", users[0]
        )
    selected = await scan(pool, monkeypatch)
    assert [row["photo_id"] for row in selected if row["user_id"] in users] == [pending["photo_id"]]


@pytest.mark.asyncio
async def test_inactive_only_account_finishes_while_another_account_remains_pending(photo_users, monkeypatch):
    pool, users = photo_users
    await add_photo(pool, users[0], active=False)
    pending = await add_photo(pool, users[1])
    async with pool.acquire() as conn:
        await conn.execute("INSERT INTO background_jobs(user_id,job_type) VALUES($1,'photo_clip_embed')", users[0])
    selected = await scan(pool, monkeypatch)
    assert [row["photo_id"] for row in selected if row["user_id"] in users] == [pending["photo_id"]]
    async with pool.acquire() as conn:
        assert (
            await conn.fetchval(
                "SELECT status FROM background_jobs WHERE user_id=$1 AND job_type='photo_clip_embed'", users[0]
            )
            == "completed"
        )


@pytest.mark.asyncio
async def test_legacy_activity_error_is_preserved_without_suppressing_photos(photo_users, monkeypatch):
    pool, users = photo_users
    async with pool.acquire() as conn:
        activity = await conn.fetchval(
            "INSERT INTO activities(user_id,title,sport_type,started_at) VALUES($1,'Synthetic ride','cycling',now()) RETURNING id",
            users[0],
        )
        old_error = await conn.fetchval(
            "INSERT INTO enrichment_errors(activity_id,module,error_message) VALUES($1,'clip_embedding','Legacy failure without photo identity') RETURNING id",
            activity,
        )
    photo = await add_photo(pool, users[0], activity=str(activity))
    selected = await scan(pool, monkeypatch)
    assert photo["photo_id"] in [row["photo_id"] for row in selected]
    async with pool.acquire() as conn:
        assert (
            await conn.fetchval("SELECT error_message FROM enrichment_errors WHERE id=$1", old_error)
            == "Legacy failure without photo identity"
        )


@pytest.mark.asyncio
async def test_busy_photo_does_not_finish_account_or_block_another_account(photo_users, monkeypatch):
    pool, users = photo_users
    photo = await add_photo(pool, users[0])
    peer = await add_photo(pool, users[1])
    await scan(pool, monkeypatch)
    started, release = asyncio.Event(), asyncio.Event()
    downloads = 0

    async def blocked_download(*args, **kwargs) -> bytes:
        nonlocal downloads
        downloads += 1
        started.set()
        await release.wait()
        return b"synthetic-image"

    worker = asyncio.create_task(process(pool, photo, blocked_download))
    try:
        await asyncio.wait_for(started.wait(), 2)
        # A duplicate in a second replica owns a separate local photo slot.
        with monkeypatch.context() as other:
            other.setattr(nats_photo, "_photo_embed_semaphore", asyncio.Semaphore(1))
            duplicate = await asyncio.wait_for(process(pool, photo, blocked_download), 2)
        assert duplicate.acked == 1
        assert downloads == 1
        async with pool.acquire() as conn:
            await conn.execute("UPDATE user_files SET status='archived' WHERE id=$1", photo["file_id"])
        selected = await asyncio.wait_for(scan(pool, monkeypatch), 2)
        assert peer["photo_id"] in [row["photo_id"] for row in selected]
        async with pool.acquire() as conn:
            assert (
                await conn.fetchval(
                    "SELECT status FROM background_jobs WHERE user_id=$1 AND job_type='photo_clip_embed'", users[0]
                )
                == "running"
            )
        release.set()
        await asyncio.wait_for(worker, 2)
        await scan(pool, monkeypatch)
        async with pool.acquire() as conn:
            assert await conn.fetchval(
                "SELECT clip_embedding IS NULL FROM activity_photos WHERE id=$1", photo["photo_id"]
            )
            assert (
                await conn.fetchval(
                    "SELECT status FROM background_jobs WHERE user_id=$1 AND job_type='photo_clip_embed'", users[0]
                )
                == "completed"
            )
    finally:
        release.set()
        if not worker.done():
            worker.cancel()
        await asyncio.gather(worker, return_exceptions=True)


@pytest.mark.asyncio
async def test_cancelled_original_leaves_duplicate_acknowledged_photo_recoverable(photo_users, monkeypatch):
    pool, users = photo_users
    photo = await add_photo(pool, users[0])
    started = asyncio.Event()

    async def blocked_download(*args, **kwargs) -> bytes:
        started.set()
        await asyncio.Event().wait()
        return b"unreachable"

    worker = asyncio.create_task(process(pool, photo, blocked_download))
    try:
        await asyncio.wait_for(started.wait(), 2)
        # A duplicate in a second replica owns a separate local photo slot.
        with monkeypatch.context() as other:
            other.setattr(nats_photo, "_photo_embed_semaphore", asyncio.Semaphore(1))
            duplicate = await asyncio.wait_for(process(pool, photo, blocked_download), 2)
        assert duplicate.acked == 1
    finally:
        worker.cancel()
        await asyncio.gather(worker, return_exceptions=True)
    selected = await scan(pool, monkeypatch)
    assert photo["photo_id"] in [row["photo_id"] for row in selected]
    result = await process(pool, photo, successful_download)
    assert result.acked == 1
    await scan(pool, monkeypatch)
    async with pool.acquire() as conn:
        assert await conn.fetchval(
            "SELECT clip_embedding IS NOT NULL FROM activity_photos WHERE id=$1", photo["photo_id"]
        )


async def photo_jobs(pool: asyncpg.Pool, user: str) -> list[tuple]:
    """Return ID, status, finished and total photos of every photo job of the account."""
    async with pool.acquire() as conn:
        rows = await conn.fetch(
            "SELECT id, status, progress_current, progress_total FROM background_jobs "
            "WHERE user_id=$1 AND job_type='photo_clip_embed'",
            user,
        )
    return [tuple(row) for row in rows]


@pytest.mark.asyncio
async def test_workers_starting_together_share_one_job(photo_users, monkeypatch):
    pool, users = photo_users
    await add_photo(pool, users[0])
    starting = [
        await asyncpg.create_pool(
            os.environ["TEST_DATABASE_URL"],
            min_size=1,
            max_size=1,
            connection_class=ServiceConnection,
            server_settings=SETTINGS,
        )
        for _ in range(2)
    ]
    try:
        await start_workers(starting, monkeypatch)
        [(job, *state)] = await photo_jobs(pool, users[0])
        assert state == ["running", 0, 1]
        # The next start finds the photo still pending and the job already there.
        await start_workers(starting, monkeypatch)
        assert await photo_jobs(pool, users[0]) == [(job, "running", 0, 1)]
    finally:
        await asyncio.gather(*(other.close() for other in starting))


@pytest.mark.asyncio
async def test_starting_workers_keep_the_running_job_of_another_worker(photo_users, monkeypatch):
    pool, users = photo_users
    done, photo = await add_photo(pool, users[0]), await add_photo(pool, users[0])
    await process(pool, done, successful_download)
    await scan(pool, monkeypatch)
    started, release = asyncio.Event(), asyncio.Event()

    async def slow_download(*args, **kwargs) -> bytes:
        started.set()
        await release.wait()
        return b"synthetic-image"

    worker = asyncio.create_task(process(pool, photo, slow_download))
    starting = [
        await asyncpg.create_pool(
            os.environ["TEST_DATABASE_URL"],
            min_size=1,
            max_size=1,
            connection_class=ServiceConnection,
            server_settings=SETTINGS,
        )
        for _ in range(2)
    ]
    try:
        await asyncio.wait_for(started.wait(), 5)
        [(job, *state)] = await photo_jobs(pool, users[0])
        assert state == ["running", 1, 2]
        for _ in range(2):
            await start_workers(starting, monkeypatch)
            assert await photo_jobs(pool, users[0]) == [(job, "running", 1, 2)]
        release.set()
        assert (await asyncio.wait_for(worker, 5)).acked == 1
    finally:
        worker.cancel()
        await asyncio.gather(worker, return_exceptions=True)
        await asyncio.gather(*(other.close() for other in starting))
    await scan(pool, monkeypatch)
    assert await photo_jobs(pool, users[0]) == [(job, "completed", 2, 2)]


@pytest.mark.asyncio
@pytest.mark.parametrize(
    ("lost_login", "next_login"), [("service", "service"), ("owner", "service"), ("service", "owner")]
)
async def test_next_catch_up_continues_the_job_of_a_lost_worker(
    photo_users, service_url, monkeypatch, lost_login, next_login
):
    """Two workers share the photos, also while only one of them has the login of the service."""
    pool, users = photo_users
    photo = await add_photo(pool, users[0])
    started = asyncio.Event()

    async def endless_download(*args, **kwargs) -> bytes:
        started.set()
        await asyncio.Event().wait()
        return b"unreachable"

    def of_another_process(patch) -> None:
        patch.setattr(nats_photo, "_photo_embed_semaphore", asyncio.Semaphore(1))

    logins = {"service": service_url, "owner": os.environ["TEST_DATABASE_URL"]}
    lost = await asyncpg.create_pool(
        logins[lost_login], min_size=1, max_size=1, server_settings={"application_name": "lost-photo-worker"}
    )
    successor = await asyncpg.create_pool(logins[next_login], min_size=1, max_size=2)
    worker = asyncio.create_task(process(lost, photo, endless_download))
    try:
        await asyncio.wait_for(started.wait(), 5)
        [(job, *_)] = await photo_jobs(pool, users[0])
        with monkeypatch.context() as other:
            of_another_process(other)
            assert (await asyncio.wait_for(process(successor, photo, failing_download), 5)).naked == 0
        async with pool.acquire() as conn:
            # What the API does about lost servers leaves this worker alone.
            await conn.execute(
                "SELECT skadia_cancel_worker_queries('skadia-api:synthetic', '0'::interval), skadia_reap_worker_sessions(0)"
            )
            assert await photo_jobs(pool, users[0]) == [(job, "running", 0, 0)]
            # A killed process never runs its cleanup: only its connection ends.
            assert await conn.fetchval(
                "SELECT bool_and(pg_terminate_backend(pid, 5000)) FROM pg_stat_activity "
                "WHERE application_name='lost-photo-worker' AND datname=current_database()"
            )
        selected = await scan(successor, monkeypatch)
        assert photo["photo_id"] in [row["photo_id"] for row in selected]
        assert await photo_jobs(pool, users[0]) == [(job, "running", 0, 1)]
        with monkeypatch.context() as other:
            of_another_process(other)
            assert (await asyncio.wait_for(process(successor, photo, successful_download, delivery=2), 5)).acked == 1
        await scan(successor, monkeypatch)
    finally:
        worker.cancel()
        await asyncio.gather(worker, return_exceptions=True)
        lost.terminate()
        await successor.close()
    assert await photo_jobs(pool, users[0]) == [(job, "completed", 1, 1)]


@pytest.mark.asyncio
async def test_missing_storage_bytes_becomes_terminal_instead_of_requeued_forever(photo_users, monkeypatch):
    pool, users = photo_users
    photo = await add_photo(pool, users[0])

    async def missing(*args, **kwargs) -> None:
        return None

    result = await process(pool, photo, missing, delivery=MAX_RETRIES)
    assert result.acked == 1
    selected = await scan(pool, monkeypatch)
    assert photo["photo_id"] not in [row["photo_id"] for row in selected]


@pytest.mark.asyncio
async def test_failure_state_does_not_follow_replaced_original(photo_users, monkeypatch):
    pool, users = photo_users
    photo = await add_photo(pool, users[0])
    await process(pool, photo, failing_download, delivery=MAX_RETRIES)
    replacement = await add_photo(pool, users[0])
    async with pool.acquire() as conn:
        await conn.execute("DELETE FROM activity_photos WHERE id=$1", replacement["photo_id"])
        await conn.execute(
            "UPDATE activity_photos SET file_id=$2 WHERE id=$1", photo["photo_id"], replacement["file_id"]
        )
    selected = await scan(pool, monkeypatch)
    assert any(row["photo_id"] == photo["photo_id"] and row["file_id"] == replacement["file_id"] for row in selected)
    stale = await process(pool, photo, failing_download, delivery=MAX_RETRIES)
    assert stale.acked == 1
    selected = await scan(pool, monkeypatch)
    assert any(row["photo_id"] == photo["photo_id"] and row["file_id"] == replacement["file_id"] for row in selected)


@pytest.mark.asyncio
async def test_default_enabled_account_without_settings_is_not_stranded(photo_users, monkeypatch):
    pool, users = photo_users
    photo = await add_photo(pool, users[0])
    async with pool.acquire() as conn:
        await conn.execute("DELETE FROM user_enrichment_settings WHERE user_id=$1", users[0])
    assert photo["photo_id"] in [row["photo_id"] for row in await scan(pool, monkeypatch)]


@pytest.mark.asyncio
async def test_disabled_embeddings_close_empty_queue_with_skipped_count(photo_users, monkeypatch):
    pool, users = photo_users
    await add_photo(pool, users[0])
    await scan(pool, monkeypatch)
    async with pool.acquire() as conn:
        await conn.execute(
            "UPDATE user_enrichment_settings SET enable_photo_clip_embedding=false WHERE user_id=$1", users[0]
        )
    assert not [row for row in await scan(pool, monkeypatch) if row["user_id"] == users[0]]
    async with pool.acquire() as conn:
        job = await conn.fetchrow(
            "SELECT status,metadata FROM background_jobs WHERE user_id=$1 AND job_type='photo_clip_embed'", users[0]
        )
    assert job["status"] == "completed"
    assert json.loads(job["metadata"])["params"] == {"succeeded": 0, "failed": 0, "skipped": 1}


@pytest.mark.asyncio
async def test_failure_does_not_follow_changed_bytes_at_same_file_identity(photo_users, monkeypatch):
    pool, users = photo_users
    photo = await add_photo(pool, users[0])
    async with pool.acquire() as conn:
        await conn.execute(
            "UPDATE user_files SET file_hash=$2, updated_at=clock_timestamp() WHERE id=$1", photo["file_id"], "a" * 64
        )
    await process(pool, photo, failing_download, delivery=MAX_RETRIES)
    assert photo["photo_id"] not in [row["photo_id"] for row in await scan(pool, monkeypatch)]
    async with pool.acquire() as conn:
        await conn.execute(
            "UPDATE user_files SET file_hash=$2, updated_at=clock_timestamp() WHERE id=$1", photo["file_id"], "b" * 64
        )
    assert photo["photo_id"] in [row["photo_id"] for row in await scan(pool, monkeypatch)]


@pytest.mark.asyncio
async def test_changed_source_during_inference_rejects_stale_outcome(photo_users, monkeypatch):
    pool, users = photo_users
    photo = await add_photo(pool, users[0])
    started, release = asyncio.Event(), asyncio.Event()

    async def blocked_download(*args, **kwargs) -> bytes:
        started.set()
        await release.wait()
        return b"synthetic-image"

    worker = asyncio.create_task(process(pool, photo, blocked_download))
    try:
        await asyncio.wait_for(started.wait(), 2)
        async with pool.acquire() as conn:
            await conn.execute(
                "UPDATE user_files SET file_hash=$2, updated_at=clock_timestamp() WHERE id=$1",
                photo["file_id"],
                "b" * 64,
            )
        release.set()
        await asyncio.wait_for(worker, 2)
        async with pool.acquire() as conn:
            assert await conn.fetchval(
                "SELECT clip_embedding IS NULL FROM activity_photos WHERE id=$1", photo["photo_id"]
            )
        assert photo["photo_id"] in [row["photo_id"] for row in await scan(pool, monkeypatch)]
    finally:
        release.set()
        if not worker.done():
            worker.cancel()
        await asyncio.gather(worker, return_exceptions=True)


@pytest.mark.asyncio
async def test_success_uses_registry_metadata_and_delivery_is_idempotent(photo_users):
    pool, users = photo_users
    photo = await add_photo(pool, users[0])
    downloads = []

    async def download(*args, **kwargs):
        downloads.append((args, kwargs))
        return b"synthetic-image"

    for _ in range(2):
        msg = await process(pool, photo, download)
        assert (msg.acked, msg.naked) == (1, 0)
    assert downloads == [
        (
            ("local", f"synthetic/{photo['file_id']}.jpg", "media"),
            {"size_bytes": 4, "max_bytes": 1024, "label": "photo"},
        )
    ]
    async with pool.acquire() as conn:
        row = await conn.fetchrow(
            "SELECT clip_embedding::text,clip_embedding_error FROM activity_photos WHERE id=$1", photo["photo_id"]
        )
    assert row["clip_embedding"] == "[" + ",".join(["0.1"] * 1152) + "]"
    assert row["clip_embedding_error"] is None


@pytest.mark.parametrize("delivery", [1, MAX_RETRIES])
@pytest.mark.asyncio
async def test_delivery_retry_and_terminal_failure_are_per_photo(photo_users, delivery):
    pool, users = photo_users
    photo = await add_photo(pool, users[0])
    before = get_metrics()
    msg = await process(pool, photo, failing_download, delivery=delivery)
    terminal = delivery == MAX_RETRIES
    assert (msg.acked, msg.naked) == (int(terminal), int(not terminal))
    async with pool.acquire() as conn:
        row = await conn.fetchrow(
            "SELECT ap.clip_embedding_error,ap.clip_embedding_error_file_id,ap.clip_embedding_error_file_updated_at,uf.updated_at FROM activity_photos ap JOIN user_files uf ON uf.id=ap.file_id WHERE ap.id=$1",
            photo["photo_id"],
        )
    assert row["clip_embedding_error"] == ("embedding_failed" if terminal else None)
    if terminal:
        assert str(row["clip_embedding_error_file_id"]) == photo["file_id"]
        assert row["clip_embedding_error_file_updated_at"] == row["updated_at"]
    after = get_metrics()
    assert after["active_tasks"] == before["active_tasks"]
    assert after["errors_total"] == before["errors_total"] + 1
    assert after["processed_total"] == before["processed_total"]


@pytest.mark.asyncio
async def test_deleted_photo_delivery_does_not_read_storage(photo_users):
    pool, users = photo_users
    photo = await add_photo(pool, users[0])
    async with pool.acquire() as conn:
        await conn.execute("DELETE FROM activity_photos WHERE id=$1", photo["photo_id"])

    async def forbidden(*args, **kwargs):
        pytest.fail("deleted photo read storage")

    msg = await process(pool, photo, forbidden)
    assert (msg.acked, msg.naked) == (1, 0)


@pytest.mark.asyncio
async def test_terminal_failure_stays_settled_across_reads_until_registry_revision(photo_users, monkeypatch):
    pool, users = photo_users
    photo = await add_photo(pool, users[0])
    await process(pool, photo, failing_download, delivery=MAX_RETRIES)
    for _ in range(3):
        async with pool.acquire() as conn:
            await conn.fetchrow("SELECT * FROM user_files WHERE id=$1", photo["file_id"])
        assert photo["photo_id"] not in [row["photo_id"] for row in await scan(pool, monkeypatch)]
    # Compensation restores the registry to active and advances its revision,
    # even when the source bytes and UUID are unchanged.
    async with pool.acquire() as conn:
        await conn.execute(
            "UPDATE user_files SET status='active', updated_at=clock_timestamp() WHERE id=$1", photo["file_id"]
        )
    assert photo["photo_id"] in [row["photo_id"] for row in await scan(pool, monkeypatch)]


@pytest.mark.asyncio
async def test_inference_timeout_releases_account_and_records_final_attempt(photo_users, monkeypatch):
    pool, users = photo_users
    photo = await add_photo(pool, users[0])
    monkeypatch.setattr(nats_photo, "PHOTO_INFERENCE_TIMEOUT_SECONDS", 0.01)

    async def wait(*args, **kwargs):
        await asyncio.Event().wait()

    msg = await process(pool, photo, wait, delivery=MAX_RETRIES)
    assert (msg.acked, msg.naked) == (1, 0)
    assert photo["photo_id"] not in [row["photo_id"] for row in await scan(pool, monkeypatch)]
    async with pool.acquire() as conn:
        assert (
            await conn.fetchval("SELECT clip_embedding_error FROM activity_photos WHERE id=$1", photo["photo_id"])
            == "embedding_timeout"
        )
        assert (
            await conn.fetchval(
                "SELECT status FROM background_jobs WHERE user_id=$1 AND job_type='photo_clip_embed'", users[0]
            )
            == "failed"
        )


@pytest.mark.asyncio
async def test_photo_slot_wait_does_not_enter_processing_deadline(monkeypatch):
    admitted = asyncio.Event()
    queued = asyncio.Event()
    entered = []

    @asynccontextmanager
    async def deadline(seconds):
        entered.append(seconds)
        if seconds == nats_photo.PHOTO_QUEUE_TIMEOUT_SECONDS:
            queued.set()
        yield

    async def operation():
        admitted.set()

    slot = asyncio.Semaphore(0)
    monkeypatch.setattr(nats_photo, "_photo_embed_semaphore", slot)
    monkeypatch.setattr(nats_photo, "asyncio", types.SimpleNamespace(timeout=deadline))
    worker = asyncio.create_task(nats_photo._run_with_photo_slot(operation))
    try:
        await asyncio.wait_for(queued.wait(), 2)
        assert not admitted.is_set()
        assert entered == [nats_photo.PHOTO_QUEUE_TIMEOUT_SECONDS]
        slot.release()
        await asyncio.wait_for(worker, 2)
        assert admitted.is_set()
        assert entered == [nats_photo.PHOTO_QUEUE_TIMEOUT_SECONDS, nats_photo.PHOTO_WORK_TIMEOUT_SECONDS]
    finally:
        if not worker.done():
            worker.cancel()
        await asyncio.gather(worker, return_exceptions=True)


@pytest.mark.asyncio
async def test_photo_slot_expiry_naks_final_delivery_without_fake_terminal_failure(monkeypatch):
    slot = asyncio.Semaphore(0)
    monkeypatch.setattr(nats_photo, "_photo_embed_semaphore", slot)
    monkeypatch.setattr(nats_photo, "PHOTO_QUEUE_TIMEOUT_SECONDS", 0.01)

    async def must_not_process(*args, **kwargs):
        pytest.fail("admission expiry must not start or mark the source")

    monkeypatch.setattr(nats_photo, "_embed_current_photo", must_not_process)
    photo = {key: str(uuid.uuid4()) for key in ("photo_id", "user_id", "file_id")}
    msg = await process(None, photo, successful_download, delivery=MAX_RETRIES)
    assert (msg.acked, msg.naked) == (0, 1)
    assert slot.locked(), "a timed-out waiter must not release an unacquired slot"


@pytest.mark.asyncio
async def test_photo_catchup_omits_quiescent_account_but_reconciles_old_running_job(photo_users):
    pool, users = photo_users
    await add_photo(pool, users[0], active=False)
    photo = await add_photo(pool, users[1])
    await process(pool, photo, failing_download, delivery=MAX_RETRIES)
    async with pool.acquire() as conn:
        assert users[0] not in await nats_photo_state.list_photo_accounts(conn)
        # A now-terminal photo still belongs to a job requiring settlement.
        assert users[1] in await nats_photo_state.list_photo_accounts(conn)
        await conn.execute(
            "UPDATE background_jobs SET status='failed' WHERE user_id=$1 AND job_type='photo_clip_embed'", users[1]
        )
        assert users[1] not in await nats_photo_state.list_photo_accounts(conn)


@pytest.mark.asyncio
async def test_photo_catchup_rotates_past_account_using_entire_batch(photo_users, monkeypatch):
    pool, users = photo_users
    first, second = sorted(users)
    for _ in range(51):
        await add_photo(pool, first)
        await add_photo(pool, second)
    publisher = Publisher()
    passes = []
    other = nats_photo.PhotoCatchup()
    other_publisher = Publisher()

    async def only_own_accounts(_conn):
        return {first, second}

    async def next_pass(seconds):
        assert seconds == 5
        passes.append(publisher.photos[:])
        publisher.photos.clear()
        publisher.pending = 50 if len(passes) < 4 else 0
        if publisher.pending:
            await other.run_pass(pool, other_publisher, await nats_photo._catchup_limit(publisher, ready))
        if len(passes) == 5:
            raise asyncio.CancelledError()

    monkeypatch.setattr(nats_photo, "list_photo_accounts", only_own_accounts)
    monkeypatch.setattr(nats_photo.asyncio, "sleep", next_pass)
    with pytest.raises(asyncio.CancelledError):
        await nats_photo._catchup_missing_embeddings(
            pool,
            publisher,
            publisher,
            _full_only_processing_disabled=lambda: False,
            _storage_read_ready_for_full_processing=ready,
        )
    assert [row["user_id"] for row in passes[0]] == [first] * 50
    assert passes[1:4] == [[], [], []]
    assert other_publisher.photos == []
    assert [row["user_id"] for row in passes[4]] == [second] * 50


@pytest.mark.parametrize("event", ["last photo still running", "storage unavailable"])
@pytest.mark.asyncio
async def test_refill_continues_only_while_work_is_possible(photo_users, monkeypatch, event):
    pool, users = photo_users
    first, second = [await add_photo(pool, users[0]) for _ in range(2)]
    publisher = Publisher()
    waits = []
    storage = True

    async def storage_ready():
        return storage, {}

    async def only_own_account(_conn):
        return {users[0]}

    async with pool.acquire() as conn:
        processing = conn.transaction()

        async def next_pass(seconds):
            nonlocal storage
            waits.append(seconds)
            if len(waits) == 1:
                await conn.execute("UPDATE user_files SET status='archived' WHERE id=$1", first["file_id"])
                await processing.start()
                if event == "storage unavailable":
                    storage = False
                else:
                    assert await nats_photo_state.lock_account(conn, users[0], shared=True)
            else:
                await processing.rollback()
                raise asyncio.CancelledError()

        monkeypatch.setattr(nats_photo, "CATCHUP_BATCH", 1)
        monkeypatch.setattr(nats_photo, "list_photo_accounts", only_own_account)
        monkeypatch.setattr(nats_photo.asyncio, "sleep", next_pass)
        with pytest.raises(asyncio.CancelledError):
            await nats_photo._catchup_missing_embeddings(
                pool,
                publisher,
                publisher,
                _full_only_processing_disabled=lambda: False,
                _storage_read_ready_for_full_processing=storage_ready,
            )
    assert [row["photo_id"] for row in publisher.photos] == [first["photo_id"]]
    assert waits == [5, 5 if event == "last photo still running" else 60]
    # The account has been scanned again, so the next photo follows at once.
    if event == "last photo still running":
        assert await catchup_ids(pool, nats_photo.PhotoCatchup()) == [second["photo_id"]]


@pytest.mark.parametrize(
    ("pending", "ack_pending"),
    [(1, 0), (None, 0), (0, nats_photo.MAX_BUSY_DELIVERIES + 1), (0, None), ("unavailable", 0)],
)
@pytest.mark.asyncio
async def test_backlog_or_unknown_depth_pauses_only_publication(photo_users, monkeypatch, pending, ack_pending):
    pool, users = photo_users
    await add_photo(pool, users[0])
    await add_photo(pool, users[1], active=False)
    async with pool.acquire() as conn:
        await conn.execute("INSERT INTO background_jobs(user_id,job_type) VALUES($1,'photo_clip_embed')", users[1])

    async def consumer_info():
        if pending == "unavailable":
            raise TimeoutError
        return types.SimpleNamespace(num_pending=pending, num_ack_pending=ack_pending)

    end_catch_up_after_one_pass(monkeypatch)
    publisher = Publisher()
    with pytest.raises(asyncio.CancelledError):
        await nats_photo._catchup_missing_embeddings(
            pool,
            publisher,
            types.SimpleNamespace(consumer_info=consumer_info),
            _full_only_processing_disabled=lambda: False,
            _storage_read_ready_for_full_processing=ready,
        )
    assert publisher.photos == []
    assert (await photo_jobs(pool, users[0]))[0][1:] == ("running", 0, 1)
    assert (await photo_jobs(pool, users[1]))[0][1:] == ("completed", 1, 1)


async def catchup_ids(pool: asyncpg.Pool, catchup: nats_photo.PhotoCatchup, limit: int = 50) -> list[str]:
    publisher = Publisher()
    await catchup.run_pass(pool, publisher, limit)
    return [row["photo_id"] for row in publisher.photos]


async def fail_photo(pool: asyncpg.Pool, user: str) -> dict:
    photo = await add_photo(pool, user)
    assert (await process(pool, photo, failing_download, delivery=MAX_RETRIES)).acked == 1
    return photo


@pytest.mark.asyncio
async def test_startup_retries_idle_account_while_peer_drains_then_retries_daily(photo_users, monkeypatch):
    pool, (busy, idle) = photo_users
    now = 100.0
    monkeypatch.setattr(nats_photo, "monotonic", lambda: now)
    failed = await fail_photo(pool, busy)
    pending = await add_photo(pool, busy)
    old = await fail_photo(pool, idle)
    await scan(pool, monkeypatch)
    [(previous, status, *_)] = await photo_jobs(pool, idle)
    assert status == "failed"
    [(original, *_)] = await photo_jobs(pool, busy)

    worker = nats_photo.PhotoCatchup()
    assert set(await catchup_ids(pool, worker)) == {pending["photo_id"], old["photo_id"]}
    assert await photo_jobs(pool, busy) == [(original, "running", 1, 2)]
    assert (previous, "failed", 1, 1) in await photo_jobs(pool, idle)
    assert (await process(pool, old, failing_download, delivery=MAX_RETRIES)).acked == 1
    assert (await process(pool, pending, successful_download)).acked == 1
    assert await catchup_ids(pool, worker) == [failed["photo_id"]]
    jobs = await photo_jobs(pool, busy)
    assert (original, "failed", 2, 2) in jobs
    assert [job[1:] for job in jobs if job[0] != original] == [("running", 1, 2)]
    assert (await process(pool, failed, successful_download)).acked == 1

    now += 86399
    assert await catchup_ids(pool, worker) == []
    now += 1
    assert await catchup_ids(pool, worker) == [old["photo_id"]]
    assert (await process(pool, old, failing_download, delivery=MAX_RETRIES)).acked == 1
    assert await catchup_ids(pool, worker) == []
    assert await catchup_ids(pool, nats_photo.PhotoCatchup()) == [old["photo_id"]]


@pytest.mark.asyncio
async def test_daily_retry_cannot_starve_photo_101_after_timeouts(photo_users, monkeypatch):
    pool, users = photo_users
    user = users[0]
    now = 0.0
    monkeypatch.setattr(nats_photo, "monotonic", lambda: now)
    photos = [await add_photo(pool, user) for _ in range(101)]
    worker = nats_photo.PhotoCatchup()
    assert len(await catchup_ids(pool, worker)) == 50
    [(original, *_)] = await photo_jobs(pool, user)

    async def timeout(*args, **kwargs):
        raise TimeoutError

    for photo in photos[:100]:
        assert (await process(pool, photo, timeout, delivery=MAX_RETRIES)).acked == 1
    now += 86401
    assert await catchup_ids(pool, worker) == [photos[-1]["photo_id"]]
    assert await photo_jobs(pool, user) == [(original, "running", 100, 101)]
    assert (await process(pool, photos[-1], successful_download)).acked == 1
    assert len(await catchup_ids(pool, worker)) == 50
    jobs = await photo_jobs(pool, user)
    assert (original, "failed", 101, 101) in jobs
    assert [job[1:] for job in jobs if job[0] != original] == [("running", 1, 101)]
    async with pool.acquire() as conn:
        assert await conn.fetchval(
            "SELECT clip_embedding IS NOT NULL FROM activity_photos WHERE id=$1", photos[-1]["photo_id"]
        )


@pytest.mark.asyncio
async def test_retry_skips_disabled_archived_and_deleted_sources(photo_users):
    pool, (user, disabled) = photo_users
    eligible, archived, deleted = [await fail_photo(pool, user) for _ in range(3)]
    off = await fail_photo(pool, disabled)
    async with pool.acquire() as conn:
        await conn.execute("UPDATE user_files SET status='archived' WHERE id=$1", archived["file_id"])
        await conn.execute("DELETE FROM user_files WHERE id=$1", deleted["file_id"])
        await conn.execute(
            "UPDATE user_enrichment_settings SET enable_photo_clip_embedding=false WHERE user_id=$1", disabled
        )
    assert await catchup_ids(pool, nats_photo.PhotoCatchup()) == [eligible["photo_id"]]
    async with pool.acquire() as conn:
        errors = await conn.fetch(
            "SELECT id::text FROM activity_photos WHERE user_id=ANY($1::uuid[]) AND clip_embedding_error IS NOT NULL",
            [user, disabled],
        )
    assert {row["id"] for row in errors} == {archived["photo_id"], deleted["photo_id"], off["photo_id"]}


@pytest.mark.asyncio
async def test_retry_waits_for_changed_source_and_survives_busy_account(photo_users):
    pool, users = photo_users
    user = users[0]
    failed = await fail_photo(pool, user)
    changed = await fail_photo(pool, user)
    worker = nats_photo.PhotoCatchup()
    async with pool.acquire() as conn:
        await conn.execute("UPDATE user_files SET updated_at=clock_timestamp() WHERE id=$1", changed["file_id"])
        assert await catchup_ids(pool, worker) == [changed["photo_id"]]
        assert (
            await conn.fetchval("SELECT clip_embedding_error FROM activity_photos WHERE id=$1", changed["photo_id"])
            == "embedding_failed"
        )
        assert (await process(pool, changed, successful_download)).acked == 1
        async with conn.transaction():
            assert await nats_photo.lock_account(conn, user, shared=True)
            assert await asyncio.wait_for(catchup_ids(pool, worker), 2) == []
    assert await catchup_ids(pool, worker) == [failed["photo_id"]]


@pytest.mark.asyncio
async def test_retry_drops_deleted_account_and_reconciles_with_zero_limit(photo_users):
    pool, (user, deleted) = photo_users
    photo = await fail_photo(pool, user)
    await fail_photo(pool, deleted)
    worker = nats_photo.PhotoCatchup()
    async with pool.acquire() as conn:
        async with conn.transaction():
            assert await nats_photo.lock_account(conn, deleted, shared=False)
            assert await catchup_ids(pool, worker, 0) == []
            assert worker.retry_due == {deleted}
        await conn.execute("DELETE FROM users WHERE id=$1", deleted)
    assert await catchup_ids(pool, worker) == [photo["photo_id"]]
    assert not worker.retry_due


def manual_retry_sql() -> str:
    # Exercise the actual API writer, including its unordered multi-row update.
    source = (Path(__file__).resolve().parents[2] / "api/internal/database/activity_photos.go").read_text()
    function = source.split("func (db *DB) RetryPhotosWithoutEmbedding(", 1)[1]
    sql = function.split("db.Pool.Query(ctx, `", 1)[1].split("`, userID)", 1)[0]
    return sql.replace("`+ActiveFileSQL+`", ACTIVE_FILE_SQL)


@pytest.mark.parametrize("first", ["manual", "automatic", "manual_rollback"])
@pytest.mark.asyncio
async def test_manual_and_automatic_retry_preserve_vectors_in_both_orders(photo_users, first):
    pool, users = photo_users
    user = users[0]
    done = await add_photo(pool, user)
    assert (await process(pool, done, successful_download)).acked == 1
    failed = [await fail_photo(pool, user) for _ in range(3)]
    expected = {photo["photo_id"] for photo in failed}
    worker = nats_photo.PhotoCatchup()
    sql = manual_retry_sql()
    async with pool.acquire() as manual, pool.acquire() as automatic:
        if first == "automatic":
            async with automatic.transaction(isolation="repeatable_read"):
                batch, settled, _ = await nats_photo.scan_account(automatic, user, 50, retry=True)
                assert settled and {row["photo_id"] for row in batch} == expected
                click = asyncio.create_task(manual.fetch(sql, user, timeout=5))
                async with asyncio.timeout(2):
                    while not await automatic.fetchval(
                        "SELECT pg_backend_pid()=ANY(pg_blocking_pids($1))", manual.get_server_pid()
                    ):
                        await asyncio.sleep(0.01)
            rows = await asyncio.wait_for(click, 2)
        else:
            tx = manual.transaction()
            await tx.start()
            try:
                rows = await manual.fetch(sql, user, timeout=5)
                assert await asyncio.wait_for(catchup_ids(pool, worker), 2) == []
                assert worker.retry_due == {user}
                # The conflict postpones the retry, not the end of the finished job.
                assert [job[1:] for job in await photo_jobs(pool, user)] == [("failed", 4, 4)]
            finally:
                if first == "manual_rollback":
                    await tx.rollback()
                else:
                    await tx.commit()
        assert {str(row["id"]) for row in rows} == expected
        assert set(await catchup_ids(pool, worker)) == expected
        if first == "manual":
            # The click committed new pending work before the scheduled retry could run.
            assert worker.retry_due == {user}
            for photo in failed:
                assert (await process(pool, photo, successful_download)).acked == 1
            assert await catchup_ids(pool, worker) == []
        assert not worker.retry_due
        assert (
            await automatic.fetchval("SELECT clip_embedding::text FROM activity_photos WHERE id=$1", done["photo_id"])
            == "[" + ",".join(["0.1"] * 1152) + "]"
        )


@pytest.mark.asyncio
async def test_retry_conflict_with_restored_source_is_rechecked_next_pass(photo_users, monkeypatch):
    pool, users = photo_users
    photo = await fail_photo(pool, users[0])
    worker = nats_photo.PhotoCatchup()
    clear = nats_photo_state._clear_failures

    async def restore_before_update(conn, user):
        async with pool.acquire() as other:
            await other.execute(
                "UPDATE activity_photos SET clip_embedding_error='embedding_timeout' WHERE id=$1", photo["photo_id"]
            )
        await clear(conn, user)

    with monkeypatch.context() as patch:
        patch.setattr(nats_photo_state, "_clear_failures", restore_before_update)
        assert await catchup_ids(pool, worker) == []
    assert [job[1:] for job in await photo_jobs(pool, users[0])] == [("failed", 1, 1)]
    async with pool.acquire() as conn:
        assert (
            await conn.fetchval("SELECT clip_embedding_error FROM activity_photos WHERE id=$1", photo["photo_id"])
            == "embedding_timeout"
        )
    assert await catchup_ids(pool, worker) == [photo["photo_id"]]


@pytest.mark.asyncio
async def test_two_starting_workers_defer_retry_during_inference(photo_users):
    pool, users = photo_users
    user = users[0]
    failed = await fail_photo(pool, user)
    current = await add_photo(pool, user)
    started, release = asyncio.Event(), asyncio.Event()

    async def download(*args, **kwargs):
        started.set()
        await release.wait()
        return b"synthetic-image"

    workers = [nats_photo.PhotoCatchup() for _ in range(2)]
    task = asyncio.create_task(process(pool, current, download))
    try:
        await asyncio.wait_for(started.wait(), 2)
        async with asyncio.timeout(2):
            assert await asyncio.gather(*(catchup_ids(pool, w) for w in workers)) == [[], []]
        assert all(w.retry_due == {user} for w in workers)
    finally:
        release.set()
        await asyncio.wait_for(task, 2)
    assert task.result().acked == 1
    async with pool.acquire() as conn:
        async with conn.transaction(isolation="repeatable_read"):
            batch, settled, _ = await nats_photo.scan_account(conn, user, 50, retry=True)
            assert settled and [row["photo_id"] for row in batch] == [failed["photo_id"]]
            msg = await asyncio.wait_for(process(pool, failed, successful_download), 2)
            assert (msg.acked, msg.naked) == (0, 1)
        assert (await process(pool, failed, successful_download)).acked == 1
        assert await catchup_ids(pool, workers[1]) == []
        assert await conn.fetchval("SELECT count(clip_embedding) FROM activity_photos WHERE user_id=$1", user) == 2


@pytest.mark.asyncio
async def test_retry_discovery_error_does_not_skip_jobs_or_consume_the_day(photo_users, monkeypatch):
    pool, (user, peer) = photo_users
    failed = await fail_photo(pool, user)
    pending = await add_photo(pool, peer)
    worker = nats_photo.PhotoCatchup()

    async def unavailable(conn: asyncpg.Connection) -> set[str]:
        await conn.fetchval("SELECT 1 / 0")
        pytest.fail("expected a database error")

    with monkeypatch.context() as patch:
        patch.setattr(nats_photo, "list_failed_accounts", unavailable)
        assert await catchup_ids(pool, worker) == [pending["photo_id"]]
    assert (await photo_jobs(pool, user))[0][1] == "failed"
    assert set(await catchup_ids(pool, worker)) == {failed["photo_id"], pending["photo_id"]}


async def test_paused_replica_requests_files_reconciles_and_leaves_work_for_peer(photo_users, monkeypatch):
    pool, (user, peer) = photo_users
    photo = await add_photo(pool, user)
    archived = await add_photo(pool, peer)
    requested = asyncio.Event()
    paused = types.SimpleNamespace(accepting=False, request=requested.set)
    with monkeypatch.context() as patch:
        patch.setattr(nats_photo, "image_model", paused)
        assert not await catchup_ids(pool, nats_photo.PhotoCatchup(), limit=0)
        assert requested.is_set()
        await pool.execute("UPDATE user_files SET status='archived' WHERE id=$1", archived["file_id"])
        assert not await catchup_ids(pool, nats_photo.PhotoCatchup())
        assert (await photo_jobs(pool, peer))[0][1:] == ("completed", 1, 1)
        assert (await photo_jobs(pool, user))[0][1:] == ("running", 0, 1)
    assert await catchup_ids(pool, nats_photo.PhotoCatchup()) == [photo["photo_id"]]
    assert (await process(pool, photo, successful_download)).acked == 1
    assert not await catchup_ids(pool, nats_photo.PhotoCatchup())
    assert (await photo_jobs(pool, user))[0][1:] == ("completed", 1, 1)


async def test_startup_is_heartbeating_before_work_timeout_or_connection(photo_users, monkeypatch):
    pool, (user, _) = photo_users
    photo = await add_photo(pool, user)
    pulse = asyncio.Event()
    msg = Message(photo)

    async def heartbeat():
        pulse.set()

    msg.in_progress = heartbeat
    monkeypatch.setattr(nats_photo, "PHOTO_HEARTBEAT_SECONDS", 0.01)
    monkeypatch.setattr(nats_photo, "PHOTO_WORK_TIMEOUT_SECONDS", 0.25)

    observed = []

    @asynccontextmanager
    async def failed_start(_force_cpu):
        await asyncio.wait_for(pulse.wait(), 1)
        await asyncio.sleep(0.3)
        observed.append((pool.get_idle_size() == pool.get_size(), await photo_jobs(pool, user)))
        raise RuntimeError("startup failed")
        yield

    monkeypatch.setattr(nats_photo.image_model, "photo", failed_start)
    await nats_photo._process_photo_embed(
        msg,
        pool,
        None,
        download_user_file=successful_download,
        _stop_if_full_processing_unavailable=enabled,
        max_image_bytes=1024,
        max_video_bytes=2048,
    )
    assert (msg.acked, msg.naked) == (0, 1)
    assert observed == [(True, [])]
    assert await pool.fetchval(
        "SELECT clip_embedding_error IS NULL AND clip_embedding IS NULL FROM activity_photos WHERE id=$1",
        photo["photo_id"],
    )


async def test_invalid_frame_is_never_written(photo_users, monkeypatch, tmp_path):
    from models import clip
    from models.image_process import ImageProcess
    from models.onnx_model import RGB_BYTES
    from tests.test_clip import tiny_model

    pool, (user, _) = photo_users
    photo = await add_photo(pool, user)
    model = ImageProcess(tiny_model(tmp_path))

    async def invalid_frame(_):
        return await model.embed([bytes(RGB_BYTES), bytes([0, 255]) * (RGB_BYTES // 2)])

    monkeypatch.setattr(nats_photo, "image_model", model)
    monkeypatch.setattr(clip, "embed_image", invalid_frame)
    try:
        msg = await process(pool, photo, successful_download)
        assert (msg.acked, msg.naked) == (0, 1)
        assert await pool.fetchval(
            "SELECT clip_embedding IS NULL AND clip_embedding_error IS NULL FROM activity_photos WHERE id=$1",
            photo["photo_id"],
        )
    finally:
        await model.close()
