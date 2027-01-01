"""Characterization tests for shared queue bookkeeping and delivery helpers."""

import asyncio
from types import SimpleNamespace
from unittest.mock import AsyncMock

import pytest

import nats_runtime


@pytest.mark.parametrize("payload", [b"not json", b"\xff"])
@pytest.mark.asyncio
async def test_invalid_payload_is_acknowledged(payload):
    msg = SimpleNamespace(data=payload, ack=AsyncMock())

    assert await nats_runtime._decode_or_ack(msg, "synthetic event") is None
    msg.ack.assert_awaited_once_with()


@pytest.mark.asyncio
async def test_valid_payload_is_left_for_the_handler():
    msg = SimpleNamespace(data=b'{"user_id": "synthetic-user"}', ack=AsyncMock())

    assert await nats_runtime._decode_or_ack(msg, "synthetic event") == {"user_id": "synthetic-user"}
    msg.ack.assert_not_awaited()


@pytest.mark.parametrize(
    ("delivered", "terminal"),
    [
        (1, False),
        (nats_runtime.MAX_RETRIES - 1, False),
        (nats_runtime.MAX_RETRIES, True),
        (nats_runtime.MAX_RETRIES + 1, True),
        (None, True),
    ],
)
def test_retry_boundary(delivered, terminal):
    msg = SimpleNamespace(metadata=SimpleNamespace(num_delivered=delivered))

    assert nats_runtime._should_give_up(msg) is terminal


def test_missing_delivery_metadata_is_terminal():
    assert nats_runtime._should_give_up(SimpleNamespace())


def test_active_counter_is_restored_after_handler_failure():
    before = nats_runtime.get_metrics()["active_tasks"]

    def failing_handler() -> None:
        with nats_runtime._track_active():
            assert nats_runtime.get_metrics()["active_tasks"] == before + 1
            raise RuntimeError("synthetic failure")

    excinfo = pytest.raises(RuntimeError, failing_handler)
    assert excinfo.value.args == ("synthetic failure",)
    assert nats_runtime.get_metrics()["active_tasks"] == before


def test_metrics_snapshot_does_not_expose_mutable_counters():
    before = nats_runtime.get_metrics()
    snapshot = nats_runtime.get_metrics()
    snapshot["active_tasks"] = -1

    assert nats_runtime.get_metrics() == before


@pytest.mark.parametrize("eviction", ["ttl", "capacity"])
@pytest.mark.asyncio
async def test_partially_acquired_semaphore_is_not_replaced(monkeypatch, eviction):
    now = [0.0]
    monkeypatch.setattr(nats_runtime, "time", SimpleNamespace(monotonic=lambda: now[0]))
    semaphores = nats_runtime._BoundedSemaphoreMap(initial_value=2, cap=2, ttl=10)
    held = semaphores["active"]
    await held.acquire()
    assert not held.locked(), "One permit remains free while another is held"
    if eviction == "ttl":
        now[0] = 11.0
    assert not semaphores["other-a"].locked()
    assert not semaphores["other-b"].locked()
    assert semaphores["active"] is held
    held.release()


@pytest.mark.asyncio
async def test_busy_map_keeps_newly_returned_semaphore():
    semaphores = nats_runtime._BoundedSemaphoreMap(initial_value=1, cap=1)
    held = semaphores["active"]
    await held.acquire()
    newcomer = semaphores["newcomer"]
    assert semaphores["newcomer"] is newcomer
    held.release()


@pytest.mark.asyncio
async def test_idle_semaphore_is_evictable_after_waiter_cancellation(monkeypatch):
    now = [0.0]
    monkeypatch.setattr(nats_runtime, "time", SimpleNamespace(monotonic=lambda: now[0]))
    semaphores = nats_runtime._BoundedSemaphoreMap(initial_value=1, cap=2, ttl=10)
    held = semaphores["active"]
    await held.acquire()
    waiter = asyncio.create_task(held.acquire())
    await asyncio.sleep(0)
    waiter.cancel()
    with pytest.raises(asyncio.CancelledError):
        await waiter
    held.release()
    now[0] = 11.0
    assert not semaphores["other"].locked()
    assert semaphores["active"] is not held


@pytest.mark.asyncio
async def test_woken_waiter_remains_protected_until_its_release(monkeypatch):
    semaphores = nats_runtime._BoundedSemaphoreMap(initial_value=2, cap=2)
    held = semaphores["active"]
    await held.acquire()
    await held.acquire()
    waiter = asyncio.create_task(held.acquire())
    await asyncio.sleep(0)
    held.release()
    held.release()
    assert not semaphores["other-a"].locked()
    assert not semaphores["other-b"].locked()
    try:
        assert semaphores["active"] is held
        await waiter
        assert not semaphores["other-c"].locked()
        assert not semaphores["other-d"].locked()
        assert semaphores["active"] is held
    finally:
        if waiter.done() and not waiter.cancelled():
            held.release()
        else:
            waiter.cancel()
            with pytest.raises(asyncio.CancelledError):
                await waiter


@pytest.mark.asyncio
async def test_heartbeat_stops_once_the_message_is_settled():
    msg = SimpleNamespace(is_acked=False, in_progress=AsyncMock())

    async def work():
        await asyncio.sleep(0.01)
        beats = msg.in_progress.await_count
        assert beats > 0
        msg.is_acked = True
        await asyncio.sleep(0.01)
        assert msg.in_progress.await_count == beats, "A renewal would replace the delay of a returned message"

    await nats_runtime.run_with_in_progress_heartbeat(msg, work(), 1, 0.001)
