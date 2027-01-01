"""Document queue processing, storage metadata, and completion persistence."""

import asyncio
import json
import logging
from collections.abc import Awaitable, Callable
from typing import Any

import nats

from db import ACTIVE_FILE_SQL
from enrichment.document_vlm import RetryableDocumentError, _PDFPageCache
from nats_runtime import (
    MAX_RETRIES,
    RETURN_DELAY_SECONDS,
    _BoundedSemaphoreMap,
    _decode_or_ack,
    _metrics,
    _should_give_up,
    _track_active,
    _valid_uuid,
    job_slots,
)

logger = logging.getLogger("nats_consumer")

MAX_CONCURRENT_PER_USER = 2

# Per-user semaphores for rate limiting (bounded: max _SEM_MAP_CAP entries).
# Single asyncio event-loop required; do not access from multiple loops.
_user_semaphores = _BoundedSemaphoreMap(MAX_CONCURRENT_PER_USER)

# Documents may run for many minutes. Keep them below the shared limit so that
# they never take the slots of photos and analytics as well.
MAX_CONCURRENT_DOCUMENTS = 3
_document_semaphore = asyncio.Semaphore(MAX_CONCURRENT_DOCUMENTS)


async def _load_document_file_metadata(pool, file_id: str, user_id: str, doc_id: str) -> dict | None:
    """Load current user_files storage metadata for a document-processing event."""
    if not file_id or not user_id:
        return None
    async with pool.acquire() as conn:
        row = await conn.fetchrow(
            f"""
            SELECT uf.storage_backend, uf.storage_path, uf.file_type, uf.content_type, uf.size_bytes
            FROM user_files uf
            JOIN gear_documents gd
              ON gd.file_id = uf.id
             AND gd.user_id = uf.user_id
             AND gd.id = $3
            WHERE uf.id = $1 AND uf.user_id = $2 AND {ACTIVE_FILE_SQL}
            """,
            file_id,
            user_id,
            doc_id,
        )
    if not row:
        return None
    return dict(row)


async def _update_document_processing_status(
    pool,
    status: str,
    doc_id: str,
    user_id: str,
    file_id: str | None = None,
) -> None:
    async with pool.acquire() as conn:
        if file_id:
            await conn.execute(
                """
                UPDATE gear_documents
                SET processing_status = $1
                WHERE id = $2 AND user_id = $3 AND file_id = $4
                """,
                status,
                doc_id,
                user_id,
                file_id,
            )
        else:
            await conn.execute(
                """
                UPDATE gear_documents
                SET processing_status = $1
                WHERE id = $2 AND user_id = $3
                """,
                status,
                doc_id,
                user_id,
            )


async def _complete_document_import_log(
    pool,
    doc_id: str,
    user_id: str,
    file_id: str,
    success: bool,
    markdown_status: str = "",
    skipped: bool = False,
) -> None:
    if not doc_id or not user_id:
        return
    if markdown_status not in ("completed", "failed", "skipped"):
        markdown_status = ""
    if skipped:
        status = "skipped"
        step_status = "skipped"
        error_msg = None
    else:
        status = "completed" if success else "error"
        step_status = "completed" if success else "failed"
        error_msg = None if success else "document processing failed"
    async with pool.acquire() as conn:
        await conn.execute(
            """
            UPDATE import_log AS l
            SET status = $4,
                error_msg = $5,
                duration_ms = GREATEST(0, (EXTRACT(EPOCH FROM (NOW() - l.created_at)) * 1000)::int),
                metadata = COALESCE(l.metadata, '{}'::jsonb) || jsonb_build_object(
                  'document_processed', jsonb_build_object('success', $3::boolean, 'file_id', NULLIF($2, ''), 'markdown_status', NULLIF($8, '')),
                  'steps', COALESCE((
                    SELECT jsonb_agg(
                      CASE
                        WHEN step->>'key' = 'markdown' AND $8 <> '' THEN jsonb_set(step, '{status}', to_jsonb($8::text), true)
                        WHEN step->>'status' = 'pending' THEN jsonb_set(step, '{status}', to_jsonb($6::text), true)
                        ELSE step
                      END ORDER BY ordinality
                    )
                    FROM jsonb_array_elements(COALESCE(l.metadata->'steps', '[]'::jsonb)) WITH ORDINALITY AS s(step, ordinality)
                  ), '[]'::jsonb)
                )
            WHERE l.user_id = $7
              AND l.import_type = 'document'
              AND l.status IN ('pending', 'processing')
              AND l.metadata->>'target_id' = $1
              AND ($2 = '' OR l.metadata->>'file_id' = $2)
            """,
            doc_id,
            file_id or "",
            success,
            status,
            error_msg,
            step_status,
            user_id,
            markdown_status,
        )


async def _skip_document_processing_in_core(pool, doc_id: str, user_id: str, file_id: str) -> None:
    await _update_document_processing_status(pool, "idle", doc_id, user_id, file_id)
    await _complete_document_import_log(pool, doc_id, user_id, file_id, False, "skipped", skipped=True)


async def _return_document_message(msg: Any, *, get_pool: Callable[..., Awaitable[Any]]) -> None:
    """Return a message whose handler was cancelled, or give up after the last delivery."""
    if not _should_give_up(msg):
        await msg.nak(delay=RETURN_DELAY_SECONDS)
        return
    data = await _decode_or_ack(msg, "document message")
    if data is None:
        return
    doc_id = _valid_uuid(data.get("doc_id", ""))
    user_id = _valid_uuid(data.get("user_id", ""))
    file_id = _valid_uuid(data.get("file_id", ""))
    if doc_id and user_id:
        try:
            pool = await get_pool()
            await _update_document_processing_status(pool, "failed", doc_id, user_id, file_id)
            await _complete_document_import_log(pool, doc_id, user_id, file_id or "", False)
        except Exception as e:
            logger.warning("failed to settle document %s at shutdown: %s", doc_id, e)
    logger.error("Shutdown ended the last delivery of document %s, giving up", doc_id)
    await msg.ack()


async def _process_document_message(
    msg: Any,
    nc: nats.NATS,
    *,
    get_pool: Callable[..., Awaitable[Any]],
    convert_document_to_markdown: Callable[..., Awaitable[Any]],
    process_document: Callable[..., Awaitable[Any]],
    _full_only_processing_disabled: Callable[[], bool],
    _stop_if_full_processing_unavailable: Callable[..., Awaitable[bool]],
    shared_semaphore: asyncio.Semaphore,
    heartbeat_seconds: float,
    markdown_timeout_seconds: float,
    process_timeout_seconds: float,
) -> None:
    """Process a document-uploaded NATS message.

    The caller must not hold a slot of *shared_semaphore*.
    """
    data = await _decode_or_ack(msg, "document message")
    if data is None:
        return

    doc_id = data.get("doc_id", "")
    user_id = data.get("user_id", "")
    file_id = data.get("file_id", "")

    valid_doc_id = _valid_uuid(doc_id)
    valid_user_id = _valid_uuid(user_id)
    valid_file_id = _valid_uuid(file_id)
    if not valid_doc_id or not valid_user_id:
        logger.error("Malformed document message IDs: doc_id=%s user_id=%s", doc_id, user_id)
        await msg.ack()
        return
    if not valid_file_id:
        logger.warning(
            "Ignoring legacy or malformed document message without valid file_id: doc_id=%s user_id=%s",
            valid_doc_id,
            valid_user_id,
        )
        try:
            pool = await get_pool()
            await _update_document_processing_status(pool, "failed", valid_doc_id, valid_user_id)
            await _complete_document_import_log(pool, valid_doc_id, valid_user_id, "", False)
        except Exception as e:
            logger.warning("failed to mark legacy document message as failed for %s: %s", valid_doc_id, e)
        await msg.ack()
        return

    if _full_only_processing_disabled():
        logger.info("document processing: skipped because SKADIA_DEPLOYMENT_PROFILE=core")
        try:
            pool = await get_pool()
            await _skip_document_processing_in_core(pool, valid_doc_id, valid_user_id, valid_file_id)
        except Exception as e:
            logger.warning("failed to mark core-disabled document processing as skipped for %s: %s", valid_doc_id, e)
            await msg.nak(delay=30)
            return
        await msg.ack()
        return

    if await _stop_if_full_processing_unavailable(msg, "document processing"):
        return

    doc_id = valid_doc_id
    user_id = valid_user_id
    file_id = valid_file_id

    async with job_slots(msg, heartbeat_seconds, _user_semaphores, user_id, _document_semaphore, shared_semaphore):
        with _track_active():
            markdown_status = ""
            try:
                pool = await get_pool()
                storage_metadata = await _load_document_file_metadata(pool, file_id, user_id, doc_id)
                if storage_metadata is None:
                    logger.error("document message missing active user_files metadata for %s", doc_id)
                    await _update_document_processing_status(pool, "failed", doc_id, user_id, file_id)
                    await _complete_document_import_log(pool, doc_id, user_id, file_id, False)
                    await msg.ack()
                    return
                pdf_page_cache = _PDFPageCache()
                markdown_status = "skipped"
                extracted_text = data.get("extracted_text", "") or ""
                existing_markdown = ""
                try:
                    pool = await get_pool()
                    async with pool.acquire() as conn:
                        doc_row = await conn.fetchrow(
                            "SELECT extracted_text, extracted_markdown FROM gear_documents WHERE id = $1 AND user_id = $2 AND file_id = $3",
                            doc_id,
                            user_id,
                            file_id,
                        )
                    if doc_row:
                        doc_row = dict(doc_row)
                        existing_markdown = doc_row.get("extracted_markdown") or ""
                        if not extracted_text:
                            extracted_text = doc_row.get("extracted_text") or ""
                except Exception as e:
                    logger.warning("failed to load extracted document content from DB for %s: %s", doc_id, e)

                if existing_markdown:
                    markdown = existing_markdown
                    markdown_status = "completed"
                    logger.info("reusing extracted_markdown for document %s", doc_id)
                else:
                    markdown = await asyncio.wait_for(
                        convert_document_to_markdown(
                            extracted_text=extracted_text,
                            storage_backend=storage_metadata["storage_backend"],
                            storage_path=storage_metadata["storage_path"],
                            file_type=storage_metadata["file_type"],
                            content_type=storage_metadata["content_type"],
                            size_bytes=storage_metadata.get("size_bytes"),
                            pdf_page_cache=pdf_page_cache,
                        ),
                        markdown_timeout_seconds,
                    )
                if markdown and not existing_markdown:
                    async with pool.acquire() as conn:
                        await conn.execute(
                            "UPDATE gear_documents SET extracted_markdown = $1 WHERE id = $2 AND user_id = $3 AND file_id = $4",
                            markdown,
                            doc_id,
                            user_id,
                            file_id,
                        )
                    logger.info("stored extracted_markdown for document %s", doc_id)
                    markdown_status = "completed"
                elif not markdown:
                    markdown_status = "failed"

                extraction_text = markdown or extracted_text
                success = await asyncio.wait_for(
                    process_document(
                        pool=pool,
                        doc_id=doc_id,
                        gear_id=data.get("gear_id"),
                        component_id=data.get("component_id"),
                        user_id=user_id,
                        is_text_pdf=bool(markdown) or data.get("is_text_pdf", False),
                        extracted_text=extraction_text,
                        file_id=file_id,
                        storage_backend=storage_metadata["storage_backend"],
                        storage_path=storage_metadata["storage_path"],
                        file_type=storage_metadata["file_type"],
                        content_type=storage_metadata["content_type"],
                        size_bytes=storage_metadata.get("size_bytes"),
                        pdf_page_cache=pdf_page_cache,
                    ),
                    process_timeout_seconds,
                )
                logger.info("document processed: %s (success=%s)", doc_id, success)

                await _update_document_processing_status(
                    pool,
                    "processed" if success else "failed",
                    doc_id,
                    user_id,
                    file_id,
                )

                await _complete_document_import_log(pool, doc_id, user_id, file_id, success, markdown_status)

                try:
                    await nc.publish(
                        "skadia.document.processed",
                        json.dumps(
                            {
                                "doc_id": doc_id,
                                "user_id": user_id,
                                "gear_id": data.get("gear_id"),
                                "file_id": file_id,
                                "success": success,
                                "markdown_status": markdown_status,
                            }
                        ).encode(),
                    )
                except Exception as e:
                    logger.warning("failed to publish processed event for document %s: %s", doc_id, e)

                await msg.ack()
                _metrics["processed_total"] += 1
            except Exception as e:
                logger.error("document processing failed for %s: %s", doc_id, e)
                _metrics["errors_total"] += 1

                give_up = _should_give_up(msg)
                if not give_up:
                    if isinstance(e, RetryableDocumentError):
                        logger.info("document processing will be retried for %s", doc_id)
                    await msg.nak(delay=30)
                    return

                try:
                    pool = await get_pool()
                    await _update_document_processing_status(pool, "failed", doc_id, user_id, file_id)
                    await _complete_document_import_log(pool, doc_id, user_id, file_id, False, markdown_status)
                except Exception as status_err:
                    logger.warning("failed to mark document %s as failed: %s", doc_id, status_err)

                logger.error(
                    "Max retries (%d) reached for document %s, giving up",
                    MAX_RETRIES,
                    doc_id,
                )
                await msg.ack()
