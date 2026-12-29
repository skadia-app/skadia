"""Photo embedding queue processing and periodic missing-embedding catch-up."""

import asyncio
import json
import logging
import os
from bisect import bisect_right
from collections.abc import Awaitable, Callable
from time import monotonic
from typing import Any

import aioboto3

from db import ACTIVE_FILE_SQL
from models.clip import is_video
from models.image_process import image_model
from nats_photo_state import (
    PHOTO_WORK,
    ensure_photo_job,
    list_failed_accounts,
    list_photo_accounts,
    lock_account,
    scan_account,
)
from nats_runtime import (
    _decode_or_ack,
    _metrics,
    _should_give_up,
    _track_active,
    _valid_uuid,
    delivery_count,
    run_with_in_progress_heartbeat,
)
from s3_client import s3_client_kwargs

logger = logging.getLogger("nats_consumer")

MAX_CONCURRENT_PHOTO_EMBED = 1
# JetStream reports unacknowledged deliveries across all replicas.
MAX_BUSY_DELIVERIES = 2
CATCHUP_BATCH = 50
CATCHUP_INTERVAL = 60
REFILL_INTERVAL = 5
PHOTO_INFERENCE_TIMEOUT_SECONDS = 300
PHOTO_WORK_TIMEOUT_SECONDS = 360
# The registered pull loop admits one photo handler, matching the
# semaphore. Direct callers still get a separate bounded admission wait.
PHOTO_QUEUE_TIMEOUT_SECONDS = PHOTO_WORK_TIMEOUT_SECONDS + 30
PHOTO_ACK_WAIT_SECONDS = 120
PHOTO_HEARTBEAT_SECONDS = 30

_photo_embed_semaphore = asyncio.Semaphore(MAX_CONCURRENT_PHOTO_EMBED)


async def _download_from_s3(bucket: str, key: str) -> bytes:
    """Download an object from S3-compatible storage using aioboto3."""
    session = aioboto3.Session()
    async with session.client("s3", **s3_client_kwargs()) as s3:
        response = await s3.get_object(Bucket=bucket, Key=key)
        return await response["Body"].read()


def _s3_bucket_for_file_type(file_type: str) -> str:
    """Return the S3 bucket used by ShadowFS for a file type."""
    default_bucket = os.getenv("S3_BUCKET", "skadia-originals")
    if file_type in {"activity", "health"}:
        return os.getenv("S3_BUCKET_ACTIVITY") or default_bucket
    if file_type in {"media", "document", "thumb", "preview"}:
        return os.getenv("S3_BUCKET_MEDIA") or default_bucket
    return default_bucket


async def _process_photo_embed(
    msg: Any,
    pool: Any,
    nc: Any,
    *,
    download_user_file: Callable[..., Awaitable[bytes | None]],
    _stop_if_full_processing_unavailable: Callable[..., Awaitable[bool]],
    max_image_bytes: int,
    max_video_bytes: int,
) -> None:
    """Process a photo embedding request from skadia.photo.embed."""
    data = await _decode_or_ack(msg, "photo_embed")
    if data is None:
        return

    valid_photo_id = _valid_uuid(data.get("photo_id", ""))
    valid_user_id = _valid_uuid(data.get("user_id", ""))
    valid_file_id = _valid_uuid(data.get("file_id", ""))
    if not valid_photo_id or not valid_user_id or not valid_file_id:
        logger.warning("photo_embed: ignoring malformed or legacy message")
        await msg.ack()
        return
    photo_id = valid_photo_id
    user_id = valid_user_id
    file_id = valid_file_id

    if await _stop_if_full_processing_unavailable(msg, "photo_embed"):
        return

    try:
        await run_with_in_progress_heartbeat(
            msg,
            _run_with_photo_slot(
                lambda: _embed_current_photo(
                    pool, data, photo_id, user_id, file_id, msg, download_user_file, max_image_bytes, max_video_bytes
                ),
                force_cpu=delivery_count(msg) != 1,
            ),
            None,
            PHOTO_HEARTBEAT_SECONDS,
        )
    except Exception as exc:
        logger.warning("photo_embed: retrying photo %s: %r", photo_id, exc)
        await msg.nak()
        return
    # Acknowledge only AFTER the transaction has committed, including terminal
    # failure. Cancellation/DB failure leaves a runnable row for durable catch-up.
    await msg.ack()


async def _run_with_photo_slot(operation: Callable[[], Awaitable[None]], *, force_cpu: bool = False) -> None:
    try:
        async with asyncio.timeout(PHOTO_QUEUE_TIMEOUT_SECONDS):
            await _photo_embed_semaphore.acquire()
    except TimeoutError as exc:
        # Saturation isn't a terminal failure for this source.
        raise RuntimeError("waiting for photo embedding slot timed out") from exc
    try:
        async with image_model.photo(force_cpu), asyncio.timeout(PHOTO_WORK_TIMEOUT_SECONDS):
            await operation()
    finally:
        _photo_embed_semaphore.release()


async def _embed_current_photo(
    pool: Any,
    data: dict,
    photo_id: str,
    user_id: str,
    file_id: str,
    msg: Any,
    download_user_file: Callable[..., Awaitable[bytes | None]],
    max_image_bytes: int,
    max_video_bytes: int,
) -> None:
    with _track_active():
        async with pool.acquire(timeout=5) as conn:
            await ensure_photo_job(conn, user_id, photo_id, file_id)
            async with conn.transaction():
                await conn.execute("SET LOCAL statement_timeout = '5s'")
                await conn.execute("SET LOCAL idle_in_transaction_session_timeout = '345s'")
                if not await lock_account(conn, user_id, shared=True):
                    raise RuntimeError("photo account scan in progress")
                locked = await conn.fetchval(
                    "SELECT pg_try_advisory_xact_lock(hashtextextended('photo-embedding-photo:' || $1, 0))",
                    photo_id,
                )
                if not locked:
                    # Another worker owns this photo. Its committed result
                    # wins; on crash/cancellation the still-unembedded row
                    # is picked up by catch-up after the lock is released.
                    return
                source = await conn.fetchrow(
                    f"SELECT * FROM ({PHOTO_WORK}) work WHERE id=$2::uuid AND file_id=$3::uuid AND state='pending'",
                    user_id,
                    photo_id,
                    file_id,
                )
                if source is None:
                    return
                error = None
                vector = None
                try:
                    embedding = await asyncio.wait_for(
                        _infer_photo(source, data, download_user_file, max_image_bytes, max_video_bytes),
                        timeout=PHOTO_INFERENCE_TIMEOUT_SECONDS,
                    )
                    vector = "[" + ",".join(f"{v:.6f}" for v in embedding) + "]"
                except Exception as exc:
                    _metrics["errors_total"] += 1
                    logger.warning("photo_embed: inference failed for photo %s: %r", photo_id, exc)
                    if not _should_give_up(msg):
                        raise
                    error = "embedding_timeout" if isinstance(exc, TimeoutError) else "embedding_failed"
                # No row locks are held during inference. Recheck account,
                # source/revision, active status, preference and terminal state
                # in this fresh statement; a replaced/archived photo is stale.
                await conn.fetchrow(
                    "SELECT ap.id FROM activity_photos ap JOIN user_files uf "
                    f"ON uf.id=ap.file_id AND uf.user_id=ap.user_id AND {ACTIVE_FILE_SQL} "
                    "WHERE ap.id=$1::uuid AND ap.user_id=$2::uuid AND ap.file_id=$3::uuid "
                    "FOR UPDATE OF ap, uf",
                    photo_id,
                    user_id,
                    file_id,
                )
                result = await conn.execute(
                    f"""WITH current AS ({PHOTO_WORK})
                    UPDATE activity_photos ap SET clip_embedding=$5::vector,
                      clip_embedding_error=$6::text,
                      clip_embedding_error_file_id=CASE WHEN $6::text IS NULL THEN NULL ELSE $3::uuid END,
                      clip_embedding_error_file_updated_at=CASE WHEN $6::text IS NULL THEN NULL ELSE $4::timestamptz END
                    FROM current c
                    WHERE ap.id=$2::uuid AND ap.user_id=$1::uuid AND ap.file_id=$3::uuid
                      AND c.id=ap.id AND c.file_id=ap.file_id AND c.state='pending'
                      AND c.source_updated_at=$4::timestamptz""",
                    user_id,
                    photo_id,
                    file_id,
                    source["source_updated_at"],
                    vector,
                    error,
                )
                if result == "UPDATE 1" and error is None:
                    _metrics["processed_total"] += 1


async def _infer_photo(
    source: Any,
    data: dict,
    download: Callable[..., Awaitable[bytes | None]],
    max_image_bytes: int,
    max_video_bytes: int,
) -> list[float]:
    from models.clip import embed_image, embed_video_bytes

    content_type = source["content_type"] or data.get("content_type", "")
    path = source["storage_path"]
    video = is_video(path, content_type)
    image_bytes = await download(
        source["storage_backend"],
        path,
        source["file_type"],
        size_bytes=source["size_bytes"],
        max_bytes=max_video_bytes if video else max_image_bytes,
        label="photo",
    )
    if not image_bytes:
        raise ValueError("storage bytes unavailable")
    if video:
        frames = max(1, min(10, int(data.get("video_clip_frames", 4) or 4)))
        return await embed_video_bytes(image_bytes, num_frames=frames)
    return await embed_image(image_bytes)


async def _catchup_limit(subscription: Any, storage_ready: Callable[[], Awaitable[tuple[bool, dict]]]) -> int | None:
    """Return the room for new photos, or None if nobody could process them now."""
    try:
        info = await subscription.consumer_info()
        # num_pending omits returned messages that wait for another delivery.
        # They count as unacknowledged, like the photos being processed.
        if info.num_pending != 0 or info.num_ack_pending > MAX_BUSY_DELIVERIES:
            return 0
        ready, readiness = await storage_ready()
        if not ready:
            logger.warning("photo_embed catch-up: storage_read not ready: %s", readiness)
            return None
        return CATCHUP_BATCH
    except Exception as exc:
        logger.warning("photo_embed catch-up: cannot determine publication readiness: %s", exc)
        return None


class PhotoCatchup:
    def __init__(self) -> None:
        self.last_published = ""
        self.next_retry: float | None = None
        self.retry_due: set[str] = set()

    async def run_pass(self, pool: Any, js: Any, remaining: int, *, refill: bool = False) -> bool:
        """Publish pending photos. Return whether the next pass should follow soon."""
        published = 0
        busy = False
        async with pool.acquire(timeout=5) as conn:
            users = await list_photo_accounts(conn)
            now = monotonic()
            if self.next_retry is None or now >= self.next_retry:
                try:
                    self.retry_due.update(await list_failed_accounts(conn))
                except Exception as exc:
                    logger.warning("photo_embed catch-up: cannot list accounts with failed photos: %s", exc)
                else:
                    self.next_retry = now + 24 * 60 * 60
        users = sorted(self.retry_due.union(users))
        # Rotate even if one account fills the batch. Zero-limit scans
        # still settle jobs and reopen eligible failures.
        start = bisect_right(users, self.last_published)
        for user in users[start:] + users[:start]:
            try:
                async with pool.acquire(timeout=5) as conn:
                    rows, settled, pending = await scan_account(
                        conn, user, remaining if image_model.accepting else 0, retry=user in self.retry_due
                    )
                busy = busy or pending is None
                if pending:
                    image_model.request()
                if settled:
                    self.retry_due.discard(user)
                for row in rows:
                    if not image_model.accepting:
                        break
                    remaining -= 1
                    await js.publish("skadia.photo.embed", json.dumps(row).encode())
                    published += 1
                    self.last_published = user
            except Exception as exc:
                logger.warning("photo_embed catch-up: account scan failed: %s", exc)
        # The last photo of a batch still locks its account. Keep polling until
        # that account has been scanned.
        return published == CATCHUP_BATCH or (refill and busy and image_model.accepting)


async def _catchup_missing_embeddings(
    pool: Any,
    js: Any,
    subscription: Any,
    *,
    _full_only_processing_disabled: Callable[[], bool],
    _storage_read_ready_for_full_processing: Callable[[], Awaitable[tuple[bool, dict]]],
) -> None:
    """Reconcile account jobs and publish up to 50 runnable photos per pass.

    After a full batch, poll the queue every five seconds until it drains.
    Even with a backlog, reconcile jobs once a minute. A pass skips
    accounts with a photo in progress. The next pass continues the job of a
    worker whose connection ended. If the connection is lost without being
    closed, PostgreSQL first ends its transaction, at most 345 seconds after
    the last statement (see _embed_current_photo).
    """
    catchup = PhotoCatchup()
    refill = False
    next_scan = 0.0
    while True:
        try:
            if _full_only_processing_disabled():
                refill = False
            else:
                limit = await _catchup_limit(subscription, _storage_read_ready_for_full_processing)
                if limit is None:
                    refill = False
                if limit or not refill or monotonic() >= next_scan:
                    full = await catchup.run_pass(pool, js, limit or 0, refill=refill)
                    next_scan = monotonic() + CATCHUP_INTERVAL
                    if limit or not image_model.accepting:
                        refill = full
        except Exception as exc:
            logger.warning("photo_embed catch-up scan failed: %s", exc)
            refill = False
        await asyncio.sleep(REFILL_INTERVAL if refill else CATCHUP_INTERVAL)
