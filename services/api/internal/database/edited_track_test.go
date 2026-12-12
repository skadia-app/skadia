package database

import (
	"slices"
	"testing"
	"time"

	"github.com/paulmach/orb"

	"github.com/skadia-app/skadia/services/api/internal/editor"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestSpliceHighRateTrack(t *testing.T) {
	// Integers denote 1 Hz anchors, half-steps denote burst samples.
	for _, tc := range []struct {
		name          string
		anchors, line []float64
		remove        []int
		want          []float64 // nil means to rebuild from the edited stream
	}{
		{"first and last", []float64{1, 2, 3, 4}, []float64{1, 1.5, 2, 2.5, 3, 3.5, 4}, []int{0, 3}, []float64{2, 2.5, 3}},
		{"adjacent removals", []float64{1, 2, 3, 4, 5}, []float64{1, 1.5, 2, 2.5, 3, 3.5, 4, 4.5, 5}, []int{1, 2}, []float64{1, 4, 4.5, 5}},
		{"stationary anchors", []float64{1, 1, 2, 3, 4}, []float64{1, 1, 1.5, 2, 2.5, 3, 4}, []int{3}, []float64{1, 1, 1.5, 2, 4}},
		{"repeated endpoints", []float64{1, 2, 3, 4, 5}, []float64{1, 1, 1.5, 2, 3, 4, 4.5, 5, 5}, []int{2}, []float64{1, 1, 1.5, 2, 4, 4.5, 5, 5}},
		{"missing position", []float64{1, 2, 0, 3, 4}, []float64{1, 1.5, 2, 3, 3.5, 4}, []int{0}, []float64{2, 3, 3.5, 4}},
		{"burst across missing position", []float64{1, 2, 0, 3, 4}, []float64{1, 1.5, 2, 2.5, 3, 3.5, 4}, []int{0}, nil},
		{"ambiguous boundary", []float64{1, 2, 3, 4}, []float64{1, 1.5, 2, 2, 3, 3.5, 4}, []int{2}, nil},
		{"missing anchor", []float64{1, 2, 3, 4}, []float64{1, 1.5, 2, 3.5, 4}, []int{2}, nil},
		{"no bursts left", []float64{1, 2, 3}, []float64{1, 1.5, 2, 2.5, 3}, []int{1}, nil},
		{"too few anchors", []float64{1, 2, 3}, []float64{1, 1.5, 2, 2.5, 3}, []int{0, 1}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := make([]editor.StreamPoint, len(tc.anchors))
			for i, x := range tc.anchors {
				before[i].Time = time.Unix(int64(i), 0)
				if x != 0 {
					before[i].Lat, before[i].Lng = new(40.0), new(10+x/10000)
				}
			}
			after := slices.Clone(before)
			for _, i := range tc.remove {
				after[i].Lat, after[i].Lng = nil, nil
			}
			var line orb.LineString
			for _, x := range tc.line {
				line = append(line, orb.Point{10 + x/10000, 40})
			}
			var want []model.TrackPoint
			for _, x := range tc.want {
				want = append(want, model.TrackPoint{Lat: 40, Lng: 10 + x/10000})
			}
			got := spliceHighRateTrack(line, before, after)
			if !slices.Equal(got, want) {
				t.Fatalf("splice = %v, want %v", got, want)
			}
		})
	}
}
