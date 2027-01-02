package routing

import (
	"math"
	"slices"

	"github.com/skadia-app/skadia/services/api/internal/routing/graph"
)

// lineWays lists the ways a line uses, in order. It includes those of which the
// line only uses a part, at the start and the end. A way reaches from its first
// point to that of the next way or to the end of the line. Distances count from
// the start of the line, along the elevation profile.
type lineWays struct {
	firstPoint   []int
	tags1, tags2 []uint64
	fromM, toM   []float64
}

// minPartM is the length from which a route uses a part of a way at all.
const minPartM = 0.01

// addBefore puts a part of a way before the others, which move back by its
// points and its length.
func (w *lineWays) addBefore(points int, lengthM float64, tags1, tags2 uint64) {
	for i := range w.firstPoint {
		w.firstPoint[i] += points
		w.fromM[i] += lengthM
		w.toM[i] += lengthM
	}
	w.firstPoint = slices.Insert(w.firstPoint, 0, 0)
	w.tags1 = slices.Insert(w.tags1, 0, tags1)
	w.tags2 = slices.Insert(w.tags2, 0, tags2)
	w.fromM = slices.Insert(w.fromM, 0, 0)
	w.toM = slices.Insert(w.toM, 0, lengthM)
}

// addAfter puts a part of a way that begins at the given point after the others.
func (w *lineWays) addAfter(firstPoint int, lengthM float64, tags1, tags2 uint64) {
	var fromM float64
	if n := len(w.toM); n > 0 {
		fromM = w.toM[n-1]
	}
	w.firstPoint = append(w.firstPoint, firstPoint)
	w.tags1 = append(w.tags1, tags1)
	w.tags2 = append(w.tags2, tags2)
	w.fromM = append(w.fromM, fromM)
	w.toM = append(w.toM, fromM+lengthM)
}

// climbOf adds up the ascent and descent of a profile along the ways. Nobody climbs
// on board, so after a ferry the sum goes on with the next elevation, whatever the
// difference to those before, also if the ferry has none of its own.
func (w *lineWays) climbOf(profile []ElevationPoint) (ascentM, descentM float64) {
	way := 0
	for i := 1; i < len(profile); i++ {
		for way < len(w.toM) && w.toM[way] <= profile[i-1].DistM {
			way++
		}
		onBoard := false
		for k := way; k < len(w.toM) && w.fromM[k] < profile[i].DistM; k++ {
			onBoard = onBoard || graph.IsFerry(w.tags1[k])
		}
		if !onBoard {
			up, down := climbOf(profile[i-1 : i+1])
			ascentM += up
			descentM += down
		}
	}
	return ascentM, descentM
}

// describeWays adds the ways of a finished line to a route.
func (r *RouteResult) describeWays(w lineWays) {
	r.EdgeCoordStart, r.EdgeTags1, r.EdgeTags2 = w.firstPoint, w.tags1, w.tags2
	r.Segments = buildSegmentsUnified(len(w.firstPoint), w.firstPoint, w.tags1, w.tags2,
		w.fromM, w.toM, len(r.Coordinates)-1)
}

// compareWay adds a way at an end of the route to those that count when loops
// are compared: its tags in the direction of travel, and the length and the
// climb of the route on it.
func (r *RouteResult) compareWay(reader GraphReader, handle, tags1 uint64, lengthM, ascentM, descentM float64, cfg *CostConfig) {
	r.EdgeHandles = append(r.EdgeHandles, handle)
	r.WholeWaysAscentM += ascentM
	if cfg != nil && cfg.EdgeCostRaw != nil {
		r.DistSum += float32(lengthM)
		riseDm := int32(math.Round((ascentM - descentM) * 10))
		cost := cfg.EdgeCostRaw(tags1, reader.EdgeTags2(handle)).onGrade(riseDm, float32(lengthM))
		r.QualitySum += float32(lengthM) * cost.Flat
		r.AscentSum += float32(ascentM)
		r.DescentSum += float32(descentM)
	}
}

// partLengthM returns the length of a part of a way. The profile comes first,
// because distances on a route follow it.
func partLengthM(profile []ElevationPoint, line []LatLonEle) float64 {
	if n := len(profile); n > 0 && profile[n-1].DistM > 0 {
		return profile[n-1].DistM
	}
	return haversineSum(line)
}
