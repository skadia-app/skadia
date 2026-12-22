"""Numerical regression tests for NeuroKit2 HRV and TSFEL feature extraction.

Guards against silent metric drift or API breakage across neurokit2, tsfel,
numpy, scipy, and pandas upgrades. In CI (``CI=true``) missing dependencies
fail loudly rather than skipping.
"""

from __future__ import annotations

import json
import math
import os
from datetime import UTC, date, datetime, timedelta
from uuid import uuid4

import pytest


def _require_or_skip(module_name: str):
    if os.environ.get("CI"):
        return __import__(module_name)
    return pytest.importorskip(module_name)


class _FakeConn:
    def __init__(self, writes: list[tuple]) -> None:
        self._writes = writes

    async def execute(self, query: str, *args) -> None:
        self._writes.append((query, args))


class _FakeAcquire:
    def __init__(self, writes: list[tuple]) -> None:
        self._writes = writes

    async def __aenter__(self) -> _FakeConn:
        return _FakeConn(self._writes)

    async def __aexit__(self, exc_type, exc, tb) -> None:
        return None


class _FakePool:
    def __init__(self, rows: list[dict]) -> None:
        self._rows = rows
        self.writes: list[tuple] = []

    async def fetch(self, query: str, *args) -> list[dict]:
        return self._rows

    def acquire(self) -> _FakeAcquire:
        return _FakeAcquire(self.writes)


@pytest.mark.asyncio
async def test_hrv_extended_numerical_regression_and_artifact_filtering():
    _require_or_skip("neurokit2")
    _require_or_skip("pandas")
    from analytics.hrv_extended import compute_hrv_extended

    # 180 synthetic RR intervals oscillating deterministically around 800 ms
    # plus two physiological artifacts (<300 ms and >2000 ms) that must be dropped.
    rr_rows = [
        {"rr_ms": 800.0 + 35.0 * math.sin(2.0 * math.pi * i / 12.0) + 12.0 * math.sin(2.0 * math.pi * i / 3.5)}
        for i in range(180)
    ]
    rr_rows.insert(10, {"rr_ms": 180.0})
    rr_rows.insert(90, {"rr_ms": 2600.0})

    pool = _FakePool(rr_rows)
    curated = await compute_hrv_extended(pool, uuid4(), uuid4(), date(2026, 12, 1))

    assert curated, "expected non-empty curated HRV metrics"
    for key in ("HRV_MeanNN", "HRV_SDNN", "HRV_RMSSD", "HRV_SD1", "HRV_SD2", "HRV_pNN50"):
        assert key in curated, f"missing expected curated metric {key}"
        assert math.isfinite(curated[key]), f"non-finite value for {key}"

    assert 790.0 <= curated["HRV_MeanNN"] <= 810.0
    assert 20.0 <= curated["HRV_SDNN"] <= 35.0
    assert 15.0 <= curated["HRV_RMSSD"] <= 45.0
    assert curated["HRV_SD1"] > 0.0
    assert curated["HRV_SD2"] > 0.0

    # Verify DB writes: one row per curated metric plus hrv.full_blob JSON.
    feature_keys = [args[3] for query, args in pool.writes if "'hrv.full_blob'" not in query and len(args) >= 4]
    assert "hrv.HRV_RMSSD" in feature_keys

    blob_writes = [args[3] for query, args in pool.writes if "'hrv.full_blob'" in query]
    assert len(blob_writes) == 1
    parsed_blob = json.loads(blob_writes[0])
    assert isinstance(parsed_blob, dict)
    assert parsed_blob["HRV_MeanNN"] == curated["HRV_MeanNN"]


@pytest.mark.asyncio
async def test_hrv_extended_skips_too_few_clean_rr_intervals():
    _require_or_skip("neurokit2")
    from analytics.hrv_extended import compute_hrv_extended

    # 35 total rows, but only 20 are inside [300, 2000] ms.
    rr_rows = [{"rr_ms": 800.0}] * 20 + [{"rr_ms": 150.0}] * 15
    pool = _FakePool(rr_rows)

    curated = await compute_hrv_extended(pool, uuid4(), uuid4(), date(2026, 12, 1))

    assert curated == {}
    assert pool.writes == []


@pytest.mark.asyncio
async def test_tsfel_activity_features_numerical_regression_and_coverage_filter():
    _require_or_skip("tsfel")
    _require_or_skip("pandas")
    from analytics.feature_store import compute_activity_features

    # 120-second synthetic stream:
    # - heart_rate, speed_ms, cadence, altitude_m: >90% coverage (with small gaps to test forward-fill)
    # - power_w: <30% coverage (must be omitted from extracted features)
    rows = []
    for i in range(120):
        rows.append(
            {
                "time": i,
                "merged": False,
                "heart_rate": None if i in (15, 60) else 145.0 + 10.0 * math.sin(2.0 * math.pi * i / 30.0),
                "speed_ms": 3.5 + 0.4 * math.cos(2.0 * math.pi * i / 20.0),
                "cadence": 172.0 + 2.0 * math.sin(2.0 * math.pi * i / 10.0),
                "power_w": 240.0 * (i % 2) if i < 10 else None,
                "altitude_m": 500.0 + 0.5 * i,
                "developer_power_w": None,
                "on_foot": False,
                "in_window": True,
            }
        )
    # Trimmed off, so it must not count.
    rows.append(rows[-1] | {"time": 120, "heart_rate": 100_000.0, "in_window": False})

    pool = _FakePool(rows)
    features = await compute_activity_features(pool, uuid4(), uuid4(), date(2026, 12, 1))

    assert features, "expected non-empty TSFEL features"
    assert all(isinstance(v, float) and math.isfinite(v) for v in features.values())

    # TSFEL prefixes keys with the column name (lowercased + spaces -> underscores).
    hr_mean_keys = [k for k in features if k.startswith("heart_rate_") and k.endswith("_mean")]
    assert hr_mean_keys, f"expected heart_rate mean key in {list(features)[:10]}"
    assert 142.0 <= features[hr_mean_keys[0]] <= 148.0

    # Sparse power_w (<30% coverage) must not appear.
    assert not any(k.startswith("power_w_") for k in features)

    blob_writes = [args[3] for query, args in pool.writes if "tsfel.full_blob" in query]
    assert len(blob_writes) == 1
    parsed_blob = json.loads(blob_writes[0])
    assert parsed_blob == features

    outside = _FakePool([r | {"in_window": False} for r in rows[:-1]])
    assert await compute_activity_features(outside, uuid4(), uuid4(), date(2026, 12, 1)) == features


@pytest.mark.parametrize(
    ("times", "watts", "merged", "want"),
    [
        ([0, 1, 2], [200, None, 100], False, [200, 0, 100]),
        ([0, 1, 2], [200, None, 100], True, [200, None, 100]),
        ([0, 1, 2], [200, None, 0], False, [200, None, 0]),
        ([0, 0, 1, 1], [None, 200, 0, 150], False, [200, 200, 150, 150]),
        ([0, 1, 2], [200, -5, 0], False, [200, None, 0]),
        ([0, 1], [0, 0], False, [None, None]),
        ([0, 1], [None, None], False, [None, None]),
    ],
)
def test_fill_power(times, watts, merged, want):
    assert _fill_power(times, watts, [None] * len(times), merged=merged) == want


@pytest.mark.parametrize(
    ("times", "device", "developer", "on_foot", "want"),
    [
        pytest.param([0, 1], [300, 310], [250.4, 0.0], True, [250, 0], id="foot pod wins on foot"),
        pytest.param([0, 1], [300, 310], [250.0, 260.0], False, [300, 310], id="device wins in other sports"),
        pytest.param([0, 1], [None, None], [250.0, None], False, [250, None], id="only the second channel"),
        pytest.param([0, 1], [300, 310], [0.0, 0.0], True, [300, 310], id="only zeros"),
        pytest.param([0, 1], [300, 310], [65535.0, None], True, [300, 310], id="placeholder"),
        pytest.param([0, 10, 20, 30], [300] * 4, [250.0, None, None, None], True, [300] * 4, id="foot pod fails early"),
        pytest.param(
            [0, 10, 20, 30], [300, 0, None, None], [250.0] * 4, False, [300, 0, None, None], id="half is enough"
        ),
        pytest.param([0, 10, 20, 30], [300, None, None, None], [250.0] * 4, False, [250] * 4, id="device fails early"),
    ],
)
def test_fill_power_second_channel(times, device, developer, on_foot, want):
    assert _fill_power(times, device, developer, on_foot=on_foot) == want


def _fill_power(seconds, watts, developer, *, merged=False, on_foot=False):
    _require_or_skip("tsfel")
    from analytics.feature_store import fill_power

    start = datetime(2026, 1, 1, 8, tzinfo=UTC)
    return fill_power([start + timedelta(seconds=s) for s in seconds], watts, developer, merged=merged, on_foot=on_foot)


@pytest.mark.asyncio
async def test_tsfel_skips_streams_shorter_than_50_samples():
    _require_or_skip("tsfel")
    from analytics.feature_store import compute_activity_features

    rows = [
        {
            "heart_rate": 140.0,
            "speed_ms": 3.0,
            "cadence": 170.0,
            "power_w": None,
            "altitude_m": 500.0,
            "in_window": True,
        }
        for _ in range(49)
    ]
    pool = _FakePool(rows)

    features = await compute_activity_features(pool, uuid4(), uuid4(), date(2026, 12, 1))

    assert features == {}
    assert pool.writes == []
