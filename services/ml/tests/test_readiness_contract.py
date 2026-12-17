"""Readiness helper contracts independent of the database and model runtime."""

from dataclasses import FrozenInstanceError

import pytest

from analytics import readiness


def test_factor_input_remains_frozen_and_replace_keeps_metadata():
    factor = readiness.FactorInput(key="sleep", value=80.0, raw_unit="score", source="skadia", stale_hours=2.0)
    changed = factor._replace(available_sources=("skadia", "manual_override"))
    assert changed.value == factor.value
    assert changed.raw_unit == factor.raw_unit
    assert changed.stale_hours == factor.stale_hours
    assert factor.available_sources == ()
    with pytest.raises(FrozenInstanceError):
        factor.value = 20.0


def test_composite_resolves_level_helper_from_worker(monkeypatch):
    monkeypatch.setattr(readiness, "_score_to_level", lambda score: f"level:{score}")
    factors = {k: readiness.FactorInput(k, 75.0) for k in readiness.CRITICAL_FACTORS}
    assert readiness._compute_composite(factors) == (
        75,
        {"hrv_status": 0.3, "sleep": 0.4, "training_load": 0.3},
        "level:75",
    )


@pytest.mark.parametrize("preference", [None, "skadia", "manufacturer"])
def test_source_mix_keeps_inputs_and_factor_metadata(preference):
    factor = readiness.FactorInput("sleep", 80.0, raw_value=80.0, raw_unit="score", source="skadia")
    eigen = {"sleep": factor}
    manufacturer = {"sleep_history_factor_pct": 60.0, "source_type": "manual_override"}
    mixed = readiness._mix_sources(eigen, manufacturer, preference)
    assert eigen == {"sleep": factor}
    assert factor.available_sources == ()
    assert mixed["sleep"].available_sources == ("skadia", "manual_override")
    assert mixed["sleep"].value == (60.0 if preference == "manufacturer" else 80.0)
    assert manufacturer == {"sleep_history_factor_pct": 60.0, "source_type": "manual_override"}


@pytest.mark.parametrize("dfa,delta", [(0.49, -3), (0.5, 0), (0.75, 0), (0.76, 3)])
@pytest.mark.parametrize("path_kind", ["A", "B"])
def test_bonus_thresholds_and_manufacturer_path(dfa, delta, path_kind):
    assert readiness._apply_bonus_modifiers(
        composite_score=70,
        dfa_alpha1=dfa,
        sampen=1.0,
        sampen_median=1.0,
        rhr_changepoint=None,
        path_kind=path_kind,
        manufacturer_in_critical=False,
    ) == (70 + delta if path_kind == "A" else 70, None)


def test_manufacturer_envelope_preserves_missing_and_available_sources():
    eigen = {"sleep": readiness.FactorInput("sleep", 80.0, source="skadia")}
    factors = readiness._mfr_to_factors({"sleep_history_factor_pct": 60.0, "source_type": "manual_override"}, eigen)
    assert [factor["key"] for factor in factors] == list(readiness.CRITICAL_FACTORS)
    assert factors[0]["missing"] is True
    assert factors[0]["value"] is None
    assert factors[1] == {
        "key": "sleep",
        "value": 60.0,
        "raw_value": 60.0,
        "raw_unit": "pct",
        "weight": 0.4,
        "source": "manual_override",
        "stale_hours": None,
        "missing": False,
        "available_sources": ["skadia", "manual_override"],
    }


@pytest.mark.parametrize(
    "count,stale_hours,path_kind,baseline_ok,history_ok,expected,queries",
    [
        (0, None, "A", True, True, "low", []),
        (1, 0.0, "A", True, True, "low", []),
        (2, 24.0, "A", True, True, "medium", []),
        (2, 24.1, "A", True, True, "low", []),
        (3, 24.1, "A", True, True, "low", []),
        (3, 24.0, "A", True, True, "high", [60, 28]),
        (3, None, "A", False, True, "medium", [60, 28]),
        (3, None, "A", True, False, "medium", [60, 28]),
        (3, None, "B", True, True, "medium", []),
    ],
)
@pytest.mark.asyncio
async def test_confidence_resolves_history_seams_in_order(
    monkeypatch, count, stale_hours, path_kind, baseline_ok, history_ok, expected, queries
):
    connection = object()
    seen = []

    async def hrv_history(conn, user_id, days, user_tz):
        assert (conn, user_id, user_tz) == (connection, "synthetic-user", "UTC")
        seen.append(days)
        return baseline_ok

    async def acwr_history(conn, user_id, days, user_tz):
        assert (conn, user_id, user_tz) == (connection, "synthetic-user", "UTC")
        seen.append(days)
        return history_ok

    monkeypatch.setattr(readiness, "_hrv_baseline_days_geq", hrv_history)
    monkeypatch.setattr(readiness, "_acwr_history_days_geq", acwr_history)
    factors = {k: readiness.FactorInput(k, 75.0, stale_hours=stale_hours) for k in readiness.CRITICAL_FACTORS[:count]}
    assert (
        await readiness._derive_confidence(
            connection, "synthetic-user", factors=factors, path_kind=path_kind, user_tz="UTC"
        )
        == expected
    )
    assert seen == queries


@pytest.mark.parametrize(
    "count,preference,mfr,expected_score,bonus_queries",
    [
        (3, None, True, 75, True),
        (2, None, True, 60, False),
        (2, "skadia", True, 75, True),
        (3, "manufacturer", True, 60, False),
        (2, None, False, 75, True),
    ],
)
@pytest.mark.asyncio
async def test_locked_worker_keeps_source_choice_and_call_order(
    monkeypatch, count, preference, mfr, expected_score, bonus_queries
):
    calls = []
    factors = {
        key: readiness.FactorInput(key, 75.0 if i < count else None, missing=i >= count, source="skadia")
        for i, key in enumerate(readiness.CRITICAL_FACTORS)
    }
    results = {
        "_load_user_timezone": "UTC",
        "_read_pref": (preference, "version-1"),
        "_load_hrv_status": factors["hrv_status"],
        "_load_sleep_factor": factors["sleep"],
        "_load_training_load_factor": factors["training_load"],
        "_load_manufacturer_factors": {"score": 60} if mfr else None,
        "_read_rhr_changepoint_signal": None,
        "_load_dfa_alpha1": None,
        "_load_sample_entropy": (None, None),
        "_derive_confidence": "medium",
    }

    def callback(name, result):
        async def run(*args, **kwargs):
            calls.append(name)
            return result

        return run

    for name, result in results.items():
        monkeypatch.setattr(readiness, name, callback(name, result))
    envelope = await readiness._compute_readiness_locked(object(), "synthetic-user")
    assert envelope["score"] == expected_score
    assert envelope["refused"] is False
    assert envelope["level"] == "good"
    assert envelope["preferences_version"] == "version-1"
    assert envelope["recommendation_code"] == "good_medium_normal"
    assert [factor["key"] for factor in envelope["factors"]] == list(readiness.CRITICAL_FACTORS)
    expected = [
        "_load_user_timezone",
        "_read_pref",
        "_load_hrv_status",
        "_load_sleep_factor",
        "_load_training_load_factor",
        "_load_manufacturer_factors",
        "_read_rhr_changepoint_signal",
    ]
    if bonus_queries:
        expected += ["_load_dfa_alpha1", "_load_sample_entropy"]
    expected += ["_derive_confidence", "_read_pref"]
    assert calls == expected


def test_refused_envelope_resolves_worker_clock(monkeypatch):
    from datetime import UTC, datetime

    now = datetime(2026, 1, 3, 12, 0, tzinfo=UTC)

    class Clock(datetime):
        @classmethod
        def now(cls, tz=None):
            return now

    monkeypatch.setattr(readiness, "datetime", Clock)
    result = readiness._refused_envelope(
        refusal_reason="no_data",
        data_window_end="2026-01-03",
        preferences_version=None,
        factors_eigen={},
        mfr=None,
    )
    assert result["computed_at"] == "2026-01-03T12:00:00Z"
    assert result["missing_factors"] == [
        {"key": key, "reason": "no_data", "last_seen_at": None} for key in readiness.CRITICAL_FACTORS
    ]
