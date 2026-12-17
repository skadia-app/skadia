"""Consumer registration and stable dependency-injection entry points for ML queues."""

import asyncio
import contextlib
import logging
import os

import nats
from nats.js.api import AckPolicy, ConsumerConfig, DeliverPolicy

from analytics import (
    cluster_activities,
    handle_readiness_message,
)
from config import get_storage_readiness_async, storage_readiness_ready
from db import get_pool
from enrichment.document_vlm import (
    DOCUMENT_PAGE_MARKDOWN_TIMEOUT_SECONDS,
    DOCUMENT_VISION_TIMEOUT_SECONDS,
    MAX_SCANNED_PDF_PAGES,
    convert_document_to_markdown,
    process_document,
)
from enrichment.user_files import download_user_file
from nats_analytics import _process_analytics_message as _dispatch_analytics_message
from nats_document import _process_document_message as _dispatch_document_message
from nats_photo import _catchup_missing_embeddings as _run_photo_catchup
from nats_photo import _process_photo_embed as _dispatch_photo_embed
from nats_runtime import MAX_RETRIES

logger = logging.getLogger(__name__)

MAX_GLOBAL_CONCURRENT = 5

# Global semaphore to prevent resource exhaustion under burst load
_global_semaphore = asyncio.Semaphore(MAX_GLOBAL_CONCURRENT)

DOCUMENT_ACK_WAIT_SECONDS = int(os.getenv("ML_DOCUMENT_ACK_WAIT_SECONDS", "900"))
DOCUMENT_MARKDOWN_TIMEOUT_SECONDS = float(
    os.getenv(
        "ML_DOCUMENT_MARKDOWN_TIMEOUT_SECONDS",
        str((MAX_SCANNED_PDF_PAGES * DOCUMENT_PAGE_MARKDOWN_TIMEOUT_SECONDS) + 120),
    )
)
DOCUMENT_PROCESS_TIMEOUT_SECONDS = float(
    os.getenv(
        "ML_DOCUMENT_PROCESS_TIMEOUT_SECONDS",
        str((MAX_SCANNED_PDF_PAGES * DOCUMENT_VISION_TIMEOUT_SECONDS) + 120),
    )
)
DOCUMENT_IN_PROGRESS_INTERVAL_SECONDS = float(os.getenv("ML_DOCUMENT_IN_PROGRESS_INTERVAL_SECONDS", "60"))
MAX_PHOTO_EMBED_IMAGE_BYTES = int(os.getenv("ML_PHOTO_EMBED_IMAGE_MAX_BYTES", str(50 << 20)))
MAX_PHOTO_EMBED_VIDEO_BYTES = int(os.getenv("ML_PHOTO_EMBED_VIDEO_MAX_BYTES", str(500 << 20)))
FULL_ONLY_STORAGE_NAK_DELAY_SECONDS = int(os.getenv("ML_FULL_ONLY_STORAGE_NAK_DELAY_SECONDS", "30"))


def _full_only_processing_disabled() -> bool:
    return os.getenv("SKADIA_DEPLOYMENT_PROFILE", "full").strip() == "core"


async def _storage_read_ready_for_full_processing() -> tuple[bool, dict]:
    storage_readiness = await get_storage_readiness_async()
    return storage_readiness_ready(storage_readiness), storage_readiness


async def _stop_if_full_processing_unavailable(msg, label: str) -> bool:
    if _full_only_processing_disabled():
        logger.info("%s: skipped because SKADIA_DEPLOYMENT_PROFILE=core", label)
        await msg.ack()
        return True
    ready, storage_readiness = await _storage_read_ready_for_full_processing()
    if not ready:
        logger.warning("%s: storage_read not ready: %s", label, storage_readiness)
        await msg.nak(delay=FULL_ONLY_STORAGE_NAK_DELAY_SECONDS)
        return True
    return False


async def _run_with_in_progress_heartbeat(msg, awaitable, timeout_seconds: float):
    heartbeat = getattr(msg, "in_progress", None)
    if heartbeat is None:
        return await asyncio.wait_for(awaitable, timeout=timeout_seconds)

    done = asyncio.Event()

    async def _heartbeat_loop() -> None:
        while not done.is_set():
            try:
                await asyncio.wait_for(done.wait(), timeout=DOCUMENT_IN_PROGRESS_INTERVAL_SECONDS)
            except TimeoutError:
                try:
                    await heartbeat()
                except Exception as e:
                    logger.warning("document in-progress heartbeat failed: %s", e)

    task = asyncio.create_task(_heartbeat_loop())
    try:
        return await asyncio.wait_for(awaitable, timeout=timeout_seconds)
    finally:
        done.set()
        task.cancel()
        with contextlib.suppress(asyncio.CancelledError):
            await task


async def _process_document_message(msg, nc: nats.NATS) -> None:
    await _dispatch_document_message(
        msg,
        nc,
        get_pool=get_pool,
        convert_document_to_markdown=convert_document_to_markdown,
        process_document=process_document,
        _full_only_processing_disabled=_full_only_processing_disabled,
        _stop_if_full_processing_unavailable=_stop_if_full_processing_unavailable,
        _run_with_in_progress_heartbeat=_run_with_in_progress_heartbeat,
        markdown_timeout_seconds=DOCUMENT_MARKDOWN_TIMEOUT_SECONDS,
        process_timeout_seconds=DOCUMENT_PROCESS_TIMEOUT_SECONDS,
    )


async def _process_analytics_message(msg, nc: nats.NATS, publisher=None) -> None:
    await _dispatch_analytics_message(
        msg,
        nc,
        publisher,
        get_pool=get_pool,
        cluster_activities=cluster_activities,
        handle_readiness_message=handle_readiness_message,
    )


async def _process_photo_embed(msg, pool, nc) -> None:
    await _dispatch_photo_embed(
        msg,
        pool,
        nc,
        download_user_file=download_user_file,
        _stop_if_full_processing_unavailable=_stop_if_full_processing_unavailable,
        max_image_bytes=MAX_PHOTO_EMBED_IMAGE_BYTES,
        max_video_bytes=MAX_PHOTO_EMBED_VIDEO_BYTES,
    )


async def _catchup_missing_embeddings(pool, js) -> None:
    await _run_photo_catchup(
        pool,
        js,
        _full_only_processing_disabled=_full_only_processing_disabled,
        _storage_read_ready_for_full_processing=_storage_read_ready_for_full_processing,
    )


async def _ensure_stream(js, name: str, subjects: list[str]) -> None:
    """Create a JetStream stream if it doesn't exist."""
    try:
        await js.find_stream_name_by_subject(subjects[0])
    except nats.js.errors.NotFoundError:
        await js.add_stream(name=name, subjects=subjects, retention="workqueue")


async def _pull_loop(sub, handler, name: str) -> None:
    """Generic pull-consumer loop: fetch one message at a time, dispatch to handler.

    Pull consumers don't bind exclusively to a subscription, so they survive
    service restarts without "consumer is already bound" errors.

    Shutdown cancels and joins owned handlers before the caller closes NATS
    and the database pool. Each completed handler releases its own permit.
    """
    logger.info("Pull consumer %s started", name)
    handlers: set[asyncio.Task] = set()
    semaphore = _global_semaphore

    def handler_finished(task: asyncio.Task) -> None:
        handlers.discard(task)
        semaphore.release()
        if not task.cancelled() and (error := task.exception()) is not None:
            logger.error("Pull consumer %s handler failed: %s", name, error, exc_info=error)

    try:
        while True:
            try:
                msgs = await sub.fetch(batch=1, timeout=5)
                for msg in msgs:
                    # A cancelled acquire owns no permit to release.
                    await semaphore.acquire()
                    transferred = False
                    try:
                        task = asyncio.create_task(handler(msg))
                        handlers.add(task)
                        task.add_done_callback(handler_finished)
                        transferred = True
                    finally:
                        # After handoff, only the handler's callback releases it.
                        if not transferred:
                            semaphore.release()
            except nats.errors.TimeoutError:
                pass  # No messages available — poll again
            except asyncio.CancelledError:
                raise
            except Exception as e:
                logger.error("Pull consumer %s fetch error: %s", name, e)
                await asyncio.sleep(1)
    except asyncio.CancelledError:
        logger.info("Pull consumer %s shutting down", name)
    finally:
        pending = tuple(handlers)
        for task in pending:
            task.cancel()
        if pending:
            await asyncio.gather(*pending, return_exceptions=True)


async def start_consumers(nc: nats.NATS) -> list[asyncio.Task]:
    """Start JetStream pull consumers for all queues.

    Returns a list of asyncio.Tasks (one per consumer loop) that can be
    cancelled on shutdown. Uses pull-based consumers instead of push-based
    to avoid "consumer is already bound" errors on restart.
    """
    js = nc.jetstream()

    # --- Document processing ---
    await _ensure_stream(js, "document", ["skadia.document.>"])

    sub_doc = await js.pull_subscribe(
        "skadia.document.uploaded",
        durable="ml-document-processor",
        config=ConsumerConfig(
            deliver_policy=DeliverPolicy.ALL,
            ack_policy=AckPolicy.EXPLICIT,
            max_deliver=MAX_RETRIES,
            ack_wait=DOCUMENT_ACK_WAIT_SECONDS,
        ),
    )

    # --- Analytics invalidation ---
    await _ensure_stream(js, "analytics", ["skadia.analytics.>"])

    sub_analytics = await js.pull_subscribe(
        "skadia.analytics.invalidate",
        durable="ml-analytics-invalidate",
        config=ConsumerConfig(
            deliver_policy=DeliverPolicy.ALL,
            ack_policy=AckPolicy.EXPLICIT,
            max_deliver=MAX_RETRIES,
            ack_wait=300,
        ),
    )

    # --- Photo CLIP embedding ---
    await _ensure_stream(js, "photo", ["skadia.photo.>"])

    pool = await get_pool()

    # --- Startup cleanup: mark orphaned running jobs as failed ---
    # Any background_job left in status='running' at startup was interrupted
    # by a previous container crash/restart and will never complete on its own.
    try:
        async with pool.acquire() as conn:
            n = await conn.execute(
                "UPDATE background_jobs "
                "SET status = 'failed', finished_at = NOW() "
                "WHERE status = 'running' AND job_type = 'photo_clip_embed'",
            )
        logger.info("Startup cleanup: marked orphaned photo_clip_embed jobs as failed (%s)", n)
    except Exception as e:
        logger.warning("Startup cleanup: failed to mark orphaned jobs: %s", e)

    sub_photo = await js.pull_subscribe(
        "skadia.photo.embed",
        durable="ml-photo-embed",
        config=ConsumerConfig(
            deliver_policy=DeliverPolicy.ALL,
            ack_policy=AckPolicy.EXPLICIT,
            max_deliver=MAX_RETRIES,
            ack_wait=120,
        ),
    )
    # Do not detach tasks until all awaited startup steps have succeeded.
    # The caller only receives (and can shut down) this list on success.
    tasks = [
        asyncio.create_task(_pull_loop(sub_doc, lambda msg: _process_document_message(msg, nc), "document")),
        asyncio.create_task(_pull_loop(sub_analytics, lambda msg: _process_analytics_message(msg, nc), "analytics")),
        asyncio.create_task(_pull_loop(sub_photo, lambda msg: _process_photo_embed(msg, pool, nc), "photo-embed")),
        asyncio.create_task(_catchup_missing_embeddings(pool, js)),
    ]

    logger.info("All NATS pull consumers started (%d tasks)", len(tasks))
    return tasks
