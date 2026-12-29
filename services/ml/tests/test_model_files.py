"""Small downloads over real sockets. No access to the model repository."""

import asyncio
import errno
import hashlib
from pathlib import Path

import pytest

from models import model_files
from models.model_files import ModelFiles

DATA = b"synthetic weights"
FILES = {"weights": (len(DATA), hashlib.sha256(DATA).hexdigest())}


@pytest.fixture
async def origin(monkeypatch):
    monkeypatch.setattr(model_files, "POLL_SECONDS", 0.01)
    requests = []
    replies = asyncio.Queue()

    async def serve(reader, writer):
        request = await reader.readuntil(b"\r\n\r\n")
        requests.append(request)
        try:
            writer.write(await replies.get())
            await writer.drain()
        finally:
            writer.close()
            await writer.wait_closed()

    async with await asyncio.start_server(serve, "127.0.0.1", 0) as server:
        yield f"http://127.0.0.1:{server.sockets[0].getsockname()[1]}", requests, replies


async def wait_for_error(files, reason):
    async with asyncio.timeout(3):
        while not files.reason:
            await asyncio.sleep(0.01)
    assert files.reason == reason
    assert not files.ready.is_set()


async def test_offline_file_set_and_manual_repair(tmp_path, origin):
    url, requests, replies = origin
    files = ModelFiles(tmp_path, FILES, url)
    target = tmp_path / "weights"
    target.write_bytes(DATA)
    assert await files.available()
    assert not requests
    target.write_bytes(b"X" * len(DATA))
    replies.put_nowait(b"HTTP/1.1 404 Not Found\r\nContent-Length: 0\r\n\r\n")
    assert not await files.available()
    await wait_for_error(files, "source")
    target.write_bytes(DATA)
    await asyncio.wait_for(files.ready.wait(), 2)
    assert not files.reason
    assert len(requests) == 1


@pytest.mark.parametrize("resume", [True, False])
async def test_two_workers_resume_one_interrupted_download(tmp_path, origin, resume):
    url, requests, replies = origin
    first, second = (ModelFiles(tmp_path, FILES, url) for _ in range(2))
    replies.put_nowait(b"HTTP/1.1 200 OK\r\nContent-Length: 17\r\n\r\nsynth")
    assert not await first.available()
    await wait_for_error(first, "connection")
    await first.close()
    assert not (tmp_path / "weights").exists()
    assert (tmp_path / ".weights.part").read_bytes() == DATA[:5]
    assert not await first.available()
    assert not await second.available()
    if resume:
        replies.put_nowait(b"HTTP/1.1 206 Partial Content\r\nContent-Range: bytes 5-16/17\r\n\r\n" + DATA[5:])
    else:
        replies.put_nowait(b"HTTP/1.1 200 OK\r\n\r\n" + DATA)
    async with asyncio.timeout(3):
        await asyncio.gather(first.ready.wait(), second.ready.wait())
    assert len(requests) == 2
    assert b"Range: bytes=5-" in requests[1]
    assert (tmp_path / "weights").read_bytes() == DATA


async def test_wrong_digest_retries_without_replacing_intact_sibling(tmp_path, origin, monkeypatch):
    url, requests, replies = origin
    monkeypatch.setattr(model_files, "RETRY_SECONDS", 0.1)
    files = ModelFiles(tmp_path, {**FILES, "other": FILES["weights"]}, url)
    target = tmp_path / "weights"
    target.write_bytes(DATA)
    before = target.stat().st_ino
    replies.put_nowait(b"HTTP/1.1 200 OK\r\n\r\n" + DATA.upper())
    files.request()
    await wait_for_error(files, "checksum")
    assert not (tmp_path / "other").exists()
    replies.put_nowait(b"HTTP/1.1 200 OK\r\n\r\n" + DATA)
    await asyncio.wait_for(files.ready.wait(), 3)
    assert all(b"GET /other " in req for req in requests)
    assert target.stat().st_ino == before


async def test_disk_full_and_manual_recovery(tmp_path, origin, monkeypatch):
    url, _, _ = origin
    files = ModelFiles(tmp_path, FILES, url)

    def full(*args, **kwargs):
        raise OSError(errno.ENOSPC, "disk full")

    with monkeypatch.context() as patch:
        patch.setattr(Path, "mkdir", full)
        files.request()
        await wait_for_error(files, "space")
    (tmp_path / "weights").write_bytes(DATA)
    await asyncio.wait_for(files.ready.wait(), 2)
    assert not files.reason


async def test_resumed_download_reports_progress_instead_of_the_old_error(tmp_path, monkeypatch):
    monkeypatch.setattr(model_files, "POLL_SECONDS", 0.01)
    monkeypatch.setattr(model_files, "RETRY_SECONDS", 0.2)
    ranges = []
    finish = asyncio.Event()

    async def serve(reader, writer):
        request = await reader.readuntil(b"\r\n\r\n")
        offset = len(ranges) * 2
        ranges.append(f"bytes={offset}-".encode() in request)
        head = b"HTTP/1.1 206 Partial Content\r\nContent-Range: bytes %d-16/17\r\n\r\n" % offset
        writer.write((head if offset else b"HTTP/1.1 200 OK\r\nContent-Length: 17\r\n\r\n") + DATA[offset : offset + 2])
        await writer.drain()
        if len(ranges) == 5:
            await finish.wait()
            writer.write(DATA[offset + 2 :])
        writer.close()

    async with await asyncio.start_server(serve, "127.0.0.1", 0) as server:
        files = ModelFiles(tmp_path, FILES, f"http://127.0.0.1:{server.sockets[0].getsockname()[1]}")
        files.request()
        try:
            await wait_for_error(files, "connection")
            # Four interruptions with doubled delays would take 3 s.
            async with asyncio.timeout(2):
                while len(ranges) < 5 or files.reason:
                    await asyncio.sleep(0.005)
            assert files.loading and not files.ready.is_set()
        finally:
            finish.set()
        await asyncio.wait_for(files.ready.wait(), 2)
    assert ranges == [False, True, True, True, True]


async def test_source_without_ranges_is_asked_less_often(tmp_path, origin, monkeypatch):
    url, requests, replies = origin
    monkeypatch.setattr(model_files, "RETRY_SECONDS", 0.1)
    files = ModelFiles(tmp_path, FILES, url)
    for _ in range(9):
        replies.put_nowait(b"HTTP/1.1 200 OK\r\nContent-Length: 17\r\n\r\nsynth")
    files.request()
    # Delays of 0.1, 0.2, 0.4 and 0.8 s. A constant delay would ask about nine times.
    await asyncio.sleep(1)
    await files.close()
    assert 2 <= len(requests) <= 5


async def test_page_with_another_size_is_not_stored(tmp_path, origin):
    url, _, replies = origin
    files = ModelFiles(tmp_path, FILES, url)
    replies.put_nowait(b"HTTP/1.1 200 OK\r\nContent-Length: 5\r\n\r\nlogin")
    files.request()
    await wait_for_error(files, "checksum")
    await files.close()
    assert not (tmp_path / ".weights.part").exists()


async def test_unreadable_file_is_reported_once_per_retry(tmp_path, monkeypatch, caplog):
    monkeypatch.setattr(model_files, "POLL_SECONDS", 0.001)
    files = ModelFiles(tmp_path, FILES)
    (tmp_path / "weights").write_bytes(DATA)
    polls = []

    def denied(*args):
        polls.append(args)
        raise PermissionError("synthetic")

    with monkeypatch.context() as patch:
        patch.setattr(files, "_valid", denied)
        files.request()
        async with asyncio.timeout(3):
            while len(polls) < 10:
                await asyncio.sleep(0.001)
    assert files.reason == "storage"
    assert caplog.text.count("Model files unavailable") == 1
    await asyncio.wait_for(files.ready.wait(), 2)


async def test_close_stops_hashing(tmp_path, monkeypatch):
    files = ModelFiles(tmp_path, FILES)
    (tmp_path / "weights").write_bytes(DATA)
    await files.close()
    with pytest.raises(InterruptedError):
        await asyncio.to_thread(files._complete)
    assert await files.available()


async def test_image_readiness_triggers_independent_text_set(tmp_path, origin):
    url, requests, replies = origin
    text = ModelFiles(tmp_path / "text", FILES, url)
    image = ModelFiles(tmp_path / "image", FILES, url, on_ready=text.request)
    replies.put_nowait(b"HTTP/1.1 200 OK\r\n\r\n" + DATA)
    replies.put_nowait(b"HTTP/1.1 404 Not Found\r\n\r\n")
    image.request()
    await wait_for_error(text, "source")
    assert len(requests) == 2
    assert await image.available()
    assert not await text.available()
    await text.close()
