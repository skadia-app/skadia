"""Photo embedding queue processing and periodic missing-embedding catch-up."""

import asyncio
import json
import logging
import os
from collections.abc import Awaitable, Callable
from typing import Any

import aioboto3

from nats_runtime import (
    MAX_RETRIES,
    _decode_or_ack,
    _metrics,
    _should_give_up,
    _track_active,
    _valid_uuid,
)
from s3_client import s3_client_kwargs

logger = logging.getLogger("nats_consumer")

MAX_CONCURRENT_PHOTO_EMBED = 2

# Global semaphore for photo embedding (CPU/GPU-bound CLIP inference)
_photo_embed_semaphore = asyncio.Semaphore(MAX_CONCURRENT_PHOTO_EMBED)


def _looks_like_video(path: str, content_type: str = "") -> bool:
    ext = os.path.splitext((path or "").lower())[1]
    video_mimetypes = {
        "video/mp4",
        "video/quicktime",
        "video/x-msvideo",
        "video/x-matroska",
        "video/webm",
    }
    return ext in {".mp4", ".mov", ".avi", ".mkv", ".webm", ".m4v"} or (content_type or "").lower() in video_mimetypes


async def _load_photo_file_metadata(pool, file_id: str, user_id: str, photo_id: str) -> dict | None:
    """Load current user_files storage metadata for a photo embedding event."""
    if not file_id or not user_id or not photo_id:
        return None
    async with pool.acquire() as conn:
        row = await conn.fetchrow(
            """
            SELECT uf.storage_backend, uf.storage_path, uf.file_type, uf.content_type, uf.size_bytes
            FROM user_files uf
            JOIN activity_photos ap
              ON ap.file_id = uf.id
             AND ap.user_id = uf.user_id
             AND ap.id = $3
            WHERE uf.id = $1 AND uf.user_id = $2 AND uf.status = 'active'
            """,
            file_id,
            user_id,
            photo_id,
        )
    if not row:
        return None
    return dict(row)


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

    # Respect per-user setting — skip if user has disabled photo CLIP embedding
    if pool:
        async with pool.acquire() as conn:
            row = await conn.fetchrow(
                "SELECT enable_photo_clip_embedding FROM user_enrichment_settings WHERE user_id = $1::uuid",
                user_id,
            )
        if row is not None and not row["enable_photo_clip_embedding"]:
            logger.debug("photo_embed: skipped for photo %s (user disabled)", photo_id)
            await msg.ack()
            return

    storage_metadata = await _load_photo_file_metadata(pool, file_id, user_id, photo_id)
    if storage_metadata is None:
        logger.warning("photo_embed: missing active user_files metadata for photo %s", photo_id)
        await msg.ack()
        return

    content_type = storage_metadata.get("content_type") or data.get("content_type", "")
    storage_path = storage_metadata["storage_path"]
    is_video_file = _looks_like_video(storage_path, content_type)
    max_bytes = max_video_bytes if is_video_file else max_image_bytes

    async with _photo_embed_semaphore:
        with _track_active():
            try:
                from models.clip import embed_image, embed_video_bytes, is_video  # lazy imports

                image_bytes = await download_user_file(
                    storage_metadata["storage_backend"],
                    storage_path,
                    storage_metadata["file_type"],
                    size_bytes=storage_metadata.get("size_bytes"),
                    max_bytes=max_bytes,
                    label="photo",
                )
                if not image_bytes:
                    logger.warning("photo_embed: storage bytes unavailable for photo %s", photo_id)
                    await msg.ack()
                    return

                if is_video_file or is_video(storage_path, content_type):
                    num_frames = max(1, min(10, int(data.get("video_clip_frames", 4) or 4)))
                    logger.info(
                        "photo_embed: video detected for photo %s, extracting %d frame(s)", photo_id, num_frames
                    )
                    embedding = await embed_video_bytes(image_bytes, num_frames=num_frames)
                else:
                    embedding = await embed_image(image_bytes)

                # Store as pgvector literal string
                vec_str = "[" + ",".join(f"{v:.6f}" for v in embedding) + "]"
                async with pool.acquire() as conn:
                    result = await conn.execute(
                        "UPDATE activity_photos SET clip_embedding = $1::vector WHERE id = $2::uuid AND user_id = $3::uuid AND file_id = $4::uuid",
                        vec_str,
                        photo_id,
                        user_id,
                        file_id,
                    )
                if result != "UPDATE 1":
                    logger.warning("photo_embed: stale photo/file binding for photo %s file %s", photo_id, file_id)
                    await msg.ack()
                    return
                logger.info("photo_embed: embedding saved for photo %s", photo_id)
                await msg.ack()
                _metrics["processed_total"] += 1
            except Exception as e:
                logger.error("photo_embed: failed for photo %s: %s", data.get("photo_id", "?"), e)
                _metrics["errors_total"] += 1

                if _should_give_up(msg):
                    logger.error(
                        "photo_embed: max retries (%d) reached for photo %s, giving up — %s",
                        MAX_RETRIES,
                        photo_id,
                        e,
                    )
                    # Permanently mark as failed so catch-up doesn't re-queue this photo.
                    # Uses enrichment_errors (activity_id scope) to avoid a new migration.
                    try:
                        async with pool.acquire() as conn:
                            row = await conn.fetchrow(
                                "SELECT activity_id FROM activity_photos WHERE id = $1::uuid",
                                photo_id,
                            )
                            if row and row["activity_id"]:
                                existing = await conn.fetchval(
                                    "SELECT COUNT(*) FROM enrichment_errors "
                                    "WHERE activity_id = $1 AND module = 'clip_embedding'",
                                    row["activity_id"],
                                )
                                if not existing:
                                    await conn.execute(
                                        "INSERT INTO enrichment_errors "
                                        "(activity_id, module, error_message) "
                                        "VALUES ($1, 'clip_embedding', $2)",
                                        row["activity_id"],
                                        f"Photo {photo_id}: {e}",
                                    )
                    except Exception as db_err:
                        logger.warning("photo_embed: failed to write enrichment_error: %s", db_err)
                    await msg.ack()
                else:
                    await msg.nak()


async def _catchup_missing_embeddings(
    pool: Any,
    js: Any,
    *,
    _full_only_processing_disabled: Callable[[], bool],
    _storage_read_ready_for_full_processing: Callable[[], Awaitable[tuple[bool, dict]]],
) -> None:
    """Every 60 s: publish skadia.photo.embed for photos without a CLIP embedding.

    Also manages a background_jobs entry per user so the UI ActiveJobsIndicator
    shows progress. Uses INSERT … ON CONFLICT to upsert the job row.
    """
    while True:
        try:
            if _full_only_processing_disabled():
                logger.debug("photo_embed catch-up: skipped because SKADIA_DEPLOYMENT_PROFILE=core")
                await asyncio.sleep(60)
                continue
            ready, storage_readiness = await _storage_read_ready_for_full_processing()
            if not ready:
                logger.warning("photo_embed catch-up: storage_read not ready: %s", storage_readiness)
                await asyncio.sleep(60)
                continue

            async with pool.acquire() as conn:
                # --- per-user stats (total + missing) ---
                stats = await conn.fetch(
                    "SELECT ap.user_id::text AS user_id, "
                    "COUNT(*) AS total, "
                    "COUNT(*) FILTER ("
                    "  WHERE ap.clip_embedding IS NULL "
                    "  AND NOT EXISTS ("
                    "    SELECT 1 FROM enrichment_errors ee "
                    "    WHERE ee.activity_id = ap.activity_id AND ee.module = 'clip_embedding'"
                    "  )"
                    ") AS missing "
                    "FROM activity_photos ap "
                    "JOIN user_enrichment_settings ues ON ues.user_id = ap.user_id "
                    "WHERE ues.enable_photo_clip_embedding = true "
                    "GROUP BY ap.user_id"
                )

                users_with_missing = {
                    s["user_id"]: {"total": s["total"], "missing": s["missing"]} for s in stats if s["missing"] > 0
                }

                # --- upsert/update background_jobs per user with pending work ---
                for user_id, counts in users_with_missing.items():
                    done = counts["total"] - counts["missing"]
                    total = counts["total"]
                    # Update existing running job OR insert a new one
                    updated = await conn.execute(
                        "UPDATE background_jobs "
                        "SET progress_current = $2, progress_total = $3 "
                        "WHERE user_id = $1 AND job_type = 'photo_clip_embed' "
                        "AND status = 'running'",
                        user_id,
                        done,
                        total,
                    )
                    if updated == "UPDATE 0":
                        await conn.execute(
                            "INSERT INTO background_jobs "
                            "(user_id, job_type, status, progress_current, progress_total) "
                            "VALUES ($1, 'photo_clip_embed', 'running', $2, $3)",
                            user_id,
                            done,
                            total,
                        )

                # --- complete jobs for users whose queue is now empty ---
                await conn.execute(
                    "UPDATE background_jobs "
                    "SET status = 'completed', finished_at = NOW() "
                    "WHERE job_type = 'photo_clip_embed' AND status = 'running' "
                    "AND user_id NOT IN (SELECT DISTINCT user_id::text FROM activity_photos "
                    "WHERE clip_embedding IS NULL)"
                )

                # --- publish next batch (LIMIT 50) ---
                # Exclude permanently failed photos (enrichment_errors module='clip_embedding').
                # All other formats (image/*, video/*, HEIC, JXL) are now supported.
                rows = await conn.fetch(
                    "SELECT ap.id, ap.user_id, ap.file_id, ap.content_type, "
                    "ues.video_clip_frames "
                    "FROM activity_photos ap "
                    "JOIN user_files uf ON uf.id = ap.file_id AND uf.user_id = ap.user_id "
                    "JOIN user_enrichment_settings ues ON ues.user_id = ap.user_id "
                    "WHERE ap.clip_embedding IS NULL "
                    "AND uf.status = 'active' "
                    "AND ues.enable_photo_clip_embedding = true "
                    "AND NOT EXISTS ("
                    "  SELECT 1 FROM enrichment_errors ee "
                    "  WHERE ee.activity_id = ap.activity_id "
                    "  AND ee.module = 'clip_embedding'"
                    ") "
                    "LIMIT 50"
                )

            if rows:
                for row in rows:
                    payload = {
                        "photo_id": str(row["id"]),
                        "user_id": str(row["user_id"]),
                        "file_id": str(row["file_id"]),
                        "content_type": row.get("content_type") or "",
                        "video_clip_frames": row.get("video_clip_frames") or 4,
                    }
                    await js.publish(
                        "skadia.photo.embed",
                        json.dumps(payload).encode(),
                    )
                logger.debug("photo_embed catch-up: queued %d photo embeddings", len(rows))
        except Exception as e:
            logger.warning("photo_embed catch-up scan failed: %s", e)
        await asyncio.sleep(60)
