"""One account-scoped definition of runnable and settled photo embeddings."""

import json
import logging
from typing import Any

import asyncpg

from db import ACTIVE_FILE_SQL

logger = logging.getLogger("nats_consumer")

# Service-tier pool, like the existing catch-up: scans span accounts. Each work
# query and write still binds the photo and source to the same explicit account.
# Legacy activity-wide errors are retained, but cannot identify a failed photo.
_PHOTO_STATE_QUERY = f"""
SELECT ap.id, ap.user_id, ap.file_id, ap.created_at,
       COALESCE(uf.content_type, ap.content_type) AS content_type,
       uf.storage_backend, uf.storage_path, uf.file_type, uf.size_bytes,
       uf.updated_at AS source_updated_at,
       COALESCE(ues.video_clip_frames, 4) AS video_clip_frames,
       CASE
         WHEN ap.clip_embedding IS NOT NULL THEN 'succeeded'
         WHEN uf.id IS NULL
           OR NOT COALESCE(ues.enable_photo_clip_embedding, true) THEN 'skipped'
         WHEN ap.clip_embedding_error IS NOT NULL
           AND ap.clip_embedding_error_file_id = ap.file_id
           AND ap.clip_embedding_error_file_updated_at = uf.updated_at THEN 'failed'
         ELSE 'pending'
       END AS state
FROM activity_photos ap
LEFT JOIN user_files uf ON uf.id = ap.file_id AND uf.user_id = ap.user_id AND {ACTIVE_FILE_SQL}
LEFT JOIN user_enrichment_settings ues ON ues.user_id = ap.user_id
"""
PHOTO_WORK = _PHOTO_STATE_QUERY + " WHERE ap.user_id = $1::uuid"


async def list_photo_accounts(conn: Any) -> set[str]:
    """Only revisit accounts with runnable work or a job to reconcile."""
    rows = await conn.fetch(
        f"""SELECT user_id::text AS user_id
            FROM ({_PHOTO_STATE_QUERY} WHERE ap.clip_embedding IS NULL) work
            WHERE state='pending'
            UNION
            SELECT b.user_id FROM background_jobs b JOIN users u ON u.id::text=b.user_id
            WHERE b.job_type='photo_clip_embed' AND b.status='running'""",
        timeout=5,
    )
    return {row["user_id"] for row in rows}


async def list_failed_accounts(conn: Any) -> set[str]:
    """Take a fresh snapshot at startup and once a day, including accounts without jobs."""
    rows = await conn.fetch(
        f"""SELECT DISTINCT user_id::text AS user_id
            FROM ({_PHOTO_STATE_QUERY} WHERE ap.clip_embedding_error IS NOT NULL) work
            WHERE state='failed'""",
        timeout=5,
    )
    return {row["user_id"] for row in rows}


async def lock_account(conn: Any, user_id: str, *, shared: bool) -> bool:
    """Never wait for another account scan or an in-flight embedding."""
    function = "pg_try_advisory_xact_lock_shared" if shared else "pg_try_advisory_xact_lock"
    return await conn.fetchval(f"SELECT {function}(hashtextextended('photo-embedding-account:' || $1, 0))", user_id)


async def ensure_photo_job(conn: Any, user_id: str, photo_id: str, file_id: str) -> None:
    # Autocommit BEFORE inference: the unique running-job key must not be held
    # uncommitted during slow ML work, blocking other photos of the account.
    await conn.execute(
        f"""INSERT INTO background_jobs(user_id, job_type)
            SELECT $1::text, 'photo_clip_embed'
            WHERE EXISTS (SELECT FROM ({PHOTO_WORK}) work
                          WHERE id=$2::uuid AND file_id=$3::uuid AND state='pending')
            ON CONFLICT DO NOTHING""",
        user_id,
        photo_id,
        file_id,
        timeout=5,
    )


async def scan_account(
    conn: Any, user_id: str, limit: int, *, retry: bool = False
) -> tuple[list[dict], bool, bool | None]:
    """Return the batch, retry settlement and demand even when publication is paused.

    Demand is None while a photo of the account is in progress.
    """
    # A retry must see the same sources and backlog before and after closing
    # the previous job. A concurrent change to a target row postpones the retry.
    async with conn.transaction(isolation="repeatable_read" if retry else None):
        await conn.execute("SET LOCAL statement_timeout = '5s'")
        if not await lock_account(conn, user_id, shared=False):
            return [], False, None
        row = await _reconcile_job(conn, user_id, limit)
        settled = retry and not row["pending"]
        if settled and row["failed"]:
            try:
                # A savepoint: a conflict must not undo the settled job.
                async with conn.transaction():
                    await _clear_failures(conn, user_id)
                    row = await _reconcile_job(conn, user_id, limit)
            except asyncpg.PostgresError as exc:
                logger.warning("photo_embed catch-up: failed photos stay due for a retry: %s", exc)
                settled = False
        return json.loads(row["photos"]), settled, bool(row["pending"])


async def _clear_failures(conn: Any, user_id: str) -> None:
    # Manual retries and imports don't take the account lock. Never wait
    # behind them while holding another photo row in a different order.
    await conn.execute(
        f"""WITH locked AS MATERIALIZED (
                SELECT ap.id FROM activity_photos ap
                JOIN ({PHOTO_WORK}) work ON work.id=ap.id AND work.user_id=ap.user_id
                WHERE work.state='failed'
                ORDER BY ap.id FOR NO KEY UPDATE OF ap NOWAIT
            )
            UPDATE activity_photos ap SET clip_embedding_error=NULL,
                clip_embedding_error_file_id=NULL, clip_embedding_error_file_updated_at=NULL
            FROM locked WHERE ap.user_id=$1::uuid AND ap.id=locked.id""",
        user_id,
    )


async def _reconcile_job(conn: Any, user_id: str, limit: int) -> Any:
    """Compute counts, completion and selection from the same statement snapshot."""
    row = await conn.fetchrow(
        f"""WITH work AS MATERIALIZED ({PHOTO_WORK})
            SELECT COUNT(*) AS total,
              COUNT(*) FILTER (WHERE state='pending') AS pending,
              COUNT(*) FILTER (WHERE state='succeeded') AS succeeded,
              COUNT(*) FILTER (WHERE state='failed') AS failed,
              COUNT(*) FILTER (WHERE state='skipped') AS skipped,
              COALESCE((SELECT jsonb_agg(to_jsonb(batch)) FROM (
                SELECT id AS photo_id, user_id, file_id, content_type, video_clip_frames
                FROM work WHERE state='pending' ORDER BY created_at, id LIMIT $2
              ) batch), '[]'::jsonb) AS photos
            FROM work""",
        user_id,
        limit,
    )
    pending, total = row["pending"], row["total"]
    if pending:
        await conn.execute(
            "INSERT INTO background_jobs(user_id,job_type) VALUES($1,'photo_clip_embed') ON CONFLICT DO NOTHING",
            user_id,
        )
    status = "running" if pending else ("failed" if row["failed"] else "completed")
    metadata = json.dumps({"succeeded": row["succeeded"], "failed": row["failed"], "skipped": row["skipped"]})
    await conn.execute(
        """UPDATE background_jobs SET progress_current=$2, progress_total=$3,
             status=$4, finished_at=CASE WHEN $4='running' THEN NULL ELSE NOW() END,
             error=CASE WHEN $4='failed' THEN 'Some photo embeddings failed' ELSE NULL END,
             metadata=jsonb_set(COALESCE(metadata,'{}'::jsonb),'{params}',$5::jsonb), updated_at=NOW()
           WHERE user_id=$1 AND job_type='photo_clip_embed' AND status='running'""",
        user_id,
        total - pending,
        total,
        status,
        metadata,
    )
    return row
