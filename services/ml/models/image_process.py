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

from config import ML_GPU_DEVICE
from models import gpu_check, onnx_model
from models.model_files import VISION, ModelFiles, image_files

logger = logging.getLogger(__name__)
START_SECONDS = 120
IDLE_SECONDS = 300
PAUSE_SECONDS = 900
REST_SECONDS = 60
STOP_SECONDS = 2
GPU_RETRY_SECONDS = (900, 3600, 7200, 14400)
GPU_FRAME_SECONDS = 30
GPU_CHECK_SECONDS = 10


class CardError(RuntimeError):
    """Only stable codes cross the worker boundary."""


async def _expect(reader: asyncio.StreamReader, expected: bytes) -> None:
    marker = await reader.readexactly(1)
    if marker == b"E":
        raise CardError((await reader.readline()).decode().strip())
    if marker != expected:
        raise RuntimeError("Invalid image process response")


def _reason(exc: BaseException) -> str:
    if isinstance(exc, CardError) and str(exc) in {"access", "check", "memory", "unknown"}:
        return str(exc)
    if isinstance(exc, (TimeoutError, asyncio.CancelledError)):
        return "slow"
    if isinstance(exc, (ConnectionError, asyncio.IncompleteReadError)):
        return "crash"
    if isinstance(exc, ValueError):
        return "check"
    return "unknown"


def normalized(vector: np.ndarray) -> np.ndarray:
    values = np.asarray(vector, dtype=np.float64)
    if values.shape != (onnx_model.DIM,):
        raise ValueError("Invalid embedding shape")
    length = np.linalg.norm(values)
    if not np.isfinite(length) or length <= 0:
        raise ValueError("Invalid embedding length")
    return values / length


class ImageProcess:
    def __init__(self, files: ModelFiles, device: str = "") -> None:
        self.files = files
        self.device = device
        self._gpu = False
        self._card_name = ""
        self._card_reason = ""
        self._card_retry = 0.0
        self._card_failures = 0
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
        if not self.process or self.process.returncode is not None:
            return {"state": "idle", "reason": self._card_reason} if self._card_reason else {"state": "idle"}
        if self._gpu:
            return {"state": "gpu", "name": self._card_name}
        if self.device:
            return {"state": "cpu", "reason": self._card_reason or "redelivery"}
        return {"state": "cpu"}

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
                async with self.photo(force_cpu=True):
                    pass
            except Exception:
                return False
        return await self.files.available()

    def _stop(self) -> None:
        if self._idle:
            self._idle.cancel()
            self._idle = None
        self._gpu = False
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
            if process.returncode is not None:
                return
            if self.device:
                self._card_reason = "crash"
            # One that ended late no longer holds memory and does not count.
            self._stuck = [old for old in self._stuck if old.returncode is None] + [process]
            if len(self._stuck) >= 2:
                self._retry_at = float("inf")

    async def close(self) -> None:
        self._stop()
        if self._stopping:
            await asyncio.shield(self._stopping)

    def _card_available(self) -> bool:
        # A process that survived the kill can still hold graphics memory.
        stuck = any(process.returncode is None for process in self._stuck)
        return bool(self.device) and not stuck and monotonic() >= self._card_retry

    def _card_failed(self, exc: BaseException, *, permanent: bool = False) -> None:
        self._card_reason = _reason(exc)
        delay = GPU_RETRY_SECONDS[min(self._card_failures, len(GPU_RETRY_SECONDS) - 1)]
        self._card_retry = float("inf") if permanent else monotonic() + delay
        self._card_failures += 1

    async def _frame(self, frame: bytes) -> np.ndarray:
        process = self.process
        if process is None:
            raise RuntimeError("Image process not started")
        if len(frame) != onnx_model.RGB_BYTES:
            raise ValueError("Invalid image size")
        process.stdin.write(frame)
        await process.stdin.drain()
        if self._gpu:
            await _expect(process.stdout, b"V")
        data = await process.stdout.readexactly(onnx_model.DIM * 4)
        return normalized(np.frombuffer(data, np.float32))

    async def _check_card(self) -> None:
        for i, frame in enumerate(gpu_check.test_frames()):
            async with asyncio.timeout(GPU_CHECK_SECONDS if i else None):
                try:
                    vector = await self._frame(frame)
                except CardError as exc:
                    if str(exc) == "check":
                        raise ValueError("Invalid graphics card test vector") from exc
                    raise
            if vector @ gpu_check.REFERENCE[i] < 0.999:
                raise ValueError("Wrong result for graphics card test image")

    async def _start(self, gpu: bool) -> None:
        self._starting = True
        self._gpu = gpu
        try:
            async with asyncio.timeout(START_SECONDS):
                self.process = await asyncio.create_subprocess_exec(
                    sys.executable,
                    "-I",
                    "-B",
                    str(Path(onnx_model.__file__)),
                    str(self.files.directory / VISION),
                    str(os.getpid()),
                    self.device if gpu else "",
                    stdin=asyncio.subprocess.PIPE,
                    stdout=asyncio.subprocess.PIPE,
                    env={},
                )
                await _expect(self.process.stdout, b"R")
                if gpu:
                    self._card_name = (await self.process.stdout.readline()).decode().strip()
                    await self._check_card()
            self._retry_at = 0
        except BaseException as exc:
            if gpu:
                self._card_failed(exc, permanent=isinstance(exc, ValueError))
            else:
                self._retry_at = monotonic() + PAUSE_SECONDS
                logger.error("CPU image process did not start. Photo indexing pauses in this container")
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

    async def _prepare(self, force_cpu: bool) -> None:
        if not await self.files.available():
            raise RuntimeError("Image model unavailable")
        if self._idle:
            self._idle.cancel()
            self._idle = None
        if self.process and self.process.returncode is not None:
            if self._gpu:
                self._card_failed(ConnectionError("Image process exited between photos"))
            self._stop()
        use_card = not force_cpu and self._card_available()
        if self.process and self._gpu != use_card:
            self._stop()
        if self._stopping:
            await asyncio.shield(self._stopping)
        if monotonic() < self._retry_at:
            raise RuntimeError("Image process paused")
        if not self.process:
            await self._start_with_fallback(use_card)

    async def _start_with_fallback(self, use_card: bool) -> None:
        # Reaping the previous process may have disabled the card.
        if use_card and self._card_available():
            try:
                await self._start(True)
                return
            except Exception:
                # The photo has no database connection or deadline yet.
                if self._retry_at == float("inf"):
                    raise
        await self._start(False)

    @contextlib.asynccontextmanager
    async def photo(self, force_cpu: bool = False) -> AsyncIterator[None]:
        await self._prepare(force_cpu)
        try:
            yield
        finally:
            if self.process:
                self._idle = asyncio.get_running_loop().call_later(IDLE_SECONDS, self._stop)

    async def _failed(self, exc: BaseException) -> None:
        # Offer the returned delivery to healthy peers first on either device.
        # Only repeated CPU failures can pause the whole model.
        self._rest_until = monotonic() + REST_SECONDS
        if self._gpu:
            self._card_failed(exc)
        else:
            self._failures += 1
            if self._failures >= 3:
                self._retry_at = monotonic() + PAUSE_SECONDS
                logger.error("Image model failed repeatedly. Photo indexing pauses in this container")
        await self._discard(exc)

    async def embed(self, frames: list[bytes]) -> list[float]:
        try:
            vectors = []
            for frame in frames:
                async with asyncio.timeout(GPU_FRAME_SECONDS if self._gpu else None):
                    vectors.append(await self._frame(frame))
            result = normalized(np.mean(vectors, axis=0))
        except BaseException as exc:
            # A cancelled read can leave a native calculation in progress.
            await self._failed(exc)
            raise
        self._failures = 0
        if self._gpu:
            self._card_failures = 0
            self._card_retry = 0
            self._card_reason = ""
        return result.tolist()


image_model = ImageProcess(image_files, ML_GPU_DEVICE)
