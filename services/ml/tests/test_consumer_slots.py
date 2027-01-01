"""Slot sharing between the users and between the consumers."""

import asyncio
import contextlib
import json
import types
import uuid

import nats
import pytest

import nats_analytics
import nats_consumer
import nats_document
import nats_runtime

SHARED_SLOTS = 5
DOCUMENT_SLOTS = 3
USER_SLOTS = 2
FETCHED_MESSAGES = 20

FIRST_USER = str(uuid.uuid4())
OTHER_USER = str(uuid.uuid4())


async def wait_until(condition):
    async with asyncio.timeout(2):
        while not condition():
            await asyncio.sleep(0.001)


def message(**payload):
    msg = types.SimpleNamespace(
        data=json.dumps(payload).encode(),
        metadata=types.SimpleNamespace(num_delivered=1),
        acked=0,
        naked=0,
        delay=None,
        beats=0,
        is_acked=False,
    )

    async def ack():
        msg.acked += 1
        msg.is_acked = True

    async def nak(delay=None):
        msg.naked += 1
        msg.delay = delay
        msg.is_acked = True

    async def in_progress():
        msg.beats += 1

    msg.ack, msg.nak, msg.in_progress = ack, nak, in_progress
    return msg


def document(user_id: str = FIRST_USER):
    doc_id = str(uuid.uuid4())
    msg = message(doc_id=doc_id, user_id=user_id, file_id=str(uuid.uuid4()))
    msg.doc_id = doc_id
    return msg


class Service:
    """The registered consumers on in-memory queues, with documents held open."""

    def __init__(self):
        self.queues = {name: asyncio.Queue() for name in ("document", "photo", "analytics")}
        self.fetched: list = []
        self.running: list[str] = []
        self.peak = 0
        self.failing: set[str] = set()
        self.finish = asyncio.Event()
        self.statuses: list[tuple[str, str]] = []
        self.photo_handled = asyncio.Event()
        self.analytics_users: list[str] = []
        self.analytics_running: list[str] = []
        self.finish_analytics = asyncio.Event()
        self.finish_analytics.set()
        self.tasks: list[asyncio.Task] = []

    def subscription(self, subject: str):
        name = subject.split(".")[1]

        async def fetch(**kwargs):
            try:
                msg = await asyncio.wait_for(self.queues[name].get(), 0.005)
            except TimeoutError:
                raise nats.errors.TimeoutError from None
            if name == "document":
                self.fetched.append(msg)
            return [msg]

        return types.SimpleNamespace(fetch=fetch)

    async def process_document(self, *, doc_id, **kwargs):
        self.running.append(doc_id)
        self.peak = max(self.peak, len(self.running))
        try:
            await self.finish.wait()
            if doc_id in self.failing:
                raise RuntimeError("synthetic failure")
            return True
        finally:
            self.running.remove(doc_id)

    async def cluster_activities(self, conn, user_id):
        assert user_id not in self.analytics_running, "Jobs of one user must not overlap"
        self.analytics_users.append(user_id)
        self.analytics_running.append(user_id)
        try:
            await self.finish_analytics.wait()
        finally:
            self.analytics_running.remove(user_id)

    def add(self, name, *messages):
        for msg in messages:
            self.queues[name].put_nowait(msg)

    async def stop(self):
        for task in self.tasks:
            task.cancel()
        await asyncio.gather(*self.tasks, return_exceptions=True)


@pytest.fixture
async def service(monkeypatch):
    svc = Service()

    class Connection:
        async def fetchrow(self, query, *args):
            return {
                "storage_backend": "local",
                "storage_path": "synthetic",
                "file_type": "document",
                "content_type": "application/pdf",
                "size_bytes": 1,
            }

        async def execute(self, query, *args):
            if "SET processing_status" in query:
                svc.statuses.append((args[1], args[0]))
            return "UPDATE 1"

    class Pool:
        @contextlib.asynccontextmanager
        async def acquire(self, timeout=None):
            yield Connection()

    async def get_pool():
        return Pool()

    async def nothing(*args, **kwargs):
        return None

    async def ready(*args):
        return True

    async def storage_ready():
        return {"local": {"status": "ready", "base_path": "/tmp"}, "s3": {"status": "disabled"}}

    async def pull_subscribe(subject, **kwargs):
        return svc.subscription(subject)

    async def handle_photo(*args):
        svc.photo_handled.set()

    monkeypatch.setenv("SKADIA_DEPLOYMENT_PROFILE", "full")
    monkeypatch.setattr(nats_consumer, "get_storage_readiness_async", storage_ready)
    monkeypatch.setattr(nats_consumer, "get_pool", get_pool)
    monkeypatch.setattr(nats_consumer, "_ensure_stream", nothing)
    monkeypatch.setattr(nats_consumer, "_photo_ready", ready)
    monkeypatch.setattr(nats_consumer, "_catchup_missing_embeddings", nothing)
    monkeypatch.setattr(nats_consumer, "_process_photo_embed", handle_photo)
    monkeypatch.setattr(nats_consumer, "cluster_activities", svc.cluster_activities)
    monkeypatch.setattr(nats_consumer, "handle_readiness_message", nothing)
    monkeypatch.setattr(nats_consumer, "convert_document_to_markdown", nothing)
    monkeypatch.setattr(nats_consumer, "process_document", svc.process_document)
    monkeypatch.setattr(nats_consumer, "DOCUMENT_IN_PROGRESS_INTERVAL_SECONDS", 0.005)
    # Semaphores belong to one event loop, and every test has its own.
    monkeypatch.setattr(nats_consumer, "_global_semaphore", asyncio.Semaphore(SHARED_SLOTS))
    monkeypatch.setattr(nats_document, "_document_semaphore", asyncio.Semaphore(DOCUMENT_SLOTS), raising=False)
    monkeypatch.setattr(nats_document, "_user_semaphores", nats_runtime._BoundedSemaphoreMap(USER_SLOTS))
    monkeypatch.setattr(nats_analytics, "_analytics_semaphores", nats_runtime._BoundedSemaphoreMap(1))
    monkeypatch.setattr(nats_analytics, "ANALYTICS_HEARTBEAT_SECONDS", 0.005, raising=False)

    async def publish(*args):
        return None

    nc = types.SimpleNamespace(
        jetstream=lambda: types.SimpleNamespace(pull_subscribe=pull_subscribe),
        publish=publish,
    )
    svc.nc = nc
    svc.tasks = await nats_consumer.start_consumers(nc)
    try:
        yield svc
    finally:
        await svc.stop()


async def assert_all_slots_free():
    """Every slot can be taken again, and no release added one."""
    for semaphore, size in (
        (nats_consumer._global_semaphore, SHARED_SLOTS),
        (nats_document._document_semaphore, DOCUMENT_SLOTS),
        (nats_document._user_semaphores[FIRST_USER], USER_SLOTS),
    ):
        for _ in range(size):
            await asyncio.wait_for(semaphore.acquire(), 1)
        assert semaphore.locked()


def test_limits_leave_shared_slots_for_photos_and_analytics():
    assert nats_document.MAX_CONCURRENT_PER_USER == USER_SLOTS
    assert nats_document.MAX_CONCURRENT_DOCUMENTS == DOCUMENT_SLOTS
    assert nats_consumer.MAX_GLOBAL_CONCURRENT == SHARED_SLOTS
    assert nats_consumer.MAX_FETCHED_MESSAGES == FETCHED_MESSAGES


async def test_six_documents_of_one_user_hold_up_nobody_else(service):
    mine = [document() for _ in range(6)]
    service.add("document", *mine)
    await wait_until(lambda: len(service.running) == USER_SLOTS)
    await asyncio.sleep(0.05)
    assert len(service.running) == USER_SLOTS

    other = document(OTHER_USER)
    service.add("photo", object())
    service.add("analytics", message(user_id=OTHER_USER))
    service.add("document", other)

    await asyncio.wait_for(service.photo_handled.wait(), 1)
    await wait_until(lambda: service.analytics_users == [OTHER_USER])
    await wait_until(lambda: other.doc_id in service.running)

    service.finish.set()
    await wait_until(lambda: all(msg.acked == 1 for msg in [*mine, other]))


async def test_waiting_document_keeps_its_delivery_alive(service):
    messages = [document() for _ in range(USER_SLOTS + 1)]
    service.add("document", *messages)
    await wait_until(lambda: len(service.fetched) == len(messages) and len(service.running) == USER_SLOTS)

    waiting = messages[-1]
    assert waiting.doc_id not in service.running
    await wait_until(lambda: waiting.beats > 1)

    service.finish.set()
    await wait_until(lambda: waiting.acked == 1)
    beats = waiting.beats
    await asyncio.sleep(0.02)
    assert waiting.beats == beats, "A finished delivery must not be renewed"


async def test_documents_of_many_users_leave_shared_slots_free(service):
    service.add("document", *(document(str(uuid.uuid4())) for _ in range(FETCHED_MESSAGES + 5)))
    await wait_until(lambda: len(service.fetched) == FETCHED_MESSAGES)
    await asyncio.sleep(0.05)
    assert len(service.running) == DOCUMENT_SLOTS
    assert len(service.fetched) == FETCHED_MESSAGES, "The rest stays in the queue without using up deliveries"

    service.add("photo", object())
    await asyncio.wait_for(service.photo_handled.wait(), 1)


async def test_failed_documents_return_their_slots(service):
    messages = [document() for _ in range(6)]
    service.failing = {msg.doc_id for msg in messages[:4]}
    service.add("document", *messages)
    service.finish.set()

    await wait_until(lambda: all(msg.acked + msg.naked == 1 for msg in messages))
    assert [msg.naked for msg in messages] == [1, 1, 1, 1, 0, 0]
    assert service.peak <= USER_SLOTS
    await service.stop()
    await assert_all_slots_free()


@pytest.mark.parametrize("stage", ["user", "document", "shared"])
async def test_shutdown_while_waiting_returns_every_slot(service, stage):
    user_slots = [nats_document._user_semaphores[FIRST_USER]] * USER_SLOTS
    held = {
        "user": user_slots,
        "document": [nats_document._document_semaphore] * DOCUMENT_SLOTS,
        "shared": [nats_consumer._global_semaphore] * SHARED_SLOTS,
    }[stage]
    messages = [document(), document()]

    # Let both documents arrive at the first slot, then move them on to the
    # one under test.
    for semaphore in user_slots:
        await asyncio.wait_for(semaphore.acquire(), 1)
    service.add("document", *messages)
    await wait_until(lambda: len(service.fetched) == len(messages) and all(msg.beats for msg in messages))
    if stage != "user":
        for semaphore in held:
            await asyncio.wait_for(semaphore.acquire(), 1)
        for semaphore in user_slots:
            semaphore.release()
        await asyncio.sleep(0.02)
        assert nats_document._user_semaphores[FIRST_USER].locked(), "The documents moved on to the next slot"
    assert service.running == []

    await service.stop()
    assert [(msg.acked, msg.naked, msg.delay) for msg in messages] == [(0, 1, 30)] * 2
    assert service.statuses == []
    for semaphore in held:
        semaphore.release()
    await assert_all_slots_free()


async def test_one_user_can_hold_twenty_fetched_documents(service):
    mine = [document() for _ in range(FETCHED_MESSAGES + 5)]
    service.add("document", *mine)
    await wait_until(lambda: len(service.fetched) == FETCHED_MESSAGES)
    await asyncio.sleep(0.05)
    assert len(service.fetched) == FETCHED_MESSAGES
    assert len(service.running) == USER_SLOTS

    service.finish.set()
    await wait_until(lambda: all(msg.acked == 1 for msg in mine))


async def test_shutdown_during_the_last_delivery_fails_the_document(service):
    messages = [document() for _ in range(USER_SLOTS + 1)]
    for msg in messages:
        msg.metadata.num_delivered = nats_runtime.MAX_RETRIES
    service.add("document", *messages)
    await wait_until(lambda: len(service.fetched) == len(messages) and len(service.running) == USER_SLOTS)

    await service.stop()
    assert [(msg.acked, msg.naked) for msg in messages] == [(1, 0)] * len(messages)
    assert sorted(service.statuses) == sorted((msg.doc_id, "failed") for msg in messages)
    await assert_all_slots_free()


async def stop_loop_with(msg, handler, return_message):
    """Run the loop for one message and shut it down before the handler can finish."""
    fetched = False

    async def fetch(**kwargs):
        nonlocal fetched
        if fetched:
            raise asyncio.CancelledError
        fetched = True
        return [msg]

    await asyncio.wait_for(
        nats_consumer._pull_loop(
            types.SimpleNamespace(fetch=fetch),
            handler,
            "test",
            max_inflight=2,
            handler_takes_slot=True,
            return_message=return_message,
        ),
        1,
    )


async def test_shutdown_returns_a_message_whose_handler_never_started():
    msg = message()

    async def handler(msg):
        pytest.fail("The task is cancelled before its first step")

    await stop_loop_with(msg, handler, lambda msg: msg.nak(delay=30))
    assert (msg.naked, msg.delay) == (1, 30)


async def test_shutdown_leaves_a_settled_message_alone(service):
    async def publish(*args):
        # Stand still between the last two steps, after the acknowledgement.
        await msg.ack()
        await asyncio.Event().wait()

    msg = document()
    service.nc.publish = publish
    service.finish.set()
    service.add("document", msg)
    await wait_until(lambda: msg.acked)

    await service.stop()
    assert (msg.acked, msg.naked) == (1, 0)


@pytest.mark.parametrize("fault", ["closed", "hanging"])
async def test_shutdown_ends_when_messages_cannot_be_returned(monkeypatch, caplog, fault):
    monkeypatch.setattr(nats_consumer, "SHUTDOWN_RETURN_TIMEOUT_SECONDS", 0.02)

    async def return_message(msg):
        if fault == "closed":
            raise nats.errors.ConnectionClosedError
        await asyncio.Event().wait()

    async def handler(msg):
        return None

    await stop_loop_with(message(), handler, return_message)
    assert "could not return 1 of 1 messages" in caplog.text


async def test_analytics_jobs_of_one_user_hold_up_nobody_else(service):
    service.finish_analytics.clear()
    mine = [message(user_id=FIRST_USER) for _ in range(6)]
    service.add("analytics", *mine)
    await wait_until(lambda: service.analytics_running == [FIRST_USER])
    await asyncio.sleep(0.05)

    other = message(user_id=OTHER_USER)
    service.add("photo", object())
    service.add("analytics", other)
    await asyncio.wait_for(service.photo_handled.wait(), 1)
    await wait_until(lambda: service.analytics_running == [FIRST_USER, OTHER_USER])
    await wait_until(lambda: all(msg.beats > 1 for msg in mine))

    service.finish_analytics.set()
    await wait_until(lambda: all(msg.acked == 1 for msg in [*mine, other]))
    assert service.analytics_users.count(FIRST_USER) == len(mine), "Every request is computed"
    assert not any(msg.naked for msg in mine)


async def test_shutdown_returns_the_slots_of_waiting_analytics_jobs(service):
    service.finish_analytics.clear()
    messages = [message(user_id=FIRST_USER) for _ in range(3)]
    messages[-1].metadata.num_delivered = nats_runtime.MAX_RETRIES
    service.add("analytics", *messages)
    await wait_until(lambda: all(msg.beats for msg in messages))
    assert service.analytics_running == [FIRST_USER]

    await service.stop()
    assert service.analytics_running == []
    assert [(msg.acked, msg.naked, msg.delay) for msg in messages] == [(0, 1, 30), (0, 1, 30), (1, 0, None)]
    await assert_all_slots_free()
    await asyncio.wait_for(nats_analytics._analytics_semaphores[FIRST_USER].acquire(), 1)


async def test_stuck_analytics_job_gives_its_slots_to_the_next(service, monkeypatch):
    monkeypatch.setattr(nats_analytics, "ANALYTICS_WORK_TIMEOUT_SECONDS", 0.1)
    service.finish_analytics.clear()
    stuck, last, waiting = (message(user_id=FIRST_USER) for _ in range(3))
    last.metadata.num_delivered = nats_runtime.MAX_RETRIES
    service.add("analytics", stuck, last, waiting)

    await wait_until(lambda: stuck.naked == 1)
    await wait_until(lambda: last.acked == 1)
    # Its wait was longer than the limit, which only counts the computation.
    assert not waiting.is_acked
    service.finish_analytics.set()
    await wait_until(lambda: waiting.acked == 1)
    await service.stop()
    await assert_all_slots_free()
