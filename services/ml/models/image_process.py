"""One image model per ML service. The photo slot owns it for a whole photo."""

import asyncio
import contextlib
import logging
import os
import sys
from collections.abc import AsyncIterator
from pathlib import Path
from time import monotonic

import numpy as np

from models import onnx_model
from models.model_files import VISION, ModelFiles, image_files

logger = logging.getLogger(__name__)
START_SECONDS = 120
IDLE_SECONDS = 300
PAUSE_SECONDS = 900
REST_SECONDS = 60
STOP_SECONDS = 2


def normalized(vector: np.ndarray) -> np.ndarray:
    values = np.asarray(vector, dtype=np.float64)
    if values.shape != (onnx_model.DIM,):
        raise ValueError("Invalid embedding shape")
    length = np.linalg.norm(values)
    if not np.isfinite(length) or length <= 0:
        raise ValueError("Invalid embedding length")
    return values / length


class ImageProcess:
    def __init__(self, files: ModelFiles) -> None:
        self.files = files
        self.process: asyncio.subprocess.Process | None = None
        self._idle: asyncio.TimerHandle | None = None
        self._stopping: asyncio.Task | None = None
        self._failures = 0
        self._stuck: list[asyncio.subprocess.Process] = []
        self._retry_at = 0.0
        self._rest_until = 0.0
        self._starting = False

    @property
    def accepting(self) -> bool:
        return self.files.ready.is_set() and not self._retry_at

    def status(self) -> dict[str, str]:
        if self.files.reason or self._retry_at:
            return {"state": "failed", "reason": self.files.reason or "runtime"}
        if self.files.loading or self._starting:
            return {"state": "loading"}
        return {"state": "cpu" if self.process and self.process.returncode is None else "idle"}

    def request(self) -> None:
        self.files.request()

    async def before_fetch(self) -> bool:
        # After a failure, leave the returned photo to another container first.
        if not self.files.ready.is_set() or monotonic() < self._rest_until:
            return False
        if self._retry_at:
            if monotonic() < self._retry_at:
                return False
            # Prove startup works again before taking work from healthy peers.
            try:
                async with self.photo():
                    pass
            except Exception:
                return False
        return await self.files.available()

    def _stop(self) -> None:
        if self._idle:
            self._idle.cancel()
            self._idle = None
        process, self.process = self.process, None
        if process is not None:
            with contextlib.suppress(ProcessLookupError):
                process.kill()
            self._stopping = asyncio.create_task(self._reap(process))

    async def _reap(self, process: asyncio.subprocess.Process) -> None:
        try:
            await asyncio.wait_for(process.wait(), STOP_SECONDS)
        except TimeoutError:
            logger.error("Image process did not exit after kill")
            # One that ended late no longer holds memory and does not count.
            self._stuck = [old for old in self._stuck if old.returncode is None] + [process]
            if len(self._stuck) >= 2:
                self._retry_at = float("inf")

    async def close(self) -> None:
        self._stop()
        if self._stopping:
            await asyncio.shield(self._stopping)

    async def _start(self) -> None:
        self._starting = True
        try:
            async with asyncio.timeout(START_SECONDS):
                self.process = await asyncio.create_subprocess_exec(
                    sys.executable,
                    "-I",
                    "-B",
                    str(Path(onnx_model.__file__)),
                    str(self.files.directory / VISION),
                    str(os.getpid()),
                    stdin=asyncio.subprocess.PIPE,
                    stdout=asyncio.subprocess.PIPE,
                    env={},
                )
                if await self.process.stdout.readexactly(1) != b"R":
                    raise RuntimeError("Invalid image process handshake")
            self._retry_at = 0
        except BaseException as exc:
            self._retry_at = monotonic() + PAUSE_SECONDS
            if isinstance(exc, Exception):
                logger.error("Image process did not start. Photo indexing pauses in this container")
            await self._discard(exc)
            raise
        finally:
            self._starting = False

    async def _discard(self, exc: BaseException) -> None:
        """Stop a process that failed. Its exit code tells a crash from a hang."""
        process = self.process
        await self.close()
        code = process.returncode if process else None
        if isinstance(exc, asyncio.CancelledError):
            logger.info("Image process stopped during work, exit code %s", code)
            return
        logger.warning("Image process failed: %r, exit code %s", exc, code)

    @contextlib.asynccontextmanager
    async def photo(self) -> AsyncIterator[None]:
        if self.process and self.process.returncode is not None:
            self._stop()
        if not await self.files.available():
            raise RuntimeError("Image model unavailable")
        if self._idle:
            self._idle.cancel()
            self._idle = None
        if self._stopping:
            await asyncio.shield(self._stopping)
        if monotonic() < self._retry_at:
            raise RuntimeError("Image process paused")
        if not self.process:
            await self._start()
        try:
            yield
        finally:
            if self.process:
                self._idle = asyncio.get_running_loop().call_later(IDLE_SECONDS, self._stop)

    async def embed(self, frames: list[bytes]) -> list[float]:
        process = self.process
        if process is None:
            raise RuntimeError("Image process not started")
        try:
            vectors = []
            for frame in frames:
                if len(frame) != onnx_model.RGB_BYTES:
                    raise ValueError("Invalid image size")
                process.stdin.write(frame)
                await process.stdin.drain()
                data = await process.stdout.readexactly(onnx_model.DIM * 4)
                vectors.append(normalized(np.frombuffer(data, np.float32)))
            result = normalized(np.mean(vectors, axis=0))
        except BaseException as exc:
            # Even after a cancelled read the subprocess may still be computing.
            # Discard both the process and its pipes before accepting a new photo.
            self._failures += 1
            self._rest_until = monotonic() + REST_SECONDS
            if self._failures >= 3:
                self._retry_at = monotonic() + PAUSE_SECONDS
                logger.error("Image model failed repeatedly. Photo indexing pauses in this container")
            await self._discard(exc)
            raise
        self._failures = 0
        return result.tolist()


image_model = ImageProcess(image_files)
