package workshop

import (
	"testing"
)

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
