// reachable.go — Pareto-based findReachable + AlphaShape/ConvexHull utilities
// for isochrone + SuggestRoutes.
// Legacy scalar-cost Dijkstra lives in reachable_legacy.go.
package routing

import (
	"cmp"
	"context"
	"math"
	"slices"
	"sort"

	"github.com/fogleman/delaunay"
	"github.com/paulmach/orb"
	"github.com/paulmach/orb/planar"
	"github.com/skadia-app/skadia/services/api/internal/routing/graph"
)

// frontContainsState checks whether the given stateID is still active in the front.
func frontContainsState(front *paretoFront, stateID uint32) bool {
	return slices.Contains(front.activeIDs, stateID)
}

const roundTripMargin = 1.5

// MaxTurnaroundFactor bounds the candidate band relative to half the loop length.
const MaxTurnaroundFactor = 1.5

// Time bands use a fixed budget. Round trips can exceed the estimate
// while looking for a path to the target within the turnaround band.
type reachBudget struct {
	limit   float32
	targetM float32
}

func (b reachBudget) measuring(distanceM float32) bool {
	return b.targetM > 0 && distanceM <= b.targetM*MaxTurnaroundFactor
}

func (b reachBudget) allows(distanceM, cost float32) bool {
	return cost <= b.limit || b.measuring(distanceM)
}

// The frontier is ordered by cost. A cheap path that jumps across the
// whole band may still be reachable, but cannot raise the estimate.
func (b *reachBudget) observe(distanceM, cost float32) {
	if distanceM >= b.targetM && b.measuring(distanceM) {
		b.limit = max(b.limit, cost*roundTripMargin)
		b.targetM = 0
	}
}

// findReachable expands Pareto-Dijkstra over cost and ascent. A pending
// distance target changes neither the queue order nor the resource caps.
func findReachable(ctx context.Context, reader GraphReader, src uint64,
	cfg *CostConfig, budget reachBudget, expansionLimit int,
) (*reachableState, error) {
	rs := newReachableState()
	frontier := paretoFrontier{entries: make([]paretoFrontierEntry, 0, 8192)}

	// Insert root state.
	rootState := paretoState{
		cost:          0,
		ascent:        0,
		parentStateID: rootStateID,
		nodeID:        src,
	}
	rootID, _ := rs.tryInsert(src, rootState)
	rootFront := rs.fronts[src]
	frontier.Push(paretoFrontierEntry{
		nodeID:   src,
		stateID:  rootID,
		cost:     0,
		frontGen: rootFront.generation,
	})

	expansions := 0

	for !rs.truncated && frontier.Len() > 0 {
		if expansions&(reachableCheckCancel-1) == 0 {
			if err := ctx.Err(); err != nil {
				return rs, err
			}
		}
		expansions++
		if expansions > expansionLimit {
			rs.markExpansionTruncated()
			break
		}

		entry := frontier.Pop()

		// Stale-entry check: front generation changed or state no longer active.
		front, ok := rs.fronts[entry.nodeID]
		if !ok {
			continue
		}
		if front.generation != entry.frontGen || !frontContainsState(front, entry.stateID) {
			continue
		}

		curState := rs.slab.states[entry.stateID]
		budget.observe(curState.dist, curState.cost)
		if !budget.allows(curState.dist, curState.cost) {
			break
		}

		curLat, curLon, _ := reader.NodeCoord(entry.nodeID)

		reader.ForEachEdge(entry.nodeID, func(ev EdgeView) {
			ecf := cfg.EdgeCost(ev.Tags1, ev.Tags2)
			if ecf.Blocked() {
				return
			}

			// Save raw (unpenalized) flat factor before applying way penalty.
			rawFlat := ecf.Flat

			// Apply way penalty (monotone, >= 1.0)
			penalty := lookupWayPenalty(ev.ElevHandle, reader, cfg.WayPenalties)
			applyPenaltyToECF(&ecf, penalty)

			hr := propagateHysteresis(curState.pathState, ev.DeltaEle*100, int32(ev.Dist)*10, cfg)
			// Penalty scales elevCost too (critical for alpine avoidance)
			if penalty > 1.0 {
				hr.ElevCost *= penalty
			}

			cf := ecf.slopeWeighted(hr.UpWeight, hr.DownWeight)
			edgeDistM := float32(ev.Dist) / 100.0
			distCost := edgeDistM * cf

			turnCost, newDX, newDY := computeTurnCost(
				curLon, curLat, ev.TargetLon, ev.TargetLat,
				curState.lastDX, curState.lastDY, cfg.TurnCost, ev.Dist)

			var initialCost float32
			if curState.lastWC != ecf.WayClass && curState.lastWC > 0 {
				if ecf.WayClass == 1 || curState.lastWC == 1 {
					initialCost = 10000
				} else {
					initialCost = cfg.TurnCost * 2
				}
			}

			newCost := curState.cost + distCost + hr.ElevCost + initialCost + turnCost

			newDist := curState.dist + edgeDistM
			if !budget.allows(newDist, newCost) {
				return
			}

			// Ascent / descent from DeltaEle (decimeters -> meters).
			deltaM := float32(ev.DeltaEle) / 10.0
			newAscent := curState.ascent
			newDescent := curState.descent
			if deltaM > 0 {
				newAscent += deltaM
			} else {
				newDescent += -deltaM
			}

			// Quality sum: unpenalised flat factor * distance.
			newQualitySum := curState.qualitySum + edgeDistM*rawFlat

			// Accumulate distance-weighted coverage scores.
			covDist := edgeDistM
			newCovForest := curState.covForestSum + float32(graph.DecodeForestPct(ev.Tags2))/100.0*covDist
			newCovNoise := curState.covNoiseSum + float32(graph.DecodeNoiseScore(ev.Tags2))/100.0*covDist
			newCovProtected := curState.covProtectedSum + float32(graph.DecodeProtectedArea(ev.Tags2))/3.0*covDist
			newCovUrban := curState.covUrbanSum + float32(graph.DecodeUrbanization(ev.Tags2))/7.0*covDist
			newCovRiver := curState.covRiverSum + float32(graph.DecodeRiverProximity(ev.Tags2))/7.0*covDist
			newCovTraffic := curState.covTrafficSum + float32(graph.DecodeTrafficClass(ev.Tags2))/6.0*covDist
			newCovDistSum := curState.covDistSum + covDist

			candidate := paretoState{
				cost:            newCost,
				ascent:          newAscent,
				descent:         newDescent,
				dist:            newDist,
				qualitySum:      newQualitySum,
				pathState:       hr.State,
				lastDX:          newDX,
				lastDY:          newDY,
				handle:          ev.ElevHandle,
				nodeID:          ev.Target,
				parentStateID:   entry.stateID,
				lastWC:          ecf.WayClass,
				covForestSum:    newCovForest,
				covNoiseSum:     newCovNoise,
				covProtectedSum: newCovProtected,
				covUrbanSum:     newCovUrban,
				covRiverSum:     newCovRiver,
				covTrafficSum:   newCovTraffic,
				covDistSum:      newCovDistSum,
			}

			newID, inserted := rs.tryInsert(ev.Target, candidate)
			if inserted {
				targetFront := rs.fronts[ev.Target]
				frontier.Push(paretoFrontierEntry{
					nodeID:   ev.Target,
					stateID:  newID,
					cost:     newCost,
					frontGen: targetFront.generation,
				})
			}
		})
	}

	rs.finishReachable(budget)
	return rs, nil
}

func (rs *reachableState) finishReachable(budget reachBudget) {
	for node, front := range rs.fronts {
		// Expensive paths can enter the queue before the limit is known.
		// Fronts are sorted by cost. Keep slab IDs stable for reconstruction.
		for n := len(front.activeIDs); n > 0; n-- {
			state := &rs.slab.states[front.activeIDs[n-1]]
			if budget.allows(state.dist, state.cost) {
				break
			}
			front.activeIDs = front.activeIDs[:n-1]
		}
		if len(front.activeIDs) == 0 {
			delete(rs.fronts, node)
			continue
		}
		ParetoFrontSize.Observe(float64(len(front.activeIDs)))
	}
	if rs.truncated {
		ParetoTruncatedCount.WithLabelValues(rs.truncatedReason).Inc()
	}
}

const reachableCheckCancel = 4096

// AlphaShape computes a concave boundary using Delaunay triangulation.
// Triangles with circumradius > alpha are removed. The result is the largest
// simple ring around the remaining triangles, counter-clockwise. If
// alpha <= 0, it is twice the average edge length. Returns nil if there are
// too few points or no triangle remains. The order of points has no effect.
func AlphaShape(points []orb.Point, alpha float64) orb.Ring {
	points = slices.Clone(points)
	slices.SortFunc(points, func(a, b orb.Point) int {
		return cmp.Or(cmp.Compare(a[0], b[0]), cmp.Compare(a[1], b[1]))
	})
	points = slices.Compact(points)
	if len(points) < 3 {
		return nil
	}

	dPoints := make([]delaunay.Point, len(points))
	for i, p := range points {
		dPoints[i] = delaunay.Point{X: p[0], Y: p[1]}
	}
	tri, err := delaunay.Triangulate(dPoints)
	if err != nil || len(tri.Triangles) < 3 {
		return nil
	}
	if alpha <= 0 {
		alpha = averageEdgeLength(tri) * 2
	}
	kept := make([]bool, len(tri.Triangles)/3)
	for i := range kept {
		corners := tri.Triangles[3*i : 3*i+3]
		kept[i] = circumradius(dPoints[corners[0]], dPoints[corners[1]], dPoints[corners[2]]) <= alpha
	}

	var best orb.Ring
	bestArea := 0.0
	for _, loop := range boundaryLoops(tri, kept) {
		for _, simple := range splitAtRepeats(loop) {
			ring := make(orb.Ring, 0, len(simple)+1)
			for _, corner := range simple {
				ring = append(ring, points[corner])
			}
			ring = append(ring, ring[0])
			if area := math.Abs(planar.Area(ring)); area > bestArea {
				best, bestArea = ring, area
			}
		}
	}
	if best != nil && best.Orientation() == orb.CW {
		best.Reverse()
	}
	return best
}

func averageEdgeLength(tri *delaunay.Triangulation) float64 {
	total := 0.0
	for edge, corner := range tri.Triangles {
		a, b := tri.Points[corner], tri.Points[tri.Triangles[nextInTriangle(edge)]]
		total += math.Hypot(a.X-b.X, a.Y-b.Y)
	}
	return total / float64(len(tri.Triangles))
}

// nextInTriangle returns the edge that follows in the same triangle. Edge i
// starts at corner i of the triangulation and belongs to triangle i/3.
func nextInTriangle(edge int) int {
	if edge%3 == 2 {
		return edge - 2
	}
	return edge + 1
}

// boundaryLoops walks along the edges between kept and removed triangles. At
// each corner it turns through the neighbouring kept triangles, so a walk
// neither ends early nor crosses itself. A loop can pass a corner twice.
func boundaryLoops(tri *delaunay.Triangulation, kept []bool) [][]int {
	inside := func(edge int) bool { return edge >= 0 && kept[edge/3] }
	walked := make([]bool, len(tri.Triangles))
	var loops [][]int
	for start := range tri.Triangles {
		if !inside(start) || inside(tri.Halfedges[start]) || walked[start] {
			continue
		}
		var loop []int
		for edge := start; !walked[edge]; {
			walked[edge] = true
			loop = append(loop, tri.Triangles[edge])
			edge = nextInTriangle(edge)
			for inside(tri.Halfedges[edge]) {
				edge = nextInTriangle(tri.Halfedges[edge])
			}
		}
		loops = append(loops, loop)
	}
	return loops
}

// splitAtRepeats cuts a loop that passes a corner more than once into loops
// that pass every corner once.
func splitAtRepeats(loop []int) [][]int {
	var parts [][]int
	var open []int
	place := make(map[int]int, len(loop))
	for _, corner := range loop {
		if at, ok := place[corner]; ok {
			parts = append(parts, slices.Clone(open[at:]))
			for _, closed := range open[at+1:] {
				delete(place, closed)
			}
			open = open[:at+1]
			continue
		}
		place[corner] = len(open)
		open = append(open, corner)
	}
	return append(parts, open)
}

func circumradius(a, b, c delaunay.Point) float64 {
	ax, ay := b.X-a.X, b.Y-a.Y
	bx, by := c.X-a.X, c.Y-a.Y
	D := 2 * (ax*by - ay*bx)
	if math.Abs(D) < 1e-10 {
		return math.Inf(1) // degenerate (collinear)
	}
	ux := (by*(ax*ax+ay*ay) - ay*(bx*bx+by*by)) / D
	uy := (ax*(bx*bx+by*by) - bx*(ax*ax+ay*ay)) / D
	return math.Sqrt(ux*ux + uy*uy)
}

// ConvexHull computes the convex hull using Andrew's monotone chain algorithm.
// Returns an orb.Ring (closed, CCW) or nil if fewer than 3 unique points.
// Kept as utility (POI hull, degenerate fallback).
func ConvexHull(points []orb.Point) orb.Ring {
	if len(points) < 3 {
		return nil
	}

	// Sort by X, then Y
	sorted := make([]orb.Point, len(points))
	copy(sorted, points)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i][0] != sorted[j][0] {
			return sorted[i][0] < sorted[j][0]
		}
		return sorted[i][1] < sorted[j][1]
	})

	// Remove exact duplicates
	unique := sorted[:1]
	for i := 1; i < len(sorted); i++ {
		if sorted[i] != sorted[i-1] {
			unique = append(unique, sorted[i])
		}
	}
	if len(unique) < 3 {
		// Degenerate: return all points as a closed ring
		ring := make(orb.Ring, len(unique)+1)
		copy(ring, unique)
		ring[len(unique)] = unique[0]
		return ring
	}

	n := len(unique)
	hull := make(orb.Ring, 0, 2*n)

	// Lower hull
	for _, p := range unique {
		for len(hull) >= 2 && cross(hull[len(hull)-2], hull[len(hull)-1], p) <= 0 {
			hull = hull[:len(hull)-1]
		}
		hull = append(hull, p)
	}

	// Upper hull
	lower := len(hull) + 1
	for i := n - 2; i >= 0; i-- {
		p := unique[i]
		for len(hull) >= lower && cross(hull[len(hull)-2], hull[len(hull)-1], p) <= 0 {
			hull = hull[:len(hull)-1]
		}
		hull = append(hull, p)
	}

	return hull
}

// cross returns the cross product of vectors OA and OB where O=o, A=a, B=b.
// Positive = counter-clockwise, negative = clockwise, zero = collinear.
func cross(o, a, b orb.Point) float64 {
	return (a[0]-o[0])*(b[1]-o[1]) - (a[1]-o[1])*(b[0]-o[0])
}
