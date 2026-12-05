"""Model loading in models/tsfm.py runs off the event loop and degrades to None."""

from __future__ import annotations

import threading

import pytest

from models import tsfm


@pytest.fixture(autouse=True)
def _reset_models(monkeypatch):
    for name in ("_tspulse", "_ttm", "_chronos"):
        monkeypatch.setattr(tsfm, name, None)


@pytest.mark.asyncio
@pytest.mark.parametrize(
    ("getter", "loader"),
    [("get_tspulse", "_load_tspulse"), ("get_ttm", "_load_ttm"), ("get_chronos", "_load_chronos")],
)
async def test_loader_runs_off_the_event_loop_thread_and_is_cached(monkeypatch, getter, loader):
    loop_thread = threading.get_ident()
    calls: list[int] = []
    sentinel = object()

    def _fake_load():
        calls.append(threading.get_ident())
        return sentinel

    monkeypatch.setattr(tsfm, loader, _fake_load)

    assert await getattr(tsfm, getter)() is sentinel
    assert await getattr(tsfm, getter)() is sentinel
    assert len(calls) == 1
    assert calls[0] != loop_thread


@pytest.mark.asyncio
@pytest.mark.parametrize(
    ("getter", "loader"),
    [("get_tspulse", "_load_tspulse"), ("get_ttm", "_load_ttm"), ("get_chronos", "_load_chronos")],
)
async def test_loader_failure_returns_none(monkeypatch, getter, loader):
    def _failing_load():
        raise RuntimeError("model download failed")

    monkeypatch.setattr(tsfm, loader, _failing_load)

    assert await getattr(tsfm, getter)() is None
