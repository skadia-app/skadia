from __future__ import annotations

import subprocess
import sys
import threading
import types

import pytest

sys.modules.setdefault("aioboto3", types.ModuleType("aioboto3"))

from enrichment import document_vlm  # noqa: E402


@pytest.mark.asyncio
async def test_standalone_pdf_extraction_without_cache_renders_each_time(monkeypatch):
    renders: list[bytes] = []

    async def render(data: bytes) -> list[bytes]:
        renders.append(data)
        return [b"synthetic-jpeg"]

    async def broker(*args, **kwargs):
        return '{"vendor":"Synthetic vendor"}'

    monkeypatch.setattr(document_vlm, "render_pdf_pages", render)
    monkeypatch.setattr(document_vlm, "_chat_via_broker", broker)

    for _ in range(2):
        result = await document_vlm.extract_from_file_bytes(b"%PDF-1.7 synthetic", "invoice", "application/pdf")
        assert result == {"products": [], "vendor": "Synthetic vendor"}
    assert renders == [b"%PDF-1.7 synthetic", b"%PDF-1.7 synthetic"]


@pytest.mark.asyncio
async def test_pdf_page_cache_computes_content_key_off_event_loop_on_miss_and_hit(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    loop_thread = threading.get_ident()
    digest_threads: list[int] = []
    renders: list[bytes] = []
    real_digest = document_vlm._pdf_content_digest

    def digest(data: bytes) -> bytes:
        digest_threads.append(threading.get_ident())
        return real_digest(data)

    async def render(data: bytes) -> list[bytes]:
        renders.append(data)
        return [b"jpeg"]

    monkeypatch.setattr(document_vlm, "_pdf_content_digest", digest)
    monkeypatch.setattr(document_vlm, "render_pdf_pages", render)
    cache = document_vlm._PDFPageCache()
    payload = b"%PDF-1.7 " + b"x" * (1 << 20)

    assert await cache.render(payload) == [b"jpeg"]
    assert await cache.render(payload) == [b"jpeg"]
    assert renders == [payload]
    assert len(digest_threads) == 2
    assert all(thread != loop_thread for thread in digest_threads)


@pytest.mark.parametrize("first_pages", [[], [b""], [b"oversized"], [b"a", b"b", b"c"]])
@pytest.mark.asyncio
async def test_pdf_page_cache_does_not_retain_empty_or_unbounded_results(monkeypatch, first_pages):
    attempts = 0

    async def render(data: bytes) -> list[bytes]:
        nonlocal attempts
        attempts += 1
        return first_pages if attempts == 1 else [b"jpeg"]

    monkeypatch.setattr(document_vlm, "MAX_SCANNED_PDF_PAGES", 2)
    monkeypatch.setattr(document_vlm, "MAX_VISION_IMAGE_BYTES", 4)
    monkeypatch.setattr(document_vlm, "render_pdf_pages", render)
    cache = document_vlm._PDFPageCache()

    assert await cache.render(b"%PDF-1.7 synthetic") == first_pages
    assert await cache.render(b"%PDF-1.7 synthetic") == [b"jpeg"]
    assert await cache.render(b"%PDF-1.7 synthetic") == [b"jpeg"]
    assert attempts == 2


@pytest.mark.asyncio
async def test_pdf_page_cache_retries_after_render_exception(monkeypatch):
    attempts = 0

    async def render(data: bytes) -> list[bytes]:
        nonlocal attempts
        attempts += 1
        if attempts == 1:
            raise RuntimeError("synthetic renderer failure")
        return [b"jpeg"]

    monkeypatch.setattr(document_vlm, "render_pdf_pages", render)
    cache = document_vlm._PDFPageCache()

    with pytest.raises(RuntimeError, match="synthetic renderer failure"):
        await cache.render(b"%PDF-1.7 synthetic")
    assert await cache.render(b"%PDF-1.7 synthetic") == [b"jpeg"]
    assert await cache.render(b"%PDF-1.7 synthetic") == [b"jpeg"]
    assert attempts == 2


@pytest.mark.asyncio
async def test_pdf_page_cache_does_not_change_raw_image_extraction(monkeypatch):
    async def render(data: bytes) -> list[bytes]:
        raise AssertionError("raw image must not be rendered or cached")

    async def broker(role, task, messages, **kwargs):
        assert role == document_vlm.ML_VISION_ROLE
        assert task == "document_vision"
        assert messages[0]["content"][1]["image_url"]["url"] == "data:image/png;base64,cG5n"
        return '{"vendor":"Synthetic vendor"}'

    monkeypatch.setattr(document_vlm, "render_pdf_pages", render)
    monkeypatch.setattr(document_vlm, "_chat_via_broker", broker)

    result = await document_vlm.extract_from_file_bytes(
        b"png", "invoice", "image/png", pdf_page_cache=document_vlm._PDFPageCache()
    )
    assert result == {"vendor": "Synthetic vendor"}


@pytest.mark.asyncio
async def test_extract_from_text_returns_structured_not_configured(monkeypatch):
    async def fake_broker(*args, **kwargs):
        raise document_vlm.LLMRoleNotConfigured("document_extract")

    monkeypatch.setattr(document_vlm, "_chat_via_broker", fake_broker)

    result = await document_vlm.extract_from_text("Rechnungstext " * 20)

    assert result == {
        "error": {
            "code": "llm_role_not_configured",
            "role": "document_extract",
            "status": "not_configured",
        }
    }


@pytest.mark.asyncio
async def test_process_document_marks_not_configured_as_failed(monkeypatch):
    class _Conn:
        async def execute(self, *args, **kwargs):  # pragma: no cover - must not run
            raise AssertionError("process_document must not write gear rows")

    class _Acquire:
        async def __aenter__(self):
            return _Conn()

        async def __aexit__(self, exc_type, exc, tb):
            return False

    class _Pool:
        def acquire(self):
            return _Acquire()

    async def fake_prompt(*args, **kwargs):
        return document_vlm.EXTRACTION_PROMPT

    async def fake_extract(*args, **kwargs):
        return document_vlm.not_configured_payload("document_extract")

    monkeypatch.setattr(document_vlm, "_get_user_prompt", fake_prompt)
    monkeypatch.setattr(document_vlm, "extract_from_text", fake_extract)

    ok = await document_vlm.process_document(
        pool=_Pool(),
        doc_id="doc-1",
        gear_id=None,
        component_id=None,
        user_id="user-1",
        is_text_pdf=True,
        extracted_text="Rechnungstext " * 20,
        file_id="file-1",
        storage_backend="s3",
        storage_path="docs/invoice.pdf",
        file_type="document",
        content_type="application/pdf",
    )

    assert ok is False


@pytest.mark.asyncio
async def test_convert_to_markdown_returns_none_when_role_not_configured(monkeypatch):
    async def fake_broker(*args, **kwargs):
        raise document_vlm.LLMRoleNotConfigured("markdown_extract")

    monkeypatch.setattr(document_vlm, "_chat_via_broker", fake_broker)

    assert await document_vlm.convert_to_markdown("Text " * 80) is None


@pytest.mark.asyncio
async def test_convert_to_markdown_raises_retryable_on_transient_broker_error(monkeypatch):
    async def fake_broker(*args, **kwargs):
        raise RuntimeError("temporary broker outage")

    monkeypatch.setattr(document_vlm, "_chat_via_broker", fake_broker)

    with pytest.raises(document_vlm.RetryableDocumentError):
        await document_vlm.convert_to_markdown("Text " * 80)


@pytest.mark.asyncio
async def test_convert_document_to_markdown_uses_clean_extracted_text(monkeypatch):
    calls: list[tuple[str, object]] = []

    async def fake_text_markdown(text):
        calls.append(("text", text))
        return "# Receipt"

    async def fake_download(*args, **kwargs):  # pragma: no cover - must not run
        raise AssertionError("clean text must not download original file")

    monkeypatch.setattr(document_vlm, "convert_to_markdown", fake_text_markdown)
    monkeypatch.setattr(document_vlm, "download_user_file", fake_download)

    result = await document_vlm.convert_document_to_markdown(
        extracted_text="Receipt text " * 20,
        storage_backend="s3",
        storage_path="documents/synthetic-document",
        file_type="document",
        content_type="application/pdf",
    )

    assert result == "# Receipt"
    assert calls == [("text", "Receipt text " * 20)]


@pytest.mark.asyncio
async def test_convert_document_to_markdown_renders_pdf_operator_stream(monkeypatch):
    calls: list[str] = []

    async def fake_text_markdown(*args, **kwargs):  # pragma: no cover - must not run
        raise AssertionError("PDF operator streams must not use text markdown conversion")

    async def fake_download(*args, **kwargs):
        calls.append("download")
        return b"%PDF-1.7 rendered"

    async def fake_render(_pdf):
        calls.append("render")
        return [b"page-1", b"page-2"]

    async def fake_page_markdown(page_bytes, **kwargs):
        calls.append(f"page:{page_bytes.decode()}")
        return f"Markdown {page_bytes.decode()}"

    operator_text = "\n".join(
        [
            "q 0.12 0 0 0.12 0 0 cm",
            "/R7 gs",
            "1 1 1 rg",
            "1 i",
            "210 6754 4532 1 re",
            "f",
            "210 6572 4532 1 re",
            "f",
            "2 2 2 rg",
            "210 6753 4532 1 re",
            "f",
            "210 6573 4532 1 re",
            "f",
        ]
    )

    monkeypatch.setattr(document_vlm, "convert_to_markdown", fake_text_markdown)
    monkeypatch.setattr(document_vlm, "download_user_file", fake_download)
    monkeypatch.setattr(document_vlm, "render_pdf_pages", fake_render)
    monkeypatch.setattr(document_vlm, "convert_image_to_markdown", fake_page_markdown)

    result = await document_vlm.convert_document_to_markdown(
        extracted_text=operator_text,
        storage_backend="s3",
        storage_path="documents/synthetic-operator-stream",
        file_type="document",
        content_type="application/pdf",
    )

    assert result == "Markdown page-1\n\n---\n\nMarkdown page-2"
    assert calls == ["download", "render", "page:page-1", "page:page-2"]


@pytest.mark.asyncio
async def test_convert_image_to_markdown_uses_document_page_task(monkeypatch):
    calls: list[tuple[str, str, list]] = []

    async def fake_broker(role, task_type, messages, timeout=120.0):
        calls.append((role, task_type, messages))
        return "<think>hidden</think>\n# Receipt\n\nVisible line item"

    monkeypatch.setattr(document_vlm, "_chat_via_broker", fake_broker)

    result = await document_vlm.convert_image_to_markdown(b"jpeg-bytes", content_type="image/jpeg")

    assert result == "# Receipt\n\nVisible line item"
    assert calls[0][0] == document_vlm.ML_VISION_ROLE
    assert calls[0][1] == "document_page"


@pytest.mark.asyncio
async def test_extract_from_image_uses_structured_document_vision_task(monkeypatch):
    calls: list[tuple[str, str, float]] = []

    async def fake_broker(role, task_type, messages, timeout=120.0):
        calls.append((role, task_type, timeout))
        return '{"products":[],"vendor":"Shop"}'

    monkeypatch.setattr(document_vlm, "_chat_via_broker", fake_broker)

    result = await document_vlm.extract_from_image(b"jpeg-bytes", prompt="prompt", content_type="image/jpeg")

    assert result == {"products": [], "vendor": "Shop"}
    assert calls == [
        (
            document_vlm.ML_VISION_ROLE,
            "document_vision",
            document_vlm.DOCUMENT_VISION_TIMEOUT_SECONDS,
        )
    ]


@pytest.mark.asyncio
async def test_process_document_uses_file_metadata_not_legacy_s3_payload(monkeypatch):
    calls: dict[str, object] = {}

    class _Conn:
        async def execute(self, *args):
            calls.setdefault("execute", []).append(args)

    class _Acquire:
        async def __aenter__(self):
            return _Conn()

        async def __aexit__(self, exc_type, exc, tb):
            return False

    class _Pool:
        def acquire(self):
            return _Acquire()

    async def fake_prompt(*args, **kwargs):
        return document_vlm.EXTRACTION_PROMPT

    async def fake_download(storage_backend: str, storage_path: str, file_type: str, size_bytes: int | None = None):
        calls["download"] = (storage_backend, storage_path, file_type)
        return b"\xff\xd8jpeg\xff\xd9"

    async def fake_extract(*args, **kwargs):
        return {"products": []}

    monkeypatch.setattr(document_vlm, "_get_user_prompt", fake_prompt)
    monkeypatch.setattr(document_vlm, "download_user_file", fake_download)
    monkeypatch.setattr(document_vlm, "extract_from_image", fake_extract)

    ok = await document_vlm.process_document(
        pool=_Pool(),
        doc_id="doc-2",
        gear_id=None,
        component_id=None,
        user_id="user-1",
        is_text_pdf=False,
        extracted_text=None,
        file_id="file-2",
        storage_backend="s3",
        storage_path="documents/synthetic-image-document",
        file_type="document",
        content_type="image/jpeg",
    )

    assert ok is True
    assert calls["download"] == ("s3", "documents/synthetic-image-document", "document")


@pytest.mark.asyncio
async def test_process_document_persists_extracted_data_and_product_count(monkeypatch):
    executed: list[tuple] = []

    class _Conn:
        async def execute(self, *args):
            executed.append(args)

    class _Acquire:
        async def __aenter__(self):
            return _Conn()

        async def __aexit__(self, exc_type, exc, tb):
            return False

    class _Pool:
        def acquire(self):
            return _Acquire()

    async def fake_prompt(*args, **kwargs):
        return document_vlm.EXTRACTION_PROMPT

    async def fake_extract(*args, **kwargs):
        return {
            "products": [
                {"name": "Brake Pads", "type": "component", "currency": "EUR"},
                {"name": "Frame", "type": "frame", "brand": "Acme", "currency": "Fr."},
            ],
            "vendor": "Bike Shop",
        }

    monkeypatch.setattr(document_vlm, "_get_user_prompt", fake_prompt)
    monkeypatch.setattr(document_vlm, "extract_from_text", fake_extract)

    ok = await document_vlm.process_document(
        pool=_Pool(),
        doc_id="doc-3",
        gear_id=None,
        component_id=None,
        user_id="user-1",
        is_text_pdf=True,
        extracted_text="Rechnungstext " * 20,
        file_id="file-3",
        storage_backend="s3",
        storage_path="documents/synthetic-pdf-document",
        file_type="document",
        content_type="application/pdf",
    )

    assert ok is True
    update_calls = [args for args in executed if "extracted_data" in args[0] and "products_found" in args[0]]
    assert len(update_calls) == 1
    assert '"Bike Shop"' in update_calls[0][1]
    assert update_calls[0][2] == 2
    assert update_calls[0][3] == "doc-3"
    assert "user_id" in update_calls[0][0]
    assert "file_id" in update_calls[0][0]
    assert update_calls[0][4:] == ("user-1", "file-3")
    # Without a readable currency the account's one applies, never a fixed one.
    suggestions = [args for args in executed if "INSERT INTO gear " in args[0]]
    assert [args[8] for args in suggestions] == ["EUR", None]


@pytest.mark.asyncio
async def test_process_document_falls_back_to_rendered_file_when_text_result_is_empty(monkeypatch):
    executed: list[tuple] = []
    calls: list[str] = []

    class _Conn:
        async def execute(self, *args):
            executed.append(args)

    class _Acquire:
        async def __aenter__(self):
            return _Conn()

        async def __aexit__(self, exc_type, exc, tb):
            return False

    class _Pool:
        def acquire(self):
            return _Acquire()

    async def fake_prompt(*args, **kwargs):
        return document_vlm.EXTRACTION_PROMPT

    async def fake_extract_text(*args, **kwargs):
        calls.append("text")
        return {"products": [], "vendor": None, "invoice_date": None, "total": None}

    async def fake_download(*args, **kwargs):
        calls.append("download")
        return b"%PDF-1.7 rendered"

    async def fake_render(_pdf):
        calls.append("render")
        return [b"page-1"]

    async def fake_extract_image(page_bytes, **kwargs):
        calls.append(f"image:{page_bytes.decode()}")
        return {"products": [], "vendor": "Shop", "invoice_date": "2026-05-01"}

    monkeypatch.setattr(document_vlm, "_get_user_prompt", fake_prompt)
    monkeypatch.setattr(document_vlm, "extract_from_text", fake_extract_text)
    monkeypatch.setattr(document_vlm, "download_user_file", fake_download)
    monkeypatch.setattr(document_vlm, "render_pdf_pages", fake_render)
    monkeypatch.setattr(document_vlm, "extract_from_image", fake_extract_image)

    ok = await document_vlm.process_document(
        pool=_Pool(),
        doc_id="doc-empty-text",
        gear_id=None,
        component_id=None,
        user_id="user-1",
        is_text_pdf=True,
        extracted_text="# Receipt\n\nNo structured JSON result from text path",
        file_id="file-empty-text",
        storage_backend="s3",
        storage_path="documents/synthetic-document",
        file_type="document",
        content_type="application/pdf",
    )

    assert ok is True
    assert calls == ["text", "download", "render", "image:page-1"]
    update_calls = [args for args in executed if "extracted_data" in args[0] and "products_found" in args[0]]
    assert len(update_calls) == 1
    assert '"Shop"' in update_calls[0][1]
    assert '"2026-05-01"' in update_calls[0][1]
    assert update_calls[0][2] == 0


@pytest.mark.asyncio
async def test_process_document_falls_back_to_rendered_file_when_text_result_is_missing(monkeypatch):
    executed: list[tuple] = []
    calls: list[str] = []

    class _Conn:
        async def execute(self, *args):
            executed.append(args)

    class _Acquire:
        async def __aenter__(self):
            return _Conn()

        async def __aexit__(self, exc_type, exc, tb):
            return False

    class _Pool:
        def acquire(self):
            return _Acquire()

    async def fake_prompt(*args, **kwargs):
        return document_vlm.EXTRACTION_PROMPT

    async def fake_extract_text(*args, **kwargs):
        calls.append("text")
        return None

    async def fake_download(*args, **kwargs):
        calls.append("download")
        return b"%PDF-1.7 rendered"

    async def fake_render(_pdf):
        calls.append("render")
        return [b"page-1"]

    async def fake_extract_image(page_bytes, **kwargs):
        calls.append(f"image:{page_bytes.decode()}")
        return {"products": [], "vendor": "Shop"}

    monkeypatch.setattr(document_vlm, "_get_user_prompt", fake_prompt)
    monkeypatch.setattr(document_vlm, "extract_from_text", fake_extract_text)
    monkeypatch.setattr(document_vlm, "download_user_file", fake_download)
    monkeypatch.setattr(document_vlm, "render_pdf_pages", fake_render)
    monkeypatch.setattr(document_vlm, "extract_from_image", fake_extract_image)

    ok = await document_vlm.process_document(
        pool=_Pool(),
        doc_id="doc-missing-text",
        gear_id=None,
        component_id=None,
        user_id="user-1",
        is_text_pdf=True,
        extracted_text="# Receipt\n\nNo JSON returned from text path",
        file_id="file-missing-text",
        storage_backend="s3",
        storage_path="documents/synthetic-document",
        file_type="document",
        content_type="application/pdf",
    )

    assert ok is True
    assert calls == ["text", "download", "render", "image:page-1"]
    update_calls = [args for args in executed if "extracted_data" in args[0] and "products_found" in args[0]]
    assert len(update_calls) == 1
    assert '"Shop"' in update_calls[0][1]


@pytest.mark.asyncio
async def test_process_document_merges_scanned_pdf_page_results(monkeypatch):
    executed: list[tuple] = []

    class _Conn:
        async def execute(self, *args):
            executed.append(args)

    class _Acquire:
        async def __aenter__(self):
            return _Conn()

        async def __aexit__(self, exc_type, exc, tb):
            return False

    class _Pool:
        def acquire(self):
            return _Acquire()

    async def fake_prompt(*args, **kwargs):
        return document_vlm.EXTRACTION_PROMPT

    async def fake_download(*args, **kwargs):
        return b"%PDF-1.7 scanned"

    async def fake_render(_pdf):
        return [b"page-1", b"page-2"]

    async def fake_extract(page_bytes, **kwargs):
        if page_bytes == b"page-1":
            return {"products": [{"name": "Brake Pads"}], "vendor": "Shop"}
        return {"products": [{"name": "Chain"}], "invoice_date": "2026-05-01"}

    monkeypatch.setattr(document_vlm, "_get_user_prompt", fake_prompt)
    monkeypatch.setattr(document_vlm, "download_user_file", fake_download)
    monkeypatch.setattr(document_vlm, "render_pdf_pages", fake_render)
    monkeypatch.setattr(document_vlm, "extract_from_image", fake_extract)

    ok = await document_vlm.process_document(
        pool=_Pool(),
        doc_id="doc-merge",
        gear_id=None,
        component_id=None,
        user_id="user-1",
        is_text_pdf=False,
        extracted_text=None,
        file_id="file-merge",
        storage_backend="s3",
        storage_path="documents/synthetic-pdf-document",
        file_type="document",
        content_type="application/pdf",
    )

    assert ok is True
    update_calls = [args for args in executed if "extracted_data" in args[0] and "products_found" in args[0]]
    assert len(update_calls) == 1
    assert update_calls[0][2] == 2
    assert '"Brake Pads"' in update_calls[0][1]
    assert '"Chain"' in update_calls[0][1]


@pytest.mark.asyncio
async def test_process_document_renders_pdf_when_extracted_text_is_pdf_operator_stream(monkeypatch):
    executed: list[tuple] = []
    calls: list[str] = []

    class _Conn:
        async def execute(self, *args):
            executed.append(args)

    class _Acquire:
        async def __aenter__(self):
            return _Conn()

        async def __aexit__(self, exc_type, exc, tb):
            return False

    class _Pool:
        def acquire(self):
            return _Acquire()

    async def fake_prompt(*args, **kwargs):
        return document_vlm.EXTRACTION_PROMPT

    async def fake_text(*args, **kwargs):  # pragma: no cover - must not run
        raise AssertionError("PDF operator streams must not use text extraction")

    async def fake_download(*args, **kwargs):
        calls.append("download")
        return b"%PDF-1.7 rendered"

    async def fake_render(_pdf):
        calls.append("render")
        return [b"page-1"]

    async def fake_extract(page_bytes, **kwargs):
        calls.append(f"vision:{page_bytes.decode()}")
        return {"products": [{"name": "Brake Pads"}], "vendor": "Shop"}

    operator_text = "\n".join(
        [
            "q 0.12 0 0 0.12 0 0 cm",
            "/R7 gs",
            "1 1 1 rg",
            "1 i",
            "210 6754 4532 1 re",
            "f",
            "210 6572 4532 1 re",
            "f",
            "2 2 2 rg",
            "210 6753 4532 1 re",
            "f",
            "210 6573 4532 1 re",
            "f",
        ]
    )

    monkeypatch.setattr(document_vlm, "_get_user_prompt", fake_prompt)
    monkeypatch.setattr(document_vlm, "extract_from_text", fake_text)
    monkeypatch.setattr(document_vlm, "download_user_file", fake_download)
    monkeypatch.setattr(document_vlm, "render_pdf_pages", fake_render)
    monkeypatch.setattr(document_vlm, "extract_from_image", fake_extract)

    ok = await document_vlm.process_document(
        pool=_Pool(),
        doc_id="doc-operator-text",
        gear_id=None,
        component_id=None,
        user_id="user-1",
        is_text_pdf=True,
        extracted_text=operator_text,
        file_id="file-operator-text",
        storage_backend="s3",
        storage_path="documents/synthetic-operator-stream",
        file_type="document",
        content_type="application/pdf",
    )

    assert ok is True
    assert calls == ["download", "render", "vision:page-1"]
    update_calls = [args for args in executed if "extracted_data" in args[0] and "products_found" in args[0]]
    assert len(update_calls) == 1
    assert '"Brake Pads"' in update_calls[0][1]


@pytest.mark.asyncio
async def test_download_user_file_rejects_s3_size_before_download(monkeypatch):
    async def fake_s3(*args, **kwargs):  # pragma: no cover - must not run
        raise AssertionError("oversized S3 document must be rejected before download")

    monkeypatch.setattr(document_vlm, "download_s3_doc", fake_s3)

    assert (
        await document_vlm.download_user_file(
            "s3",
            "documents/synthetic-large-document",
            "document",
            size_bytes=document_vlm.MAX_DOCUMENT_DOWNLOAD_BYTES + 1,
        )
        is None
    )


@pytest.mark.asyncio
async def test_download_s3_doc_uses_aioboto3_credentials_and_size_cap(monkeypatch):
    calls: dict[str, object] = {}

    class _Body:
        def __init__(self):
            self._chunks = [
                b"x" * document_vlm.MAX_DOCUMENT_DOWNLOAD_BYTES,
                b"y",
                b"",
            ]
            self.closed = False

        async def read(self, _size):
            return self._chunks.pop(0)

        def close(self):
            self.closed = True

    body = _Body()

    class _S3:
        async def __aenter__(self):
            return self

        async def __aexit__(self, exc_type, exc, tb):
            return False

        async def get_object(self, **kwargs):
            calls["get_object"] = kwargs
            return {"ContentLength": document_vlm.MAX_DOCUMENT_DOWNLOAD_BYTES, "Body": body}

    class _Session:
        def client(self, service, **kwargs):
            calls["client"] = (service, kwargs)
            return _S3()

    monkeypatch.setenv("S3_ENDPOINT", "http://garage.test")
    monkeypatch.setenv("S3_ACCESS_KEY", "access")
    monkeypatch.setenv("S3_SECRET_KEY", "secret")
    monkeypatch.setattr(document_vlm.user_file_storage.aioboto3, "Session", _Session, raising=False)

    assert await document_vlm.download_s3_doc("bucket", "huge.pdf") is None

    service, kwargs = calls["client"]
    assert service == "s3"
    assert kwargs["endpoint_url"] == "http://garage.test"
    assert kwargs["aws_access_key_id"] == "access"
    assert kwargs["aws_secret_access_key"] == "secret"
    assert calls["get_object"] == {"Bucket": "bucket", "Key": "huge.pdf"}
    assert body.closed is True


@pytest.mark.asyncio
async def test_download_s3_doc_reads_file_secrets_region_and_path_style(monkeypatch, tmp_path):
    calls: dict[str, object] = {}

    access_file = tmp_path / "s3_access_key"
    secret_file = tmp_path / "s3_secret_key"
    access_file.write_text("file-access\n", encoding="utf-8")
    secret_file.write_text("file-secret\n", encoding="utf-8")

    class _Body:
        def __init__(self):
            self._chunks = [b"ok", b""]

        async def read(self, _size):
            return self._chunks.pop(0)

        def close(self):
            return None

    class _S3:
        async def __aenter__(self):
            return self

        async def __aexit__(self, exc_type, exc, tb):
            return False

        async def get_object(self, **kwargs):
            calls["get_object"] = kwargs
            return {"ContentLength": 2, "Body": _Body()}

    class _Session:
        def client(self, service, **kwargs):
            calls["client"] = (service, kwargs)
            return _S3()

    monkeypatch.setenv("S3_ENDPOINT", "http://garage:3900")
    monkeypatch.delenv("S3_ACCESS_KEY", raising=False)
    monkeypatch.delenv("S3_SECRET_KEY", raising=False)
    monkeypatch.setenv("S3_ACCESS_KEY_FILE", str(access_file))
    monkeypatch.setenv("S3_SECRET_KEY_FILE", str(secret_file))
    monkeypatch.setenv("S3_REGION", "us-east-1")
    monkeypatch.setenv("S3_FORCE_PATH_STYLE", "true")
    monkeypatch.setattr(document_vlm.user_file_storage.aioboto3, "Session", _Session, raising=False)

    assert await document_vlm.download_s3_doc("bucket", "doc.pdf") == b"ok"

    service, kwargs = calls["client"]
    assert service == "s3"
    assert kwargs["aws_access_key_id"] == "file-access"
    assert kwargs["aws_secret_access_key"] == "file-secret"
    assert kwargs["region_name"] == "us-east-1"
    assert kwargs["endpoint_url"] == "http://garage:3900"
    assert kwargs["config"].s3 == {"addressing_style": "path"}


def test_render_pdf_pages_timeout_returns_empty(monkeypatch):
    def fake_run(*args, **kwargs):
        raise subprocess.TimeoutExpired(cmd="pdftoppm", timeout=1)

    monkeypatch.setattr(document_vlm.subprocess, "run", fake_run)

    assert document_vlm._render_pdf_pages_sync(b"%PDF-1.7") == []


@pytest.mark.asyncio
async def test_extract_from_image_rejects_pdf_bytes_without_render(monkeypatch):
    async def fake_broker(*args, **kwargs):  # pragma: no cover - must not run
        raise AssertionError("raw PDF bytes must not be sent as an image payload")

    monkeypatch.setattr(document_vlm, "_chat_via_broker", fake_broker)

    assert await document_vlm.extract_from_image(b"%PDF-1.7...", prompt="prompt") is None
