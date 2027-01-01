package lifts

import (
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// LatLng is a position in degrees.
type LatLng struct{ Lat, Lng float64 }

// RideBounds returns when the ride itself begins and ends within the window
// [start, end] of a lift ride. The window can also hold the way to the lift and
// the way from it: a ride found only by the map covers everything near the
// line, such as a descent beside the lift.
//
// The ride lasts from the sample closest to one end of the lift to the sample
// closest to the other. Without the line of the lift, which is missing once the
// ride has no segment effort any more, the two ends are the samples farthest
// apart. pts is ordered by time. Without two different positions the window
// stays as it is.
func RideBounds(pts []model.StreamPoint, start, end time.Time, line *[2]LatLng) (from, to time.Time) {
	var ride []model.StreamPoint
	for _, p := range pts {
		if p.Lat != nil && p.Lng != nil && !p.Time.Before(start) && !p.Time.After(end) {
			ride = append(ride, p)
		}
	}
	if len(ride) < 2 {
		return start, end
	}
	// extreme returns the sample whose distance to at is the best one.
	extreme := func(at LatLng, better func(d, best float64) bool) int {
		found, best := 0, 0.0
		for i, p := range ride {
			if d := Haversine(at.Lat, at.Lng, *p.Lat, *p.Lng); i == 0 || better(d, best) {
				found, best = i, d
			}
		}
		return found
	}
	position := func(i int) LatLng { return LatLng{*ride[i].Lat, *ride[i].Lng} }
	closer := func(d, best float64) bool { return d < best }
	farther := func(d, best float64) bool { return d > best }

	var a, b int
	if line != nil {
		a, b = extreme(line[0], closer), extreme(line[1], closer)
	} else {
		a = extreme(position(0), farther)
		b = extreme(position(a), farther)
	}
	if a > b {
		a, b = b, a
	}
	if !ride[a].Time.Before(ride[b].Time) {
		return start, end
	}
	return ride[a].Time, ride[b].Time
}
