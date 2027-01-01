"""One native model in its own process, on the graphics card or the CPU.

The process has no access to the database or to NATS. A crash or a hang in a
driver ends only that process. Subclasses define what goes through the pipe.
"""

import asyncio
import contextlib
import logging
import os
import sys
from collections.abc import AsyncIterator
from pathlib import Path
from time import monotonic

from models.model_files import ModelFiles

logger = logging.getLogger(__name__)
IDLE_SECONDS = 300
PAUSE_SECONDS = 900
STOP_SECONDS = 2
GPU_RETRY_SECONDS = (900, 3600, 7200, 14400)


class CardError(RuntimeError):
    """Only stable codes cross the worker boundary."""


async def expect(reader: asyncio.StreamReader, expected: bytes) -> None:
    marker = await reader.readexactly(1)
    if marker == b"E":
        raise CardError((await reader.readline()).decode().strip())
    if marker != expected:
        raise RuntimeError("Invalid model process response")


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


# Processes of all models that survived the kill. Each can still hold graphics memory.
card_blockers: list[asyncio.subprocess.Process] = []


class ModelProcess:
    label = "Model"  # Names the process in log messages.
    work = "Work"  # What pauses after repeated failures on the CPU.
    pause_seconds = PAUSE_SECONDS
    script: Path

    def __init__(
        self, files: ModelFiles, device: str = "", blockers: list[asyncio.subprocess.Process] | None = None
    ) -> None:
        self.files = files
        self.device = device
        self._blockers = [] if blockers is None else blockers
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
        self._starting = False

    def _arguments(self) -> list[str]:
        """Files for the script. The parent process and the card follow them."""
        raise NotImplementedError

    def _start_seconds(self, gpu: bool) -> float:
        raise NotImplementedError

    async def _check_card(self) -> None:
        """Compare known inputs. A ValueError rules the card out until a restart."""
        raise NotImplementedError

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
            logger.error("%s process did not exit after kill", self.label)
            if process.returncode is not None:
                return
            if self.device:
                self._card_reason = "crash"
            self._blockers[:] = [old for old in self._blockers if old.returncode is None] + [process]
            # One that ended late no longer holds memory and does not count.
            self._stuck = [old for old in self._stuck if old.returncode is None] + [process]
            if len(self._stuck) >= 2:
                self._retry_at = float("inf")

    async def close(self) -> None:
        self._stop()
        if self._stopping:
            await asyncio.shield(self._stopping)

    def _card_available(self) -> bool:
        blocked = any(process.returncode is None for process in self._blockers)
        return bool(self.device) and not blocked and monotonic() >= self._card_retry

    def _card_failed(self, exc: BaseException, *, permanent: bool = False) -> None:
        self._card_reason = _reason(exc)
        delay = GPU_RETRY_SECONDS[min(self._card_failures, len(GPU_RETRY_SECONDS) - 1)]
        self._card_retry = float("inf") if permanent else monotonic() + delay
        self._card_failures += 1

    async def _start(self, gpu: bool) -> None:
        self._starting = True
        self._gpu = gpu
        try:
            async with asyncio.timeout(self._start_seconds(gpu)):
                self.process = await asyncio.create_subprocess_exec(
                    sys.executable,
                    "-I",
                    "-B",
                    str(self.script),
                    *self._arguments(),
                    str(os.getpid()),
                    self.device if gpu else "",
                    stdin=asyncio.subprocess.PIPE,
                    stdout=asyncio.subprocess.PIPE,
                    env={},
                )
                await expect(self.process.stdout, b"R")
                if gpu:
                    self._card_name = (await self.process.stdout.readline()).decode().strip()
                    await self._check_card()
            self._retry_at = 0
        except BaseException as exc:
            if gpu:
                self._card_failed(exc, permanent=isinstance(exc, ValueError))
            elif not isinstance(exc, asyncio.CancelledError):
                self._retry_at = monotonic() + self.pause_seconds
                logger.error("%s process did not start on the CPU. %s pauses in this container", self.label, self.work)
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
            logger.info("%s process stopped during work, exit code %s", self.label, code)
            return
        logger.warning("%s process failed: %r, exit code %s", self.label, exc, code)

    async def _prepare(self, force_cpu: bool) -> None:
        if not await self.files.available():
            raise RuntimeError(f"{self.label} files unavailable")
        if self._idle:
            self._idle.cancel()
            self._idle = None
        if self.process and self.process.returncode is not None:
            if self._gpu:
                self._card_failed(ConnectionError(f"{self.label} process exited while idle"))
            self._stop()
        use_card = not force_cpu and self._card_available()
        if self.process and self._gpu != use_card:
            self._stop()
        if self._stopping:
            await asyncio.shield(self._stopping)
        if monotonic() < self._retry_at:
            raise RuntimeError(f"{self.label} process paused")
        if not self.process:
            await self._start_with_fallback(use_card)

    async def _start_with_fallback(self, use_card: bool) -> None:
        # Reaping the previous process may have disabled the card.
        if use_card and self._card_available():
            try:
                await self._start(True)
                return
            except Exception:
                # Nothing has been sent yet, so the CPU can take over.
                if self._retry_at == float("inf"):
                    raise
        await self._start(False)

    @contextlib.asynccontextmanager
    async def running(self, force_cpu: bool = False) -> AsyncIterator[None]:
        """Keep the process for this block and a while longer."""
        await self._prepare(force_cpu)
        try:
            yield
        finally:
            if self.process:
                self._idle = asyncio.get_running_loop().call_later(IDLE_SECONDS, self._stop)

    async def _failed(self, exc: BaseException) -> None:
        # Only repeated CPU failures can pause the whole model.
        if self._gpu:
            self._card_failed(exc)
        else:
            self._failures += 1
            if self._failures >= 3:
                self._retry_at = monotonic() + self.pause_seconds
                logger.error(
                    "%s process failed repeatedly on the CPU. %s pauses in this container", self.label, self.work
                )
        await self._discard(exc)

    def _succeeded(self) -> None:
        self._failures = 0
        if self._gpu:
            self._card_failures = 0
            self._card_retry = 0
            self._card_reason = ""
