package workshop

import (
	"reflect"
	"testing"
)

func TestLegacyExplanations(t *testing.T) {
	part, gear := Target{PartTarget, "p"}, Target{GearTarget, "g"}
	r := LegacyReport{Reconciliation: []LegacyReading{
		{Target: part, Metric: DistanceM, Stored: new(30.), Result: new(10.), Source: "rotation"},
		{Target: Target{PartTarget, "q"}, Metric: DistanceM, Stored: new(30.), Result: new(20.), Source: "rotation"},
		{Target: part, Metric: Uses, Result: new(4.), Source: "activities"},
		{Target: gear, Metric: DistanceM, Stored: new(50.), Result: new(50.), Source: "opening"},
		{Target: gear, Metric: Uses, Source: "unknown"},
		{Target: gear, Metric: ElapsedTimeS, Result: new(0.), Source: "activities"},
	}}
	want := []LegacyExplanation{
		{Scope: PartTarget, Metric: Uses, Code: LegacyRecordedUsage, Delta: 4, Count: 1},
		{Scope: PartTarget, Metric: DistanceM, Code: LegacyRotationDoubleCount, Delta: -30, Count: 2},
	}
	if got := r.Explanations(); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v", got)
	}
}
