package handler

import (
	"cmp"
	"slices"
	"sort"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/geo"
)

const (
	lapFinishProximityM = 30.0  // a ride this close to the finish passes it
	lapMinGapM          = 100.0 // shortest way between two passes

	// A recording that stops for this long and goes on this close by stood there.
	lapMinPause      = 20 * time.Second
	lapPauseMaxMoveM = 5.0
)

// standRule says how long a ride stays within a radius of one place to stand there.
type standRule struct {
	min     time.Duration
	radiusM float64
}

// lapStandRules are the stays that are a stand. A longer one may shake more.
// The radii are small for their times, so that a slow way is no stay: with a
// point a second, a ride stands on a straight way below about 0.12 m/s and in
// hairpins 6 m apart below 0.25 m/s. A pause is no faster than 0.25 m/s.
var lapStandRules = []standRule{
	{time.Minute, 5},
	{3 * time.Minute, 10},
	{10 * time.Minute, 20},
}

// finishRide is a recording as the lap courses with one finish see it: the time
// spent standing at the finish does not count, and neither does the way that a
// shaking position makes in that time.
type finishRide struct {
	stream []database.GPSStreamPoint
	stands []stand
	// From the start of the recording to every point.
	riddenM []float64
	stood   []time.Duration
	// Every point where the ride passes the finish.
	passes []int
}

// stand is a stay at one place between two points of a stream.
type stand struct {
	start, end int
}

// lap is a ride from one pass of the finish to another: two indices of a stream.
type lap struct {
	start, end int
}

// finishPoint is where a lap course starts and ends.
type finishPoint struct {
	lat, lng float64
}

func (f finishPoint) distanceM(p database.GPSStreamPoint) float64 {
	return geo.DistanceHaversine(p.Lat, p.Lng, f.lat, f.lng)
}

func newFinishRide(stream []database.GPSStreamPoint, finishLat, finishLng float64) *finishRide {
	finish := finishPoint{lat: finishLat, lng: finishLng}
	r := &finishRide{
		stream:  stream,
		stands:  standsNear(stream, finish),
		riddenM: make([]float64, len(stream)),
		stood:   make([]time.Duration, len(stream)),
	}
	next := 0
	for i := 1; i < len(stream); i++ {
		for next < len(r.stands) && r.stands[next].end < i {
			next++
		}
		r.riddenM[i], r.stood[i] = r.riddenM[i-1], r.stood[i-1]
		if next == len(r.stands) || i <= r.stands[next].start {
			r.riddenM[i] += pointDistance(stream[i-1], stream[i])
			continue
		}
		r.stood[i] += stream[i].Time.Sub(stream[i-1].Time)
		if s := r.stands[next]; i == s.end {
			r.riddenM[i] += pointDistance(stream[s.start], stream[s.end])
		}
	}
	r.passes = r.findPasses(finish)
	return r
}

// laps returns the laps on a course of the length. A lap ends at the first pass
// at which the ridden length fits the course, so that a short return to the
// finish does not split it. A way that is too long is no lap; the search goes on
// from the next pass.
func (r *finishRide) laps(courseLengthM float64) []lap {
	if courseLengthM <= 0 {
		return nil
	}
	minM, maxM := reasonableLengths(courseLengthM)

	var laps []lap
	for from := 0; from < len(r.passes); {
		next := from + 1
		for to := from + 1; to < len(r.passes); to++ {
			l := lap{start: r.passes[from], end: r.passes[to]}
			lengthM := r.riddenM[l.end] - r.riddenM[l.start]
			if lengthM > maxM {
				break
			}
			if lengthM >= minM {
				if r.elapsedSeconds(l) >= minSegmentEffortTimeS {
					laps = append(laps, l)
				}
				next = to
				break
			}
		}
		from = next
	}
	return laps
}

// elapsedSeconds returns the time of a lap without the time spent standing at the finish.
func (r *finishRide) elapsedSeconds(l lap) int {
	stood := r.stood[l.end] - r.stood[l.start]
	return int((r.stream[l.end].Time.Sub(r.stream[l.start].Time) - stood).Seconds())
}

// points returns the points of a lap without those recorded while standing at the finish.
func (r *finishRide) points(l lap) []database.GPSStreamPoint {
	points := slices.Clone(r.stream[l.start : l.end+1])
	for _, s := range slices.Backward(r.stands) {
		// The stay itself remains as the way between its two ends.
		from, to := max(s.start, l.start)+1, min(s.end, l.end)
		if from < to {
			points = slices.Delete(points, from-l.start, to-l.start)
		}
	}
	return points
}

// findPasses returns the point closest to the finish for every visit to it. A
// ride that leaves and is back after less than lapMinGapM is still on the same visit.
func (r *finishRide) findPasses(finish finishPoint) []int {
	fromFinish := func(idx int) float64 { return finish.distanceM(r.stream[idx]) }
	var passes []int
	near := findProximityIndices(r.stream, finish.lat, finish.lng, lapFinishProximityM)
	for i := 0; i < len(near); {
		closest, last := near[i], near[i]
		for i++; i < len(near) && near[i] == last+1; i++ {
			last = near[i]
			if fromFinish(last) < fromFinish(closest) {
				closest = last
			}
		}
		if len(passes) == 0 || r.riddenM[closest]-r.riddenM[passes[len(passes)-1]] >= lapMinGapM {
			passes = append(passes, closest)
		} else if previous := &passes[len(passes)-1]; fromFinish(closest) < fromFinish(*previous) {
			*previous = closest
		}
	}
	return passes
}

// standsNear returns where a ride stands within lapFinishProximityM of the finish.
func standsNear(stream []database.GPSStreamPoint, finish finishPoint) []stand {
	farthestM := lapFinishProximityM + lapStandRules[len(lapStandRules)-1].radiusM
	var stands []stand
	for i := 0; i+1 < len(stream); {
		if finish.distanceM(stream[i]) > farthestM {
			i++
			continue
		}
		s, end := stayFrom(stream, i, finish)
		if end == i {
			i++
			continue
		}
		if s.atFinish {
			stands = append(stands, s.stand)
		}
		// A stay is one stay: a part of one that is not at the finish is no stand.
		i = end
	}
	return stands
}

// stay is the time a ride is at one place, and whether the place is within
// lapFinishProximityM of the finish.
type stay struct {
	stand
	atFinish bool
}

// stayFrom returns the longest stay that starts at a point, and the point at
// which the ride leaves the place: the start if it does not stay.
func stayFrom(stream []database.GPSStreamPoint, start int, finish finishPoint) (stay, int) {
	found, end := stay{}, start
	if from, to := stream[start], stream[start+1]; pausedBetween(from, to) {
		atFinish := finish.distanceM(from) <= lapFinishProximityM && finish.distanceM(to) <= lapFinishProximityM
		found, end = stay{stand{start: start, end: start + 1}, atFinish}, start+1
	}
	for _, rule := range lapStandRules {
		if s, to := ruleStayFrom(stream, start, rule, finish); to > end {
			found, end = s, to
		}
	}
	return found, end
}

// pausedBetween tells whether the recording stopped between two points that
// follow each other, and went on close by.
func pausedBetween(from, to database.GPSStreamPoint) bool {
	return to.Time.Sub(from.Time) >= lapMinPause && pointDistance(from, to) <= lapPauseMaxMoveM
}

// ruleStayFrom returns the stay that starts at a point and meets the rule, and
// the point at which the ride leaves the place: the start without a stay. The
// place is where the ride is for the first rule.min; it does not follow a
// position that moves on.
func ruleStayFrom(stream []database.GPSStreamPoint, start int, rule standRule, finish finishPoint) (stay, int) {
	end := start + sort.Search(len(stream)-start, func(n int) bool {
		return stream[start+n].Time.Sub(stream[start].Time) >= rule.min
	})
	if end == len(stream) {
		return stay{}, start
	}
	// Points within the radius of one place are no farther apart than twice
	// that. A ride that moves on is found here before the place is worked out.
	for i := start + 1; i <= end; i++ {
		if pointDistance(stream[start], stream[i]) > 2*rule.radiusM {
			return stay{}, start
		}
	}
	first := stand{start: start, end: end}
	place := database.GPSStreamPoint{
		Lat: stayQuantile(stream, first, 0.5, func(p database.GPSStreamPoint) float64 { return p.Lat }),
		Lng: stayQuantile(stream, first, 0.5, func(p database.GPSStreamPoint) float64 { return p.Lng }),
	}
	fromPlaceM := func(p database.GPSStreamPoint) float64 { return pointDistance(p, place) }
	for i := start; i <= end; i++ {
		if fromPlaceM(stream[i]) > rule.radiusM {
			return stay{}, start
		}
	}
	for end+1 < len(stream) && fromPlaceM(stream[end+1]) <= rule.radiusM {
		end++
	}
	// The ways into and out of the place are no part of the time there. The
	// ride is at the place as close to its middle as it is for three quarters
	// of the time, so that a position that shakes more has a larger place. A
	// pause of the recording is no way.
	atPlace := stand{start: start, end: end}
	atPlaceM := max(stayQuantile(stream, atPlace, 0.75, fromPlaceM), lapStandRules[0].radiusM/2)
	for atPlace.start < atPlace.end && fromPlaceM(stream[atPlace.start]) > atPlaceM && !pausedBetween(stream[atPlace.start], stream[atPlace.start+1]) {
		atPlace.start++
	}
	for atPlace.end > atPlace.start && fromPlaceM(stream[atPlace.end]) > atPlaceM && !pausedBetween(stream[atPlace.end-1], stream[atPlace.end]) {
		atPlace.end--
	}
	if stream[atPlace.end].Time.Sub(stream[atPlace.start].Time) < rule.min {
		return stay{}, start
	}
	return stay{atPlace, finish.distanceM(place) <= lapFinishProximityM}, end
}

// stayQuantile returns the value that a share of the time of a stay is at or
// below: half of it for the middle. Every point counts for the time around it.
func stayQuantile(stream []database.GPSStreamPoint, s stand, share float64, value func(database.GPSStreamPoint) float64) float64 {
	type sample struct{ value, seconds float64 }
	samples := make([]sample, 0, s.end-s.start+1)
	var total float64
	for i := s.start; i <= s.end; i++ {
		from, to := max(i-1, s.start), min(i+1, s.end)
		seconds := stream[to].Time.Sub(stream[from].Time).Seconds()
		samples = append(samples, sample{value(stream[i]), seconds})
		total += seconds
	}
	slices.SortFunc(samples, func(a, b sample) int { return cmp.Compare(a.value, b.value) })
	var passed float64
	for i, sample := range samples {
		passed += sample.seconds
		if passed == total*share && i+1 < len(samples) {
			// Exactly between two values, as with the two ends of a pause.
			return (sample.value + samples[i+1].value) / 2
		}
		if passed > total*share {
			return sample.value
		}
	}
	return samples[len(samples)-1].value
}

func pointDistance(a, b database.GPSStreamPoint) float64 {
	return geo.DistanceHaversine(a.Lat, a.Lng, b.Lat, b.Lng)
}
