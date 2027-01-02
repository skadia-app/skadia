"""Speech recognition for dictation. One process per service, one recording at a time.

The service keeps nothing between two requests. The caller sends all audio it
has not had confirmed yet and learns how much of it the answer covers.
"""

import asyncio
import contextlib
import json
import logging
import re
import wave
from collections.abc import AsyncIterator, Awaitable, Callable
from dataclasses import dataclass, replace
from pathlib import Path

from config import HF_HOME, ML_GPU_DEVICE
from models import model_process, speech_model
from models.model_files import ModelFiles
from models.model_process import ModelProcess, card_blockers, expect
from models.speech_text import remove_fillers

logger = logging.getLogger(__name__)
LANGUAGES = ("de", "en", "fr", "it", "es")
RATE = 16000
MAX_BYTES = 40 * RATE * 2
WAIT_SECONDS = 20
REQUEST_SECONDS = 100  # With waiting, the card and the fallback. The API and the browser wait longer.
CHECK_SECONDS = 0.5
CARD_START_SECONDS = 15
CARD_SECONDS = 20
RESERVE_SECONDS = 2  # For finding the speech, before the model starts.
CHECK_TEXT = "and so my fellow americans ask not what your country can do for you ask what you can do for your country"


def _files(repository: str, revision: str, name: str, size: int, digest: str) -> ModelFiles:
    return ModelFiles(
        Path(HF_HOME) / "speech" / revision,
        {name: (size, digest)},
        f"https://huggingface.co/handy-computer/{repository}/resolve/{revision}",
        automatic=False,
    )


# Another checked model only needs an entry here.
MODELS = {
    "nano": _files(
        "cohere-transcribe-2.0-nano-gguf",
        "e964315c3683c5c767418452ccce0819f455ac11",
        "cohere-transcribe-2.0-nano-Q8_0.gguf",
        527797280,
        "2afb16bce03e75f2c25aefc3dbc0eaba8734a98a6ddb3bba50147d6b6fcbcd89",
    ),
    "large": _files(
        "cohere-transcribe-2.0-gguf",
        "c5ee570b152bafdede71a08da15a10526d889209",
        "cohere-transcribe-2.0-Q8_0.gguf",
        2352361856,
        "5541edf296d1c2eac72aa299d653ad750dc1161c8986e1a3df560c3f1507d9ca",
    ),
}
VAD = _files(
    "silero-vad-v6.2-gguf",
    "97bbd75179f535e4708bccdf61e9278b8b60dfc7",
    "silero-vad-v6.2-F32.gguf",
    1241056,
    "0d871a800c420fdd5d1b17a3aea4296d1c39608f0ff4a9295eb76457eb1c88e6",
)


# Known words to check a graphics card: a public-domain recording from 1961.
CHECK_RECORDING = ModelFiles(
    Path(HF_HOME) / "speech" / "check",
    {"jfk.wav": (352078, "59dfb9a4acb36fe2a2affc14bacbee2920ff435cb13cc314a08c13f66ba7860e")},
    "https://raw.githubusercontent.com/handy-computer/transcribe.cpp/fcdf11ce393741db1bf7a84c9d3b6d74c6684866/samples",
    automatic=False,
)


class SpeechError(RuntimeError):
    """A fixed code for the caller: busy, loading, too_slow or failed."""


@dataclass(frozen=True)
class Transcript:
    text: str
    samples: int  # Audio from the start that is finished.
    speech: bool
    incomplete: bool = False  # The model stopped early, so words are missing.


def _path(files: ModelFiles) -> str:
    (name,) = files.files
    return str(files.directory / name)


class SpeechProcess(ModelProcess):
    label = "Speech model"
    work = "Dictation"
    # Somebody is waiting for the text, so try again soon.
    pause_seconds = 60
    script = Path(speech_model.__file__)

    def __init__(
        self,
        models: dict[str, ModelFiles],
        vad: ModelFiles,
        recording: ModelFiles,
        device: str = "",
        blockers: list[asyncio.subprocess.Process] | None = None,
    ) -> None:
        self.models = models
        self.vad = vad
        self.recording = recording
        self.model = next(iter(models))
        super().__init__(models[self.model], device, blockers)
        self._slot = asyncio.Lock()
        self._choice = asyncio.Lock()
        self._wrong_on_card: set[str] = set()

    def _arguments(self) -> list[str]:
        return [_path(self.files), _path(self.vad)]

    def _start_seconds(self, gpu: bool) -> float:
        # On the CPU only the limit of the request counts. A slow disk is no failure.
        return CARD_START_SECONDS if gpu else REQUEST_SECONDS

    def _card_available(self) -> bool:
        # Never trust a card that cannot be checked.
        return super()._card_available() and self.recording.ready.is_set() and self.model not in self._wrong_on_card

    def _card_failed(self, exc: BaseException, *, permanent: bool = False) -> None:
        if permanent:
            # Wrong words rule out this model only. The other one can still be right.
            self._wrong_on_card.add(self.model)
            self._card_reason = "check"
        else:
            super()._card_failed(exc)

    async def _check_card(self) -> None:
        with wave.open(_path(self.recording)) as audio:
            pcm = audio.readframes(audio.getnframes())
        answer = await self._ask(pcm, "en", final=True)
        if re.findall(r"[a-z]+", answer.text.lower()) != CHECK_TEXT.split():
            raise ValueError("Wrong words for the test recording on the graphics card")

    async def _ask(self, pcm: bytes, language: str | None, final: bool, seconds: float = 0) -> Transcript:
        """Without seconds to spare, speech that ends the model early gets no second try."""
        process = self.process
        if process is None:
            raise RuntimeError("Speech process not started")
        header = {"bytes": len(pcm), "language": language, "final": final, "seconds": seconds}
        process.stdin.write(json.dumps(header).encode() + b"\n" + pcm)
        await process.stdin.drain()
        await expect(process.stdout, b"V")
        size = int.from_bytes(await process.stdout.readexactly(4), "little")
        answer = Transcript(**json.loads(await process.stdout.readexactly(size)))
        if answer.incomplete:
            logger.warning("Speech model stopped before the end of a recording")
        return answer

    # ── Files ──

    def _sets(self, model: str) -> tuple[ModelFiles, ModelFiles]:
        return self.models[model], self.vad

    async def select(self, model: str | None) -> None:
        """Download the model of the installation, or nothing. Installed files stay."""
        unused = [files for name, files in self.models.items() if name != model]
        if model is None:
            unused += [self.vad, self.recording]
        # One choice after the other, or a new one gets lost while a download ends.
        async with self._choice:
            for files in unused:
                # Also without a running download, or a later check would start one.
                await files.close()
                files.reason = ""
            if model is not None:
                for files in self._sets(model):
                    if files.loading and files.reason:
                        # It waits after a failure, which somebody may have fixed.
                        await files.close()
                        files.reason = ""
                    files.request()
                if self.device:
                    self.recording.request()

    async def state(self, model: str) -> dict[str, object]:
        """State of a model. Checks files that are there, but never downloads."""
        sets = self._sets(model)
        present = await asyncio.gather(*(asyncio.to_thread(files.present) for files in sets))
        for files, found in zip(sets, present, strict=True):
            if found != files.size:
                files.ready.clear()  # Removed since the last check.
            files.check()
        if self.device:
            self.recording.check()
        # Only reading a large file for the first time takes longer than this.
        with contextlib.suppress(TimeoutError):
            async with asyncio.timeout(CHECK_SECONDS):
                await asyncio.gather(*(files.checked.wait() for files in sets))
        size = sum(files.size for files in sets)
        result: dict[str, object] = {"model": model, "present": sum(present), "size": size}
        reason = next((files.reason for files in sets if files.reason), "")
        paused = model_process.monotonic() < self._retry_at and (model == self.model or self._retry_at == float("inf"))
        if reason or paused:
            return result | {"state": "failed", "reason": reason or "runtime"}
        if all(files.ready.is_set() for files in sets):
            return result | {"state": "ready", "runs_on": self._runs_on(model)}
        return result | {"state": "loading" if any(files.loading for files in sets) else "missing"}

    def _runs_on(self, model: str) -> dict[str, str]:
        if model in self._wrong_on_card:
            return {"state": "cpu", "reason": "check"}
        if self.device and not self.recording.ready.is_set():
            return {"state": "cpu", "reason": "recording"}
        status = {"state": "idle"} if model != self.model else self.status()
        return status if status["state"] in {"idle", "gpu", "cpu"} else {"state": "idle"}

    async def installed(self) -> dict[str, int]:
        """Models on disk with their size, without checking them again."""
        sizes = {name: await asyncio.to_thread(files.present) for name, files in self.models.items()}
        return {name: size for name, size in sizes.items() if size == self.models[name].size}

    async def close_files(self) -> None:
        await asyncio.gather(*(files.close() for files in (*self.models.values(), self.vad, self.recording)))

    # ── Recognition ──

    @property
    def occupies_card(self) -> bool:
        """Somebody waits for the card. Beside photos even loading takes many times longer."""
        return self._slot.locked() and self._gpu

    @contextlib.asynccontextmanager
    async def _turn(self) -> AsyncIterator[None]:
        try:
            async with asyncio.timeout(WAIT_SECONDS):
                await self._slot.acquire()
        except TimeoutError:
            raise SpeechError("busy") from None
        try:
            yield
        finally:
            self._slot.release()

    def _use(self, model: str) -> None:
        if model != self.model:
            self._stop()
            self.model, self.files = model, self.models[model]
            self._retry_at = self._retry_at if self._retry_at == float("inf") else 0
            self._failures = 0
            if model_process.monotonic() >= self._card_retry:
                self._card_reason = ""

    async def transcribe(
        self,
        model: str,
        pcm: bytes,
        language: str | None,
        final: bool,
        abandoned: Callable[[], Awaitable[bool]],
    ) -> Transcript:
        """Recognize the finished part. Without audio, only get the model ready."""
        if self.device:
            # Missing if the card was set up after the download of the model.
            self.recording.request()
        for files in self._sets(model):
            files.check()
            if not files.ready.is_set() or not await files.available():
                raise SpeechError("loading")
        try:
            async with asyncio.timeout(REQUEST_SECONDS) as limit, self._turn():
                if await abandoned():
                    raise SpeechError("busy")
                self._use(model)
                answer = await self._recognize(pcm, language, final, limit.when())
        except TimeoutError:
            raise SpeechError("too_slow") from None
        except SpeechError:
            raise
        except Exception as exc:
            # The type is enough. A message could repeat what was said.
            logger.warning("Speech recognition failed: %s", type(exc).__name__)
            raise SpeechError("failed") from None
        return replace(answer, text=remove_fillers(answer.text, language or ""))

    async def _recognize(self, pcm: bytes, language: str | None, final: bool, end: float) -> Transcript:
        force_cpu = False
        while True:
            async with self.running(force_cpu):
                if not pcm:
                    return Transcript("", 0, False)
                on_card = self._gpu
                seconds = end - asyncio.get_running_loop().time()
                if on_card:
                    seconds = min(seconds, CARD_SECONDS)
                seconds -= RESERVE_SECONDS
                try:
                    async with asyncio.timeout(CARD_SECONDS if on_card else None):
                        answer = await self._ask(pcm, language, final, seconds)
                except asyncio.CancelledError as exc:
                    # Too slow or the service stops. Neither means that the CPU is broken.
                    if on_card:
                        self._card_failed(exc)
                    await self._discard(exc)
                    raise
                except Exception as exc:
                    await self._failed(exc)
                    if not on_card:
                        raise
                    force_cpu = True  # The same audio, in the same request.
                else:
                    self._succeeded()
                    return answer


speech = SpeechProcess(MODELS, VAD, CHECK_RECORDING, ML_GPU_DEVICE, card_blockers)
