"""Unit tests for services/ml/models/clip.py SigLIP2 feature extraction.

Covers both transformers v4 (raw Tensor return) and transformers v5
(BaseModelOutputWithPooling with ``pooler_output``) for ``embed_image`` and
``embed_text``.
"""
from __future__ import annotations

import contextlib
import io
import math
import sys
import types
from types import SimpleNamespace

import numpy as np
import pytest
from PIL import Image

try:
    import torch  # noqa: F401
    _HAS_TORCH = True
except ImportError:
    _HAS_TORCH = False

    class _FakeTensor:
        def __init__(self, data):
            self._arr = np.asarray(data, dtype=np.float32)

        def cpu(self):
            return self

        def tolist(self):
            return self._arr.tolist()

        def __getitem__(self, idx):
            val = self._arr[idx]
            if isinstance(val, np.ndarray):
                return _FakeTensor(val)
            return val

    def _fake_normalize(tensor, p=2, dim=-1):
        arr = tensor._arr
        norm = np.linalg.norm(arr, ord=p, axis=dim, keepdims=True)
        return _FakeTensor(arr / norm)

    _torch_mod = types.ModuleType("torch")
    _torch_mod.Tensor = _FakeTensor
    _torch_mod.no_grad = contextlib.nullcontext
    _torch_mod.from_numpy = lambda arr: _FakeTensor(arr)

    _nn_mod = types.ModuleType("torch.nn")
    _fn_mod = types.ModuleType("torch.nn.functional")
    _fn_mod.normalize = _fake_normalize
    _nn_mod.functional = _fn_mod
    _torch_mod.nn = _nn_mod

    sys.modules["torch"] = _torch_mod
    sys.modules["torch.nn"] = _nn_mod
    sys.modules["torch.nn.functional"] = _fn_mod

import torch  # noqa: E402
from models import clip  # noqa: E402


def _make_tensor(rows: list[list[float]]):
    if _HAS_TORCH:
        return torch.tensor(rows, dtype=torch.float32)
    return torch.Tensor(rows)


def _make_png_bytes() -> bytes:
    buf = io.BytesIO()
    Image.new("RGB", (8, 8), color=(12, 34, 56)).save(buf, format="PNG")
    return buf.getvalue()


def test_extract_features_accepts_raw_tensor():
    tensor = _make_tensor([[3.0, 4.0]])
    assert clip._extract_features(tensor) is tensor


def test_extract_features_accepts_output_with_pooler_output():
    pooled = _make_tensor([[3.0, 4.0]])
    output = SimpleNamespace(last_hidden_state=_make_tensor([[9.0, 9.0]]), pooler_output=pooled)
    assert clip._extract_features(output) is pooled


def test_extract_features_accepts_tuple_fallback():
    hidden = _make_tensor([[9.0, 9.0]])
    pooled = _make_tensor([[3.0, 4.0]])
    assert clip._extract_features((hidden, pooled)) is pooled


def test_extract_features_rejects_unknown_output():
    with pytest.raises(TypeError, match="Unsupported SigLIP2 feature output type"):
        clip._extract_features(SimpleNamespace(pooler_output=None))


@pytest.mark.asyncio
async def test_embed_image_and_text_with_v5_pooled_output(monkeypatch):
    pooled = _make_tensor([[3.0, 4.0]])

    class _FakeModel:
        def get_image_features(self, **kwargs):
            return SimpleNamespace(last_hidden_state=_make_tensor([[1.0, 0.0]]), pooler_output=pooled)

        def get_text_features(self, **kwargs):
            return SimpleNamespace(last_hidden_state=_make_tensor([[0.0, 1.0]]), pooler_output=pooled)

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
