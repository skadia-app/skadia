"""Model I/O shared by the service and its isolated image subprocess."""

import ctypes
import os
import signal
import sys
from pathlib import Path
from typing import TYPE_CHECKING

if TYPE_CHECKING:
    import onnxruntime

DIM = 1152
SIDE = 384
RGB_BYTES = SIDE * SIDE * 3


def session(path: Path) -> "onnxruntime.InferenceSession":
    import onnxruntime as ort

    ort.disable_telemetry_events()
    return ort.InferenceSession(path, providers=["CPUExecutionProvider"])


def _serve(path: Path, parent: int) -> None:
    # Linux containers: kill even during native startup or a hung inference.
    # Check for parent death in the gap between exec and prctl as well.
    if sys.platform == "linux":
        pr_set_pdeathsig = 1
        if ctypes.CDLL(None).prctl(pr_set_pdeathsig, signal.SIGKILL, 0, 0, 0) != 0 or os.getppid() != parent:
            sys.exit(1)

    import numpy as np

    model = session(path)
    output = sys.stdout.buffer
    output.write(b"R")
    output.flush()
    while data := sys.stdin.buffer.read(RGB_BYTES):
        pixels = np.frombuffer(data, np.uint8).reshape(SIDE, SIDE, 3).astype(np.float32)
        values = (pixels / 127.5 - 1).transpose(2, 0, 1)[None]
        (vector,) = model.run(["image_embeds"], {"pixel_values": values})
        if vector.shape != (1, DIM):
            raise ValueError("Invalid image embedding shape")
        output.write(vector.astype(np.float32, copy=False).tobytes())
        output.flush()


if __name__ == "__main__":
    _serve(Path(sys.argv[1]), int(sys.argv[2]))
