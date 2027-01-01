"""Run the real supervisor against a controllable graphics process and a tiny CPU model."""

import asyncio
import signal
import sys
from types import SimpleNamespace

import numpy as np
import pytest

from models import gpu_check, image_process, isolated, model_process, onnx_model
from models.image_process import ImageProcess
from models.onnx_model import RGB_BYTES
from tests.test_clip import tiny_model

FRAME = bytes(RGB_BYTES)
# Only replace the card driver. Exercise actual pipe reads, cancellation,
# process death and replacement without a card or a large model in CI.
DRIVER = r"""
import os, signal, sys
from pathlib import Path
action, refs, frame_size = sys.argv[1:]
def send(data):
    sys.stdout.buffer.write(data)
    sys.stdout.buffer.flush()
if action == 'access':
    send(b'Eaccess\n')
    sys.exit(1)
if action == 'start':
    os.kill(os.getpid(), signal.SIGSTOP)
send(b'RTest Card\n')
first, second = [Path(refs + str(i)).read_bytes() for i in range(2)]
i = 0
while sys.stdin.buffer.read(int(frame_size)):
    i += 1
    if (i == 2 and action == 'slow') or (i == 4 and action == 'hang'):
        os.kill(os.getpid(), signal.SIGSTOP)
    if i == 4 and action == 'crash':
        os.kill(os.getpid(), signal.SIGKILL)
    if i == 3 and action == 'memory':
        send(b'Ememory\n')
        break
    if (i == 4 and action == 'invalid') or (i == 1 and action == 'zero'):
        send(b'V' + bytes(len(first)))
    else:
        send(b'V' + (second if i == 2 and action != 'wrong' else first))
"""


@pytest.fixture
async def card(tmp_path, monkeypatch):
    create = asyncio.create_subprocess_exec
    for i, vector in enumerate(gpu_check.REFERENCE):
        (tmp_path / f"ref{i}").write_bytes(vector.astype(np.float32).tobytes())
    driver = SimpleNamespace(action="ok", starts=0, now=1000.0)

    async def launch(*args, **kwargs):
        if args[-1]:
            driver.starts += 1
            args = (sys.executable, "-I", "-c", DRIVER, driver.action, str(tmp_path / "ref"), str(RGB_BYTES))
        return await create(*args, **kwargs)

    monkeypatch.setattr(model_process, "monotonic", lambda: driver.now)
    monkeypatch.setattr(asyncio, "create_subprocess_exec", launch)
    model = ImageProcess(tiny_model(tmp_path), "/dev/dri/renderD128")
    try:
        yield model, driver
    finally:
        await model.close()
        await model.files.close()


def test_assignment_requires_the_full_compute_graph():
    def graph(provider, operations):
        return SimpleNamespace(ep_name=provider, get_nodes=lambda: [SimpleNamespace(op_type=op) for op in operations])

    graphs = [graph("gpu", ["MatMul"] * 222 + ["Conv", "Gemm"]), graph("cpu", ["Slice", "Gather", "Concat"])]
    model = SimpleNamespace(get_provider_graph_assignment_info=lambda: graphs)
    onnx_model._check_assignment(model, "gpu")
    graphs.append(graph("cpu", ["MatMul"]))
    with pytest.raises(ValueError):
        onnx_model._check_assignment(model, "gpu")
    graphs.clear()
    with pytest.raises(ValueError):
        onnx_model._check_assignment(model, "gpu")


@pytest.mark.parametrize(
    ("exc", "reason"),
    [
        (PermissionError(), b"access"),
        (ValueError(), b"check"),
        (RuntimeError("VK_ERROR_OUT_OF_DEVICE_MEMORY"), b"memory"),
        (RuntimeError("Failed to create GPU buffer"), b"memory"),
        (RuntimeError("Memory allocation failed"), b"memory"),
        (RuntimeError("private"), b"unknown"),
    ],
)
def test_driver_errors_are_codes(exc, reason):
    assert isolated.failure(exc) == reason


@pytest.mark.parametrize(
    ("action", "reason"),
    [("access", "access"), ("start", "slow"), ("slow", "slow"), ("zero", "check"), ("wrong", "check")],
)
async def test_failed_check_uses_cpu_for_same_photo(card, monkeypatch, action, reason):
    model, driver = card
    driver.action = action
    monkeypatch.setattr(image_process, "GPU_CHECK_SECONDS", 0.05)
    if action == "start":
        monkeypatch.setattr(image_process, "START_SECONDS", 2)
    async with model.photo():
        assert model.status() == {"state": "cpu", "reason": reason}
        assert (await model.embed([FRAME]))[0] < 0
    assert await model.before_fetch()
    driver.action = "ok"
    driver.now += 86400
    async with model.photo():
        assert model.status()["state"] == ("cpu" if reason == "check" else "gpu")


@pytest.mark.parametrize(
    ("action", "reason"),
    [("crash", "crash"), ("hang", "slow"), ("invalid", "check"), ("memory", "memory")],
)
async def test_failed_photo_never_changes_device_mid_attempt(card, monkeypatch, action, reason):
    import main

    model, driver = card
    driver.action = action
    monkeypatch.setattr(image_process, "GPU_FRAME_SECONDS", 0.2)
    with pytest.raises((asyncio.IncompleteReadError, ValueError, TimeoutError, model_process.CardError)):
        async with model.photo():
            assert model.status() == {"state": "gpu", "name": "Test Card"}
            child = model.process
            await model.embed([FRAME, FRAME])
    assert child.returncode is not None
    assert model.status() == {"state": "idle", "reason": reason}
    assert (await main.livez())["status"] == "ok"
    driver.now += 59
    assert not await model.before_fetch()
    driver.now += 1
    assert await model.before_fetch()
    async with model.photo():
        assert model.status() == {"state": "cpu", "reason": reason}
        assert (await model.embed([FRAME]))[0] < 0


async def test_a_wait_outside_the_calculation_never_blames_the_card(card):
    # The database pool, a download or reading a video can time out, too.
    model, driver = card
    with pytest.raises(TimeoutError):
        async with model.photo():
            child = model.process
            async with asyncio.timeout(0):
                await asyncio.Event().wait()
    assert child.returncode is None
    assert await model.before_fetch()
    async with model.photo():
        assert model.process is child
        assert model.status() == {"state": "gpu", "name": "Test Card"}
        await model.embed([FRAME])
    assert driver.starts == 1


async def test_waits_increase_until_a_real_photo_succeeds(card):
    model, driver = card
    driver.action = "memory"
    for delay in (900, 3600, 7200, 14400, 14400, 900):
        async with model.photo():
            assert model.status()["state"] == "gpu"
            with pytest.raises(model_process.CardError):
                await model.embed([FRAME])
        driver.now += delay - 1
        async with model.photo():
            assert model.status() == {"state": "cpu", "reason": "memory"}
            await model.embed([FRAME])
        driver.now += 1
        if driver.starts == 5:
            driver.action = "ok"
            async with model.photo():
                assert model.status()["state"] == "gpu"
                await model.embed([FRAME])
            await model.close()
            driver.action = "memory"
    assert driver.starts == 7


async def test_stuck_cpu_prevents_switch_back_to_card(card, monkeypatch):
    model, driver = card
    monkeypatch.setattr(model_process, "STOP_SECONDS", 0.01)
    async with model.photo(force_cpu=True):
        child = model.process
        stuck = model.process = SimpleNamespace(kill=child.kill, wait=asyncio.Event().wait, returncode=None)
    async with model.photo():
        assert model.status() == {"state": "cpu", "reason": "crash"}
        assert (await model.embed([FRAME]))[0] < 0
    await asyncio.wait_for(child.wait(), 2)
    assert driver.starts == 0
    stuck.returncode = -signal.SIGKILL
    async with model.photo():
        assert model.status()["state"] == "gpu"


async def test_stuck_process_without_a_card_never_mentions_one(card, monkeypatch):
    model, driver = card
    model.device = ""
    monkeypatch.setattr(model_process, "STOP_SECONDS", 0.01)
    async with model.photo():
        child = model.process
        model.process = SimpleNamespace(kill=child.kill, wait=asyncio.Event().wait, returncode=None)
    await model.close()
    await asyncio.wait_for(child.wait(), 2)
    assert model.status() == {"state": "idle"}
    async with model.photo():
        assert model.status() == {"state": "cpu"}
    assert driver.starts == 0


async def test_stuck_card_allows_only_a_cpu_replacement(card, monkeypatch):
    model, driver = card
    monkeypatch.setattr(model_process, "STOP_SECONDS", 0.01)
    for device in ("gpu", "cpu"):
        async with model.photo():
            assert model.status()["state"] == device
            child = model.process
            model.process = SimpleNamespace(kill=child.kill, wait=asyncio.Event().wait, returncode=None)
        await model.close()
        await asyncio.wait_for(child.wait(), 2)
        assert child.returncode == -signal.SIGKILL
        driver.now += 86400
    assert not await model.before_fetch()
    assert model.status()["state"] == "failed"
    assert driver.starts == 1


@pytest.mark.parametrize("delivery", [2, 3])
async def test_another_container_with_a_warm_card_runs_redelivery_on_cpu(card, concurrent_pool, monkeypatch, delivery):
    import nats_photo
    from models import clip
    from tests.conftest import seed_user
    from tests.test_photo_embedding_jobs import add_photo, process, successful_download

    model, driver = card
    pool = concurrent_pool
    async with pool.acquire() as conn:
        user = await seed_user(conn)
        await conn.execute("INSERT INTO user_enrichment_settings (user_id) VALUES ($1) ON CONFLICT DO NOTHING", user)

    async def embed(_):
        return await nats_photo.image_model.embed([FRAME, FRAME])

    monkeypatch.setattr(clip, "embed_image", embed)
    try:
        photo = await add_photo(pool, user)
        driver.action = "invalid"
        monkeypatch.setattr(nats_photo, "image_model", model)
        first = await process(pool, photo, successful_download)
        assert (first.acked, first.naked) == (0, 1)
        query = "SELECT clip_embedding::text FROM activity_photos WHERE id=$1"
        assert await pool.fetchval(query, photo["photo_id"]) is None
        peer = ImageProcess(model.files, model.device)
        driver.action = "ok"
        monkeypatch.setattr(nats_photo, "image_model", peer)
        try:
            async with peer.photo():
                assert peer.status()["state"] == "gpu"
            again = await process(pool, photo, successful_download, delivery=delivery)
            assert (again.acked, again.naked) == (1, 0)
            assert peer.status() == {"state": "cpu", "reason": "redelivery"}
            assert (await pool.fetchval(query, photo["photo_id"])).startswith("[-")
            async with peer.photo():
                assert peer.status()["state"] == "gpu"
        finally:
            await peer.close()
    finally:
        await pool.execute("DELETE FROM background_jobs WHERE user_id=$1", user)
        await pool.execute("DELETE FROM users WHERE id=$1", user)
