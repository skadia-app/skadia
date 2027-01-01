"""One image model per ML service. The photo slot owns it for a whole photo."""

import asyncio
import contextlib
from pathlib import Path

import numpy as np

from config import ML_GPU_DEVICE
from models import gpu_check, model_process, onnx_model
from models.model_files import VISION, ModelFiles, image_files
from models.model_process import CardError, ModelProcess, card_blockers, expect

START_SECONDS = 120
REST_SECONDS = 60
GPU_FRAME_SECONDS = 30
GPU_CHECK_SECONDS = 10


def normalized(vector: np.ndarray) -> np.ndarray:
    values = np.asarray(vector, dtype=np.float64)
    if values.shape != (onnx_model.DIM,):
        raise ValueError("Invalid embedding shape")
    length = np.linalg.norm(values)
    if not np.isfinite(length) or length <= 0:
        raise ValueError("Invalid embedding length")
    return values / length


class ImageProcess(ModelProcess):
    label = "Image model"
    work = "Photo indexing"
    script = Path(onnx_model.__file__)

    def __init__(
        self, files: ModelFiles, device: str = "", blockers: list[asyncio.subprocess.Process] | None = None
    ) -> None:
        super().__init__(files, device, blockers)
        self._rest_until = 0.0

    def _arguments(self) -> list[str]:
        return [str(self.files.directory / VISION)]

    def _start_seconds(self, gpu: bool) -> float:
        return START_SECONDS

    async def before_fetch(self) -> bool:
        # After a failure, leave the returned photo to another container first.
        now = model_process.monotonic()
        if not self.files.ready.is_set() or now < self._rest_until:
            return False
        if self._retry_at:
            if now < self._retry_at:
                return False
            # Prove startup works again before taking work from healthy peers.
            try:
                async with self.photo(force_cpu=True):
                    pass
            except Exception:
                return False
        return await self.files.available()

    async def _frame(self, frame: bytes) -> np.ndarray:
        process = self.process
        if process is None:
            raise RuntimeError("Image process not started")
        if len(frame) != onnx_model.RGB_BYTES:
            raise ValueError("Invalid image size")
        process.stdin.write(frame)
        await process.stdin.drain()
        if self._gpu:
            await expect(process.stdout, b"V")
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

    def photo(self, force_cpu: bool = False) -> contextlib.AbstractAsyncContextManager[None]:
        # The photo has no database connection or deadline while the model starts.
        return self.running(force_cpu)

    async def _failed(self, exc: BaseException) -> None:
        # Offer the returned delivery to healthy peers first on either device.
        self._rest_until = model_process.monotonic() + REST_SECONDS
        await super()._failed(exc)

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
        self._succeeded()
        return result.tolist()


image_model = ImageProcess(image_files, ML_GPU_DEVICE, card_blockers)
