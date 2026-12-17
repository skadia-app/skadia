"""Catch-up job status and published work use the same eligibility rules."""

import asyncio
import contextlib
import json
from uuid import uuid4

import pytest

from nats_photo import _catchup_missing_embeddings
from tests.conftest import seed_user


class _ConnectionPool:
    """Use the real rollback-scoped test connection, not a database mock."""

    def __init__(self, conn):
        self.conn = conn

    @contextlib.asynccontextmanager
    async def acquire(self):
        yield self.conn


async def _photo(conn, uid, state):
    activity_id = await conn.fetchval(
        "INSERT INTO activities (user_id, sport_type, started_at) VALUES ($1::uuid, 'walking', NOW()) RETURNING id",
        uid,
    )
    file_id = None
    if state != "missing_file":
        file_id = await conn.fetchval(
            """
            INSERT INTO user_files (user_id, file_type, storage_backend, storage_path,
                                    content_type, file_name, size_bytes, status)
            VALUES ($1::uuid, 'media', 'local', $2, 'image/jpeg', 'synthetic-photo.jpg', 10, $3)
            RETURNING id
            """,
            uid,
            f"synthetic/{uuid4()}.jpg",
            "archived" if state == "archived" else "active",
        )
    photo_id = await conn.fetchval(
        """
        INSERT INTO activity_photos (user_id, activity_id, file_id, original_filename,
                                     content_type, file_size_bytes, clip_embedding)
        VALUES ($1::uuid, $2, $3, 'synthetic-photo.jpg', 'image/jpeg', 10, $4::vector)
        RETURNING id
        """,
        uid,
        activity_id,
        file_id,
        "[" + ",".join(["0.1"] * 1152) + "]" if state == "completed" else None,
    )
    if state == "terminal":
        await conn.execute(
            "INSERT INTO enrichment_errors (activity_id, module, error_message) VALUES ($1, 'clip_embedding', 'synthetic')",
            activity_id,
        )
    return photo_id, file_id


async def _scan_once(conn, monkeypatch):
    published = []
    scan_task = asyncio.current_task()
    original_sleep = asyncio.sleep

    async def stop_after_scan(seconds):
        if asyncio.current_task() is scan_task and seconds == 60:
            raise asyncio.CancelledError()
        await original_sleep(seconds)

    async def storage_ready():
        return True, {}

    class Publisher:
        async def publish(self, subject, data):
            published.append((subject, json.loads(data)))

    monkeypatch.setattr(asyncio, "sleep", stop_after_scan)
    with pytest.raises(asyncio.CancelledError):
        await _catchup_missing_embeddings(
            _ConnectionPool(conn),
            Publisher(),
            _full_only_processing_disabled=lambda: False,
            _storage_read_ready_for_full_processing=storage_ready,
        )
    return published


@pytest.mark.parametrize("state", ["terminal", "disabled", "archived", "missing_file", "completed", "pending"])
async def test_catchup_completes_only_jobs_without_eligible_work(conn, monkeypatch, caplog, state):
    uid = await seed_user(conn)
    await conn.execute(
        "INSERT INTO user_enrichment_settings (user_id, enable_photo_clip_embedding) VALUES ($1::uuid, $2)",
        uid,
        state != "disabled",
    )
    photo_id, file_id = await _photo(conn, uid, state)
    job_id = await conn.fetchval(
        "INSERT INTO background_jobs (user_id, job_type, status) VALUES ($1, 'photo_clip_embed', 'running') RETURNING id",
        uid,
    )
    # Other job types must not be completed by photo catch-up.
    other_job_id = await conn.fetchval(
        "INSERT INTO background_jobs (user_id, job_type, status) VALUES ($1, 'synthetic_job', 'running') RETURNING id",
        uid,
    )
    published = await _scan_once(conn, monkeypatch)
    assert "catch-up scan failed" not in caplog.text
    job = await conn.fetchrow("SELECT status, finished_at FROM background_jobs WHERE id = $1", job_id)
    assert job["status"] == ("running" if state == "pending" else "completed")
    assert (job["finished_at"] is None) == (state == "pending")
    assert await conn.fetchval("SELECT status FROM background_jobs WHERE id = $1", other_job_id) == "running"
    if state == "pending":
        assert len(published) == 1
        assert published[0][0] == "skadia.photo.embed"
        assert published[0][1]["photo_id"] == str(photo_id)
        assert published[0][1]["file_id"] == str(file_id)
        assert published[0][1]["user_id"] == uid
    else:
        assert published == []


@pytest.mark.parametrize("state", ["archived", "missing_file"])
async def test_catchup_does_not_create_jobs_for_unavailable_files(conn, monkeypatch, caplog, state):
    uid = await seed_user(conn)
    await conn.execute("INSERT INTO user_enrichment_settings (user_id) VALUES ($1::uuid)", uid)
    await _photo(conn, uid, state)
    assert await _scan_once(conn, monkeypatch) == []
    assert "catch-up scan failed" not in caplog.text
    assert await conn.fetchval("SELECT COUNT(*) FROM background_jobs WHERE user_id = $1", uid) == 0


async def test_catchup_keeps_pending_work_when_another_photo_failed(conn, monkeypatch, caplog):
    uid = await seed_user(conn)
    await conn.execute("INSERT INTO user_enrichment_settings (user_id) VALUES ($1::uuid)", uid)
    await _photo(conn, uid, "terminal")
    pending_id, _ = await _photo(conn, uid, "pending")
    published = await _scan_once(conn, monkeypatch)
    assert "catch-up scan failed" not in caplog.text
    assert [payload["photo_id"] for _, payload in published] == [str(pending_id)]
    job = await conn.fetchrow(
        "SELECT status, progress_current, progress_total FROM background_jobs WHERE user_id = $1", uid
    )
    assert dict(job) == {"status": "running", "progress_current": 1, "progress_total": 2}
