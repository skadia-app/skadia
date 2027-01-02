"""Model I/O shared by the service and its isolated image subprocess."""

import os
import sys
from collections import Counter
from pathlib import Path
from typing import TYPE_CHECKING

if TYPE_CHECKING:
    import onnxruntime

if __name__ == "__main__":
    # Isolated mode leaves the directory of the service out of the search path.
    sys.path.append(str(Path(__file__).resolve().parents[1]))

from models import isolated  # noqa: E402

# Read once when the runtime loads. Its disable_telemetry_events() comes too late
# to stop the start event. Set here because the image subprocess starts with an
# empty environment.
os.environ["ORT_DISABLE_TELEMETRY"] = "1"

DIM = 1152
SIDE = 384
RGB_BYTES = SIDE * SIDE * 3


def session(path: Path) -> "onnxruntime.InferenceSession":
    import onnxruntime as ort

    return ort.InferenceSession(path, providers=["CPUExecutionProvider"])


def _check_assignment(model: "onnxruntime.InferenceSession", provider: str) -> None:
    # For the pinned graph only shape construction may stay on the CPU.
    assigned: Counter[str] = Counter()
    for graph in model.get_provider_graph_assignment_info():
        for node in graph.get_nodes():
            if graph.ep_name == provider:
                assigned[node.op_type] += 1
            elif node.op_type not in {"Shape", "Slice", "Gather", "Concat", "Unsqueeze", "Squeeze", "Reshape"}:
                raise ValueError(f"Unexpected CPU operation: {node.op_type}")
    if not assigned["Conv"] or not assigned["Gemm"] or assigned["MatMul"] < 222:
        raise ValueError("Incomplete graphics card assignment")


def _gpu_session(path: Path, device: str) -> tuple["onnxruntime.InferenceSession", str]:
    pci, name = isolated.select_card(device)
    import onnxruntime as ort
    import onnxruntime_ep_webgpu as plugin

    ort.register_execution_provider_library("webgpu", plugin.get_library_path())
    provider = plugin.get_ep_name()
    for candidate in ort.get_ep_devices():
        if candidate.ep_name == provider and candidate.device.metadata.get("pci_bus_id") == pci:
            break
    else:
        raise PermissionError("Render device unavailable to provider")
    options = ort.SessionOptions()
    options.add_session_config_entry("session.record_ep_graph_assignment_info", "1")
    options.add_provider_for_devices([candidate], {"adapterIndex": "0"})
    model = ort.InferenceSession(path, sess_options=options, enable_fallback=False)
    _check_assignment(model, provider)
    isolated.check_opened_card(device)
    return model, name


def _serve(path: Path, parent: int, device: str = "") -> None:
    isolated.die_with_parent(parent)

    import numpy as np

    output = isolated.reserve_output()
    try:
        if device:
            model, name = _gpu_session(path, device)
            output.write(b"R" + name.encode() + b"\n")
        else:
            model = session(path)
            output.write(b"R")
        output.flush()
        while data := sys.stdin.buffer.read(RGB_BYTES):
            pixels = np.frombuffer(data, np.uint8).reshape(SIDE, SIDE, 3).astype(np.float32)
            values = (pixels / 127.5 - 1).transpose(2, 0, 1)[None]
            (vector,) = model.run(["image_embeds"], {"pixel_values": values})
            if vector.shape != (1, DIM):
                raise ValueError("Invalid image embedding shape")
            if device:
                output.write(b"V")
            output.write(vector.astype(np.float32, copy=False).tobytes())
            output.flush()
    except Exception as exc:
        if device:
            output.write(b"E" + isolated.failure(exc) + b"\n")
            output.flush()
        raise


if __name__ == "__main__":
    _serve(Path(sys.argv[1]), int(sys.argv[2]), *sys.argv[3:])
