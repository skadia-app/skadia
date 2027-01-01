"""Consumer registration and stable dependency-injection entry points for ML queues."""

import asyncio
import logging
import os
from collections.abc import Awaitable, Callable, Iterable
from typing import Any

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
from models.image_process import image_model
from models.speech_process import speech
from nats_analytics import _process_analytics_message as _dispatch_analytics_message
from nats_analytics import _return_analytics_message
from nats_document import _process_document_message as _dispatch_document_message
from nats_document import _return_document_message
from nats_photo import MAX_CONCURRENT_PHOTO_EMBED, PHOTO_ACK_WAIT_SECONDS
from nats_photo import _catchup_missing_embeddings as _run_photo_catchup
from nats_photo import _process_photo_embed as _dispatch_photo_embed
from nats_runtime import MAX_RETRIES, is_settled

logger = logging.getLogger(__name__)

MAX_GLOBAL_CONCURRENT = 5

# Fetched messages of a consumer whose handler takes its own slot, running or
# waiting. The loop has to look past the waiting jobs of one user to find those
# of others. Every fetch uses up one of MAX_RETRIES deliveries, even if a
# restart ends the wait, so this stays bounded.
MAX_FETCHED_MESSAGES = 20

# Returning messages shares the stop_grace_period of the container (30 seconds)
# with the rest of the shutdown.
SHUTDOWN_RETURN_TIMEOUT_SECONDS = 5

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


async def _process_document_message(msg, nc: nats.NATS) -> None:
    await _dispatch_document_message(
        msg,
        nc,
        get_pool=get_pool,
        convert_document_to_markdown=convert_document_to_markdown,
        process_document=process_document,
        _full_only_processing_disabled=_full_only_processing_disabled,
        _stop_if_full_processing_unavailable=_stop_if_full_processing_unavailable,
        shared_semaphore=_global_semaphore,
        heartbeat_seconds=DOCUMENT_IN_PROGRESS_INTERVAL_SECONDS,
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
        shared_semaphore=_global_semaphore,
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


async def _catchup_missing_embeddings(pool, js, sub_photo) -> None:
    await _run_photo_catchup(
        pool,
        js,
        sub_photo,
        _full_only_processing_disabled=_full_only_processing_disabled,
        _storage_read_ready_for_full_processing=_storage_read_ready_for_full_processing,
    )


async def _ensure_stream(js, name: str, subjects: list[str]) -> None:
    """Create a JetStream stream if it doesn't exist."""
    try:
        await js.find_stream_name_by_subject(subjects[0])
    except nats.js.errors.NotFoundError:
        await js.add_stream(name=name, subjects=subjects, retention="workqueue")


async def _photo_ready(subscription) -> bool:
    if _full_only_processing_disabled():
        return True
    if not image_model.files.ready.is_set():
        # Inspect without reserving a delivery while this replica lacks files.
        info = await subscription.consumer_info()
        if info.num_pending or info.num_ack_pending:
            image_model.request()
    # A short dictation goes first. The next photo follows right after it.
    return not speech.occupies_card and await image_model.before_fetch()


async def _return_messages(
    name: str, messages: Iterable[Any], return_message: Callable[[Any], Awaitable[None]]
) -> None:
    """Return the messages that cancelled handlers left behind, so that no restart waits for ack_wait."""
    tasks = [asyncio.create_task(return_message(msg)) for msg in messages if not is_settled(msg)]
    if not tasks:
        return
    done, late = await asyncio.wait(tasks, timeout=SHUTDOWN_RETURN_TIMEOUT_SECONDS)
    for task in late:
        task.cancel()
    failed = len(late) + sum(task.cancelled() or task.exception() is not None for task in done)
    if failed:
        logger.warning("Pull consumer %s could not return %d of %d messages", name, failed, len(tasks))


async def _pull_loop(
    sub,
    handler,
    name: str,
    *,
    max_inflight: int | None = None,
    before_fetch: Callable[[], Awaitable[bool]] | None = None,
    handler_takes_slot: bool = False,
    return_message: Callable[[Any], Awaitable[None]] | None = None,
) -> None:
    """Generic pull-consumer loop: fetch one message at a time, dispatch to handler.

    Pull consumers don't bind exclusively to a subscription, so they survive
    service restarts without "consumer is already bound" errors.

    Shutdown cancels and joins owned handlers before the caller closes NATS
    and the database pool. Each completed handler releases its own permit.

    With *handler_takes_slot* the loop leaves the shared semaphore to the
    handler, which may first have to wait for something else. Such a loop needs
    *max_inflight* to bound the messages it holds.

    After a shutdown, *return_message* gets each message that its handler did
    not settle. The loop does this because a task that is cancelled before its
    first step never runs any code of the handler.
    """
    logger.info("Pull consumer %s started", name)
    handlers: dict[asyncio.Task, Any] = {}
    semaphore = _global_semaphore

    def handler_finished(task: asyncio.Task) -> None:
        handlers.pop(task, None)
        if not handler_takes_slot:
            semaphore.release()
        if not task.cancelled() and (error := task.exception()) is not None:
            logger.error("Pull consumer %s handler failed: %s", name, error, exc_info=error)

    try:
        while True:
            try:
                reserved = False
                try:
                    if max_inflight is not None:
                        if len(handlers) >= max_inflight:
                            # Backpressure before fetch: keep slots for other
                            # consumers rather than waiting with live deliveries.
                            await asyncio.wait(handlers, return_when=asyncio.FIRST_COMPLETED)
                            continue
                        if before_fetch is not None and not await before_fetch():
                            await asyncio.sleep(2)
                            continue
                        if not handler_takes_slot:
                            await semaphore.acquire()
                            reserved = True

                    msgs = await sub.fetch(batch=1, timeout=5)
                    for msg in msgs:
                        if not reserved and not handler_takes_slot:
                            # A cancelled acquire owns no permit to release.
                            await semaphore.acquire()
                            reserved = True
                        task = asyncio.create_task(handler(msg))
                        handlers[task] = msg
                        task.add_done_callback(handler_finished)
                        # After handoff, only the handler's callback releases it.
                        reserved = False
                finally:
                    if reserved:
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
        pending = dict(handlers)
        for task in pending:
            task.cancel()
        if pending:
            await asyncio.gather(*pending, return_exceptions=True)
            if return_message is not None:
                await _return_messages(name, pending.values(), return_message)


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

    # Photo catch-up reconciles persisted work after a crash. A new replica
    # must not fail another replica's still-running photo jobs at startup.

    sub_photo = await js.pull_subscribe(
        "skadia.photo.embed",
        durable="ml-photo-embed",
        config=ConsumerConfig(
            deliver_policy=DeliverPolicy.ALL,
            ack_policy=AckPolicy.EXPLICIT,
            max_deliver=MAX_RETRIES,
            ack_wait=PHOTO_ACK_WAIT_SECONDS,
        ),
    )
    # Do not detach tasks until all awaited startup steps have succeeded.
    # The caller only receives (and can shut down) this list on success.
    tasks = [
        asyncio.create_task(
            _pull_loop(
                sub_doc,
                lambda msg: _process_document_message(msg, nc),
                "document",
                max_inflight=MAX_FETCHED_MESSAGES,
                handler_takes_slot=True,
                return_message=lambda msg: _return_document_message(msg, get_pool=get_pool),
            )
        ),
        asyncio.create_task(
            _pull_loop(
                sub_analytics,
                lambda msg: _process_analytics_message(msg, nc),
                "analytics",
                max_inflight=MAX_FETCHED_MESSAGES,
                handler_takes_slot=True,
                return_message=_return_analytics_message,
            )
        ),
        asyncio.create_task(
            _pull_loop(
                sub_photo,
                lambda msg: _process_photo_embed(msg, pool, nc),
                "photo-embed",
                max_inflight=MAX_CONCURRENT_PHOTO_EMBED,
                before_fetch=lambda: _photo_ready(sub_photo),
            )
        ),
        asyncio.create_task(_catchup_missing_embeddings(pool, js, sub_photo)),
    ]

    logger.info("All NATS pull consumers started (%d tasks)", len(tasks))
    return tasks
