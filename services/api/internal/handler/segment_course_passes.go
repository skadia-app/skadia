package handler

import (
	"cmp"
	"math"
	"slices"
	"sort"

	"github.com/paulmach/orb"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/geo"
)

type passLine struct {
	points orb.LineString
	metres []float64
}

func measurePassLine(points orb.LineString) passLine {
	m := make([]float64, len(points))
	for i := 1; i < len(points); i++ {
		a, b := points[i-1], points[i]
		m[i] = m[i-1] + geo.DistanceHaversine(a[1], a[0], b[1], b[0])
	}
	return passLine{points, m}
}

func (l passLine) at(m float64) orb.Point {
	i := sort.SearchFloat64s(l.metres, m)
	if i == 0 {
		return l.points[0]
	}
	if i >= len(l.points) {
		return l.points[len(l.points)-1]
	}
	a, b := l.points[i-1], l.points[i]
	t := (m - l.metres[i-1]) / (l.metres[i] - l.metres[i-1])
	return orb.Point{a[0] + t*math.Remainder(b[0]-a[0], 360), a[1] + t*(b[1]-a[1])}
}

// Compare equal fractions of both paths in course order. A distance to the
// nearest point anywhere on the line cannot distinguish opposite laps.
func (l passLine) deviation(ride passLine, p traversal) float64 {
	from, to := ride.metres[p.startIdx], ride.metres[p.endIdx]
	if p.isReverse {
		from, to = to, from
	}
	sum := 0.0
	const intervals = 64
	for i := 0; i <= intervals; i++ {
		f := float64(i) / intervals
		a, b := l.at(f*l.metres[len(l.metres)-1]), ride.at(from+(to-from)*f)
		sum += geo.DistanceHaversine(a[1], a[0], b[1], b[0])
	}
	return sum
}

// The first qualifying exit can only move forward as the entry advances.
// When entries share an exit the last entry gives the shortest section.
func passPairs(m []float64, from, to []int, reverse bool, minimum float64) []traversal {
	var pairs []traversal
	j := 0
	for _, a := range from {
		for j < len(to) && (to[j] <= a || m[to[j]] <= m[a] || m[to[j]]-m[a] < minimum) {
			j++
		}
		if j == len(to) {
			break
		}
		p := traversal{a, to[j], reverse}
		if n := len(pairs); n > 0 && pairs[n-1].endIdx == p.endIdx {
			pairs[n-1] = p
		} else {
			pairs = append(pairs, p)
		}
	}
	return pairs
}

func coursePasses(stream []database.GPSStreamPoint, ep database.SegmentEndpoints, line passLine) []coursePass {
	starts, ends := endpointVisits(stream, &ep)
	if len(starts) == 0 || len(ends) == 0 {
		return nil
	}
	ride := measurePassLine(gpsStreamToLineString(stream))
	var pairs []traversal
	for _, threshold := range []float64{ep.LengthM / 2, 0} {
		pairs = append(passPairs(ride.metres, starts, ends, false, threshold), passPairs(ride.metres, ends, starts, true, threshold)...)
		if len(pairs) > 0 {
			break
		}
	}
	slices.SortStableFunc(pairs, func(a, b traversal) int { return cmp.Compare(a.startIdx, b.startIdx) })
	pairs = line.removeOppositeOverlaps(ride, pairs)
	passes := make([]coursePass, 0, len(pairs))
	for _, p := range pairs {
		passes = append(passes, coursePass{stream[p.startIdx].Time, stream[p.endIdx].Time, ride.metres[p.endIdx] - ride.metres[p.startIdx], p.isReverse})
	}
	return passes
}

func (l passLine) removeOppositeOverlaps(ride passLine, pairs []traversal) []traversal {
	m := ride.metres
	length := func(p traversal) float64 { return m[p.endIdx] - m[p.startIdx] }
	dropped := make([]bool, len(pairs))
	for i, p := range pairs {
		if dropped[i] {
			continue
		}
		for j := i + 1; j < len(pairs); j++ {
			q := pairs[j]
			if q.startIdx >= p.endIdx {
				break
			}
			if dropped[j] || q.isReverse == p.isReverse || 2*(m[min(p.endIdx, q.endIdx)]-m[q.startIdx]) < min(length(p), length(q)) {
				continue
			}
			if l.deviation(ride, p) > l.deviation(ride, q) {
				dropped[i] = true
				break
			}
			dropped[j] = true
		}
	}
	kept := pairs[:0]
	for i, p := range pairs {
		if !dropped[i] {
			kept = append(kept, p)
		}
	}
	return kept
}
