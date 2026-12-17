"""Tests for the analytics dispatch in nats_consumer._process_analytics_message.

Covers:
- Mock NATS message → readiness cache row written.
- Blank user → refused:no_data envelope still ends up in analytics_cache.
- Module-failure isolation: cluster_activities raising does not block readiness.
- Pref-race → publisher.publish_analytics_invalidate is invoked.
- _BoundedSemaphoreMap: LRU-Cap, TTL eviction, acquired-semaphore safety.
"""

from __future__ import annotations

import asyncio
import contextlib
import importlib
import json
import sys
import time
import traceback
import types

import asyncpg
import pytest

import nats_runtime

# nats_consumer pulls aioboto3 + nats + sklearn (via analytics) at import-time;
# the dev venv may be minimal (asyncpg + pytest only). Try importing real
# packages first and only inject stubs on ImportError so collection order can
# never clobber real installed libraries (e.g. numpy in test_clip.py).
try:
    importlib.import_module("aioboto3")
except ImportError:
    sys.modules.setdefault("aioboto3", types.ModuleType("aioboto3"))

try:
    importlib.import_module("nats.js.api")
    importlib.import_module("nats.js.errors")
except ImportError:
    for _name in ("nats", "nats.errors", "nats.js", "nats.js.api", "nats.js.errors"):
        sys.modules[_name] = types.ModuleType(_name)
    _api = sys.modules["nats.js.api"]
    for _attr in ("ConsumerConfig", "DeliverPolicy", "AckPolicy"):
        setattr(_api, _attr, type(_attr, (), {}))
    sys.modules["nats.js.errors"].NotFoundError = type("NotFoundError", (Exception,), {})
    sys.modules["nats"].NATS = type("NATS", (), {})
    sys.modules["nats"].errors = sys.modules["nats.errors"]
    sys.modules["nats.errors"].TimeoutError = type("TimeoutError", (Exception,), {})
    sys.modules["nats"].js = sys.modules["nats.js"]
    sys.modules["nats.js"].errors = sys.modules["nats.js.errors"]
    sys.modules["nats.js"].api = sys.modules["nats.js.api"]

try:
    importlib.import_module("sklearn.cluster")
    importlib.import_module("sklearn.preprocessing")
    importlib.import_module("sklearn.metrics")
except ImportError:
    for _sk in ("sklearn", "sklearn.cluster", "sklearn.preprocessing", "sklearn.metrics"):
        sys.modules[_sk] = types.ModuleType(_sk)
    sys.modules["sklearn.cluster"].KMeans = type("KMeans", (), {"__init__": lambda s, *a, **kw: None})
    sys.modules["sklearn.preprocessing"].StandardScaler = type(
        "StandardScaler", (), {"__init__": lambda s, *a, **kw: None}
    )
    sys.modules["sklearn.metrics"].silhouette_score = lambda *a, **kw: 0.0

try:
    importlib.import_module("ruptures")
except ImportError:
    _rpt_mod = types.ModuleType("ruptures")
    _rpt_mod.Pelt = type(
        "Pelt",
        (),
        {
            "__init__": lambda s, *a, **kw: None,
            "fit": lambda s, *a, **kw: s,
            "predict": lambda s, *a, **kw: [],
        },
    )
    sys.modules["ruptures"] = _rpt_mod

try:
    importlib.import_module("numpy")
except ImportError:
    _np = types.ModuleType("numpy")

    class _NdArray:
        pass

    _np.ndarray = _NdArray
    _np.bool_ = bool
    _np.isscalar = lambda obj: not isinstance(obj, _NdArray)
    _np.array = lambda *a, **kw: _NdArray()
    _np.arange = lambda *a, **kw: _NdArray()
    _np.cumsum = lambda *a, **kw: _NdArray()
    _np.mean = lambda *a, **kw: 0.0
    _np.std = lambda *a, **kw: 0.0
    _np.nan = float("nan")
    _np.inf = float("inf")
    _np.log = lambda *a, **kw: 0.0
    _np.polyfit = lambda *a, **kw: [0.0, 0.0]
    _np.polyval = lambda *a, **kw: 0.0
    _np.isfinite = lambda *a, **kw: True
    _np.isnan = lambda *a, **kw: False
    _np.maximum = lambda *a, **kw: 0.0
    _np.float64 = float
    sys.modules["numpy"] = _np

# enrichment.document_vlm pulls in optional deps too — stub if missing.
try:  # pragma: no cover
    import enrichment.document_vlm  # noqa: F401
except Exception:  # noqa: BLE001
    enr = types.ModuleType("enrichment")
    doc_vlm = types.ModuleType("enrichment.document_vlm")
    doc_vlm.convert_document_to_markdown = lambda *a, **kw: None
    doc_vlm.process_document = lambda *a, **kw: None
    sys.modules.setdefault("enrichment", enr)
    sys.modules["enrichment.document_vlm"] = doc_vlm

import analytics.readiness as readiness_mod  # noqa: E402
import nats_consumer  # noqa: E402
from tests.conftest import seed_user  # noqa: E402

DOC_ID = "11111111-1111-1111-1111-111111111111"
USER_ID = "22222222-2222-2222-2222-222222222222"
FILE_ID = "33333333-3333-3333-3333-333333333333"
PHOTO_ID = "44444444-4444-4444-4444-444444444444"


@pytest.fixture(autouse=True)
def full_profile_storage_ready(monkeypatch):
    async def ready_storage():
        return {"local": {"status": "ready", "base_path": "/tmp"}, "s3": {"status": "disabled"}}

    monkeypatch.setenv("SKADIA_DEPLOYMENT_PROFILE", "full")
    monkeypatch.setattr(
        nats_consumer,
        "get_storage_readiness_async",
        ready_storage,
    )


# ---------------------------------------------------------------------------
# Helpers
# ---------------------------------------------------------------------------


class _FakeMsg:
    def __init__(self, payload: dict):
        self.data = json.dumps(payload).encode()
        self.metadata = type("Meta", (), {"num_delivered": 1})()
        self.acked = 0
        self.naked = 0
        self.in_progress_calls = 0

    async def ack(self):
        self.acked += 1

    async def nak(self, delay: int = 0):  # noqa: D401
        self.naked += 1

    async def in_progress(self):
        self.in_progress_calls += 1


class _FakePool:
    """Pool stand-in whose acquire() yields a pre-built connection."""

    def __init__(self, conn):
        self._conn = conn

    def acquire(self):
        conn = self._conn

        @contextlib.asynccontextmanager
        async def _cm():
            yield conn

        return _cm()


class _FakePub:
    def __init__(self):
        self.calls: list[str] = []

    async def publish_analytics_invalidate(self, user_id: str) -> None:
        self.calls.append(user_id)


class _NCNoop:
    async def publish(self, *args):
        return None


@pytest.mark.parametrize("release_before_cancel", [False, True])
@pytest.mark.asyncio
async def test_pull_loop_cancellation_does_not_release_an_unacquired_permit(
    monkeypatch: pytest.MonkeyPatch, release_before_cancel: bool
) -> None:
    waiting = asyncio.Event()

    class ObservedSemaphore(asyncio.Semaphore):
        async def acquire(self) -> bool:
            waiting.set()
            return await super().acquire()

    semaphore = ObservedSemaphore(1)
    await semaphore.acquire()
    waiting.clear()
    monkeypatch.setattr(nats_consumer, "_global_semaphore", semaphore)

    async def fetch(**kwargs: object) -> list[object]:
        return [object()]

    async def handler(msg: object) -> None:
        pytest.fail("A cancelled acquisition must not dispatch the message")

    loop = asyncio.create_task(nats_consumer._pull_loop(types.SimpleNamespace(fetch=fetch), handler, "test"))
    try:
        await asyncio.wait_for(waiting.wait(), timeout=1)
        if release_before_cancel:
            # Wake the waiter, but cancel before it can consume the permit.
            semaphore.release()
        loop.cancel()
        await asyncio.wait_for(loop, timeout=1)
        if not release_before_cancel:
            assert semaphore.locked(), "Cancellation released another task's permit"
            semaphore.release()
        await asyncio.wait_for(semaphore.acquire(), timeout=1)
        assert semaphore.locked(), "Cancellation increased the semaphore capacity"
        semaphore.release()
    finally:
        loop.cancel()
        await loop


@pytest.mark.asyncio
async def test_pull_loop_releases_permit_when_dispatch_is_cancelled(monkeypatch: pytest.MonkeyPatch) -> None:
    semaphore = asyncio.Semaphore(1)
    monkeypatch.setattr(nats_consumer, "_global_semaphore", semaphore)

    async def fetch(**kwargs: object) -> list[object]:
        return [object()]

    def handler(msg: object) -> None:
        raise asyncio.CancelledError()

    await asyncio.wait_for(nats_consumer._pull_loop(types.SimpleNamespace(fetch=fetch), handler, "test"), timeout=1)

    await asyncio.wait_for(semaphore.acquire(), timeout=1)
    assert semaphore.locked(), "Failed handoff must release exactly the acquired permit"
    semaphore.release()


@pytest.mark.parametrize("cancel_handler", [False, True])
@pytest.mark.asyncio
async def test_pull_loop_transfers_permit_release_to_handler(
    monkeypatch: pytest.MonkeyPatch, cancel_handler: bool
) -> None:
    semaphore = asyncio.Semaphore(1)
    monkeypatch.setattr(nats_consumer, "_global_semaphore", semaphore)
    started = asyncio.Event()
    finish = asyncio.Event()
    handler_task: asyncio.Task[None] | None = None
    fetched = False

    async def fetch(**kwargs: object) -> list[object]:
        nonlocal fetched
        if fetched:
            await asyncio.Future()
        fetched = True
        return [object()]

    async def handler(msg: object) -> None:
        nonlocal handler_task
        handler_task = asyncio.current_task()
        started.set()
        await finish.wait()

    loop = asyncio.create_task(nats_consumer._pull_loop(types.SimpleNamespace(fetch=fetch), handler, "test"))
    try:
        await asyncio.wait_for(started.wait(), timeout=1)
        assert semaphore.locked(), "The running handler still owns the permit"
        assert handler_task is not None
        if cancel_handler:
            handler_task.cancel()
            with pytest.raises(asyncio.CancelledError):
                await handler_task
        else:
            finish.set()
            await asyncio.wait_for(handler_task, timeout=1)
        await asyncio.wait_for(semaphore.acquire(), timeout=1)
        assert semaphore.locked(), "The handler must release exactly one permit"
        semaphore.release()
    finally:
        loop.cancel()
        await loop
        if handler_task is not None:
            handler_task.cancel()
            with contextlib.suppress(asyncio.CancelledError):
                await handler_task


@pytest.mark.asyncio
async def test_pull_loop_preserves_failed_handler_tracebacks_and_permits(
    monkeypatch: pytest.MonkeyPatch, caplog: pytest.LogCaptureFixture
) -> None:
    semaphore = asyncio.Semaphore(1)
    monkeypatch.setattr(nats_consumer, "_global_semaphore", semaphore)
    failures = [RuntimeError("synthetic first delivery"), ValueError("synthetic second delivery")]
    messages = iter(range(3))
    handled: list[int] = []
    handlers: list[asyncio.Task[None]] = []
    healthy_started = asyncio.Event()
    finish_healthy = asyncio.Event()

    async def fetch(**kwargs: object) -> list[int]:
        message = next(messages, None)
        if message is None:
            await asyncio.Future()
        return [message]

    async def handler(message: int) -> None:
        task = asyncio.current_task()
        assert task is not None
        handlers.append(task)
        handled.append(message)
        if message < len(failures):
            raise failures[message]
        healthy_started.set()
        await finish_healthy.wait()

    with caplog.at_level("ERROR", logger="nats_consumer"):
        loop = asyncio.create_task(nats_consumer._pull_loop(types.SimpleNamespace(fetch=fetch), handler, "test"))
        try:
            await asyncio.wait_for(healthy_started.wait(), timeout=1)
            assert handled == [0, 1, 2]
            assert semaphore.locked(), "The healthy handler must retain the only permit"
            finish_healthy.set()
            await asyncio.wait_for(handlers[-1], timeout=1)
            loop.cancel()
            await asyncio.wait_for(loop, timeout=1)
            assert all(task.done() for task in handlers)
            assert await asyncio.gather(*handlers, return_exceptions=True) == [*failures, None]
            await asyncio.wait_for(semaphore.acquire(), timeout=1)
            try:
                assert semaphore.locked(), "Failed handlers must not inflate the permit count"
            finally:
                semaphore.release()

            records = [record for record in caplog.records if record.name == "nats_consumer"]
            assert len(records) == len(failures)
            for record, failure in zip(records, failures, strict=True):
                assert record.levelname == "ERROR"
                assert record.exc_info is not None
                assert record.exc_info[:2] == (type(failure), failure)
                assert record.exc_info[2] is failure.__traceback__
                assert traceback.extract_tb(record.exc_info[2])[-1].name == "handler"
        finally:
            finish_healthy.set()
            loop.cancel()
            await loop
            for task in handlers:
                task.cancel()
            await asyncio.gather(*handlers, return_exceptions=True)


@pytest.mark.asyncio
async def test_pull_loop_shutdown_waits_for_handler_cleanup(monkeypatch):
    semaphore = asyncio.Semaphore(2)
    monkeypatch.setattr(nats_consumer, "_global_semaphore", semaphore)
    started = asyncio.Event()
    cancelled = asyncio.Event()
    cleanup = asyncio.Event()
    handler_task = None
    fetched = False

    async def fetch(**kwargs):
        nonlocal fetched
        if fetched:
            await asyncio.Future()
        fetched = True
        return [object()]

    async def handler(msg):
        nonlocal handler_task
        handler_task = asyncio.current_task()
        started.set()
        try:
            await asyncio.Future()
        finally:
            cancelled.set()
            await cleanup.wait()

    loop = asyncio.create_task(nats_consumer._pull_loop(types.SimpleNamespace(fetch=fetch), handler, "test"))
    try:
        await asyncio.wait_for(started.wait(), timeout=1)
        loop.cancel()
        await asyncio.wait_for(cancelled.wait(), timeout=1)
        assert not loop.done(), "Shutdown returned before handler cleanup completed"
        cleanup.set()
        await asyncio.wait_for(loop, timeout=1)
        assert handler_task.done()
        assert handler_task.cancelled()
        for _ in range(2):
            await asyncio.wait_for(semaphore.acquire(), timeout=1)
        assert semaphore.locked(), "Shutdown must release exactly the owned permit"
    finally:
        cleanup.set()
        loop.cancel()
        await loop
        if handler_task is not None:
            handler_task.cancel()
            with contextlib.suppress(asyncio.CancelledError):
                await handler_task


@pytest.mark.asyncio
async def test_consumer_startup_failure_leaves_no_background_loops(monkeypatch):
    spawned = []
    gate = asyncio.Event()

    async def loop(*args):
        spawned.append(asyncio.current_task())
        await gate.wait()

    async def ensure_stream(*args):
        return None

    async def pull_subscribe(*args, **kwargs):
        return object()

    async def fail_pool():
        # Let any prematurely spawned consumers run before startup fails.
        await asyncio.sleep(0)
        raise RuntimeError("synthetic startup failure")

    monkeypatch.setattr(nats_consumer, "_pull_loop", loop)
    monkeypatch.setattr(nats_consumer, "_ensure_stream", ensure_stream)
    monkeypatch.setattr(nats_consumer, "get_pool", fail_pool)
    monkeypatch.setattr(nats_consumer, "ConsumerConfig", types.SimpleNamespace)
    monkeypatch.setattr(nats_consumer, "DeliverPolicy", types.SimpleNamespace(ALL="all"))
    monkeypatch.setattr(nats_consumer, "AckPolicy", types.SimpleNamespace(EXPLICIT="explicit"))
    nc = types.SimpleNamespace(jetstream=lambda: types.SimpleNamespace(pull_subscribe=pull_subscribe))
    try:
        with pytest.raises(RuntimeError, match="synthetic startup failure"):
            await nats_consumer.start_consumers(nc)
        assert all(task.done() for task in spawned), "Startup failure orphaned consumer loops"
    finally:
        gate.set()
        for task in spawned:
            task.cancel()
        await asyncio.gather(*spawned, return_exceptions=True)


def test_s3_bucket_for_file_type_defaults_to_shadowfs_rules(monkeypatch):
    import nats_photo

    monkeypatch.delenv("S3_BUCKET", raising=False)
    monkeypatch.delenv("S3_BUCKET_MEDIA", raising=False)
    monkeypatch.delenv("S3_BUCKET_ACTIVITY", raising=False)

    assert nats_photo._s3_bucket_for_file_type("media") == "skadia-originals"
    assert nats_photo._s3_bucket_for_file_type("activity") == "skadia-originals"

    monkeypatch.setenv("S3_BUCKET", "default-bucket")
    monkeypatch.setenv("S3_BUCKET_MEDIA", "media-bucket")
    monkeypatch.setenv("S3_BUCKET_ACTIVITY", "activity-bucket")

    assert nats_photo._s3_bucket_for_file_type("media") == "media-bucket"
    assert nats_photo._s3_bucket_for_file_type("document") == "media-bucket"
    assert nats_photo._s3_bucket_for_file_type("activity") == "activity-bucket"
    assert nats_photo._s3_bucket_for_file_type("other") == "default-bucket"


def test_document_timeout_envelopes_cover_bounded_page_work():
    page_markdown_budget = nats_consumer.MAX_SCANNED_PDF_PAGES * nats_consumer.DOCUMENT_PAGE_MARKDOWN_TIMEOUT_SECONDS
    structured_budget = nats_consumer.MAX_SCANNED_PDF_PAGES * nats_consumer.DOCUMENT_VISION_TIMEOUT_SECONDS

    assert nats_consumer.DOCUMENT_MARKDOWN_TIMEOUT_SECONDS > page_markdown_budget
    assert nats_consumer.DOCUMENT_PROCESS_TIMEOUT_SECONDS > structured_budget


@pytest.mark.asyncio
async def test_load_document_file_metadata_uses_file_id_user_and_doc_scope():
    import nats_document

    class _Conn:
        def __init__(self):
            self.calls: list[tuple] = []

        async def fetchrow(self, query, *args):
            self.calls.append((query, *args))
            return {
                "storage_backend": "s3",
                "storage_path": "documents/synthetic-invoice",
                "file_type": "document",
                "content_type": "application/pdf",
                "size_bytes": 1234,
            }

    conn = _Conn()
    metadata = await nats_document._load_document_file_metadata(_FakePool(conn), FILE_ID, USER_ID, DOC_ID)

    assert metadata == {
        "storage_backend": "s3",
        "storage_path": "documents/synthetic-invoice",
        "file_type": "document",
        "content_type": "application/pdf",
        "size_bytes": 1234,
    }
    assert "user_files" in conn.calls[0][0]
    assert "gear_documents" in conn.calls[0][0]
    assert conn.calls[0][1:] == (FILE_ID, USER_ID, DOC_ID)


@pytest.mark.asyncio
async def test_load_photo_file_metadata_uses_photo_file_and_user_scope():
    import nats_photo

    class _Conn:
        def __init__(self):
            self.calls: list[tuple] = []

        async def fetchrow(self, query, *args):
            self.calls.append((query, *args))
            return {
                "storage_backend": "local",
                "storage_path": "user/media/synthetic-photo.jpg",
                "file_type": "media",
                "content_type": "image/jpeg",
                "size_bytes": 1234,
            }

    conn = _Conn()
    metadata = await nats_photo._load_photo_file_metadata(_FakePool(conn), FILE_ID, USER_ID, PHOTO_ID)

    assert metadata == {
        "storage_backend": "local",
        "storage_path": "user/media/synthetic-photo.jpg",
        "file_type": "media",
        "content_type": "image/jpeg",
        "size_bytes": 1234,
    }
    assert "activity_photos" in conn.calls[0][0]
    assert "user_files" in conn.calls[0][0]
    assert conn.calls[0][1:] == (FILE_ID, USER_ID, PHOTO_ID)


@pytest.mark.asyncio
async def test_process_photo_embed_loads_storage_metadata_from_file_id(monkeypatch):
    class _Conn:
        def __init__(self):
            self.execute_calls: list[tuple] = []

        async def fetchrow(self, query, *args):
            if "enable_photo_clip_embedding" in query:
                return {"enable_photo_clip_embedding": True}
            return {
                "storage_backend": "local",
                "storage_path": "user/media/synthetic-photo.jpg",
                "file_type": "media",
                "content_type": "image/jpeg",
                "size_bytes": 1234,
            }

        async def execute(self, *args):
            self.execute_calls.append(args)
            return "UPDATE 1"

    downloaded: list[tuple] = []

    async def fake_download_user_file(
        storage_backend, storage_path, file_type, *, size_bytes=None, max_bytes=None, label="user_file"
    ):
        downloaded.append((storage_backend, storage_path, file_type, size_bytes, max_bytes, label))
        return b"fake-image"

    async def fake_embed_image(_bytes):
        return [0.1] * 1152

    clip_mod = types.ModuleType("models.clip")
    clip_mod.embed_image = fake_embed_image
    clip_mod.embed_video_bytes = lambda *args, **kwargs: None
    clip_mod.is_video = lambda *args, **kwargs: False

    monkeypatch.setattr(nats_consumer, "download_user_file", fake_download_user_file)
    monkeypatch.setitem(sys.modules, "models.clip", clip_mod)

    conn = _Conn()
    msg = _FakeMsg({"photo_id": PHOTO_ID, "user_id": USER_ID, "file_id": FILE_ID})
    await nats_consumer._process_photo_embed(msg, _FakePool(conn), nc=None)

    assert msg.acked == 1
    assert downloaded == [
        ("local", "user/media/synthetic-photo.jpg", "media", 1234, nats_consumer.MAX_PHOTO_EMBED_IMAGE_BYTES, "photo")
    ]
    assert "file_id = $4::uuid" in conn.execute_calls[0][0]
    assert conn.execute_calls[0][1:] == ("[" + ",".join(["0.100000"] * 1152) + "]", PHOTO_ID, USER_ID, FILE_ID)


@pytest.mark.asyncio
async def test_process_photo_embed_acks_without_storage_read_on_metadata_mismatch(monkeypatch):
    class _Conn:
        async def fetchrow(self, query, *args):
            if "enable_photo_clip_embedding" in query:
                return {"enable_photo_clip_embedding": True}
            return None

    reads = 0

    async def fake_download_user_file(*args, **kwargs):
        nonlocal reads
        reads += 1
        return b"bad"

    monkeypatch.setattr(nats_consumer, "download_user_file", fake_download_user_file)

    msg = _FakeMsg({"photo_id": PHOTO_ID, "user_id": USER_ID, "file_id": FILE_ID})
    await nats_consumer._process_photo_embed(msg, _FakePool(_Conn()), nc=None)

    assert msg.acked == 1
    assert reads == 0


@pytest.mark.asyncio
async def test_process_photo_embed_naks_when_local_storage_mount_unavailable(monkeypatch):
    class _Conn:
        async def fetchrow(self, query, *args):
            if "enable_photo_clip_embedding" in query:
                return {"enable_photo_clip_embedding": True}
            return {
                "storage_backend": "local",
                "storage_path": "user/media/synthetic-photo.jpg",
                "file_type": "media",
                "content_type": "image/jpeg",
                "size_bytes": 1234,
            }

    monkeypatch.delenv("ML_SHADOWFS_BASE_PATH", raising=False)
    monkeypatch.delenv("LIBRARY_BASE_PATH", raising=False)
    monkeypatch.delenv("SHADOW_FS_BASE_PATH", raising=False)

    clip_mod = types.ModuleType("models.clip")
    clip_mod.embed_image = lambda *args, **kwargs: None
    clip_mod.embed_video_bytes = lambda *args, **kwargs: None
    clip_mod.is_video = lambda *args, **kwargs: False
    monkeypatch.setitem(sys.modules, "models.clip", clip_mod)

    msg = _FakeMsg({"photo_id": PHOTO_ID, "user_id": USER_ID, "file_id": FILE_ID})
    await nats_consumer._process_photo_embed(msg, _FakePool(_Conn()), nc=None)

    assert msg.acked == 0
    assert msg.naked == 1


@pytest.mark.asyncio
async def test_process_photo_embed_acks_without_processing_in_core_profile(monkeypatch):
    class _Conn:
        async def fetchrow(self, query, *args):
            raise AssertionError("core profile must not query photo settings")

    calls = 0

    async def fake_download_user_file(*args, **kwargs):
        nonlocal calls
        calls += 1
        return b"bad"

    monkeypatch.setenv("SKADIA_DEPLOYMENT_PROFILE", "core")
    monkeypatch.setattr(nats_consumer, "download_user_file", fake_download_user_file)

    msg = _FakeMsg({"photo_id": PHOTO_ID, "user_id": USER_ID, "file_id": FILE_ID})
    await nats_consumer._process_photo_embed(msg, _FakePool(_Conn()), nc=None)

    assert msg.acked == 1
    assert msg.naked == 0
    assert calls == 0


@pytest.mark.asyncio
async def test_photo_embed_catchup_skips_db_scan_when_storage_read_unready(monkeypatch):
    class _StopLoop(Exception):
        pass

    class _Pool:
        acquire_calls = 0

        def acquire(self):
            self.acquire_calls += 1
            raise AssertionError("catch-up must not query photos when storage_read is unready")

    async def stop_sleep(_seconds):
        raise _StopLoop()

    async def unready_storage():
        return {"local": {"status": "disabled"}, "s3": {"status": "degraded", "error": "probe_failed"}}

    monkeypatch.setenv("SKADIA_DEPLOYMENT_PROFILE", "full")
    monkeypatch.setattr(
        nats_consumer,
        "get_storage_readiness_async",
        unready_storage,
        raising=False,
    )
    monkeypatch.setattr(nats_consumer.asyncio, "sleep", stop_sleep)

    pool = _Pool()
    with pytest.raises(_StopLoop):
        await nats_consumer._catchup_missing_embeddings(pool, js=None)

    assert pool.acquire_calls == 0


@pytest.mark.asyncio
async def test_full_processing_readiness_uses_active_storage_backend(monkeypatch):
    async def local_only_storage():
        return {"local": {"status": "ready"}, "s3": {"status": "disabled"}}

    monkeypatch.setattr(nats_consumer, "get_storage_readiness_async", local_only_storage)

    ready, storage_readiness = await nats_consumer._storage_read_ready_for_full_processing()

    assert ready
    assert storage_readiness["local"]["status"] == "ready"
    assert storage_readiness["s3"]["status"] == "disabled"


@pytest.mark.asyncio
async def test_photo_embed_catchup_skips_db_scan_in_core_profile(monkeypatch):
    class _StopLoop(Exception):
        pass

    class _Pool:
        acquire_calls = 0

        def acquire(self):
            self.acquire_calls += 1
            raise AssertionError("catch-up must not query photos in core profile")

    async def stop_sleep(_seconds):
        raise _StopLoop()

    monkeypatch.setenv("SKADIA_DEPLOYMENT_PROFILE", "core")
    monkeypatch.setattr(nats_consumer.asyncio, "sleep", stop_sleep)

    pool = _Pool()
    with pytest.raises(_StopLoop):
        await nats_consumer._catchup_missing_embeddings(pool, js=None)

    assert pool.acquire_calls == 0


@pytest.mark.asyncio
async def test_process_document_message_passes_user_file_metadata_not_legacy_s3(monkeypatch):
    class _Conn:
        async def fetchrow(self, query, *args):
            return {
                "storage_backend": "s3",
                "storage_path": "documents/synthetic-current-document",
                "file_type": "document",
                "content_type": "application/pdf",
                "size_bytes": 2048,
            }

        async def execute(self, *args):
            return "UPDATE 1"

    pool = _FakePool(_Conn())

    async def fake_get_pool():
        return pool

    calls: list[dict] = []

    async def fake_process_document(**kwargs):
        calls.append(kwargs)
        return False

    async def fake_markdown(**kwargs):
        return None

    class _NC:
        async def publish(self, *args):
            return None

    monkeypatch.setattr(nats_consumer, "get_pool", fake_get_pool)
    monkeypatch.setattr(nats_consumer, "process_document", fake_process_document)
    monkeypatch.setattr(nats_consumer, "convert_document_to_markdown", fake_markdown)

    msg = _FakeMsg(
        {
            "doc_id": DOC_ID,
            "user_id": USER_ID,
            "file_id": FILE_ID,
            "s3_bucket": "legacy-bucket",
            "s3_key": "legacy-key",
        }
    )

    await nats_consumer._process_document_message(msg, _NC())

    assert msg.acked == 1
    assert calls[0]["file_id"] == FILE_ID
    assert calls[0]["storage_backend"] == "s3"
    assert calls[0]["storage_path"] == "documents/synthetic-current-document"
    assert calls[0]["file_type"] == "document"
    assert calls[0]["content_type"] == "application/pdf"
    assert "s3_bucket" not in calls[0]
    assert "s3_key" not in calls[0]


@pytest.mark.asyncio
async def test_process_document_message_acks_without_processing_in_core_profile(monkeypatch):
    executed: list[tuple] = []

    class _Conn:
        async def execute(self, *args):
            executed.append(args)
            return "UPDATE 1"

    pool = _FakePool(_Conn())

    async def fake_get_pool():
        return pool

    calls: list[dict] = []

    async def fake_process_document(**kwargs):
        calls.append(kwargs)
        return True

    monkeypatch.setenv("SKADIA_DEPLOYMENT_PROFILE", "core")
    monkeypatch.setattr(nats_consumer, "get_pool", fake_get_pool)
    monkeypatch.setattr(nats_consumer, "process_document", fake_process_document)

    msg = _FakeMsg({"doc_id": DOC_ID, "user_id": USER_ID, "file_id": FILE_ID})
    await nats_consumer._process_document_message(msg, _NCNoop())

    assert msg.acked == 1
    assert msg.naked == 0
    assert calls == []
    status_updates = [call for call in executed if "processing_status" in call[0]]
    import_log_updates = [call for call in executed if "UPDATE import_log" in call[0]]
    assert status_updates
    assert status_updates[-1][1:] == ("idle", DOC_ID, USER_ID, FILE_ID)
    assert import_log_updates
    assert import_log_updates[-1][3] is False
    assert import_log_updates[-1][4] == "skipped"


@pytest.mark.asyncio
async def test_process_document_message_naks_core_profile_when_skip_status_update_fails(monkeypatch):
    class _Conn:
        async def execute(self, *args):
            raise RuntimeError("db unavailable")

    async def fake_get_pool():
        return _FakePool(_Conn())

    async def fake_process_document(**kwargs):  # pragma: no cover - must not process in Core
        raise AssertionError("core profile must not start document processing")

    monkeypatch.setenv("SKADIA_DEPLOYMENT_PROFILE", "core")
    monkeypatch.setattr(nats_consumer, "get_pool", fake_get_pool)
    monkeypatch.setattr(nats_consumer, "process_document", fake_process_document)

    msg = _FakeMsg({"doc_id": DOC_ID, "user_id": USER_ID, "file_id": FILE_ID})
    await nats_consumer._process_document_message(msg, _NCNoop())

    assert msg.acked == 0
    assert msg.naked == 1


@pytest.mark.asyncio
async def test_process_document_message_naks_without_processing_when_storage_read_unready(monkeypatch):
    pool_reads = 0

    async def fake_get_pool():
        nonlocal pool_reads
        pool_reads += 1
        raise AssertionError("storage_read unready must stop before DB work")

    async def unready_storage():
        return {"local": {"status": "disabled"}, "s3": {"status": "degraded", "error": "probe_failed"}}

    monkeypatch.setenv("SKADIA_DEPLOYMENT_PROFILE", "full")
    monkeypatch.setattr(
        nats_consumer,
        "get_storage_readiness_async",
        unready_storage,
        raising=False,
    )
    monkeypatch.setattr(nats_consumer, "get_pool", fake_get_pool)

    msg = _FakeMsg({"doc_id": DOC_ID, "user_id": USER_ID, "file_id": FILE_ID})
    await nats_consumer._process_document_message(msg, _NCNoop())

    assert msg.acked == 0
    assert msg.naked == 1
    assert pool_reads == 0


@pytest.mark.asyncio
async def test_process_document_message_binds_status_updates_to_document_owner(monkeypatch):
    executed: list[tuple] = []

    class _Conn:
        async def fetchrow(self, query, *args):
            return {
                "storage_backend": "s3",
                "storage_path": "documents/synthetic-current-document",
                "file_type": "document",
                "content_type": "application/pdf",
                "size_bytes": 2048,
            }

        async def execute(self, *args):
            executed.append(args)
            return "UPDATE 1"

    pool = _FakePool(_Conn())

    async def fake_get_pool():
        return pool

    async def fake_process_document(**kwargs):
        return True

    async def fake_markdown(**kwargs):
        return None

    class _NC:
        async def publish(self, *args):
            return None

    monkeypatch.setattr(nats_consumer, "get_pool", fake_get_pool)
    monkeypatch.setattr(nats_consumer, "process_document", fake_process_document)
    monkeypatch.setattr(nats_consumer, "convert_document_to_markdown", fake_markdown)

    await nats_consumer._process_document_message(
        _FakeMsg({"doc_id": DOC_ID, "user_id": USER_ID, "file_id": FILE_ID}),
        _NC(),
    )

    status_updates = [call for call in executed if "processing_status" in call[0]]
    assert status_updates
    assert all("user_id" in call[0] and "file_id" in call[0] for call in status_updates)
    assert all(call[-2:] == (USER_ID, FILE_ID) for call in status_updates)


@pytest.mark.asyncio
async def test_process_document_message_acks_malformed_or_legacy_document_ids(monkeypatch):
    async def fail_get_pool():  # pragma: no cover - must not run for invalid doc_id
        raise AssertionError("malformed messages must not touch DB")

    monkeypatch.setattr(nats_consumer, "get_pool", fail_get_pool)
    invalid = _FakeMsg({"doc_id": "not-a-uuid", "user_id": USER_ID, "file_id": FILE_ID})

    await nats_consumer._process_document_message(invalid, nc=None)

    assert invalid.acked == 1
    assert invalid.naked == 0

    executed: list[tuple] = []

    class _Conn:
        async def execute(self, *args):
            executed.append(args)
            return "UPDATE 1"

    async def fake_get_pool():
        return _FakePool(_Conn())

    monkeypatch.setattr(nats_consumer, "get_pool", fake_get_pool)
    legacy = _FakeMsg({"doc_id": DOC_ID, "user_id": USER_ID})

    await nats_consumer._process_document_message(legacy, nc=None)

    assert legacy.acked == 1
    assert legacy.naked == 0
    assert executed
    assert "file_id" not in executed[0][0]


@pytest.mark.asyncio
async def test_process_document_message_acks_when_processed_event_publish_fails(monkeypatch):
    class _Conn:
        async def fetchrow(self, query, *args):
            return {
                "storage_backend": "s3",
                "storage_path": "documents/synthetic-current-document",
                "file_type": "document",
                "content_type": "application/pdf",
                "size_bytes": 2048,
            }

        async def execute(self, *args):
            return "UPDATE 1"

    async def fake_get_pool():
        return _FakePool(_Conn())

    async def fake_process_document(**kwargs):
        return True

    async def fake_markdown(**kwargs):
        return None

    class _NC:
        async def publish(self, *args):
            raise RuntimeError("publish failed")

    monkeypatch.setattr(nats_consumer, "get_pool", fake_get_pool)
    monkeypatch.setattr(nats_consumer, "process_document", fake_process_document)
    monkeypatch.setattr(nats_consumer, "convert_document_to_markdown", fake_markdown)

    msg = _FakeMsg(
        {
            "doc_id": DOC_ID,
            "user_id": USER_ID,
            "file_id": FILE_ID,
            "extracted_text": "Rechnungstext " * 20,
        }
    )

    await nats_consumer._process_document_message(msg, _NC())

    assert msg.acked == 1
    assert msg.naked == 0


@pytest.mark.asyncio
async def test_process_document_message_converts_markdown_before_structured_extraction(monkeypatch):
    executed: list[tuple] = []

    class _Conn:
        async def fetchrow(self, query, *args):
            return {
                "storage_backend": "s3",
                "storage_path": "documents/synthetic-current-document",
                "file_type": "document",
                "content_type": "application/pdf",
                "size_bytes": 2048,
            }

        async def execute(self, *args):
            executed.append(args)
            return "UPDATE 1"

    async def fake_get_pool():
        return _FakePool(_Conn())

    calls: list[tuple[str, object]] = []

    async def fake_markdown(**kwargs):
        calls.append(("markdown", kwargs))
        return "# Invoice\n\nBrake Pads"

    async def fake_process_document(**kwargs):
        calls.append(("process", kwargs))
        return True

    monkeypatch.setattr(nats_consumer, "get_pool", fake_get_pool)
    monkeypatch.setattr(nats_consumer, "convert_document_to_markdown", fake_markdown)
    monkeypatch.setattr(nats_consumer, "process_document", fake_process_document)

    msg = _FakeMsg(
        {
            "doc_id": DOC_ID,
            "user_id": USER_ID,
            "file_id": FILE_ID,
            "is_text_pdf": False,
            "extracted_text": "q\n/R7 gs\n0 0 1 rg\n1 i\n1 2 3 4 re\nf\nQ\nq\nf\nQ",
        }
    )

    await nats_consumer._process_document_message(msg, _NCNoop())

    assert [name for name, _ in calls] == ["markdown", "process"]
    assert calls[0][1]["storage_path"] == "documents/synthetic-current-document"
    assert calls[1][1]["is_text_pdf"] is True
    assert calls[1][1]["extracted_text"] == "# Invoice\n\nBrake Pads"
    markdown_updates = [call for call in executed if "extracted_markdown" in call[0]]
    assert markdown_updates
    assert markdown_updates[0][1] == "# Invoice\n\nBrake Pads"


@pytest.mark.asyncio
async def test_process_document_message_reuses_existing_markdown_on_retry(monkeypatch):
    executed: list[tuple] = []

    class _Conn:
        async def fetchrow(self, query, *args):
            if "extracted_markdown" in query:
                return {
                    "extracted_text": "raw text",
                    "extracted_markdown": "# Existing\n\nMarkdown",
                }
            return {
                "storage_backend": "s3",
                "storage_path": "documents/synthetic-current-document",
                "file_type": "document",
                "content_type": "application/pdf",
                "size_bytes": 2048,
            }

        async def execute(self, *args):
            executed.append(args)
            return "UPDATE 1"

    async def fake_get_pool():
        return _FakePool(_Conn())

    async def fail_markdown(**kwargs):  # pragma: no cover - must not run
        raise AssertionError("existing extracted_markdown must be reused")

    calls: list[dict] = []

    async def fake_process_document(**kwargs):
        calls.append(kwargs)
        return True

    monkeypatch.setattr(nats_consumer, "get_pool", fake_get_pool)
    monkeypatch.setattr(nats_consumer, "convert_document_to_markdown", fail_markdown)
    monkeypatch.setattr(nats_consumer, "process_document", fake_process_document)

    msg = _FakeMsg({"doc_id": DOC_ID, "user_id": USER_ID, "file_id": FILE_ID})
    await nats_consumer._process_document_message(msg, _NCNoop())

    assert msg.acked == 1
    assert calls[0]["extracted_text"] == "# Existing\n\nMarkdown"
    assert not [call for call in executed if "extracted_markdown" in call[0]]


@pytest.mark.asyncio
async def test_process_document_message_naks_retryable_document_errors_without_marking_failed(monkeypatch):
    from enrichment.document_vlm import RetryableDocumentError

    executed: list[tuple] = []

    class _Conn:
        async def fetchrow(self, query, *args):
            return {
                "storage_backend": "s3",
                "storage_path": "documents/synthetic-current-document",
                "file_type": "document",
                "content_type": "application/pdf",
                "size_bytes": 2048,
            }

        async def execute(self, *args):
            executed.append(args)
            return "UPDATE 1"

    async def fake_get_pool():
        return _FakePool(_Conn())

    async def fake_process_document(**kwargs):
        raise RetryableDocumentError("broker unavailable")

    async def fake_markdown(**kwargs):
        return "# Invoice\n\nBrake Pads"

    monkeypatch.setattr(nats_consumer, "get_pool", fake_get_pool)
    monkeypatch.setattr(nats_consumer, "convert_document_to_markdown", fake_markdown)
    monkeypatch.setattr(nats_consumer, "process_document", fake_process_document)

    msg = _FakeMsg({"doc_id": DOC_ID, "user_id": USER_ID, "file_id": FILE_ID})
    await nats_consumer._process_document_message(msg, _NCNoop())

    assert msg.acked == 0
    assert msg.naked == 1
    assert not [call for call in executed if "processing_status" in call[0]]


@pytest.mark.asyncio
async def test_process_document_message_marks_failed_before_final_ack(monkeypatch):
    from enrichment.document_vlm import RetryableDocumentError

    executed: list[tuple] = []

    class _Conn:
        async def fetchrow(self, query, *args):
            return {
                "storage_backend": "s3",
                "storage_path": "documents/synthetic-current-document",
                "file_type": "document",
                "content_type": "application/pdf",
                "size_bytes": 2048,
            }

        async def execute(self, *args):
            executed.append(args)
            return "UPDATE 1"

    async def fake_get_pool():
        return _FakePool(_Conn())

    async def fake_process_document(**kwargs):
        raise RetryableDocumentError("broker unavailable")

    async def fake_markdown(**kwargs):
        return "# Invoice\n\nBrake Pads"

    monkeypatch.setattr(nats_consumer, "get_pool", fake_get_pool)
    monkeypatch.setattr(nats_consumer, "convert_document_to_markdown", fake_markdown)
    monkeypatch.setattr(nats_consumer, "process_document", fake_process_document)

    msg = _FakeMsg({"doc_id": DOC_ID, "user_id": USER_ID, "file_id": FILE_ID})
    msg.metadata.num_delivered = nats_consumer.MAX_RETRIES
    await nats_consumer._process_document_message(msg, _NCNoop())

    assert msg.acked == 1
    assert msg.naked == 0
    status_updates = [call for call in executed if "processing_status" in call[0]]
    assert status_updates
    assert status_updates[-1][1] == "failed"
    import_log_updates = [call for call in executed if "document_processed" in call[0]]
    assert import_log_updates
    assert import_log_updates[-1][-1] == "completed"


@pytest.mark.asyncio
async def test_document_processing_sends_in_progress_heartbeat(monkeypatch):
    monkeypatch.setattr(nats_consumer, "DOCUMENT_IN_PROGRESS_INTERVAL_SECONDS", 0.001)
    msg = _FakeMsg({})

    async def slow_work():
        await asyncio.sleep(0.01)
        return "done"

    assert await nats_consumer._run_with_in_progress_heartbeat(msg, slow_work(), 1.0) == "done"
    assert msg.in_progress_calls > 0


@pytest.fixture
def patch_pool(monkeypatch, conn):
    pool = _FakePool(conn)

    async def _get_pool():
        return pool

    monkeypatch.setattr(nats_consumer, "get_pool", _get_pool)
    return pool


# ---------------------------------------------------------------------------
# Seed helpers (mirror patterns from test_readiness.py — kept local to this
# file so it stays self-contained).
# ---------------------------------------------------------------------------


async def _insert_hrv_night_history(conn, uid: str, n_days: int = 30):
    """Seed n_days of nightly RMSSD ending yesterday in health_hrv_night_values."""
    for i in range(1, n_days + 1):
        rmssd = 50.0 + (5.0 if i % 2 == 0 else -5.0)
        await conn.execute(
            """
            INSERT INTO health_hrv_night_values (user_id, ts, rmssd_ms)
            VALUES ($1::uuid,
                    (CURRENT_DATE - $2::int)::timestamptz - INTERVAL '6 hours',
                    $3)
            ON CONFLICT (user_id, ts) DO NOTHING
            """,
            uid,
            i,
            rmssd,
        )


async def _insert_hrv_today(conn, uid: str, rmssd: float = 60.0):
    await conn.execute(
        """
        INSERT INTO health_snapshots (user_id, measured_at_utc, rmssd_ms, source_type)
        VALUES ($1::uuid, NOW() - INTERVAL '2 hours', $2, 'garmin_fit')
        """,
        uid,
        rmssd,
    )


async def _insert_sleep(conn, uid: str, score: int = 82):
    await conn.execute(
        """
        INSERT INTO health_sleep
            (user_id, calendar_date, sleep_start_utc, sleep_end_utc,
             deep_seconds, light_seconds, rem_seconds, score_overall, source_type)
        VALUES ($1::uuid,
                CURRENT_DATE,
                NOW() - INTERVAL '10 hours',
                NOW() - INTERVAL '2 hours',
                $2, $2, $2, $3, 'garmin_fit')
        """,
        uid,
        7 * 3600 // 3,
        score,
    )


async def _insert_pref(conn, uid: str, pref: str = "skadia"):
    await conn.execute(
        """
        INSERT INTO user_readiness_preferences (user_id, preferred_source)
        VALUES ($1::uuid, $2)
        ON CONFLICT (user_id) DO UPDATE
            SET preferred_source = EXCLUDED.preferred_source, updated_at = NOW()
        """,
        uid,
        pref,
    )


async def _fetch_readiness_cache(conn, uid: str):
    return await conn.fetchrow(
        """
        SELECT data, expires_at
          FROM analytics_cache
         WHERE user_id = $1::uuid AND cache_key = 'readiness'
        """,
        uid,
    )


# ---------------------------------------------------------------------------
# Tests
# ---------------------------------------------------------------------------


async def test_message_writes_readiness_cache(conn, patch_pool):
    """End-to-end: a NATS message for a seeded user produces a readiness
    cache row with expires_at set."""
    uid = await seed_user(conn)
    await _insert_hrv_night_history(conn, uid)
    await _insert_hrv_today(conn, uid)
    await _insert_sleep(conn, uid)
    await _insert_pref(conn, uid)

    msg = _FakeMsg({"user_id": uid})
    await nats_consumer._process_analytics_message(msg, nc=None, publisher=_FakePub())

    row = await _fetch_readiness_cache(conn, uid)
    assert row is not None, "readiness cache row missing"
    assert row["expires_at"] is not None
    data = row["data"]
    if isinstance(data, str):
        data = json.loads(data)
    # Either fully scored or refused — both are valid envelopes; the point of
    # this test is that the row was written by the dispatch loop.
    assert "refused" in data
    assert msg.acked == 1


async def test_blank_user_writes_no_data_refused(conn, patch_pool):
    """A user with no health data still gets a refused envelope written."""
    uid = await seed_user(conn)

    msg = _FakeMsg({"user_id": uid})
    await nats_consumer._process_analytics_message(msg, nc=None, publisher=_FakePub())

    row = await _fetch_readiness_cache(conn, uid)
    assert row is not None
    data = row["data"]
    if isinstance(data, str):
        data = json.loads(data)
    assert data["refused"] is True
    assert data["refusal_reason"] == "no_data"


@pytest.mark.asyncio
async def test_clustering_preserves_outer_user_context(conn: asyncpg.Connection) -> None:
    caller = await seed_user(conn)
    subject = await seed_user(conn)
    await conn.execute("SELECT set_config('app.current_user_id', $1, true)", caller)
    assert await nats_consumer.cluster_activities(conn, subject) == []
    assert await conn.fetchval("SELECT current_setting('app.current_user_id')") == caller


async def test_module_failure_isolation(conn, patch_pool, monkeypatch):
    """If cluster_activities raises, readiness still gets written."""
    import nats_analytics

    uid = await seed_user(conn)

    async def _boom(_conn, _uid):
        raise RuntimeError("clusters exploded")

    before = nats_runtime.get_metrics()
    await nats_analytics._upsert_analytics_cache(conn, uid, "clusters", [{"id": 42}])
    monkeypatch.setattr(nats_consumer, "cluster_activities", _boom)

    msg = _FakeMsg({"user_id": uid})
    await nats_consumer._process_analytics_message(msg, nc=None, publisher=_FakePub())

    row = await _fetch_readiness_cache(conn, uid)
    assert row is not None, "readiness cache missing despite cluster_activities failure"
    cached = await conn.fetchval(
        "SELECT data FROM analytics_cache WHERE user_id=$1::uuid AND cache_key='clusters'", uid
    )
    assert json.loads(cached) == [{"id": 42}]
    after = nats_runtime.get_metrics()
    assert after["errors_total"] == before["errors_total"] + 1
    assert after["clustering_errors_total"] == before["clustering_errors_total"] + 1
    assert after["processed_total"] == before["processed_total"]
    assert msg.acked == 1


async def test_pref_race_triggers_publisher(conn, patch_pool):
    """Force the pref-race path; the dispatch publisher must be called once."""
    uid = await seed_user(conn)
    await _insert_hrv_night_history(conn, uid)
    await _insert_hrv_today(conn, uid)
    await _insert_sleep(conn, uid)
    await _insert_pref(conn, uid, "skadia")

    orig = readiness_mod._read_pref
    call_count = {"n": 0}

    async def racy_read(c, user_id):
        call_count["n"] += 1
        if call_count["n"] == 1:
            return await orig(c, user_id)
        await c.execute(
            """
            UPDATE user_readiness_preferences
               SET preferred_source='manufacturer',
                   updated_at = NOW() + INTERVAL '1 second'
             WHERE user_id=$1::uuid
            """,
            user_id,
        )
        return await orig(c, user_id)

    pub = _FakePub()
    msg = _FakeMsg({"user_id": uid})

    readiness_mod._read_pref = racy_read
    try:
        await nats_consumer._process_analytics_message(msg, nc=None, publisher=pub)
    finally:
        readiness_mod._read_pref = orig

    assert pub.calls == [uid], f"expected one re-publish, got {pub.calls!r}"


# ---------------------------------------------------------------------------
# _BoundedSemaphoreMap tests
# ---------------------------------------------------------------------------


def test_bounded_semaphore_map_cap():
    """Inserting more than cap entries keeps map size at or below cap.

    Only idle (not-acquired) semaphores may be evicted.  With cap=10 and
    10 001 distinct keys (all idle), the map must not exceed 10 000.
    """
    cap = 10_000
    sm = nats_runtime._BoundedSemaphoreMap(initial_value=2, cap=cap, ttl=3600)
    for i in range(cap + 1):
        _ = sm[f"user-{i}"]

    assert len(sm) <= cap, f"map grew to {len(sm)}, expected <= {cap}"


def test_bounded_semaphore_map_ttl_eviction():
    """Accessing a key after TTL expiry returns a fresh (unused) semaphore.

    We cannot inject wall-clock time directly, so we use a tiny TTL and
    monkeypatch time.monotonic to simulate passage of time.
    """
    ttl = 10  # 10 s TTL for the test
    sm = nats_runtime._BoundedSemaphoreMap(initial_value=2, cap=10_000, ttl=ttl)

    real_mono = time.monotonic

    # Step 1 – prime user-A at t=0
    t_base = real_mono()
    mono_calls = [t_base]

    def fake_mono():
        return mono_calls[0]

    original = nats_runtime.time.monotonic
    nats_runtime.time.monotonic = fake_mono
    try:
        sem_a_first = sm["user-A"]
        assert sem_a_first._value == 2

        # Step 2 – advance fake clock beyond TTL
        mono_calls[0] = t_base + ttl + 1

        # Add a second key to trigger _maybe_evict (cap not exceeded yet, but
        # TTL-expired stale entries should be cleaned up)
        _ = sm["user-B"]

        # At this point user-A should have been evicted (it was idle + stale).
        # Accessing user-A again must create a brand-new semaphore.
        sem_a_second = sm["user-A"]
    finally:
        nats_runtime.time.monotonic = original

    # A fresh Semaphore has _value == initial_value (2).
    assert sem_a_second._value == 2
    # The two objects must be different instances (eviction happened).
    assert sem_a_second is not sem_a_first, "Expected a new Semaphore after TTL eviction, got the same object"


def test_bounded_semaphore_map_acquired_never_evicted():
    """An acquired (held) semaphore must not be evicted even when over cap.

    Safety requirement: evicting an acquired semaphore would leave waiting
    coroutines permanently blocked on a semaphore that no-one will release.
    """
    cap = 5
    sm = nats_runtime._BoundedSemaphoreMap(initial_value=1, cap=cap, ttl=3600)

    # Acquire user-protected's semaphore synchronously (no await needed for
    # Semaphore._value manipulation in a unit test — we set _value directly to
    # simulate an active acquire without running the event loop).
    protected_sem = sm["user-protected"]
    protected_sem._value = 0  # simulate acquired (makes locked() return True)

    # Now flood with cap+1 additional idle users to trigger eviction.
    for i in range(cap + 1):
        _ = sm[f"user-idle-{i}"]

    # The protected semaphore must still be present and identical.
    assert "user-protected" in sm, "acquired semaphore was evicted — safety violation"
    retrieved = sm["user-protected"]
    assert retrieved is protected_sem, "acquired semaphore was replaced — safety violation"


def test_bounded_semaphore_map_logs_warning_above_double_cap(caplog):
    """When the map exceeds 2x cap, a warning is emitted.

    This acts as a watchdog for leaked (stuck-acquired) semaphores: normal
    eviction keeps the map at or near cap, so exceeding 2x cap indicates that
    many semaphores are permanently locked and cannot be freed.
    """
    import logging

    cap = 3
    sm = nats_runtime._BoundedSemaphoreMap(initial_value=1, cap=cap, ttl=3600)

    # Directly inject 2*cap+1 locked (stuck) semaphores into the internal store
    # without going through __getitem__ so that eviction is not triggered
    # piecemeal during setup.  This simulates the stuck-worker scenario where
    # semaphores are acquired but never released.
    now = time.monotonic()
    for i in range(2 * cap + 1):
        sem = asyncio.Semaphore(1)
        sem._value = 0  # simulate permanently acquired (locked() == True)
        sm._store[f"user-stuck-{i}"] = (sem, now)

    # Now trigger one normal __getitem__ access; _maybe_evict will see
    # len(store) == 2*cap+1 > 2*cap and must emit the watchdog warning.
    with caplog.at_level(logging.WARNING, logger="nats_consumer"):
        sm._maybe_evict(time.monotonic())

    assert any("2x cap" in record.message or "above 2x cap" in record.message for record in caplog.records), (
        f"Expected 2x-cap warning, got: {[r.message for r in caplog.records]}"
    )


@pytest.mark.asyncio
async def test_publish_progress_sanitizes_subject_for_strict_nats_validation():
    from progress import publish_progress

    published: list[tuple[str, bytes]] = []

    class _RecordingNC:
        async def publish(self, subject: str, payload: bytes):
            published.append((subject, payload))

    nc = _RecordingNC()
    await publish_progress(nc, DOC_ID, "step", "running", user_id=USER_ID)
    await publish_progress(nc, DOC_ID, "step", "running", user_id="  " + USER_ID + "  ")
    await publish_progress(nc, DOC_ID, "step", "running", user_id="bad.user>* id")
    await publish_progress(nc, DOC_ID, "step", "running", user_id="")

    assert [s for s, _ in published] == [
        f"skadia.enrichment.progress.{USER_ID}",
        f"skadia.enrichment.progress.{USER_ID}",
        "skadia.enrichment.progress",
        "skadia.enrichment.progress",
    ]


@pytest.mark.parametrize("cluster_fails", [False, True])
@pytest.mark.parametrize("readiness_running", [False, True])
@pytest.mark.asyncio
async def test_analytics_dispatch_keeps_module_isolation_and_delivery_policy(
    monkeypatch, cluster_fails, readiness_running
):
    calls = []
    publisher = _FakePub()

    class _Conn:
        async def execute(self, query, *args):
            calls.append(("cache", args))

    async def get_pool():
        return _FakePool(_Conn())

    async def clusters(conn, user_id):
        calls.append(("clusters", user_id))
        if cluster_fails:
            raise RuntimeError("synthetic clustering failure")
        return [{"id": 42}]

    async def readiness(conn, user_id, received_publisher):
        assert received_publisher is publisher
        calls.append(("readiness", user_id))
        return {"refusal_reason": "already_running"} if readiness_running else {}

    monkeypatch.setattr(nats_consumer, "get_pool", get_pool)
    monkeypatch.setattr(nats_consumer, "cluster_activities", clusters)
    monkeypatch.setattr(nats_consumer, "handle_readiness_message", readiness)
    msg = _FakeMsg({"user_id": USER_ID})
    before = nats_runtime.get_metrics()

    await nats_consumer._process_analytics_message(msg, nc=None, publisher=publisher)

    assert ("clusters", USER_ID) in calls
    assert ("readiness", USER_ID) in calls
    assert [args for name, args in calls if name == "cache"] == (
        [] if cluster_fails else [(USER_ID, "clusters", '[{"id": 42}]')]
    )
    assert msg.acked == int(not readiness_running)
    assert msg.naked == int(readiness_running)
    after = nats_runtime.get_metrics()
    assert after["active_tasks"] == before["active_tasks"]
    assert after["errors_total"] - before["errors_total"] == int(cluster_fails)
    assert after["clustering_errors_total"] - before["clustering_errors_total"] == int(cluster_fails)
    assert after["processed_total"] - before["processed_total"] == int(not cluster_fails and not readiness_running)


@pytest.mark.parametrize("delivery", [1, nats_consumer.MAX_RETRIES])
@pytest.mark.asyncio
async def test_analytics_dispatch_retries_pool_failure_until_terminal_delivery(monkeypatch, delivery):
    async def get_pool():
        raise RuntimeError("synthetic unavailable pool")

    monkeypatch.setattr(nats_consumer, "get_pool", get_pool)
    msg = _FakeMsg({"user_id": USER_ID})
    msg.metadata.num_delivered = delivery
    before = nats_runtime.get_metrics()

    await nats_consumer._process_analytics_message(msg, nc=None, publisher=_FakePub())

    assert msg.acked == int(delivery == nats_consumer.MAX_RETRIES)
    assert msg.naked == int(delivery < nats_consumer.MAX_RETRIES)
    assert nats_runtime.get_metrics()["active_tasks"] == before["active_tasks"]
    assert nats_runtime.get_metrics()["errors_total"] == before["errors_total"] + 1


@pytest.mark.asyncio
async def test_document_heartbeat_timeout_cancels_work_and_stops_heartbeats(monkeypatch):
    monkeypatch.setattr(nats_consumer, "DOCUMENT_IN_PROGRESS_INTERVAL_SECONDS", 0.001)
    cancelled = asyncio.Event()
    msg = _FakeMsg({})

    async def work():
        try:
            await asyncio.Event().wait()
        finally:
            cancelled.set()

    with pytest.raises(TimeoutError):
        await nats_consumer._run_with_in_progress_heartbeat(msg, work(), 0.02)

    assert cancelled.is_set()
    heartbeat_count = msg.in_progress_calls
    await asyncio.sleep(0.01)
    assert msg.in_progress_calls == heartbeat_count


@pytest.mark.asyncio
async def test_document_heartbeat_wrapper_supports_messages_without_heartbeat():
    async def work():
        return "synthetic result"

    assert await nats_consumer._run_with_in_progress_heartbeat(object(), work(), 1.0) == "synthetic result"


@pytest.mark.parametrize("delivery", [1, nats_consumer.MAX_RETRIES])
@pytest.mark.asyncio
async def test_photo_dispatch_retries_and_records_terminal_failure(monkeypatch, delivery):
    writes = []

    class _Conn:
        async def fetchrow(self, query, *args):
            if "enable_photo_clip_embedding" in query:
                return {"enable_photo_clip_embedding": True}
            if query.startswith("SELECT activity_id"):
                return {"activity_id": DOC_ID}
            return {
                "storage_backend": "local",
                "storage_path": "user/media/synthetic-photo.jpg",
                "file_type": "media",
                "content_type": "image/jpeg",
                "size_bytes": 1234,
            }

        async def fetchval(self, query, *args):
            return 0

        async def execute(self, query, *args):
            writes.append((query, args))

    async def unavailable_download(*args, **kwargs):
        raise RuntimeError("synthetic storage failure")

    clip = types.ModuleType("models.clip")
    clip.embed_image = clip.embed_video_bytes = clip.is_video = None
    monkeypatch.setitem(sys.modules, "models.clip", clip)
    monkeypatch.setattr(nats_consumer, "download_user_file", unavailable_download)
    msg = _FakeMsg({"photo_id": PHOTO_ID, "user_id": USER_ID, "file_id": FILE_ID})
    msg.metadata.num_delivered = delivery
    before = nats_runtime.get_metrics()

    await nats_consumer._process_photo_embed(msg, _FakePool(_Conn()), nc=None)

    terminal = delivery == nats_consumer.MAX_RETRIES
    assert msg.acked == int(terminal)
    assert msg.naked == int(not terminal)
    assert len(writes) == int(terminal)
    if terminal:
        assert "INSERT INTO enrichment_errors" in writes[0][0]
        assert writes[0][1] == (DOC_ID, f"Photo {PHOTO_ID}: synthetic storage failure")
    after = nats_runtime.get_metrics()
    assert after["active_tasks"] == before["active_tasks"]
    assert after["errors_total"] == before["errors_total"] + 1
    assert after["processed_total"] == before["processed_total"]


@pytest.mark.asyncio
async def test_photo_catchup_updates_progress_and_publishes_file_reference(monkeypatch):
    writes = []
    published = []

    class _Conn:
        async def fetch(self, query):
            if "GROUP BY ap.user_id" in query:
                return [{"user_id": USER_ID, "total": 3, "missing": 1}]
            return [{"id": PHOTO_ID, "user_id": USER_ID, "file_id": FILE_ID, "content_type": "image/jpeg"}]

        async def execute(self, query, *args):
            writes.append((query, args))
            return "UPDATE 0"

    class _JS:
        async def publish(self, subject, payload):
            published.append((subject, json.loads(payload)))

    async def stop_after_iteration(seconds):
        assert seconds == 60
        raise asyncio.CancelledError()

    monkeypatch.setattr(nats_consumer.asyncio, "sleep", stop_after_iteration)

    with pytest.raises(asyncio.CancelledError):
        await nats_consumer._catchup_missing_embeddings(_FakePool(_Conn()), _JS())

    assert writes[0][1] == (USER_ID, 2, 3)
    assert "INSERT INTO background_jobs" in writes[1][0]
    assert writes[1][1] == (USER_ID, 2, 3)
    assert "SET status = 'completed'" in writes[2][0]
    assert published == [
        (
            "skadia.photo.embed",
            {
                "photo_id": PHOTO_ID,
                "user_id": USER_ID,
                "file_id": FILE_ID,
                "content_type": "image/jpeg",
                "video_clip_frames": 4,
            },
        )
    ]
