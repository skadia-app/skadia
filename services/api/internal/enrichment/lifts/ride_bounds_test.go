package lifts

import (
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// The bounds lie where the ride passes the ends of the lift, also if the window
// holds a way beside the lift before or after it.
func TestRideBounds(t *testing.T) {
	start := time.Date(2030, 1, 5, 10, 0, 0, 0, time.UTC)
	at := func(second int) time.Time { return start.Add(time.Duration(second) * time.Second) }
	// track has one position per second; x runs along the lift in units of
	// about 11 m, whose ends are 0 and 10.
	track := func(xs ...float64) []model.StreamPoint {
		pts := make([]model.StreamPoint, len(xs))
		for i, x := range xs {
			lat, lng := 47+x*0.0001, 11.0
			pts[i] = model.StreamPoint{Time: at(i), Lat: &lat, Lng: &lng}
		}
		return pts
	}
	line := &[2]LatLng{{47, 11}, {47.001, 11}}
	reversed := &[2]LatLng{line[1], line[0]}
	ride := []float64{0, 2, 4, 6, 8, 10}
	for _, tc := range []struct {
		name       string
		pts        []model.StreamPoint
		start, end int
		line       *[2]LatLng
		from, to   int
	}{
		{"only the ride", track(ride...), 0, 5, line, 0, 5},
		{"drawn the other way", track(ride...), 0, 5, reversed, 0, 5},
		{"down beside the lift before and after", track(4, 2, 0, 2, 4, 6, 8, 10, 8, 6), 0, 9, line, 2, 7},
		{"the same without the line", track(4, 2, 0, 2, 4, 6, 8, 10, 8, 6), 0, 9, nil, 2, 7},
		{"ride down", track(8, 10, 8, 5, 2, 0, 2), 0, 6, line, 1, 5},
		{"past both ends", track(-2, -1, 0, 5, 10, 11, 12), 0, 6, line, 2, 4},
		{"found late", track(3, 5, 8, 10), 0, 3, line, 0, 3},
		{"only the window counts", track(0, 2, 4, 6, 8, 10), 1, 4, line, 1, 4},
		{"standing still", track(5, 5, 5), 0, 2, line, 0, 2},
		{"one position", track(5), 0, 9, line, 0, 9},
		{"no position", []model.StreamPoint{{Time: at(1)}, {Time: at(2)}}, 0, 9, nil, 0, 9},
	} {
		t.Run(tc.name, func(t *testing.T) {
			from, to := RideBounds(tc.pts, at(tc.start), at(tc.end), tc.line)
			if !from.Equal(at(tc.from)) || !to.Equal(at(tc.to)) {
				t.Errorf("bounds = %s to %s, want second %d to %d", from.Format(time.TimeOnly), to.Format(time.TimeOnly), tc.from, tc.to)
			}
		})
	}
}
