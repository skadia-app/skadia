package gearmetrics

import (
	"slices"
	"testing"
)

func TestMetricsPerPurpose(t *testing.T) {
	for name, tc := range map[string]struct {
		purpose Purpose
		want    []Metric
	}{
		"counters":  {Counter, []Metric{DistanceM, ElevationGainM, ElevationLossM, MovingTimeS, ElapsedTimeS, Uses}},
		"intervals": {Interval, []Metric{DistanceM, ElevationGainM, ElevationLossM, MovingTimeS, Uses, ElapsedDays}},
		"derived":   {Derived, []Metric{UseDays}},
		"rotations": {Rotation, []Metric{DistanceM, ElevationGainM, ElevationLossM, MovingTimeS}},
	} {
		if got := For(tc.purpose); !slices.Equal(got, tc.want) {
			t.Errorf("%s = %v, want %v", name, got, tc.want)
		}
	}
	unknown := Metric("DROP TABLE activities")
	if UseDays.Is(Counter|Interval|Rotation) || !UseDays.Whole() {
		t.Error("days of use can be entered or limited")
	}
	if unknown.Is(Counter|Interval|Rotation) || unknown.Whole() || unknown.Unit() != "" {
		t.Error("unknown metric accepted")
	}
}
