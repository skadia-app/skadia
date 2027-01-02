"""Verified model files. Each set can be installed and used independently."""

import asyncio
import contextlib
import errno
import fcntl
import hashlib
import logging
import threading
from collections.abc import Callable
from pathlib import Path
from time import monotonic

import httpx

from config import HF_HOME

logger = logging.getLogger(__name__)
REPOSITORY = "upshift/siglip2-so400m-patch14-384-onnx"
REVISION = "5979929b48f6ca99dbba82377087ea0033a40099"
SOURCE = f"https://huggingface.co/{REPOSITORY}/resolve/{REVISION}"
MODEL_DIR = Path(HF_HOME) / "siglip2" / REVISION
VISION = "vision_model.onnx"
TEXT = "text_model_fp16.onnx"
TOKENIZER = "tokenizer.json"
IMAGE_FILES = {
    VISION: (426807, "99f70e26282f6d504349b3ef07c04cfb157818ccec70efeb765b143b7f35d21c"),
    VISION + "_data": (1714397184, "4d627dd9669e165688a838a869415f1ef663904bd11a974c543705f772681c01"),
}
TEXT_FILES = {
    TEXT: (429244, "753ecf9d75c7bf532ff6d8cd3bb42f1d5f55cc0350dfdd985a71125c5cf0dc73"),
    TEXT + "_data": (1415565792, "a187b2805de0f78ee252acf39bdd3140d4625fa7ea96eed65d2f27048c3e80ad"),
    TOKENIZER: (34363039, "cb9140fae3ac5122c972d37adf83e1248471a38147ad76f8215c8872c6fd8322"),
}
POLL_SECONDS = 5
RETRY_SECONDS = 60


def _reason(exc: Exception) -> str:
    if isinstance(exc, httpx.HTTPStatusError):
        return "source"
    if isinstance(exc, httpx.RequestError):
        return "connection"
    if isinstance(exc, OSError):
        return "space" if exc.errno in (errno.ENOSPC, errno.EDQUOT) else "storage"
    if isinstance(exc, ValueError):
        return "checksum"
    return "unknown"


class ModelFiles:
    def __init__(
        self,
        directory: Path,
        files: dict[str, tuple[int, str]],
        source: str = SOURCE,
        *,
        on_ready: Callable[[], None] | None = None,
        automatic: bool = True,
    ) -> None:
        self.directory = directory
        self.files = files
        self.source = source
        self.on_ready = on_ready
        self.automatic = automatic  # Download whenever the files are needed, or only on request.
        self.ready = asyncio.Event()
        self.checked = asyncio.Event()
        self.reason = ""
        self._verified: dict[Path, tuple[tuple[int, int, int], bool]] = {}
        self._task: asyncio.Task | None = None
        self._closing = threading.Event()
        self._advanced = False
        self._wanted = False

    @property
    def loading(self) -> bool:
        return self._task is not None and not self._task.done()

    @property
    def size(self) -> int:
        return sum(size for size, _ in self.files.values())

    def present(self) -> int:
        """Bytes on disk, also while another container downloads. Checks no content."""
        total = 0
        for name, (size, _) in self.files.items():
            for path in (self.directory / name, self._partial(name)):
                with contextlib.suppress(OSError):
                    total += min(size, path.stat().st_size)
                    break
        return total

    def _partial(self, name: str) -> Path:
        return self.directory / f".{name}.part"

    def request(self) -> None:
        """Check the files and download what is missing."""
        self._wanted = True
        self.check()

    def check(self) -> None:
        """Check files that are already there. Never downloads anything."""
        if not self.loading and not self.ready.is_set():
            self._closing.clear()
            self.checked.clear()
            self._task = asyncio.create_task(self._prepare())

    async def available(self) -> bool:
        """Wait for local verification only. A request never waits for the network."""
        if self.ready.is_set():
            try:
                if await asyncio.to_thread(self._complete):
                    return True
            except OSError:
                pass  # The background task reports and retries storage errors.
            self.ready.clear()
        if self.automatic:
            self.request()
        else:
            self.check()
        await self.checked.wait()
        return self.ready.is_set()

    async def close(self) -> None:
        # Hashing runs in a thread, which cancelling the task does not end.
        self._closing.set()
        self._wanted = False
        if self.loading:
            self._task.cancel()
            await asyncio.gather(self._task, return_exceptions=True)

    def _valid(self, path: Path, name: str) -> bool:
        size, digest = self.files[name]
        try:
            stat = path.stat()
            if stat.st_size != size:
                return False
            signature = stat.st_ino, stat.st_mtime_ns, stat.st_ctime_ns
            cached = self._verified.get(path)
            if cached and cached[0] == signature:
                return cached[1]
            found = hashlib.sha256()
            with path.open("rb") as file:
                while chunk := file.read(1 << 20):
                    if self._closing.is_set():
                        # An unfinished check says nothing about the file.
                        raise InterruptedError("Service is stopping")
                    found.update(chunk)
            valid = found.hexdigest() == digest
            self._verified[path] = signature, valid
            return valid
        except FileNotFoundError:
            return False

    def _complete(self) -> bool:
        # Do not hash gigabytes before reporting a missing tokenizer.
        if not all((self.directory / name).is_file() for name in self.files):
            return False
        return all(self._valid(self.directory / name, name) for name in self.files)

    async def _prepare(self) -> None:
        delay, retry_at = RETRY_SECONDS, 0.0
        while True:
            try:
                if await asyncio.to_thread(self._complete):
                    self.reason = ""
                    self.ready.set()
                    if self.on_ready:
                        self.on_ready()
                    self.checked.set()
                    return
                self.checked.set()
                if not self._wanted:
                    self.reason = ""
                    return
                if monotonic() >= retry_at:
                    await self._install()
                    continue
            except Exception as exc:
                self.checked.set()
                self.reason = _reason(exc)
                # Reading local files is retried at every poll. Report it as rarely as a download.
                if monotonic() >= retry_at:
                    logger.warning("Model files unavailable: %r", exc)
                    if self._advanced and self.reason == "connection":
                        delay = RETRY_SECONDS
                    retry_at = monotonic() + delay
                    delay = min(900, delay * 2)
                if not self._wanted:
                    return
            # Another container or an operator may have supplied the files.
            await asyncio.sleep(POLL_SECONDS)

    async def _install(self) -> None:
        await asyncio.to_thread(self.directory.mkdir, parents=True, exist_ok=True)
        for name in self.files:
            path = self.directory / name
            if await asyncio.to_thread(self._valid, path, name):
                continue
            # One writer per file, including across containers. Never wait for
            # a blocking flock in a thread that cannot be cancelled on shutdown.
            with path.with_suffix(path.suffix + ".lock").open("a") as lock:
                try:
                    fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
                except BlockingIOError:
                    self.reason = ""  # Another container is downloading.
                    await asyncio.sleep(POLL_SECONDS)
                    return
                if not await asyncio.to_thread(self._valid, path, name):
                    await self._download(path, name)

    async def _download(self, path: Path, name: str) -> None:
        partial = self._partial(name)
        size, _ = self.files[name]
        self._advanced = False
        start = offset = partial.stat().st_size if partial.exists() else 0
        if offset < size:
            headers = {"Accept-Encoding": "identity"}
            if offset:
                headers["Range"] = f"bytes={offset}-"
            async with (
                httpx.AsyncClient(follow_redirects=True, timeout=30) as client,
                client.stream("GET", f"{self.source}/{name}", headers=headers) as response,
            ):
                response.raise_for_status()
                if response.status_code == 206:
                    if response.headers.get("content-range") != f"bytes {offset}-{size - 1}/{size}":
                        raise ValueError(f"Unexpected range for {name}")
                else:
                    offset = 0  # The source ignored the Range header.
                    if response.headers.get("content-length", str(size)) != str(size):
                        raise ValueError(f"Unexpected size for {name}")
                with partial.open("ab" if offset else "wb") as file:
                    async for chunk in response.aiter_bytes():
                        offset += len(chunk)
                        if offset > size:
                            raise ValueError(f"Oversized download for {name}")
                        await asyncio.to_thread(file.write, chunk)
                        self.reason = ""
                        self._advanced = offset > start
        if offset < size:
            raise httpx.ReadError(f"Incomplete download for {name}")
        if not await asyncio.to_thread(self._valid, partial, name):
            partial.unlink(missing_ok=True)
            raise ValueError(f"Invalid digest for {name}")
        # A manual installation may have finished during the download.
        if not await asyncio.to_thread(self._valid, path, name):
            partial.replace(path)


text_files = ModelFiles(MODEL_DIR / "text", TEXT_FILES)
image_files = ModelFiles(MODEL_DIR / "image", IMAGE_FILES, on_ready=text_files.request)
