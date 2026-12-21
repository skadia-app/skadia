"""Synthetic document deliveries through both real extraction phases and SQL writes."""

from __future__ import annotations

import base64
import json
from collections.abc import AsyncIterator
from pathlib import Path
from types import SimpleNamespace

import asyncpg
import pytest
import pytest_asyncio

import nats_consumer
from enrichment import document_vlm
from tests.conftest import seed_user

PDF = b"%PDF-1.7 synthetic first document"
CHANGED_PDF = b"%PDF-1.7 synthetic other document"
MARKDOWN = "# Synthetic invoice\n\nNo recognizable line items."


class Message:
    def __init__(self, payload: dict) -> None:
        self.data = json.dumps(payload).encode()
        self.metadata = SimpleNamespace(num_delivered=1)
        self.acked = 0
        self.nacked = 0

    async def ack(self) -> None:
        self.acked += 1

    async def nak(self, delay: int = 0) -> None:
        self.nacked += 1


@pytest_asyncio.fixture
async def delivery(
    concurrent_pool: asyncpg.Pool, tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> AsyncIterator[SimpleNamespace]:
    pool = concurrent_pool
    async with pool.acquire() as conn:
        user_id = await seed_user(conn)
    try:
        gear_id = await pool.fetchval(
            "INSERT INTO gear (user_id, name, type, scope) VALUES ($1, 'Synthetic gear', 'bike', 'bike') RETURNING id",
            user_id,
        )
        file_id = await pool.fetchval(
            """INSERT INTO user_files
               (user_id, file_type, storage_backend, storage_path, content_type, file_name, size_bytes)
               VALUES ($1, 'document', 'local', $2, 'application/pdf', 'synthetic-document.pdf', $3) RETURNING id""",
            user_id,
            f"{user_id}/synthetic-document.pdf",
            len(PDF),
        )
        doc_id = await pool.fetchval(
            """INSERT INTO gear_documents
               (user_id, gear_id, doc_type, original_filename, content_type, file_size_bytes, file_id)
               VALUES ($1, $2, 'invoice', 'synthetic-document.pdf', 'application/pdf', $3, $4) RETURNING id""",
            user_id,
            gear_id,
            len(PDF),
            file_id,
        )
        source = tmp_path / user_id / "synthetic-document.pdf"
        source.parent.mkdir()
        source.write_bytes(PDF)
        state = SimpleNamespace(
            source=source,
            pool=pool,
            doc_id=doc_id,
            reads=[],
            renders=[],
            calls=[],
            events=[],
            after_page=None,
            empty_first_render=False,
            text_result="{}",
        )
        real_read = document_vlm.download_user_file

        async def read(backend: str, path: str, file_type: str, *, size_bytes: int | None = None) -> bytes | None:
            state.reads.append((backend, path, file_type, size_bytes))
            return await real_read(backend, path, file_type, size_bytes=size_bytes)

        def render(data: bytes) -> list[bytes]:
            state.renders.append(data)
            if state.empty_first_render and len(state.renders) == 1:
                return []
            return [b"jpeg-changed" if data == CHANGED_PDF else b"jpeg-first"]

        async def broker(role: str, task: str, messages: list, timeout: float = 120.0) -> str:
            image = None
            content = messages[-1]["content"]
            if isinstance(content, list):
                url = content[-1]["image_url"]["url"]
                assert url.startswith("data:image/jpeg;base64,")
                image = base64.b64decode(url.split(",", 1)[1])
            state.calls.append((role, task, image, timeout))
            if task == "document_page":
                if state.after_page:
                    state.after_page()
                return MARKDOWN
            if task == "markdown_extract":
                return MARKDOWN
            if task == "document_extract":
                return state.text_result
            assert task == "document_vision"
            return json.dumps({"vendor": image.decode()})

        async def get_pool() -> asyncpg.Pool:
            return pool

        async def storage_ready() -> dict:
            return {"local": {"status": "ready", "base_path": str(tmp_path)}, "s3": {"status": "disabled"}}

        async def publish(subject: str, payload: bytes) -> None:
            assert subject == "skadia.document.processed"
            state.events.append(json.loads(payload))

        async def run(**fields: object) -> Message:
            message = Message({"doc_id": str(doc_id), "user_id": user_id, "file_id": str(file_id), **fields})
            await nats_consumer._process_document_message(message, SimpleNamespace(publish=publish))
            return message

        state.run = run
        state.expected_read = ("local", f"{user_id}/synthetic-document.pdf", "document", len(PDF))
        monkeypatch.setenv("SKADIA_DEPLOYMENT_PROFILE", "full")
        monkeypatch.setenv("ML_SHADOWFS_BASE_PATH", str(tmp_path))
        monkeypatch.setattr(nats_consumer, "get_pool", get_pool)
        monkeypatch.setattr(nats_consumer, "get_storage_readiness_async", storage_ready)
        monkeypatch.setattr(document_vlm, "download_user_file", read)
        monkeypatch.setattr(document_vlm, "_render_pdf_pages_sync", render)
        monkeypatch.setattr(document_vlm, "_chat_via_broker", broker)
        yield state
    finally:
        await pool.execute("DELETE FROM users WHERE id = $1", user_id)


async def extracted_vendor(delivery: SimpleNamespace) -> str | None:
    return await delivery.pool.fetchval(
        "SELECT extracted_data->>'vendor' FROM gear_documents WHERE id = $1", delivery.doc_id
    )


@pytest.mark.asyncio
async def test_same_pdf_reuses_render_but_not_storage_read_or_broker_phases(delivery: SimpleNamespace) -> None:
    message = await delivery.run()

    assert (message.acked, message.nacked) == (1, 0)
    assert delivery.reads == [delivery.expected_read, delivery.expected_read]
    assert delivery.renders == [PDF]
    assert delivery.calls == [
        (
            document_vlm.ML_VISION_ROLE,
            "document_page",
            b"jpeg-first",
            document_vlm.DOCUMENT_PAGE_MARKDOWN_TIMEOUT_SECONDS,
        ),
        (document_vlm.ML_DOCUMENT_ROLE, "document_extract", None, 120.0),
        (document_vlm.ML_VISION_ROLE, "document_vision", b"jpeg-first", document_vlm.DOCUMENT_VISION_TIMEOUT_SECONDS),
    ]
    assert await extracted_vendor(delivery) == "jpeg-first"
    assert delivery.events[-1]["success"] is True


@pytest.mark.asyncio
async def test_changed_pdf_is_rendered_again_at_same_path(delivery: SimpleNamespace) -> None:
    delivery.after_page = lambda: delivery.source.write_bytes(CHANGED_PDF)

    message = await delivery.run()

    assert (message.acked, message.nacked) == (1, 0)
    assert delivery.reads == [delivery.expected_read, delivery.expected_read]
    assert delivery.renders == [PDF, CHANGED_PDF]
    assert await extracted_vendor(delivery) == "jpeg-changed"


@pytest.mark.parametrize("missing", [False, True])
@pytest.mark.asyncio
async def test_unavailable_second_read_never_uses_old_pages(delivery: SimpleNamespace, missing: bool) -> None:
    delivery.after_page = delivery.source.unlink if missing else lambda: delivery.source.write_bytes(b"")

    message = await delivery.run()

    assert delivery.reads == [delivery.expected_read, delivery.expected_read]
    assert delivery.renders == [PDF]
    assert [call[1] for call in delivery.calls] == ["document_page", "document_extract"]
    assert await extracted_vendor(delivery) is None
    assert (message.acked, message.nacked) == ((0, 1) if missing else (1, 0))
    if not missing:
        assert delivery.events[-1]["success"] is False


@pytest.mark.asyncio
async def test_empty_first_render_is_retried_by_structured_phase(delivery: SimpleNamespace) -> None:
    delivery.empty_first_render = True

    message = await delivery.run()

    assert (message.acked, message.nacked) == (1, 0)
    assert delivery.reads == [delivery.expected_read, delivery.expected_read]
    assert delivery.renders == [PDF, PDF]
    assert [call[1] for call in delivery.calls] == ["document_vision"]
    assert await extracted_vendor(delivery) == "jpeg-first"


@pytest.mark.parametrize("existing_markdown", [False, True])
@pytest.mark.asyncio
async def test_successful_text_path_needs_no_binary_io(delivery: SimpleNamespace, existing_markdown: bool) -> None:
    delivery.text_result = '{"vendor":"text vendor"}'
    if existing_markdown:
        await delivery.pool.execute(
            "UPDATE gear_documents SET extracted_markdown = $1 WHERE id = $2", MARKDOWN, delivery.doc_id
        )

    message = await delivery.run(extracted_text="Synthetic receipt text. " * 20, is_text_pdf=True)

    assert (message.acked, message.nacked) == (1, 0)
    assert delivery.reads == []
    assert delivery.renders == []
    assert [call[1] for call in delivery.calls] == (
        ["document_extract"] if existing_markdown else ["markdown_extract", "document_extract"]
    )
    assert await extracted_vendor(delivery) == "text vendor"


@pytest.mark.asyncio
async def test_next_delivery_renders_again(delivery: SimpleNamespace) -> None:
    first = await delivery.run()
    second = await delivery.run()

    assert first.acked == second.acked == 1
    assert first.nacked == second.nacked == 0
    # Persisted Markdown bypasses phase one's binary I/O on the second delivery.
    assert delivery.reads == [delivery.expected_read] * 3
    assert delivery.renders == [PDF, PDF]
    assert await extracted_vendor(delivery) == "jpeg-first"
