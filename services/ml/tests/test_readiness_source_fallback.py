"""Synthetic worker contracts for partial manufacturer readiness inputs."""

import pytest

from analytics import readiness


async def _compute(
    monkeypatch: pytest.MonkeyPatch,
    *,
    own_hrv: float | None,
    manufacturer_factors: tuple[float | None, float | None, float | None],
    preference: str | None,
    manufacturer_score: int | None = None,
) -> dict:
    connection = object()
    hrv, sleep, load = manufacturer_factors
    manufacturer = {
        "score": manufacturer_score,
        "level": None,
        "hrv_factor_pct": hrv,
        "sleep_history_factor_pct": sleep,
        "acwr_pct": load,
        "stress_history_factor_pct": None,
        "recovery_time_factor_pct": None,
        "source_type": "manual_override",
    }
    factors = {
        key: readiness.FactorInput(
            key=key,
            value=value,
            raw_value=value,
            source="skadia",
            missing=value is None,
            missing_reason="no_data" if value is None else None,
        )
        for key, value in zip(readiness.CRITICAL_FACTORS, (own_hrv, None, None), strict=True)
    }
    results = {
        "_load_user_timezone": "UTC",
        "_read_pref": (preference, "version-1"),
        "_load_hrv_status": factors["hrv_status"],
        "_load_sleep_factor": factors["sleep"],
        "_load_training_load_factor": factors["training_load"],
        "_load_manufacturer_factors": manufacturer,
        "_read_rhr_changepoint_signal": None,
        "_load_dfa_alpha1": None,
        "_load_sample_entropy": (None, None),
        "_hrv_baseline_days_geq": False,
        "_acwr_history_days_geq": False,
    }

    def loader(result):
        async def run(conn, user_id: str, *args):
            assert conn is connection
            assert user_id == "synthetic-user"
            return result

        return run

    for name, result in results.items():
        monkeypatch.setattr(readiness, name, loader(result))
    return await readiness._compute_readiness_locked(connection, "synthetic-user")


@pytest.mark.parametrize("preference", [None, "skadia", "manufacturer"])
@pytest.mark.parametrize(
    "own_hrv,manufacturer_factors,own_score,mfr_score,missing",
    [
        (None, (70.0, 80.0, 50.0), 68, 68, []),
        (90.0, (70.0, 80.0, 50.0), 74, 68, []),
        (None, (70.0, 80.0, None), 76, 76, ["training_load"]),
        (90.0, (70.0, 80.0, None), 84, 76, ["training_load"]),
        (90.0, (None, 80.0, None), 84, 84, ["training_load"]),
        (None, (70.0, None, 50.0), 60, 60, ["sleep"]),
        (90.0, (70.0, None, 50.0), 70, 60, ["sleep"]),
    ],
)
@pytest.mark.asyncio
async def test_worker_scores_available_factors_without_manufacturer_overall_score(
    monkeypatch, preference, own_hrv, manufacturer_factors, own_score, mfr_score, missing
):
    result = await _compute(
        monkeypatch,
        own_hrv=own_hrv,
        manufacturer_factors=manufacturer_factors,
        preference=preference,
    )
    # Hand-calculated weighted scores: HRV 0.3, sleep 0.4, load 0.3,
    # renormalized over the available factors, without bonus modifiers.
    expected_score = mfr_score if preference == "manufacturer" else own_score
    assert result["refused"] is False
    assert result["refusal_reason"] is None
    assert result["score"] == expected_score
    expected_level = "optimal" if expected_score >= 80 else "good"
    assert result["level"] == expected_level
    assert result["confidence"] == "medium"
    assert result["recommendation_code"] == f"{expected_level}_medium_normal"
    assert result["signal_modifier"] is None
    assert result["preferences_version"] == "version-1"
    assert [factor["key"] for factor in result["missing_factors"]] == missing
    hrv = result["factors"][0]
    use_own = own_hrv is not None and (preference != "manufacturer" or manufacturer_factors[0] is None)
    assert hrv["value"] == (own_hrv if use_own else manufacturer_factors[0])
    assert hrv["source"] == ("skadia" if use_own else "manual_override")
    expected_sources = (["skadia"] if own_hrv is not None else []) + (
        ["manual_override"] if manufacturer_factors[0] is not None else []
    )
    assert hrv["available_sources"] == expected_sources


@pytest.mark.parametrize("preference", [None, "skadia", "manufacturer"])
@pytest.mark.parametrize("own_hrv", [None, 90.0])
@pytest.mark.asyncio
async def test_worker_refuses_one_distinct_factor_even_when_both_sources_supply_it(monkeypatch, preference, own_hrv):
    result = await _compute(
        monkeypatch,
        own_hrv=own_hrv,
        manufacturer_factors=(70.0, None, None),
        preference=preference,
    )
    assert result["refused"] is True
    assert result["refusal_reason"] == "insufficient_factors"
    assert result["score"] is None
    assert result["level"] is None
    assert result["recommendation_code"] is None


@pytest.mark.parametrize("preference", [None, "skadia", "manufacturer"])
@pytest.mark.parametrize("own_hrv", [None, 90.0])
@pytest.mark.parametrize("score,level", [(0, "critical"), (60, "good")])
@pytest.mark.asyncio
async def test_worker_preserves_available_manufacturer_score_with_fewer_than_two_own_factors(
    monkeypatch, preference, own_hrv, score, level
):
    result = await _compute(
        monkeypatch,
        own_hrv=own_hrv,
        manufacturer_factors=(70.0, 80.0, 50.0),
        preference=preference,
        manufacturer_score=score,
    )
    assert result["refused"] is False
    assert result["score"] == score
    assert result["level"] == level
    assert result["confidence"] == "medium"
    assert result["recommendation_code"] == f"{level}_medium_normal"
    assert result["missing_factors"] == []
    assert [factor["value"] for factor in result["factors"]] == [70.0, 80.0, 50.0]
    assert all(factor["source"] == "manual_override" for factor in result["factors"])
