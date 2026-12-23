package workshop

import (
	"math"
	"testing"
	"time"
)

func TestMeasurementHistoryDirectionAndCorrections(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	series := []MeasurementSeries{
		{ID: "a", Target: Target{PartTarget, "chain"}, Key: "chain_elongation", Unit: "%", Direction: Increasing, Limit: new(0.5)},
		{ID: "b", Target: Target{GearTarget, "shoes"}, Key: "tread", Unit: "mm", Direction: Decreasing, Limit: new(2.)},
		{ID: "c", Target: Target{GearTarget, "shoes"}, Key: "mass", Unit: "g", Direction: Decreasing},
	}
	points := []MeasurementPoint{
		{ID: "zero", SeriesID: "a", At: now, Value: 0},
		{ID: "worn", SeriesID: "a", At: now, Order: 1, Value: 0.5},
		{ID: "lateImport", SeriesID: "a", At: now.Add(-time.Hour), Value: 0.1},
		{ID: "future", SeriesID: "a", At: now.Add(time.Nanosecond), Value: 0.3},
		{ID: "thin", SeriesID: "b", At: now, Value: 1.999999},
		{ID: "mass", SeriesID: "c", At: now, Value: 120},
	}
	evaluate := func(rows []MeasurementPoint) []MeasurementStatus {
		t.Helper()
		got, err := EvaluateMeasurements(now, series, rows)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := evaluate(nil); len(got) != 3 || got[0].Latest != nil || got[0].Warning {
		t.Fatal(got)
	}
	if got := evaluate(points); got[0].Latest.ID != "worn" || !got[0].Warning || !got[1].Warning || got[2].Warning {
		t.Fatal(got)
	}
	points[1].Value = 0.4
	if got := evaluate(points); got[0].Latest.Value != 0.4 || got[0].Warning {
		t.Fatal(got)
	}
	if got := evaluate(points[:1]); got[0].Latest == nil || got[0].Latest.Value != 0 || got[0].Warning {
		t.Fatal(got)
	}
}

func TestMeasurementRejectsAmbiguousEvidence(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	s := MeasurementSeries{ID: "a", Target: Target{PartTarget, "p"}, Key: "wear", Unit: "%", Direction: Increasing}
	first := MeasurementPoint{ID: "first", SeriesID: s.ID, At: now}
	for _, p := range []MeasurementPoint{
		{ID: "tied", SeriesID: s.ID, At: now.In(time.FixedZone("east", 3600))},
		{ID: "first", SeriesID: s.ID, At: now, Order: 2},
		{ID: "bad", SeriesID: s.ID, At: now, Order: 2, Value: math.NaN()},
		{ID: "dangling", SeriesID: "other", At: now},
	} {
		if _, err := EvaluateMeasurements(now, []MeasurementSeries{s}, []MeasurementPoint{first, p}); err == nil {
			t.Errorf("accepted %+v", p)
		}
	}
	s.Direction = "both"
	if _, err := EvaluateMeasurements(now, []MeasurementSeries{s}, nil); err == nil {
		t.Fatal("missing direction check")
	}
}
