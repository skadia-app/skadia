"""SigLIP2 CLIP model for semantic photo search.

Image inference runs in a separate process, text inference on a dedicated thread.

Supported formats:
- Images: JPEG, PNG, WebP, HEIC/HEIF (via pillow-heif), JXL (via pillow-jxl-plugin)
- Videos: MP4, MOV, AVI, MKV, WebM (frames extracted at intervals via ffmpeg, mean-pooled)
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
from typing import Any

import numpy as np
from PIL import Image

from models.image_process import image_model, normalized
from models.model_files import TEXT, TOKENIZER, text_files
from models.onnx_model import DIM, SIDE, session

# Register HEIC/HEIF support (pillow-heif)
try:
    import pillow_heif

    pillow_heif.register_heif_opener()
except ImportError:
    pass

# Register JXL support (pillow-jxl-plugin)
try:
    importlib.import_module("pillow_jxl")  # side-effect: registers JXL opener
    _jxl_available = True
except ImportError:
    _jxl_available = False

_VIDEO_EXTENSIONS = {".mp4", ".mov", ".avi", ".mkv", ".webm", ".m4v"}
_VIDEO_MIMETYPES = {"video/mp4", "video/quicktime", "video/x-msvideo", "video/x-matroska", "video/webm"}

logger = logging.getLogger(__name__)

_VIDEO_COMMAND_TIMEOUT_SECONDS = 15
_text_executor = ThreadPoolExecutor(max_workers=1, thread_name_prefix="siglip2-text")


class TextModel:
    """The text model in this process, loaded with the first search."""

    def __init__(self) -> None:
        self.session: Any = None
        self.tokenizer: Any = None
        self.failed = False
        self.loading = False

    def embed(self, query: str) -> list[float]:
        try:
            if self.session is None:
                self.loading = True
                from tokenizers import Tokenizer

                self.tokenizer = Tokenizer.from_file(str(text_files.directory / TOKENIZER)).compile()
                self.session = session(text_files.directory / TEXT)
            (vector,) = self.session.run(["text_embeds"], {"input_ids": _input_ids(self.tokenizer, query)})
            if vector.shape != (1, DIM):
                raise ValueError("Invalid text embedding shape")
            result = normalized(vector[0])
        except Exception:
            self.failed = True
            raise
        finally:
            self.loading = False
        self.failed = False
        return result.tolist()


text_model = TextModel()


def text_status() -> dict[str, str]:
    if text_files.reason or text_model.failed:
        return {"state": "failed", "reason": text_files.reason or "runtime"}
    if text_files.loading or text_model.loading:
        return {"state": "loading"}
    return {"state": "ready" if text_files.ready.is_set() else "unused"}


def _pixels(image: Image.Image) -> bytes:
    image = image.convert("RGB")
    if max(image.size) > 4096:
        image.thumbnail((4096, 4096), Image.Resampling.LANCZOS)
    return image.resize((SIDE, SIDE), Image.Resampling.BILINEAR).tobytes()


def _decode(data: bytes) -> bytes:
    with Image.open(io.BytesIO(data)) as image:
        return _pixels(image)


async def embed_image(image_bytes: bytes) -> list[float]:
    return await image_model.embed([await asyncio.to_thread(_decode, image_bytes)])


async def embed_text(query: str) -> list[float]:
    if not await text_files.available():
        raise RuntimeError("Text files not ready")
    # Serialize even when a caller disconnects during native code.
    return await asyncio.get_running_loop().run_in_executor(_text_executor, text_model.embed, query)


def _input_ids(tokenizer: Any, query: str) -> np.ndarray:
    # Preserve the spelling used for training, including composed umlauts.
    text = unicodedata.normalize("NFC", query).lower()
    ids = tokenizer.encode(text).ids
    if len(ids) > 64:
        ids = ids[:63] + [1]
    return np.array([ids + [0] * (64 - len(ids))], dtype=np.int64)


def is_video(s3_key: str, content_type: str = "") -> bool:
    """Return True if the file is a video based on extension or MIME type."""
    ext = os.path.splitext((s3_key or "").lower())[1]
    return ext in _VIDEO_EXTENSIONS or (content_type or "").lower() in _VIDEO_MIMETYPES


async def embed_video_bytes(video_bytes: bytes, num_frames: int = 1) -> list[float]:
    """Extract N evenly-distributed frames from a video via ffmpeg, embed via SigLIP2.

    Strategy:
    - Probe video duration with ffprobe
    - Distribute N frames evenly: offsets = [i / (N+1) * duration for i in 1..N]
      (N=1 → midpoint; N=2 → 33%/66%; N=3 → 25%/50%/75%; etc.)
    - Embed each frame with SigLIP2, mean-pool and L2-normalize

    Raises ValueError if no frames can be extracted (corrupt/unsupported video).
    """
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
    return await image_model.embed(frames)


def _run_video_command(args: list[str]) -> subprocess.CompletedProcess[bytes]:
    try:
        # subprocess.run kills and waits for its child on TimeoutExpired.
        return subprocess.run(
            args, capture_output=True, stdin=subprocess.DEVNULL, timeout=_VIDEO_COMMAND_TIMEOUT_SECONDS
        )
    except subprocess.TimeoutExpired as exc:
        raise TimeoutError(f"{args[0]} timed out") from exc


def _extract_video_frames(video_bytes: bytes, num_frames: int, stop: threading.Event) -> list[bytes]:
    import json as _json

    num_frames = max(1, min(10, num_frames))
    frames: list[bytes] = []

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

            with Image.open(frame_path) as img:
                frames.append(_pixels(img))

    return frames
