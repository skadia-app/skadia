"""Characterization tests for shared queue bookkeeping and delivery helpers."""

from types import SimpleNamespace
from unittest.mock import AsyncMock

import pytest

from nats_runtime import MAX_RETRIES, _decode_or_ack, _should_give_up, _track_active, get_metrics


@pytest.mark.parametrize("payload", [b"not json", b"\xff"])
@pytest.mark.asyncio
async def test_invalid_payload_is_acknowledged(payload):
    msg = SimpleNamespace(data=payload, ack=AsyncMock())

    assert await _decode_or_ack(msg, "synthetic event") is None
    msg.ack.assert_awaited_once_with()


@pytest.mark.asyncio
async def test_valid_payload_is_left_for_the_handler():
    msg = SimpleNamespace(data=b'{"user_id": "synthetic-user"}', ack=AsyncMock())

    assert await _decode_or_ack(msg, "synthetic event") == {"user_id": "synthetic-user"}
    msg.ack.assert_not_awaited()


@pytest.mark.parametrize(
    ("delivered", "terminal"),
    [(1, False), (MAX_RETRIES - 1, False), (MAX_RETRIES, True), (MAX_RETRIES + 1, True), (None, True)],
)
def test_retry_boundary(delivered, terminal):
    msg = SimpleNamespace(metadata=SimpleNamespace(num_delivered=delivered))

    assert _should_give_up(msg) is terminal


def test_missing_delivery_metadata_is_terminal():
    assert _should_give_up(SimpleNamespace())


def test_active_counter_is_restored_after_handler_failure():
    before = get_metrics()["active_tasks"]

    def failing_handler() -> None:
        with _track_active():
            assert get_metrics()["active_tasks"] == before + 1
            raise RuntimeError("synthetic failure")

    excinfo = pytest.raises(RuntimeError, failing_handler)
    assert excinfo.value.args == ("synthetic failure",)
    assert get_metrics()["active_tasks"] == before


def test_metrics_snapshot_does_not_expose_mutable_counters():
    before = get_metrics()
    snapshot = get_metrics()
    snapshot["active_tasks"] = -1

    assert get_metrics() == before
