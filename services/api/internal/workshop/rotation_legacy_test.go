package workshop

import (
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/gear/catalog"
)

func TestLegacyRotationTakesOnlyVerifiedPositionAndMembership(t *testing.T) {
	in, _ := rotationFixture("a", "b")
	target := Target{GearTarget, "bike"}
	parent := in.Definitions[target]
	front, _ := parent.Template.Slot("chain")
	second := front
	second.Key = "second_drive"
	parent.Template = &catalog.WorkshopTemplate{Slots: []catalog.WorkshopSlot{front, second}}
	in.Definitions[target] = parent
	report := LegacyReport{
		At: rotationAt(4),
		Evidence: LegacyEvidence{
			Rotations: []LegacyRotation{{ID: "group", GearID: "bike", Name: "Road", IntervalKM: new(500.)}},
			Members: []LegacyMember{
				{ID: "a", GroupID: "group", PartID: "a", Active: new(true), Position: 1, Values: map[Metric]*float64{DistanceM: new(999999.)}},
				{ID: "b", GroupID: "group", PartID: "b", Active: new(false), Position: 2},
			},
		},
		Baseline: []Change{{ID: "mount", At: rotationAt(4), Moves: []Move{{PartID: "b", GearID: "bike", Slot: "second_drive", Exclusive: true}}}},
	}
	baseline, conflicts, err := ImportLegacyRotations(report, in.Registry, in.Definitions)
	if err != nil || len(conflicts) != 0 || len(baseline.Groups) != 1 {
		t.Fatalf("baseline: %+v, %+v, %v", baseline, conflicts, err)
	}
	g := baseline.Groups[0]
	if g.Position != "second_drive" || !g.Legacy || g.Order[0] != "a" || g.Interval.Metric != DistanceM || g.Interval.Limit != 500000 {
		t.Fatalf("group = %+v", g)
	}
	report.Baseline = nil
	baseline, conflicts, err = ImportLegacyRotations(report, in.Registry, in.Definitions)
	if err != nil || len(baseline.Groups) != 0 || len(conflicts) != 1 || conflicts[0].Code != "rotation_position_unresolved" {
		t.Fatalf("ambiguous baseline: %+v, %+v, %v", baseline, conflicts, err)
	}
}

func TestLegacyIntervalReadsOneStatedLimit(t *testing.T) {
	for name, tc := range map[string]struct {
		in      LegacyInterval
		want    *RotationInterval
		invalid bool
	}{
		"none":             {},
		"kilometers":       {in: LegacyInterval{KM: new(300.)}, want: &RotationInterval{DistanceM, 300000}},
		"ascent only":      {in: LegacyInterval{HM: new(8000.)}, want: &RotationInterval{ElevationGainM, 8000}},
		"metric and value": {in: LegacyInterval{Metric: MovingTimeS, Value: new(3600.), KM: new(300.)}, want: &RotationInterval{MovingTimeS, 3600}},
		"both limits":      {in: LegacyInterval{KM: new(300.), HM: new(8000.)}, invalid: true},
		"metric alone":     {in: LegacyInterval{Metric: DistanceM}, invalid: true},
		"zero":             {in: LegacyInterval{KM: new(0.)}, invalid: true},
	} {
		got, err := tc.in.Decode()
		if (err != nil) != tc.invalid || (got == nil) != (tc.want == nil) || got != nil && *got != *tc.want {
			t.Errorf("%s: %+v, %v", name, got, err)
		}
		if got == nil {
			continue
		}
		if again, err := got.Legacy().Decode(); err != nil || *again != *got {
			t.Errorf("%s written back: %+v, %v", name, again, err)
		}
	}
}

func TestRotationUsesLatestElongationWithZeroAndExactLimit(t *testing.T) {
	in, statuses := rotationFixture("a", "b", "c")
	in.Groups[0].Order = []string{"a", "b", "c"}
	bDef := in.Definitions[Target{PartTarget, "b"}].resolve(in.Registry)
	series := MeasurementSeries{ID: "elongation", Target: bDef.Target, Key: bDef.Defaults.RotationMeasurement,
		Unit: "percent", Direction: Increasing, Limit: new(.5)}
	latest := MeasurementPoint{ID: "latest", SeriesID: series.ID, At: rotationAt(3), Value: .5}
	older := MeasurementPoint{ID: "older", SeriesID: series.ID, At: rotationAt(2), Value: 1}
	changes := []Change{{ID: "a", At: rotationAt(1), Moves: []Move{rotationMount("a", "bike")}}}
	for _, tc := range []struct {
		value float64
		next  string
	}{
		{.5, "c"}, {0, "b"},
	} {
		latest.Value = tc.value
		var err error
		in.Measurements, err = EvaluateMeasurements(in.AsOf, []MeasurementSeries{series}, []MeasurementPoint{latest, older})
		if err != nil {
			t.Fatal(err)
		}
		view := rotationProject(t, &in, changes, statuses, nil)[0]
		reading := view.Rows[1].Measurement
		if reading == nil || reading.Latest == nil || reading.Latest.Value != tc.value || view.NextPartID != tc.next {
			t.Fatalf("value %.2f = %+v, suggestion %s", tc.value, reading, view.NextPartID)
		}
		choice, err := view.MountChoice("b")
		if err != nil || choice.IncomingID != "b" || choice.OutgoingID != "a" ||
			(tc.value != 0) != (len(choice.Confirmations) == 1 && choice.Confirmations[0] == "wearWarning") {
			t.Fatalf("choice %+v, %v", choice, err)
		}
	}
}
