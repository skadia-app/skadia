package model

import (
	"slices"
	"testing"
)

func TestEffectiveStreamSources_DerivedFields(t *testing.T) {
	cases := []struct {
		name string
		src  EffectiveStreamSources
		want []string
	}{
		{"file", EffectiveStreamSources{DistanceSource: "file"}, nil},
		{"gps", EffectiveStreamSources{DistanceSource: "gps"},
			[]string{"distance_m", "speed_ms", "grade_pct", "gap_speed_ms"}},
		{"dem", EffectiveStreamSources{DistanceSource: "file", ElevationDEM: true},
			[]string{"grade_pct", "vertical_speed_ms", "ascent_rate_ms"}},
		{"gps and dem", EffectiveStreamSources{DistanceSource: "gps", ElevationDEM: true},
			[]string{"distance_m", "speed_ms", "grade_pct", "gap_speed_ms", "vertical_speed_ms", "ascent_rate_ms"}},
		{"group and dem", EffectiveStreamSources{DistanceSource: "group", ElevationDEM: true},
			[]string{"distance_m", "speed_ms", "grade_pct", "gap_speed_ms", "vertical_speed_ms", "ascent_rate_ms"}},
	}
	for _, c := range cases {
		if got := c.src.DerivedFields(); !slices.Equal(got, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}
