"""Model I/O shared by the service and its isolated image subprocess."""

import ctypes
import os
import re
import signal
import sys
from collections import Counter
from pathlib import Path
from typing import TYPE_CHECKING

if TYPE_CHECKING:
    import onnxruntime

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


def _card_name(vendor: str, device: str) -> str:
    # PCI names come from the image, never from driver error messages.
    brand = {"1002": "AMD", "8086": "Intel"}[vendor]
    database = Path("/usr/share/misc/pci.ids")
    if database.is_file():
        with database.open(errors="replace") as lines:
            in_vendor = False
            for line in lines:
                if line[:1].isalnum():
                    if in_vendor:
                        break
                    in_vendor = line.startswith(vendor + " ")
                if in_vendor and line.startswith("\t" + device + " "):
                    return f"{brand} {line[5:].strip()}"[:120]
    return f"{brand} {device}"


def _select_card(device: str) -> tuple[str, str]:
    if not re.fullmatch(r"/dev/dri/renderD[0-9]+", device) or not Path(device).is_char_device():
        raise PermissionError("Invalid render device")
    with open(device, "r+b", buffering=0):
        pass
    card = Path("/sys/class/drm") / Path(device).name / "device"
    vendor = card.joinpath("vendor").read_text().strip().removeprefix("0x")
    if vendor not in {"1002", "8086"}:
        raise PermissionError("Unsupported render device")
    pci = card.resolve(strict=True).name
    # The plugin enumerates adapters independently of the runtime. Expose
    # only the chosen PCI device and only hardware drivers to that enumeration.
    os.environ["DRI_PRIME"] = "pci-" + pci.replace(":", "_").replace(".", "_") + "!"
    drivers = Path("/usr/share/vulkan/icd.d")
    manifests = sorted(drivers.glob("radeon_icd*.json" if vendor == "1002" else "intel*_icd*.json"))
    if not manifests:
        raise PermissionError("No matching Vulkan driver")
    os.environ["VK_DRIVER_FILES"] = os.pathsep.join(map(str, manifests))
    return pci, _card_name(vendor, card.joinpath("device").read_text().strip().removeprefix("0x"))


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
    pci, name = _select_card(device)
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
    descriptors = (p.resolve() for p in Path("/proc/self/fd").iterdir())
    opened = {p for p in descriptors if p.name.startswith("renderD")}
    if opened != {Path(device)}:
        raise PermissionError("Unexpected render device")
    return model, name


def _failure(exc: Exception) -> bytes:
    message = str(exc).lower().replace("_", " ")
    if isinstance(exc, OSError):
        return b"access"
    if isinstance(exc, MemoryError) or any(
        t in message
        for t in (
            "out of memory",
            "out of device memory",
            "bad alloc",
            "outofmemory",
            "failed to allocate",
            "failed to create gpu buffer",
            "memory allocation failed",
        )
    ):
        return b"memory"
    return b"check" if isinstance(exc, ValueError) else b"unknown"


def _serve(path: Path, parent: int, device: str = "") -> None:
    # Linux containers: kill even during native startup or a hung inference.
    # Check for parent death in the gap between exec and prctl as well.
    if sys.platform == "linux":
        pr_set_pdeathsig = 1
        if ctypes.CDLL(None).prctl(pr_set_pdeathsig, signal.SIGKILL, 0, 0, 0) != 0 or os.getppid() != parent:
            sys.exit(1)

    import numpy as np

    # Reserve the pipe for frames, even if a native library writes to stdout.
    output = os.fdopen(os.dup(1), "wb")
    os.dup2(2, 1)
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
            output.write(b"E" + _failure(exc) + b"\n")
            output.flush()
        raise


if __name__ == "__main__":
    _serve(Path(sys.argv[1]), int(sys.argv[2]), *sys.argv[3:])
