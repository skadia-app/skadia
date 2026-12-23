"""LLM-Pipeline fuer Gear-Dokumente (Rechnungen, Handbuecher).

Ablauf:
1. Kanonischen Dokumentinhalt erzeugen: guter Text -> Markdown, PDF/Bild -> seitenweise Vision-Markdown.
2. Gear-Extraktion nutzt diesen begrenzten Inhalt oder faellt auf alte Bild/Text-Wege zurueck.
"""

import asyncio
import base64
import hashlib
import json
import logging
import os
import re
import subprocess
import tempfile
from pathlib import Path

from config import (
    ML_DOCUMENT_ROLE,
    ML_MARKDOWN_ROLE,
    ML_VISION_ROLE,
    LLMRoleNotConfigured,
    call_llm_broker,
)
from enrichment import user_files as user_file_storage
from enrichment.user_files import RetryableStorageReadError

logger = logging.getLogger(__name__)

MAX_VISION_IMAGE_BYTES = int(os.getenv("ML_DOCUMENT_VISION_MAX_IMAGE_BYTES", "700000"))
MAX_DOCUMENT_DOWNLOAD_BYTES = int(os.getenv("ML_DOCUMENT_MAX_DOWNLOAD_BYTES", str(30 << 20)))
MAX_SCANNED_PDF_PAGES = int(os.getenv("ML_DOCUMENT_SCANNED_PDF_MAX_PAGES", "3"))
SCANNED_PDF_RENDER_DPI = int(os.getenv("ML_DOCUMENT_SCANNED_PDF_RENDER_DPI", "120"))
SCANNED_PDF_RENDER_TIMEOUT_SECONDS = float(os.getenv("ML_DOCUMENT_SCANNED_PDF_RENDER_TIMEOUT_SECONDS", "30"))
DOCUMENT_PAGE_MARKDOWN_TIMEOUT_SECONDS = float(os.getenv("ML_DOCUMENT_PAGE_MARKDOWN_TIMEOUT_SECONDS", "360"))
DOCUMENT_VISION_TIMEOUT_SECONDS = float(os.getenv("ML_DOCUMENT_VISION_TIMEOUT_SECONDS", "360"))


class RetryableDocumentError(RuntimeError):
    """Raised for transient document-processing failures that should be redelivered."""


EXTRACTION_PROMPT = """Du bist ein Assistent zum Extrahieren von Produktinformationen aus Rechnungen.
Extrahiere alle Produkte aus dem Text und gib das Ergebnis als JSON zurueck.

Format:
{
  "products": [
    {
      "name": "Produktname",
      "type": "fork|frame|component|clothing|other",
      "brand": "Marke falls bekannt",
      "model": "Modellname falls bekannt",
      "price": 123.45,
      "currency": "Waehrung der Rechnung als ISO-4217-Code",
      "quantity": 1
    }
  ],
  "invoice_date": "YYYY-MM-DD oder null",
  "vendor": "Haendlername oder null",
  "total": 123.45
}

Wenn ein Feld unbekannt ist, setze es auf null. Gib NUR valides JSON zurueck, kein Markdown."""


def _gear_type_and_scope(raw_type: str | None) -> tuple[str, str]:
    value = (raw_type or "").strip().lower()
    if value in {"clothing", "apparel"}:
        return "apparel", "apparel"
    if value in {"shoe", "shoes"}:
        return "shoes", "shoes"
    if value in {"bike", "bicycle", "frame"}:
        return "bike", "bike"
    return "other", "other"


def _currency_code(raw: object) -> str | None:
    """The ISO 4217 code a document states; None lets the account's currency apply."""
    value = raw.strip().upper() if isinstance(raw, str) else ""
    return value if re.fullmatch(r"[A-Z]{3}", value) else None


def not_configured_payload(role: str) -> dict:
    return {
        "error": {
            "code": "llm_role_not_configured",
            "role": role,
            "status": "not_configured",
        }
    }


def _is_not_configured_payload(result: dict | None) -> bool:
    if not isinstance(result, dict):
        return False
    error = result.get("error")
    return isinstance(error, dict) and error.get("code") == "llm_role_not_configured"


async def _chat_via_broker(
    role: str,
    task_type: str,
    messages: list,
    timeout: float = 120.0,
) -> str:
    return await call_llm_broker(role, task_type, messages, timeout=timeout)


async def _get_user_prompt(pool, user_id: str, prompt_type: str) -> str:
    """Lädt den benutzerdefinierten Prompt oder gibt den Default zurück."""
    col = "ocr_invoice_prompt" if prompt_type == "invoice" else "ocr_gear_prompt"
    async with pool.acquire() as conn:
        result = await conn.fetchval(
            f"SELECT {col} FROM user_enrichment_settings WHERE user_id = $1",
            user_id,
        )
    return result or EXTRACTION_PROMPT


async def extract_from_text(text: str, prompt: str = EXTRACTION_PROMPT) -> dict | None:
    """Extrahiere Produktdaten aus Text-PDF via document_extract role."""
    try:
        raw = await _chat_via_broker(
            ML_DOCUMENT_ROLE,
            "document_extract",
            [
                {"role": "system", "content": prompt},
                {"role": "user", "content": f"Rechnung:\n\n{text[:8000]}"},
            ],
        )
        # JSON aus Antwort extrahieren
        start = raw.find("{")
        end = raw.rfind("}") + 1
        if start >= 0 and end > start:
            return json.loads(raw[start:end])
    except LLMRoleNotConfigured as e:
        logger.info("text extraction skipped: %s", e)
        return not_configured_payload(e.role)
    except Exception as e:
        logger.warning("text extraction failed: %s", e)
        raise RetryableDocumentError("text extraction broker call failed") from e
    return None


async def download_s3_doc(s3_bucket: str, s3_key: str) -> bytes | None:
    """Download a document from S3-compatible storage."""
    try:
        return await user_file_storage.download_s3_user_file(
            s3_bucket,
            s3_key,
            max_bytes=MAX_DOCUMENT_DOWNLOAD_BYTES,
            label="document",
        )
    except RetryableStorageReadError as e:
        raise RetryableDocumentError("S3 document download failed") from e


def _s3_bucket_for_file_type(file_type: str) -> str:
    return user_file_storage.s3_bucket_for_file_type(file_type)


async def download_user_file(
    storage_backend: str, storage_path: str, file_type: str, size_bytes: int | None = None
) -> bytes | None:
    """Load bytes for a user_files row without relying on legacy event S3 fields."""
    if size_bytes is not None and size_bytes > MAX_DOCUMENT_DOWNLOAD_BYTES:
        logger.warning("document metadata exceeds %d bytes: %s", MAX_DOCUMENT_DOWNLOAD_BYTES, storage_path)
        return None
    if storage_backend == "s3":
        return await download_s3_doc(_s3_bucket_for_file_type(file_type), storage_path)
    try:
        return await user_file_storage.download_user_file(
            storage_backend,
            storage_path,
            file_type,
            size_bytes=size_bytes,
            max_bytes=MAX_DOCUMENT_DOWNLOAD_BYTES,
            label="document",
        )
    except RetryableStorageReadError as e:
        raise RetryableDocumentError("document storage read failed") from e


def _is_pdf_bytes(data: bytes) -> bool:
    return data.lstrip().startswith(b"%PDF-")


def _is_image_payload_allowed(image_bytes: bytes, content_type: str) -> bool:
    if not image_bytes:
        return False
    if _is_pdf_bytes(image_bytes) or content_type == "application/pdf":
        logger.info("refusing raw PDF bytes for vision payload; render pages first")
        return False
    if len(image_bytes) > MAX_VISION_IMAGE_BYTES:
        logger.warning("vision image payload too large: %d bytes", len(image_bytes))
        return False
    return True


_PDF_OPERATOR_LINE_RE = re.compile(
    r"""^\s*(?:
        q|Q|f|F|B|b|S|s|n|W\*?|BT|ET|
        /[A-Za-z0-9_.-]+\s+gs|
        [-+]?\d*\.?\d+(?:\s+[-+]?\d*\.?\d+){0,7}\s+(?:cm|rg|RG|g|G|re|m|l|c|w|i|j|J)
    )\s*$""",
    re.VERBOSE,
)


def _looks_like_pdf_operator_stream(text: str) -> bool:
    lines = [line.strip() for line in text.splitlines() if line.strip()][:80]
    if len(lines) < 10:
        return False
    operator_lines = sum(1 for line in lines if _PDF_OPERATOR_LINE_RE.match(line))
    words = re.findall(r"[A-Za-zÄÖÜäöüß]{4,}", "\n".join(lines))
    return operator_lines >= 8 and operator_lines / len(lines) >= 0.55 and len(words) <= 12


def _render_pdf_pages_sync(pdf_bytes: bytes) -> list[bytes]:
    if not pdf_bytes or len(pdf_bytes) > MAX_DOCUMENT_DOWNLOAD_BYTES:
        return []
    with tempfile.TemporaryDirectory() as tmpdir:
        tmp_path = Path(tmpdir)
        pdf_path = tmp_path / "document.pdf"
        pdf_path.write_bytes(pdf_bytes)
        try:
            subprocess.run(
                [
                    "pdftoppm",
                    "-jpeg",
                    "-f",
                    "1",
                    "-l",
                    str(MAX_SCANNED_PDF_PAGES),
                    "-r",
                    str(SCANNED_PDF_RENDER_DPI),
                    str(pdf_path),
                    str(tmp_path / "page"),
                ],
                check=True,
                capture_output=True,
                timeout=SCANNED_PDF_RENDER_TIMEOUT_SECONDS,
            )
        except (FileNotFoundError, subprocess.CalledProcessError, subprocess.TimeoutExpired) as e:
            logger.warning("scanned PDF render unavailable or failed: %s", e)
            return []
        rendered: list[bytes] = []
        for page in sorted(tmp_path.glob("page-*.jpg"))[:MAX_SCANNED_PDF_PAGES]:
            data = page.read_bytes()
            if len(data) <= MAX_VISION_IMAGE_BYTES:
                rendered.append(data)
            else:
                logger.warning("rendered PDF page too large: %d bytes", len(data))
        return rendered


async def render_pdf_pages(pdf_bytes: bytes) -> list[bytes]:
    return await asyncio.to_thread(_render_pdf_pages_sync, pdf_bytes)


def _pdf_content_digest(pdf_bytes: bytes) -> bytes:
    return hashlib.sha256(pdf_bytes).digest()


class _PDFPageCache:
    """One delivery's bounded JPEG pages, reusable only after a fresh byte read."""

    def __init__(self) -> None:
        self._digest: bytes | None = None
        self._pages: list[bytes] = []

    async def render(self, pdf_bytes: bytes) -> list[bytes]:
        digest = await asyncio.to_thread(_pdf_content_digest, pdf_bytes)
        if digest == self._digest:
            return self._pages
        self._digest = None
        self._pages = []
        pages = await render_pdf_pages(pdf_bytes)
        if (
            pages
            and len(pages) <= MAX_SCANNED_PDF_PAGES
            and all(0 < len(page) <= MAX_VISION_IMAGE_BYTES for page in pages)
        ):
            self._digest = digest
            self._pages = pages
        return pages


async def extract_from_image(
    image_bytes: bytes,
    prompt: str = EXTRACTION_PROMPT,
    content_type: str = "image/jpeg",
) -> dict | None:
    """Extrahiere Produktdaten aus Bild-PDF via vision role."""
    if not _is_image_payload_allowed(image_bytes, content_type):
        return None

    b64 = base64.b64encode(image_bytes).decode()
    try:
        raw = await _chat_via_broker(
            ML_VISION_ROLE,
            "document_vision",
            [
                {
                    "role": "user",
                    "content": [
                        {
                            "type": "text",
                            "text": prompt + "\n\nExtrahiere aus diesem Rechnungsbild:",
                        },
                        {
                            "type": "image_url",
                            "image_url": {"url": f"data:{content_type};base64,{b64}"},
                        },
                    ],
                }
            ],
            timeout=DOCUMENT_VISION_TIMEOUT_SECONDS,
        )
        start = raw.find("{")
        end = raw.rfind("}") + 1
        if start >= 0 and end > start:
            return json.loads(raw[start:end])
    except LLMRoleNotConfigured as e:
        logger.info("image extraction skipped: %s", e)
        return not_configured_payload(e.role)
    except Exception as e:
        logger.warning("image extraction failed: %s", e)
        raise RetryableDocumentError("image extraction broker call failed") from e
    return None


def merge_extraction_results(results: list[dict]) -> dict | None:
    """Merge bounded per-page extraction results into one document result."""
    merged: dict = {"products": []}
    for result in results:
        if not isinstance(result, dict) or _is_not_configured_payload(result):
            continue
        products = result.get("products") or []
        if isinstance(products, list):
            merged["products"].extend(products)
        for key in ("invoice_date", "vendor", "total"):
            if merged.get(key) in (None, "") and result.get(key) not in (None, ""):
                merged[key] = result.get(key)
    if merged["products"] or any(key in merged for key in ("invoice_date", "vendor", "total")):
        return merged
    return None


def _has_extraction_content(result: dict | None) -> bool:
    if not isinstance(result, dict) or _is_not_configured_payload(result):
        return False
    products = result.get("products")
    if isinstance(products, list) and len(products) > 0:
        return True
    return any(result.get(key) not in (None, "") for key in ("invoice_date", "vendor", "total"))


async def extract_from_file_bytes(
    file_bytes: bytes,
    prompt: str,
    content_type: str,
    *,
    pdf_page_cache: _PDFPageCache | None = None,
) -> dict | None:
    """Extract structured document data from original image/PDF bytes."""
    if content_type == "application/pdf" or _is_pdf_bytes(file_bytes):
        page_results: list[dict] = []
        pages = await (pdf_page_cache.render(file_bytes) if pdf_page_cache else render_pdf_pages(file_bytes))
        for index, page_bytes in enumerate(pages, start=1):
            logger.info("extracting structured data from rendered document page %d/%d", index, len(pages))
            page_result = await extract_from_image(page_bytes, prompt=prompt, content_type="image/jpeg")
            if _is_not_configured_payload(page_result):
                return page_result
            if page_result:
                page_results.append(page_result)
        if page_results:
            return merge_extraction_results(page_results)
        return None
    return await extract_from_image(file_bytes, prompt=prompt, content_type=content_type or "image/jpeg")


async def process_document(
    pool,
    doc_id: str,
    gear_id: str | None,
    component_id: str | None,
    user_id: str,
    is_text_pdf: bool,
    extracted_text: str | None,
    file_id: str,
    storage_backend: str,
    storage_path: str,
    file_type: str,
    content_type: str,
    size_bytes: int | None = None,
    *,
    pdf_page_cache: _PDFPageCache | None = None,
) -> bool:
    """Verarbeite ein hochgeladenes Dokument und erstelle Gear-Vorschlaege.

    Returns True bei Erfolg, False bei Fehler.
    """
    logger.info("processing document %s (is_text_pdf=%s)", doc_id, is_text_pdf)

    prompt = await _get_user_prompt(pool, user_id, "invoice")
    result = None

    text_is_pdf_operator_stream = bool(extracted_text) and _looks_like_pdf_operator_stream(extracted_text or "")

    if is_text_pdf and extracted_text and not text_is_pdf_operator_stream:
        result = await extract_from_text(extracted_text, prompt)
        if not _is_not_configured_payload(result) and not _has_extraction_content(result):
            logger.info("text extraction yielded no structured content for %s; trying rendered document", doc_id)
            file_bytes = await download_user_file(storage_backend, storage_path, file_type, size_bytes=size_bytes)
            if file_bytes:
                image_result = await extract_from_file_bytes(
                    file_bytes, prompt, content_type, pdf_page_cache=pdf_page_cache
                )
                if image_result and (_has_extraction_content(image_result) or result is None):
                    result = image_result
    else:
        if text_is_pdf_operator_stream:
            logger.info("extracted text for %s looks like PDF drawing operators; rendering pages", doc_id)
        file_bytes = await download_user_file(storage_backend, storage_path, file_type, size_bytes=size_bytes)
        if file_bytes:
            result = await extract_from_file_bytes(file_bytes, prompt, content_type, pdf_page_cache=pdf_page_cache)

        # Fallback: Falls Bild-Extraktion fehlschlaegt aber extracted_text vorhanden
        if (not result or _is_not_configured_payload(result)) and extracted_text and not text_is_pdf_operator_stream:
            logger.info("image extraction failed, falling back to text extraction for %s", doc_id)
            result = await extract_from_text(extracted_text, prompt)

    if _is_not_configured_payload(result):
        logger.info("document extraction skipped for %s: %s", doc_id, result["error"])
        return False
    if not result:
        logger.info("document extraction failed for %s", doc_id)
        return False

    products = result.get("products") or []
    async with pool.acquire() as conn:
        await conn.execute(
            """
            UPDATE gear_documents
            SET extracted_data = $1::jsonb, products_found = $2
            WHERE id = $3 AND user_id = $4 AND file_id = $5
            """,
            json.dumps(result, separators=(",", ":")),
            len(products),
            doc_id,
            user_id,
            file_id,
        )

    if not products:
        logger.info("no products extracted from document %s", doc_id)
        return True

    # Gear-Vorschlaege in DB schreiben
    async with pool.acquire() as conn:
        for product in products:
            if not product.get("name"):
                continue
            type_key, scope = _gear_type_and_scope(product.get("type"))
            await conn.execute(
                """
                INSERT INTO gear (id, user_id, name, type, scope, brand, model,
                                  purchase_price, currency, review_status,
                                  source_document_id, created_at)
                SELECT gen_random_uuid(), $1, $2, $3, $4, $5, $6,
                       $7, stated.currency, 'pending_review', $9, NOW()
                FROM (SELECT coalesce($8::text, (SELECT currency FROM users WHERE id = $1)) AS currency) stated
                WHERE NOT EXISTS (
                    SELECT 1
                    FROM gear
                    WHERE user_id = $1
                      AND source_document_id = $9
                      AND name = $2
                      AND type = $3
                      AND brand IS NOT DISTINCT FROM $5
                      AND model IS NOT DISTINCT FROM $6
                      AND purchase_price IS NOT DISTINCT FROM $7
                      AND currency IS NOT DISTINCT FROM stated.currency
                )
                """,
                user_id,
                product.get("name", "Unbekanntes Produkt"),
                type_key,
                scope,
                product.get("brand"),
                product.get("model"),
                product.get("price"),
                _currency_code(product.get("currency")),
                doc_id,
            )

        logger.info(
            "created %d gear suggestions for document %s",
            len(products),
            doc_id,
        )

    return True


MARKDOWN_PROMPT = """Convert the following extracted PDF text to clean Markdown.
Preserve the structure: headings, tables, lists.
If it is an invoice, format line items as a Markdown table.
Return ONLY Markdown, no explanations."""


PAGE_MARKDOWN_PROMPT = """/no_think
Convert this document page to Markdown. Return only Markdown, no explanation, no delimiters.

RULES:
- Include all visible content on the page.
- Preserve headings, labels, line breaks, small print, headers, and footers.
- Use HTML tables for tabular content.
- Do not infer values that are not visible.
"""


def _strip_model_thinking(text: str) -> str:
    return re.sub(r"<think>.*?</think>", "", text or "", flags=re.DOTALL).strip()


async def convert_to_markdown(text: str) -> str | None:
    """Konvertiert Rohtext in strukturiertes Markdown via LLM."""
    if not text or len(text.strip()) < 50:
        return None

    try:
        result = await _chat_via_broker(
            ML_MARKDOWN_ROLE,
            "markdown_extract",
            [
                {
                    "role": "user",
                    "content": MARKDOWN_PROMPT + "\n\n" + text[:8000],
                }
            ],
        )
        result = _strip_model_thinking(result)
        if len(result) > 20:
            return result
    except LLMRoleNotConfigured as e:
        logger.info("markdown conversion skipped: %s", e)
    except Exception as e:
        logger.warning("markdown conversion failed: %s", e)
        raise RetryableDocumentError("text markdown broker call failed") from e

    return None


async def convert_image_to_markdown(
    image_bytes: bytes,
    content_type: str = "image/jpeg",
) -> str | None:
    """Convert one rendered document page or image document to Markdown."""
    if not _is_image_payload_allowed(image_bytes, content_type):
        return None

    b64 = base64.b64encode(image_bytes).decode()
    try:
        result = await _chat_via_broker(
            ML_VISION_ROLE,
            "document_page",
            [
                {
                    "role": "user",
                    "content": [
                        {"type": "text", "text": PAGE_MARKDOWN_PROMPT},
                        {
                            "type": "image_url",
                            "image_url": {"url": f"data:{content_type};base64,{b64}"},
                        },
                    ],
                }
            ],
            timeout=DOCUMENT_PAGE_MARKDOWN_TIMEOUT_SECONDS,
        )
        result = _strip_model_thinking(result)
        if len(result) > 20:
            return result
    except LLMRoleNotConfigured as e:
        logger.info("image markdown conversion skipped: %s", e)
        return None
    except Exception as e:
        logger.warning("image markdown conversion failed: %s", e)
        raise RetryableDocumentError("image markdown broker call failed") from e
    return None


async def convert_rendered_pages_to_markdown(page_images: list[bytes]) -> str | None:
    """Convert bounded rendered pages to one Markdown document."""
    parts: list[str] = []
    for page_bytes in page_images[:MAX_SCANNED_PDF_PAGES]:
        page_markdown = await convert_image_to_markdown(page_bytes, content_type="image/jpeg")
        if page_markdown:
            parts.append(page_markdown)
    if not parts:
        return None
    return "\n\n---\n\n".join(parts)


async def convert_document_to_markdown(
    extracted_text: str | None,
    storage_backend: str,
    storage_path: str,
    file_type: str,
    content_type: str,
    size_bytes: int | None = None,
    *,
    pdf_page_cache: _PDFPageCache | None = None,
) -> str | None:
    """Produce bounded canonical Markdown from text, rendered PDF pages, or images."""
    text = extracted_text or ""
    if text.strip() and not _looks_like_pdf_operator_stream(text):
        return await convert_to_markdown(text)

    if text.strip():
        logger.info("extracted text looks like PDF drawing operators; rendering document for Markdown")

    file_bytes = await download_user_file(storage_backend, storage_path, file_type, size_bytes=size_bytes)
    if not file_bytes:
        return None
    if content_type == "application/pdf" or _is_pdf_bytes(file_bytes):
        pages = await (pdf_page_cache.render(file_bytes) if pdf_page_cache else render_pdf_pages(file_bytes))
        return await convert_rendered_pages_to_markdown(pages)
    return await convert_image_to_markdown(file_bytes, content_type=content_type or "image/jpeg")
