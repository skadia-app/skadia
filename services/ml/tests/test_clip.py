"""Photo search preprocessing and native inference with tiny local models."""

import asyncio
import errno
import hashlib
import importlib
import io
import os
import select
import signal
import subprocess
import sys
import threading
import types
from pathlib import Path

import numpy as np
import pytest
from fastapi import HTTPException
from onnx import TensorProto, helper, numpy_helper
from PIL import Image
from tokenizers import Tokenizer, models

from api.embed import TextEmbedRequest, embed_text_endpoint
from models import clip, image_process, model_process, onnx_model
from models.image_process import ImageProcess, normalized
from models.model_files import TEXT, TOKENIZER, VISION, ModelFiles
from models.onnx_model import DIM, RGB_BYTES

# Positions in the model input, used to detect swapped colors or axes.
SAMPLES = np.random.default_rng(1).choice(RGB_BYTES, DIM, replace=False)


def tiny_model(directory, *, text=False, samples=False):
    # Broadcast the input mean. Black and white have opposite signs, so
    # averaging their normalized vectors produces an invalid zero vector.
    # With samples, return the input values at the fixed positions instead.
    name, src, dest = (TEXT, "input_ids", "text_embeds") if text else (VISION, "pixel_values", "image_embeds")
    dtype, shape = (TensorProto.INT64, [1, 64]) if text else (TensorProto.FLOAT, [1, 3, 384, 384])
    nodes = [
        helper.make_node("Cast", [src], ["values"], to=TensorProto.FLOAT),
        helper.make_node("ReduceMean", ["values"], ["mean"], keepdims=0),
        helper.make_node("Expand", ["mean", "size"], [dest]),
    ]
    if samples:
        nodes = [
            helper.make_node("Flatten", [src], ["flat"]),
            helper.make_node("Gather", ["flat", "samples"], [dest], axis=1),
        ]
    graph = helper.make_graph(
        nodes,
        "synthetic",
        [helper.make_tensor_value_info(src, dtype, shape)],
        [helper.make_tensor_value_info(dest, TensorProto.FLOAT, [1, DIM])],
        [
            numpy_helper.from_array(np.array([1, DIM], dtype=np.int64), name="size"),
            numpy_helper.from_array(SAMPLES.astype(np.int64), name="samples"),
        ],
    )
    data = helper.make_model(graph, ir_version=9, opset_imports=[helper.make_opsetid("", 18)]).SerializeToString()
    (directory / name).write_bytes(data)
    files = {name: (len(data), hashlib.sha256(data).hexdigest())}
    if text:
        tokenizer = Tokenizer(models.WordLevel({"unknown": 1, "berghütte": 2}, unk_token="unknown"))
        tokenizer.save(str(directory / TOKENIZER))
        data = (directory / TOKENIZER).read_bytes()
        files[TOKENIZER] = (len(data), hashlib.sha256(data).hexdigest())
    return ModelFiles(directory, files, "http://127.0.0.1:1")


@pytest.fixture
async def worker(tmp_path, monkeypatch):
    process = ImageProcess(tiny_model(tmp_path))
    monkeypatch.setattr(clip, "image_model", process)
    try:
        yield process
    finally:
        await process.close()
        await process.files.close()


@pytest.mark.parametrize("bad", [np.zeros(DIM), np.ones(DIM - 1), np.full(DIM, np.inf), np.full(DIM, np.nan)])
def test_invalid_vectors(bad):
    with pytest.raises(ValueError):
        normalized(bad)


async def test_model_receives_colors_and_positions_unchanged(tmp_path, monkeypatch):
    process = ImageProcess(tiny_model(tmp_path, samples=True))
    monkeypatch.setattr(clip, "image_model", process)
    pixels = np.random.default_rng(2).integers(0, 256, (384, 384, 3), dtype=np.uint8)
    data = io.BytesIO()
    Image.fromarray(pixels).save(data, format="PNG")
    channel, row, column = np.unravel_index(SAMPLES, (3, 384, 384))
    expected = pixels[row, column, channel] / 127.5 - 1
    try:
        async with process.photo():
            result = await clip.embed_image(data.getvalue())
    finally:
        await process.close()
        await process.files.close()
    assert result == pytest.approx(expected / np.linalg.norm(expected), abs=1e-6)


def test_resize_is_bilinear_and_ignores_the_aspect_ratio():
    # Two columns in red and blue, two rows with and without green.
    source = np.array([[[200, 0, 0], [0, 0, 100]], [[200, 80, 0], [0, 80, 100]]], dtype=np.uint8)
    source = source.repeat(3, axis=0)
    pixels = np.frombuffer(clip._pixels(Image.fromarray(source)), np.uint8).reshape(384, 384, 3)
    assert pixels[0, 0].tolist() == [200, 0, 0]
    assert pixels[383, 383].tolist() == [0, 80, 100]
    # A quarter of the way between both pixel centers. Other filters differ by 10 or more.
    np.testing.assert_allclose(pixels[0, 144], [150, 0, 25], atol=1)
    np.testing.assert_allclose(pixels[383, 239], [50, 80, 75], atol=1)


@pytest.mark.parametrize(
    ("mode", "color", "file_format", "expected"),
    [
        ("RGBA", (200, 100, 50, 10), "PNG", (200, 100, 50)),
        ("L", 90, "PNG", (90, 90, 90)),
        ("P", 0, "PNG", (200, 100, 50)),
        ("CMYK", (0, 255, 255, 0), "TIFF", (255, 0, 0)),
        ("RGB", (200, 100, 50), "HEIF", (200, 100, 50)),
        ("RGB", (200, 100, 50), "JXL", (200, 100, 50)),
    ],
)
def test_photo_formats_become_rgb(mode, color, file_format, expected):
    Image.init()
    if file_format not in Image.SAVE:
        pytest.skip(f"{file_format} is not available")
    image = Image.new(mode, (64, 48), color)
    if mode == "P":
        image.putpalette([200, 100, 50])
    data = io.BytesIO()
    image.save(data, format=file_format)
    pixels = np.frombuffer(clip._decode(data.getvalue()), np.uint8).reshape(384, 384, 3)
    np.testing.assert_allclose(pixels, np.broadcast_to(expected, pixels.shape), atol=3 if mode == "RGB" else 0)


@pytest.mark.parametrize("query", ["Berghütte", "BERGHÜTTE", "Berghu\u0308tte"])
def test_query_spelling_and_padding(query):
    def encode(text):
        assert text == "berghütte"
        return types.SimpleNamespace(ids=[5, 1])

    ids = clip._input_ids(types.SimpleNamespace(encode=encode), query)
    assert ids.tolist() == [[5, 1] + [0] * 62]
    assert ids.dtype == np.int64


def test_query_truncation():
    ids = clip._input_ids(types.SimpleNamespace(encode=lambda _: types.SimpleNamespace(ids=list(range(100)))), "long")
    assert ids.tolist() == [list(range(63)) + [1]]


async def test_text_files_are_local_or_request_returns_immediately(tmp_path, monkeypatch):
    files = tiny_model(tmp_path, text=True)
    data = (tmp_path / TEXT).read_bytes()
    (tmp_path / TEXT).unlink()
    waiting = asyncio.Event()

    async def blocked():
        waiting.set()
        await asyncio.Event().wait()

    monkeypatch.setattr(files, "_install", blocked)
    monkeypatch.setattr(clip, "text_files", files)
    monkeypatch.setattr(clip, "text_model", clip.TextModel())
    query = TextEmbedRequest(text="BERGHÜTTE")
    assert clip.text_status() == {"state": "unused"}
    with pytest.raises(HTTPException) as exc:
        await asyncio.wait_for(embed_text_endpoint(query), 1)
    assert exc.value.status_code == 503
    await asyncio.wait_for(waiting.wait(), 1)
    assert clip.text_status() == {"state": "loading"}
    await files.close()
    (tmp_path / TEXT).write_bytes(data)
    result = await embed_text_endpoint(query)
    assert result.dim == DIM
    assert np.linalg.norm(result.embedding) == pytest.approx(1)
    assert clip.text_status() == {"state": "ready"}


async def test_image_process_sleeps_only_between_photos(worker, monkeypatch):
    monkeypatch.setattr(model_process, "IDLE_SECONDS", 0.05)
    monkeypatch.setenv("DATABASE_URL", "synthetic")
    monkeypatch.setenv("NATS_URL", "synthetic")
    assert worker.status() == {"state": "idle"}
    async with worker.photo():
        process = worker.process
        assert worker.status() == {"state": "cpu"}
        if sys.platform == "linux":
            assert b"synthetic" not in Path(f"/proc/{process.pid}/environ").read_bytes()
        await asyncio.sleep(0.1)
        data = io.BytesIO()
        Image.new("RGB", (3, 4)).save(data, format="PNG")
        result = await clip.embed_image(data.getvalue())
        assert len(result) == DIM and np.linalg.norm(result) == pytest.approx(1)
        assert result[0] < 0
    await asyncio.wait_for(process.wait(), 3)
    assert worker.status() == {"state": "idle"}
    async with worker.photo():
        assert worker.process.pid != process.pid
        assert (await worker.embed([bytes([255]) * RGB_BYTES]))[0] > 0
    active = worker.process
    await worker.close()
    assert active.returncode is not None


async def test_each_frame_and_video_mean_are_checked(worker):
    async with worker.photo():
        with pytest.raises(ValueError, match="length"):
            await worker.embed([bytes(RGB_BYTES), bytes([255]) * RGB_BYTES])
    assert worker.process is None
    async with worker.photo():
        with pytest.raises(ValueError, match="length"):
            await worker.embed([bytes(RGB_BYTES), bytes([0, 255]) * (RGB_BYTES // 2)])


async def test_crash_hang_pause_and_recovery(worker, monkeypatch):
    for attempt in range(3):
        async with worker.photo():
            child = worker.process
            child.send_signal(signal.SIGSTOP)
            task = asyncio.create_task(worker.embed([bytes(RGB_BYTES)] * 2))
            await asyncio.sleep(0.025)
            assert not task.done()
            if attempt == 0:
                child.kill()
                with pytest.raises((asyncio.IncompleteReadError, ConnectionError)):
                    await asyncio.wait_for(task, 2)
            else:
                with pytest.raises(TimeoutError):
                    await asyncio.wait_for(task, 0.05)
            assert child.returncode is not None
        assert worker.accepting == (attempt < 2)
    assert worker.status() == {"state": "failed", "reason": "runtime"}
    assert not await worker.before_fetch()
    monkeypatch.setattr(model_process, "monotonic", lambda: worker._retry_at + 1)
    assert await worker.before_fetch()
    async with worker.photo():
        await worker.embed([bytes(RGB_BYTES)])
    assert worker.accepting and worker._failures == 0


async def test_start_timeout_pauses_and_reaps(worker, monkeypatch):
    monkeypatch.setattr(image_process, "START_SECONDS", 0.5)
    create = asyncio.create_subprocess_exec
    children = []

    async def stopped(*args, **kwargs):
        child = await create(*args, **kwargs)
        child.send_signal(signal.SIGSTOP)
        children.append(child)
        return child

    monkeypatch.setattr(asyncio, "create_subprocess_exec", stopped)
    with pytest.raises(TimeoutError):
        async with worker.photo():
            pytest.fail("unready process admitted photo")
    assert children[0].returncode is not None and not worker.accepting


async def test_unreapable_replacement_blocks_further_starts(worker, monkeypatch):
    # SIGKILL cannot be suppressed by a normal process. Model a blocked
    # kernel wait: a stand-in hides the exit of the child it stands for.
    monkeypatch.setattr(model_process, "STOP_SECONDS", 0.02)

    async def hang():
        async with worker.photo():
            process = worker.process
        hanging = types.SimpleNamespace(kill=process.kill, wait=asyncio.Event().wait, returncode=None)
        worker.process = hanging
        await worker.close()
        await asyncio.wait_for(process.wait(), 2)
        return hanging

    late = await hang()
    late.returncode = -signal.SIGKILL
    # The first one ended late. Only one other process still hangs.
    await hang()
    assert await worker.before_fetch()
    await hang()
    assert not await worker.before_fetch()
    assert worker._retry_at == float("inf")
    with pytest.raises(RuntimeError):
        async with worker.photo():
            pytest.fail("third process started")


@pytest.mark.parametrize("owner", ["service", "worker"])
def test_runtime_telemetry_stays_off(tmp_path, owner):
    home = tmp_path / "home"
    home.mkdir()
    tiny_model(tmp_path)
    path = str(tmp_path / VISION)
    if owner == "worker":
        command = ["-I", onnx_model.__file__, path, str(os.getpid())]
    else:
        code = "import sys; from pathlib import Path; from models.onnx_model import session; session(Path(sys.argv[1]))"
        command = ["-c", code, path]
    result = subprocess.run(
        [sys.executable, "-B", *command],
        cwd=Path(onnx_model.__file__).parents[1],
        # Keep this minimal: the runtime also turns telemetry off when CI is set.
        env={"HOME": str(home)},
        stdin=subprocess.DEVNULL,
        capture_output=True,
        timeout=60,
    )
    assert result.returncode == 0, result.stderr
    # With telemetry on, loading the runtime stores a device ID and queued events here.
    assert list(home.rglob("*")) == []


@pytest.mark.skipif(sys.platform != "linux", reason="Linux container process lifetime")
@pytest.mark.parametrize("stage", ["starting", "video"])
async def test_hard_parent_death_kills_worker(tmp_path, stage):
    tiny_model(tmp_path)
    # A FIFO blocks the native model open after the parent-death signal
    # has been installed. During video inference, stop the worker in place.
    path = tmp_path / VISION
    if stage == "starting":
        path.unlink()
        os.mkfifo(path)
    parent = await asyncio.create_subprocess_exec(
        sys.executable,
        "-c",
        """
import subprocess, sys, os, time, signal
p=subprocess.Popen([sys.executable,"-I",sys.argv[1],sys.argv[2],str(os.getpid())],stdin=subprocess.PIPE,stdout=subprocess.PIPE,env={})
print(p.pid,flush=True)
if sys.argv[3]=="video":
    assert p.stdout.read(1)==b'R'
    os.kill(p.pid,signal.SIGSTOP)
    p.stdin.write(b'a'*1024)
    p.stdin.flush()
    print('video',flush=True)
time.sleep(30)
""",
        onnx_model.__file__,
        str(path),
        stage,
        stdout=asyncio.subprocess.PIPE,
    )
    pid = int(await asyncio.wait_for(parent.stdout.readline(), 3))
    fd = os.pidfd_open(pid)
    writer = None
    try:
        if stage == "video":
            assert await asyncio.wait_for(parent.stdout.readline(), 10) == b"video\n"
        else:
            async with asyncio.timeout(10):
                while writer is None:
                    try:
                        writer = os.open(path, os.O_WRONLY | os.O_NONBLOCK)
                    except OSError as exc:
                        if exc.errno != errno.ENXIO:
                            raise
                        await asyncio.sleep(0.01)
        parent.kill()
        await parent.wait()
        assert (await asyncio.to_thread(select.select, [fd], [], [], 3))[0]
    finally:
        if parent.returncode is None:
            parent.kill()
            await parent.wait()
        if not select.select([fd], [], [], 0)[0]:
            signal.pidfd_send_signal(fd, signal.SIGKILL)
        if writer is not None:
            os.close(writer)
        os.close(fd)


@pytest.mark.parametrize(
    ("probe", "expected"), [(b"invalid", ["0.0"]), (b'{"format":{"duration":12}}', ["4.0", "8.0"])]
)
async def test_video_offsets_off_event_loop(worker, monkeypatch, probe, expected):
    offsets = []
    loop_thread = threading.get_ident()

    def fake_run(cmd, **kwargs):
        assert threading.get_ident() != loop_thread
        if cmd[0] == "ffprobe":
            return subprocess.CompletedProcess(cmd, 0, stdout=probe)
        offsets.append(cmd[cmd.index("-ss") + 1])
        Image.new("RGB", (8, 8), color="blue").save(cmd[cmd.index("-q:v") + 2], format="JPEG")
        return subprocess.CompletedProcess(cmd, 0)

    async with worker.photo():
        monkeypatch.setattr(clip.subprocess, "run", fake_run)
        result = await clip.embed_video_bytes(b"synthetic", num_frames=2)
        assert np.linalg.norm(result) == pytest.approx(1)
    assert offsets == expected


@pytest.mark.parametrize("command", ["ffprobe", "ffmpeg"])
@pytest.mark.asyncio
async def test_video_commands_have_owned_bounded_timeout(monkeypatch, command):
    input_paths = []

    def fake_run(args, **kwargs):
        assert kwargs["timeout"] == clip._VIDEO_COMMAND_TIMEOUT_SECONDS
        assert kwargs["stdin"] == subprocess.DEVNULL
        input_paths.append(Path(args[-1] if args[0] == "ffprobe" else args[args.index("-i") + 1]))
        if args[0] == command:
            raise subprocess.TimeoutExpired(args, kwargs["timeout"])
        return subprocess.CompletedProcess(args, 0, stdout=b'{"format":{"duration":12}}')

    monkeypatch.setattr(clip.subprocess, "run", fake_run)
    with pytest.raises(TimeoutError, match=f"{command} timed out"):
        await clip.embed_video_bytes(b"synthetic-video", num_frames=3)
    assert len(input_paths) == (1 if command == "ffprobe" else 2)
    assert all(not path.parent.exists() for path in input_paths)


@pytest.mark.asyncio
async def test_cancelled_video_waits_for_current_command_and_starts_no_next_command(monkeypatch):
    started, release = asyncio.Event(), threading.Event()
    calls = []
    loop = asyncio.get_running_loop()

    def fake_run(args, **kwargs):
        calls.append(args[0])
        assert args[0] == "ffprobe", "cancellation must prevent the next command"
        assert kwargs["timeout"] == clip._VIDEO_COMMAND_TIMEOUT_SECONDS
        loop.call_soon_threadsafe(started.set)
        assert release.wait(5), "the fixture did not release its owned command"
        return subprocess.CompletedProcess(args, 0, stdout=b'{"format":{"duration":12}}')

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


def test_jxl_plugin_side_effect_import_sets_flag(monkeypatch):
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
        # Restore module state so later tests never observe mutated flags.
        importlib.reload(clip)


@pytest.mark.parametrize("state", ["installed", "missing", "denied"])
async def test_service_start_checks_only_accessible_text_files(tmp_path, monkeypatch, state):
    import main

    async def nothing(*args, **kwargs):
        return types.SimpleNamespace(is_closed=True)

    async def no_consumers(_):
        return []

    async def not_superuser():
        return False

    def denied(*args, **kwargs):
        raise PermissionError("synthetic")

    directory = tmp_path / "text"
    if state != "missing":
        directory.mkdir()
    requested = []
    files = types.SimpleNamespace(
        directory=directory, request=lambda: requested.append(True), close=lambda: asyncio.sleep(0)
    )
    monkeypatch.setattr(main, "text_files", files)
    monkeypatch.setattr(main, "get_pool", nothing)
    monkeypatch.setattr(main, "close_pool", nothing)
    monkeypatch.setattr(main, "is_superuser", not_superuser)
    monkeypatch.setattr(main.nats, "connect", nothing)
    monkeypatch.setattr(main, "start_consumers", no_consumers)
    if state == "denied":
        # Path.is_dir() passes this error on in some Python versions.
        monkeypatch.setattr(Path, "is_dir", denied)
        monkeypatch.setattr(main.os.path, "isdir", lambda _: False)
    async with main.lifespan(main.app):
        assert await main.livez() == {"status": "ok"}
    assert bool(requested) == (state == "installed")


@pytest.mark.parametrize("stage", ["starting", "video"])
async def test_service_shutdown_joins_active_process(worker, monkeypatch, concurrent_pool, stage):
    import main

    async def pool():
        return concurrent_pool

    async def not_superuser():
        return False

    async def connect(*args, **kwargs):
        return types.SimpleNamespace(is_closed=True)

    started = asyncio.Event()
    children = []
    create = asyncio.create_subprocess_exec

    async def spawn(*args, **kwargs):
        child = await create(*args, **kwargs)
        children.append(child)
        if stage == "starting":
            child.send_signal(signal.SIGSTOP)
            started.set()
        return child

    async def run():
        async with worker.photo():
            worker.process.send_signal(signal.SIGSTOP)
            started.set()
            await worker.embed([bytes(RGB_BYTES)] * 2)

    async def start(_):
        return [asyncio.create_task(run())]

    monkeypatch.setattr(main, "image_model", worker)
    monkeypatch.setattr(main, "get_pool", pool)
    monkeypatch.setattr(main, "is_superuser", not_superuser)
    monkeypatch.setattr(main.nats, "connect", connect)
    monkeypatch.setattr(main, "start_consumers", start)
    monkeypatch.setattr(asyncio, "create_subprocess_exec", spawn)
    async with asyncio.timeout(10), main.lifespan(main.app):
        await asyncio.wait_for(started.wait(), 5)
        await asyncio.sleep(0.02)
        assert await main.livez() == {"status": "ok"}
    assert children[0].returncode is not None
