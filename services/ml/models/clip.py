"""SigLIP2 CLIP model for semantic photo search.

Lazy-loaded to avoid startup overhead (~1.6 GB, CPU-only).

Supported formats:
- Images: JPEG, PNG, WebP, HEIC/HEIF (via pillow-heif), JXL (via pillow-jxl-plugin)
- Videos: MP4, MOV, AVI, MKV, WebM (frames extracted every 10s via ffmpeg, mean-pooled)
"""

import asyncio
import importlib
import io
import logging
import os
import subprocess
import tempfile
import threading
import unicodedata
from concurrent.futures import ThreadPoolExecutor

import numpy as np
import torch
import torch.nn.functional as F
from PIL import Image

# Register HEIC/HEIF support (pillow-heif)
try:
    import pillow_heif

    pillow_heif.register_heif_opener()
    _heic_available = True
except ImportError:
    _heic_available = False

# Register JXL support (pillow-jxl-plugin)
try:
    importlib.import_module("pillow_jxl")  # side-effect: registers JXL opener
    _jxl_available = True
except ImportError:
    _jxl_available = False

_VIDEO_EXTENSIONS = {".mp4", ".mov", ".avi", ".mkv", ".webm", ".m4v"}
_VIDEO_MIMETYPES = {"video/mp4", "video/quicktime", "video/x-msvideo", "video/x-matroska", "video/webm"}

logger = logging.getLogger(__name__)

CLIP_MODEL_NAME = "google/siglip2-so400m-patch14-384"
CLIP_EMBEDDING_DIM = 1152
_VIDEO_COMMAND_TIMEOUT_SECONDS = 15

_model = None
_processor = None
_clip_lock = asyncio.Lock()
# Model loading and forward passes are blocking and run on one dedicated
# thread: a forward pass already uses all CPU cores, and parallel passes would
# multiply peak memory. With a single worker they stay one at a time even when
# a waiting request is cancelled. ffmpeg frame extraction runs in the default
# thread pool so it does not hold up other embeddings.
_model_executor = ThreadPoolExecutor(max_workers=1, thread_name_prefix="siglip2")


async def _run_on_model_thread(fn, *args):
    return await asyncio.get_running_loop().run_in_executor(_model_executor, fn, *args)


def _load_clip_sync() -> None:
    global _model, _processor
    # Checked again on the model thread: a load queued by a cancelled request
    # may already have finished.
    if _model is not None:
        return
    from transformers import AutoModel, AutoProcessor

    processor = AutoProcessor.from_pretrained(CLIP_MODEL_NAME)
    model = AutoModel.from_pretrained(CLIP_MODEL_NAME)
    model.eval()
    _processor = processor
    _model = model


async def get_clip():
    """Lazy-load SigLIP2 (~1.6 GB, CPU-only).

    Returns (model, processor) tuple. Thread-safe via asyncio.Lock.
    """
    async with _clip_lock:
        if _model is None:
            logger.info("Loading SigLIP2 model: %s", CLIP_MODEL_NAME)
            await _run_on_model_thread(_load_clip_sync)
            logger.info("SigLIP2 loaded (dim=%d)", CLIP_EMBEDDING_DIM)
    return _model, _processor


def _extract_features(output) -> torch.Tensor:
    """Extract the pooled embedding tensor from SigLIP2 feature calls.

    transformers v4 returned a ``torch.Tensor`` directly from
    ``get_image_features`` / ``get_text_features``; transformers v5 returns a
    ``BaseModelOutputWithPooling`` whose pooled embedding lives on
    ``pooler_output`` (or index 1 when returned as a tuple).
    """
    if isinstance(output, torch.Tensor):
        return output
    pooler = getattr(output, "pooler_output", None)
    if isinstance(pooler, torch.Tensor):
        return pooler
    if isinstance(output, tuple) and len(output) > 1 and isinstance(output[1], torch.Tensor):
        return output[1]
    raise TypeError(f"Unsupported SigLIP2 feature output type: {type(output).__name__}")


async def embed_image(image_bytes: bytes) -> list[float]:
    """Compute 1152-dim L2-normalized embedding for an image.

    Scales down images >4096px before processing (SigLIP2 resizes
    internally to 384px, but very large images waste RAM on load).
    """
    model, processor = await get_clip()
    return await _run_on_model_thread(_embed_image_sync, model, processor, image_bytes)


def _embed_image_sync(model, processor, image_bytes: bytes) -> list[float]:
    image = Image.open(io.BytesIO(image_bytes)).convert("RGB")

    MAX_DIM = 4096
    if max(image.size) > MAX_DIM:
        image.thumbnail((MAX_DIM, MAX_DIM), Image.LANCZOS)

    inputs = processor(images=image, return_tensors="pt")

    with torch.no_grad():
        outputs = _extract_features(model.get_image_features(**inputs))

    vec = F.normalize(outputs, p=2, dim=-1)
    return vec[0].cpu().tolist()


async def embed_text(query: str) -> list[float]:
    """Compute 1152-dim L2-normalized embedding for a text query.

    Supports German and English (SigLIP2 multilingual).
    SigLIP2 was trained with padding="max_length" (64 tokens).
    """
    model, processor = await get_clip()
    return await _run_on_model_thread(_embed_text_sync, model, processor, query)


def _embed_text_sync(model, processor, query: str) -> list[float]:
    # SigLIP2 was trained on lowercase text and its tokenizer keeps the case.
    # Capitalized nouns and umlauts sent as a letter plus a combining mark
    # would give a different vector and mostly unrelated photos.
    text = unicodedata.normalize("NFC", query).lower()
    # padding="max_length" matches SigLIP2 training-time normalization.
    inputs = processor(
        text=[text],
        return_tensors="pt",
        padding="max_length",
        truncation=True,
    )

    with torch.no_grad():
        outputs = _extract_features(model.get_text_features(**inputs))

    vec = F.normalize(outputs, p=2, dim=-1)
    return vec[0].cpu().tolist()


def is_video(s3_key: str, content_type: str = "") -> bool:
    """Return True if the file is a video based on extension or MIME type."""
    ext = os.path.splitext(s3_key.lower())[1]
    return ext in _VIDEO_EXTENSIONS or content_type.lower() in _VIDEO_MIMETYPES


async def embed_video_bytes(video_bytes: bytes, num_frames: int = 1) -> list[float]:
    """Extract N evenly-distributed frames from a video via ffmpeg, embed via SigLIP2.

    Strategy:
    - Probe video duration with ffprobe
    - Distribute N frames evenly: offsets = [i / (N+1) * duration for i in 1..N]
      (N=1 → midpoint; N=2 → 33%/66%; N=3 → 25%/50%/75%; etc.)
    - Embed each frame with SigLIP2, mean-pool and L2-normalize

    Raises ValueError if no frames can be extracted (corrupt/unsupported video).
    """
    model, processor = await get_clip()
    stop = threading.Event()
    extraction = asyncio.create_task(asyncio.to_thread(_extract_video_frames, video_bytes, num_frames, stop))
    try:
        frames = await asyncio.shield(extraction)
    except asyncio.CancelledError:
        # Keep ownership of the current native command until run() reaps it.
        # The worker checks stop before the next command; no model pass is
        # started for a cancelled extraction. A second cancel can arrive
        # during shutdown, but must not detach the cleanup.
        stop.set()
        while not extraction.done():
            try:
                await asyncio.shield(extraction)
            except asyncio.CancelledError:
                continue
            except Exception:
                break  # The cancelled request must still report cancellation.
        if not extraction.cancelled():
            extraction.exception()  # consume any failure that raced cancellation
        raise
    if not frames:
        raise ValueError("ffmpeg produced no usable frames")
    return await _run_on_model_thread(_embed_frames_sync, model, processor, frames)


def _run_video_command(args: list[str]) -> subprocess.CompletedProcess[bytes]:
    try:
        # subprocess.run kills and waits for its child on TimeoutExpired.
        return subprocess.run(
            args, capture_output=True, stdin=subprocess.DEVNULL, timeout=_VIDEO_COMMAND_TIMEOUT_SECONDS
        )
    except subprocess.TimeoutExpired as exc:
        raise TimeoutError(f"{args[0]} timed out") from exc


def _extract_video_frames(video_bytes: bytes, num_frames: int, stop: threading.Event) -> list[Image.Image]:
    import json as _json

    num_frames = max(1, min(10, num_frames))
    frames: list[Image.Image] = []

    with tempfile.TemporaryDirectory() as tmpdir:
        video_path = os.path.join(tmpdir, "video.bin")
        with open(video_path, "wb") as f:
            f.write(video_bytes)

        # Probe duration.
        if stop.is_set():
            return []
        duration = 0.0
        probe = _run_video_command(["ffprobe", "-v", "quiet", "-print_format", "json", "-show_format", video_path])
        if probe.returncode == 0:
            try:
                info = _json.loads(probe.stdout)
                duration = float(info.get("format", {}).get("duration", 0))
            except (ValueError, KeyError):
                # Fall back to single-frame extraction at 0s if ffprobe JSON is malformed.
                pass

        # Compute offsets based on frame count:
        # N < 4: evenly spaced excluding endpoints → i/(N+1) * duration, i=1..N
        # N >= 4: evenly spaced including endpoints → i/(N-1) * duration, i=0..N-1
        if duration > 2:
            if num_frames >= 4:
                offsets = [i / (num_frames - 1) * duration for i in range(num_frames)]
            else:
                offsets = [i / (num_frames + 1) * duration for i in range(1, num_frames + 1)]
        else:
            offsets = [0.0]  # very short video: use start

        for idx, offset in enumerate(offsets):
            if stop.is_set():
                break
            frame_path = os.path.join(tmpdir, f"frame_{idx}.jpg")
            result = _run_video_command(
                [
                    "ffmpeg",
                    "-ss",
                    str(offset),
                    "-i",
                    video_path,
                    "-vframes",
                    "1",
                    "-q:v",
                    "3",
                    frame_path,
                    "-hide_banner",
                    "-loglevel",
                    "error",
                ]
            )
            if stop.is_set():
                break
            if result.returncode != 0 or not os.path.exists(frame_path):
                logger.warning("embed_video: ffmpeg failed at offset %.1fs, skipping", offset)
                continue

            # convert() returns an in-memory copy that outlives the temp dir.
            with Image.open(frame_path) as img:
                frame = img.convert("RGB")
            if max(frame.size) > 4096:
                frame.thumbnail((4096, 4096), Image.LANCZOS)
            frames.append(frame)

    return frames


def _embed_frames_sync(model, processor, frames: list[Image.Image]) -> list[float]:
    embeddings = []
    for frame in frames:
        inputs = processor(images=frame, return_tensors="pt")
        with torch.no_grad():
            output = _extract_features(model.get_image_features(**inputs))
        vec = F.normalize(output, p=2, dim=-1)
        embeddings.append(vec[0].cpu().numpy())

    logger.info("embed_video: %d frame(s) extracted, embedding complete", len(embeddings))

    if len(embeddings) == 1:
        result_vec = torch.from_numpy(embeddings[0]).unsqueeze(0).float()
    else:
        mean_vec = np.mean(embeddings, axis=0)
        result_vec = torch.from_numpy(mean_vec).unsqueeze(0).float()

    normalized = F.normalize(result_vec, p=2, dim=-1)
    return normalized[0].tolist()


def available_models() -> dict:
    """Return load status of the CLIP model (no eager loading)."""
    return {
        "siglip2": {
            "loaded": _model is not None,
            "size_mb": 1600,
            "purpose": "photo_search",
            "dim": CLIP_EMBEDDING_DIM,
            "formats": {
                "heic": _heic_available,
                "jxl": _jxl_available,
                "video": True,  # via ffmpeg subprocess
            },
        }
    }
