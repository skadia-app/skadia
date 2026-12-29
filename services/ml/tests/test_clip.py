"""Unit tests for services/ml/models/clip.py SigLIP2 feature extraction.

Covers both transformers v4 (raw Tensor return) and transformers v5
(BaseModelOutputWithPooling with ``pooler_output``) for ``embed_image``,
``embed_text``, and ``embed_video_bytes``.
"""

from __future__ import annotations

import asyncio
import contextlib
import importlib
import io
import math
import subprocess
import sys
import threading
import time
import types
from pathlib import Path

import numpy as np
import pytest
from PIL import Image


class _FakeTensor:
    def __init__(self, data):
        self._arr = np.asarray(data, dtype=np.float32)

    def cpu(self):
        return self

    def numpy(self):
        return self._arr

    def unsqueeze(self, dim: int):
        return _FakeTensor(np.expand_dims(self._arr, axis=dim))

    def float(self):
        return _FakeTensor(self._arr.astype(np.float32))

    def tolist(self):
        return self._arr.tolist()

    def __getitem__(self, idx):
        val = self._arr[idx]
        if isinstance(val, np.ndarray):
            return _FakeTensor(val)
        return val


def _build_fake_torch():
    def _fake_normalize(tensor, p=2, dim=-1):
        arr = tensor._arr
        norm = np.linalg.norm(arr, ord=p, axis=dim, keepdims=True)
        return _FakeTensor(arr / norm)

    torch_mod = types.ModuleType("torch")
    torch_mod.Tensor = _FakeTensor
    torch_mod.no_grad = contextlib.nullcontext
    torch_mod.from_numpy = _FakeTensor

    nn_mod = types.ModuleType("torch.nn")
    fn_mod = types.ModuleType("torch.nn.functional")
    fn_mod.normalize = _fake_normalize
    nn_mod.functional = fn_mod
    torch_mod.nn = nn_mod
    return torch_mod, nn_mod, fn_mod


@pytest.fixture
def clip_env(monkeypatch):
    """Import ``models.clip`` with a scoped torch stub when PyTorch is absent.

    Never leaks stub modules into ``sys.modules`` across test files.
    """
    try:
        import torch as real_torch

        has_real_torch = True
    except ImportError:
        has_real_torch = False
        real_torch = None

    if not has_real_torch:
        torch_mod, nn_mod, fn_mod = _build_fake_torch()
        monkeypatch.setitem(sys.modules, "torch", torch_mod)
        monkeypatch.setitem(sys.modules, "torch.nn", nn_mod)
        monkeypatch.setitem(sys.modules, "torch.nn.functional", fn_mod)
        sys.modules.pop("models.clip", None)
        clip_mod = importlib.import_module("models.clip")

        def make_tensor(rows: list[list[float]]):
            return _FakeTensor(rows)

        try:
            yield clip_mod, make_tensor
        finally:
            sys.modules.pop("models.clip", None)
    else:
        clip_mod = importlib.import_module("models.clip")

        def make_tensor(rows: list[list[float]]):
            return real_torch.tensor(rows, dtype=real_torch.float32)

        yield clip_mod, make_tensor


def _make_png_bytes() -> bytes:
    buf = io.BytesIO()
    Image.new("RGB", (8, 8), color=(12, 34, 56)).save(buf, format="PNG")
    return buf.getvalue()


def test_extract_features_accepts_raw_tensor(clip_env):
    clip, make_tensor = clip_env
    tensor = make_tensor([[3.0, 4.0]])
    assert clip._extract_features(tensor) is tensor


def test_extract_features_accepts_output_with_pooler_output(clip_env):
    clip, make_tensor = clip_env
    pooled = make_tensor([[3.0, 4.0]])
    output = types.SimpleNamespace(last_hidden_state=make_tensor([[9.0, 9.0]]), pooler_output=pooled)
    assert clip._extract_features(output) is pooled


def test_extract_features_accepts_tuple_fallback(clip_env):
    clip, make_tensor = clip_env
    hidden = make_tensor([[9.0, 9.0]])
    pooled = make_tensor([[3.0, 4.0]])
    assert clip._extract_features((hidden, pooled)) is pooled


def test_extract_features_rejects_unknown_or_non_tensor_outputs(clip_env):
    clip, make_tensor = clip_env
    hidden = make_tensor([[9.0, 9.0]])
    with pytest.raises(TypeError, match="Unsupported SigLIP2 feature output type"):
        clip._extract_features(types.SimpleNamespace(pooler_output=None))
    with pytest.raises(TypeError, match="Unsupported SigLIP2 feature output type"):
        clip._extract_features(types.SimpleNamespace(pooler_output="not-a-tensor"))
    with pytest.raises(TypeError, match="Unsupported SigLIP2 feature output type"):
        clip._extract_features((hidden, None))


@pytest.mark.asyncio
async def test_embed_image_and_text_with_v5_pooled_output(clip_env, monkeypatch):
    clip, make_tensor = clip_env
    pooled = make_tensor([[3.0, 4.0]])

    class _FakeModel:
        def get_image_features(self, **kwargs):
            return types.SimpleNamespace(last_hidden_state=make_tensor([[1.0, 0.0]]), pooler_output=pooled)

        def get_text_features(self, **kwargs):
            return types.SimpleNamespace(last_hidden_state=make_tensor([[0.0, 1.0]]), pooler_output=pooled)

    def _fake_processor(**kwargs):
        return {"pixel_values": "stub"} if "images" in kwargs else {"input_ids": "stub"}

    async def _fake_get_clip():
        return _FakeModel(), _fake_processor

    monkeypatch.setattr(clip, "get_clip", _fake_get_clip)

    img_vec = await clip.embed_image(_make_png_bytes())
    txt_vec = await clip.embed_text("mountain trail")

    assert len(img_vec) == 2
    assert math.isclose(img_vec[0], 0.6, rel_tol=1e-5)
    assert math.isclose(img_vec[1], 0.8, rel_tol=1e-5)
    assert math.isclose(txt_vec[0], 0.6, rel_tol=1e-5)
    assert math.isclose(txt_vec[1], 0.8, rel_tol=1e-5)


@pytest.mark.asyncio
@pytest.mark.parametrize("query", ["Berghütte", "BERGHÜTTE", "Berghu\u0308tte"])
async def test_embed_text_uses_the_spelling_the_model_was_trained_on(clip_env, monkeypatch, query):
    clip, make_tensor = clip_env
    seen = []

    class _FakeModel:
        def get_text_features(self, **kwargs):
            return make_tensor([[3.0, 4.0]])

    def _fake_processor(**kwargs):
        seen.extend(kwargs["text"])
        return {"input_ids": "stub"}

    async def _fake_get_clip():
        return _FakeModel(), _fake_processor

    monkeypatch.setattr(clip, "get_clip", _fake_get_clip)
    await clip.embed_text(query)

    assert seen == ["berghütte"]


@pytest.mark.asyncio
async def test_embed_video_bytes_with_v5_pooled_output(clip_env, monkeypatch):
    clip, make_tensor = clip_env
    pooled = make_tensor([[3.0, 4.0]])

    class _FakeModel:
        def get_image_features(self, **kwargs):
            return types.SimpleNamespace(last_hidden_state=make_tensor([[1.0, 0.0]]), pooler_output=pooled)

    def _fake_processor(**kwargs):
        return {"pixel_values": "stub"}

    async def _fake_get_clip():
        return _FakeModel(), _fake_processor

    def _fake_subprocess_run(cmd, **kwargs):
        if cmd[0] == "ffprobe":
            return subprocess.CompletedProcess(cmd, 0, stdout=b'{"format": {"duration": "12.0"}}', stderr=b"")
        # ffmpeg writes the requested frame JPEG path (argument before -hide_banner)
        out_path = cmd[cmd.index("-q:v") + 2]
        Image.new("RGB", (8, 8), color=(30, 60, 90)).save(out_path, format="JPEG")
        return subprocess.CompletedProcess(cmd, 0, stdout=b"", stderr=b"")

    monkeypatch.setattr(clip, "get_clip", _fake_get_clip)
    monkeypatch.setattr(clip.subprocess, "run", _fake_subprocess_run)

    vec = await clip.embed_video_bytes(b"fake-mp4-bytes", num_frames=2)
    assert len(vec) == 2
    assert math.isclose(vec[0], 0.6, rel_tol=1e-5)
    assert math.isclose(vec[1], 0.8, rel_tol=1e-5)


@pytest.mark.asyncio
async def test_embed_video_bytes_falls_back_on_malformed_ffprobe_json(clip_env, monkeypatch):
    clip, make_tensor = clip_env
    pooled = make_tensor([[3.0, 4.0]])
    ffmpeg_offsets: list[str] = []

    class _FakeModel:
        def get_image_features(self, **kwargs):
            return types.SimpleNamespace(pooler_output=pooled)

    async def _fake_get_clip():
        return _FakeModel(), lambda **kwargs: {"pixel_values": "stub"}

    def _fake_subprocess_run(cmd, **kwargs):
        if cmd[0] == "ffprobe":
            return subprocess.CompletedProcess(cmd, 0, stdout=b"not-valid-json", stderr=b"")
        ffmpeg_offsets.append(cmd[cmd.index("-ss") + 1])
        out_path = cmd[cmd.index("-q:v") + 2]
        Image.new("RGB", (8, 8), color=(30, 60, 90)).save(out_path, format="JPEG")
        return subprocess.CompletedProcess(cmd, 0, stdout=b"", stderr=b"")

    monkeypatch.setattr(clip, "get_clip", _fake_get_clip)
    monkeypatch.setattr(clip.subprocess, "run", _fake_subprocess_run)

    vec = await clip.embed_video_bytes(b"fake-mp4-bytes", num_frames=3)
    assert ffmpeg_offsets == ["0.0"]
    assert math.isclose(vec[0], 0.6, rel_tol=1e-5)
    assert math.isclose(vec[1], 0.8, rel_tol=1e-5)


@pytest.mark.parametrize("command", ["ffprobe", "ffmpeg"])
@pytest.mark.asyncio
async def test_video_commands_have_owned_bounded_timeout(clip_env, monkeypatch, command):
    clip, _ = clip_env
    input_paths = []

    async def fake_get_clip():
        return None, None

    def fake_run(args, **kwargs):
        assert kwargs["timeout"] == clip._VIDEO_COMMAND_TIMEOUT_SECONDS
        assert kwargs["stdin"] == subprocess.DEVNULL
        input_paths.append(Path(args[-1] if args[0] == "ffprobe" else args[args.index("-i") + 1]))
        if args[0] == command:
            raise subprocess.TimeoutExpired(args, kwargs["timeout"])
        return subprocess.CompletedProcess(args, 0, stdout=b'{"format":{"duration":12}}')

    monkeypatch.setattr(clip, "get_clip", fake_get_clip)
    monkeypatch.setattr(clip.subprocess, "run", fake_run)
    with pytest.raises(TimeoutError, match=f"{command} timed out"):
        await clip.embed_video_bytes(b"synthetic-video", num_frames=3)
    assert len(input_paths) == (1 if command == "ffprobe" else 2)
    assert all(not path.parent.exists() for path in input_paths)


@pytest.mark.asyncio
async def test_cancelled_video_waits_for_current_command_and_starts_no_next_command(clip_env, monkeypatch):
    clip, _ = clip_env
    started, release = asyncio.Event(), threading.Event()
    calls = []
    loop = asyncio.get_running_loop()

    async def fake_get_clip():
        return None, None

    def fake_run(args, **kwargs):
        calls.append(args[0])
        assert args[0] == "ffprobe", "cancellation must prevent the next command"
        assert kwargs["timeout"] == clip._VIDEO_COMMAND_TIMEOUT_SECONDS
        loop.call_soon_threadsafe(started.set)
        assert release.wait(5), "the fixture did not release its owned command"
        return subprocess.CompletedProcess(args, 0, stdout=b'{"format":{"duration":12}}')

    monkeypatch.setattr(clip, "get_clip", fake_get_clip)
    monkeypatch.setattr(clip.subprocess, "run", fake_run)

    worker = asyncio.create_task(clip.embed_video_bytes(b"synthetic-video", num_frames=3))
    try:
        await asyncio.wait_for(started.wait(), 2)
        for _ in range(2):
            worker.cancel()
            await asyncio.sleep(0)
            assert not worker.done(), "native cleanup detached on cancellation"
        release.set()
        with pytest.raises(asyncio.CancelledError):
            await asyncio.wait_for(worker, 2)
        assert calls == ["ffprobe"]
    finally:
        release.set()
        await asyncio.gather(worker, return_exceptions=True)


@pytest.mark.asyncio
async def test_embeddings_run_off_the_event_loop_thread(clip_env, monkeypatch):
    clip, make_tensor = clip_env
    pooled = make_tensor([[3.0, 4.0]])
    loop_thread = threading.get_ident()
    feature_threads: list[int] = []
    ffmpeg_threads: list[int] = []

    class _FakeModel:
        def get_image_features(self, **kwargs):
            feature_threads.append(threading.get_ident())
            return types.SimpleNamespace(pooler_output=pooled)

        def get_text_features(self, **kwargs):
            feature_threads.append(threading.get_ident())
            return types.SimpleNamespace(pooler_output=pooled)

    async def _fake_get_clip():
        return _FakeModel(), lambda **kwargs: {"stub": "stub"}

    def _fake_subprocess_run(cmd, **kwargs):
        ffmpeg_threads.append(threading.get_ident())
        if cmd[0] == "ffprobe":
            return subprocess.CompletedProcess(cmd, 0, stdout=b'{"format": {"duration": "12.0"}}', stderr=b"")
        out_path = cmd[cmd.index("-q:v") + 2]
        Image.new("RGB", (8, 8), color=(30, 60, 90)).save(out_path, format="JPEG")
        return subprocess.CompletedProcess(cmd, 0, stdout=b"", stderr=b"")

    monkeypatch.setattr(clip, "get_clip", _fake_get_clip)
    monkeypatch.setattr(clip.subprocess, "run", _fake_subprocess_run)

    await clip.embed_image(_make_png_bytes())
    await clip.embed_text("mountain trail")
    await clip.embed_video_bytes(b"fake-mp4-bytes", num_frames=1)

    assert len(feature_threads) == 3
    assert len(ffmpeg_threads) == 2
    assert loop_thread not in feature_threads
    assert loop_thread not in ffmpeg_threads


@pytest.mark.asyncio
async def test_concurrent_embeddings_run_one_at_a_time(clip_env, monkeypatch):
    clip, make_tensor = clip_env
    pooled = make_tensor([[3.0, 4.0]])
    active = 0
    max_active = 0
    counter_lock = threading.Lock()

    class _SlowModel:
        def get_image_features(self, **kwargs):
            nonlocal active, max_active
            with counter_lock:
                active += 1
                max_active = max(max_active, active)
            time.sleep(0.05)
            with counter_lock:
                active -= 1
            return types.SimpleNamespace(pooler_output=pooled)

    async def _fake_get_clip():
        return _SlowModel(), lambda **kwargs: {"pixel_values": "stub"}

    monkeypatch.setattr(clip, "get_clip", _fake_get_clip)

    await asyncio.gather(*(clip.embed_image(_make_png_bytes()) for _ in range(3)))

    assert max_active == 1


def test_jxl_plugin_side_effect_import_sets_flag(clip_env, monkeypatch):
    clip, _ = clip_env
    try:
        with monkeypatch.context() as mp:
            fake_jxl = types.ModuleType("pillow_jxl")
            mp.setitem(sys.modules, "pillow_jxl", fake_jxl)
            reloaded = importlib.reload(clip)
            assert reloaded._jxl_available is True

        with monkeypatch.context() as mp:
            mp.delitem(sys.modules, "pillow_jxl", raising=False)
            real_import = importlib.import_module

            def _missing_jxl(name, *args, **kwargs):
                if name == "pillow_jxl":
                    raise ImportError("no pillow_jxl")
                return real_import(name, *args, **kwargs)

            mp.setattr(importlib, "import_module", _missing_jxl)
            reloaded = importlib.reload(clip)
            assert reloaded._jxl_available is False
    finally:
        # Restore module state so real-torch sessions never observe mutated flags.
        importlib.reload(clip)
