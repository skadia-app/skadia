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
