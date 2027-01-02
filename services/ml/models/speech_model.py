"""Speech recognition inside its isolated process. Reads recordings, writes text.

Neither audio nor text may reach the standard error output, which is logged.
"""

import json
import os
import sys
import time
from pathlib import Path

if __name__ == "__main__":
    # Isolated mode leaves the directory of the service out of the search path.
    sys.path.append(str(Path(__file__).resolve().parents[1]))

from models import isolated  # noqa: E402


def threads() -> int:
    """Half of the cores this container may use."""
    cores = float(len(os.sched_getaffinity(0)) if hasattr(os, "sched_getaffinity") else os.cpu_count() or 1)
    try:
        quota, period = Path("/sys/fs/cgroup/cpu.max").read_text().split()
        cores = min(cores, int(quota) / int(period))
    except (OSError, ValueError):
        pass  # No limit, or a system without control groups.
    return max(1, int(cores / 2))


def _serve(model_path: str, vad_path: str, parent: int, device: str = "") -> None:
    isolated.die_with_parent(parent)
    output = isolated.reserve_output()
    try:
        # Importing the library already starts all graphics drivers it finds.
        if device:
            pci, name = isolated.select_card(device)
        else:
            isolated.hide_cards()
        import numpy as np
        import transcribe_cpp as library

        from models.speech_cut import Segment, choose_cut, halves, spoken_part

        library.set_log_callback(lambda *_: None)
        vad = library.Model(vad_path, backend="cpu").vad_session(n_threads=1)
        if device:
            cards = [card for card in library.backends() if card.kind == "vulkan" and card.device_id == pci]
            if not cards:
                raise PermissionError("Render device unavailable to the library")
            model = library.Model(model_path, backend="vulkan", device=cards[0])
            if model.device != cards[0]:
                raise PermissionError("Model is not on the chosen card")
            isolated.check_opened_card(device)
        else:
            model = library.Model(model_path, backend="cpu")
        session = model.session(n_threads=threads())

        def run(pcm: np.ndarray, language: str | None) -> tuple[str, bool]:
            """Text, and whether some of it is missing."""
            try:
                return session.run(pcm, language=language).text, False
            except library.OutputTruncated as exc:
                return exc.partial_result.text, True

        def recognize(pcm: np.ndarray, language: str | None, seconds: float) -> tuple[str, bool]:
            """The same, with a second try in halves if that fits into the time."""
            started = time.monotonic()
            text, incomplete = run(pcm, language)
            # The text got too long or kept repeating itself. The same audio ends
            # the same way again, shorter parts often do not.
            parts = halves(pcm) if incomplete else []
            whole = time.monotonic() - started
            if not parts or 3 * whole > seconds:
                return text, incomplete
            text, incomplete = run(parts[0], language)
            spent = time.monotonic() - started
            if spent + (spent - whole) > seconds:
                return text, True  # The other half could take as long.
            rest, missing = run(parts[1], language)
            return " ".join(filter(None, (text, rest))), incomplete or missing

        output.write(b"R" + (name.encode() + b"\n" if device else b""))
        output.flush()
        while line := sys.stdin.buffer.readline():
            request = json.loads(line)
            data = sys.stdin.buffer.read(request["bytes"])
            pcm = np.frombuffer(data, "<i2").astype(np.float32) / 32768
            speech = [Segment(s.start_sample, s.end_sample) for s in vad.run(pcm).segments] if len(pcm) else []
            cut = choose_cut(pcm, speech, request["final"])
            spoken = spoken_part(pcm, speech, cut)
            text, incomplete = "", False
            if len(spoken):
                text, incomplete = recognize(spoken, request["language"], request["seconds"])
            answer = {"text": text, "samples": cut, "speech": bool(len(spoken)), "incomplete": incomplete}
            answer = json.dumps(answer).encode()
            output.write(b"V" + len(answer).to_bytes(4, "little") + answer)
            output.flush()
    except Exception as exc:
        output.write(b"E" + isolated.failure(exc) + b"\n")
        output.flush()
        # A traceback could repeat what the library said about the recording.
        sys.exit(f"Speech model failed: {type(exc).__name__}")


if __name__ == "__main__":
    _serve(sys.argv[1], sys.argv[2], int(sys.argv[3]), *sys.argv[4:])
