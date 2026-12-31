package enrichment

import (
	"context"

	"github.com/skadia-app/skadia/services/api/internal/routing/graph"
)

// trackPointMatch is the way that the matcher assigns to one track point.
type trackPointMatch struct {
	// EdgeCandidate is zero where the point lies near no way.
	graph.EdgeCandidate
	OnWay bool
	// NewTile says that another tile serves this point than the last point
	// near a way before it. The numbers of the two edges are unrelated.
	NewTile bool
}

// matchTrack assigns every track point to an edge of the routing graph that
// graphAt serves for its position. The track analysis and the suggestion for
// a segment both match through it.
//
// Every tile numbers its edges and nodes on its own, so the matcher compares
// numbers only within one tile. Where the track changes tiles, the point
// before the change is looked up in the new tile as well (see tileCrossing).
//
// The tile cache may drop a tile and load it again while a track is matched,
// and a tile may be rebuilt meanwhile, with other numbers. Consecutive points
// in one tile are therefore looked up in the graph that served the first of
// them, whatever graphAt returns later.
//
// The result holds values only: no graph stays in memory for it after the
// call, so the tile cache can drop a tile.
//
// anyGraph reports whether a graph was served for at least one point. It is
// also valid when matchTrack stops with the error of ctx.
func matchTrack(
	ctx context.Context,
	graphAt func(lat, lng float64) *graph.Graph,
	pts []resampledPoint,
) (matches []trackPointMatch, anyGraph bool, err error) {
	candidates := make([][]graph.EdgeCandidate, len(pts))
	crossings := make(map[int]tileCrossing)
	// The last point near a way and the graph that served it.
	last := -1
	var lastGraph *graph.Graph
	for i, pt := range pts {
		if err := ctx.Err(); err != nil {
			return nil, anyGraph, err
		}
		g := graphAt(pt.lat, pt.lng)
		if g == nil {
			continue
		}
		anyGraph = true
		if last >= 0 && sameTile(g, lastGraph) {
			g = lastGraph
		}
		near := graph.FindNearEdges(g, pt.lat, pt.lng)
		if len(near) == 0 {
			continue
		}
		if last >= 0 && g != lastGraph {
			// Keep the tile-change marker even when there is no transition to score.
			crossings[i] = nil
			if i-last <= maxTransitionGapPoints {
				crossings[i] = crossTiles(lastGraph, candidates[last], pts[last], g)
			}
		}
		candidates[i] = near
		last, lastGraph = i, g
	}

	matches = make([]trackPointMatch, len(pts))
	for i, edge := range viterbiMatch(pts, candidates, crossings) {
		_, newTile := crossings[i]
		matches[i] = trackPointMatch{EdgeCandidate: edge, OnWay: len(candidates[i]) > 0, NewTile: newTile}
	}
	return matches, anyGraph, nil
}

// sameTile reports whether two graphs are the same tile, also when it was
// loaded again in between. Graphs without a tile ID are only equal to
// themselves.
func sameTile(a, b *graph.Graph) bool {
	return a == b || a.TileID != 0 && a.TileID == b.TileID
}

// tileCrossing is a step of the track from one tile into another. For every
// candidate of the point before the step it lists the edges of the new tile
// that stand for it: those of the same OSM way that pass through its foot
// point. The step is then scored within the new tile.
//
// The place on the way decides, not the edge: tiles agree on neither the
// numbers of a way nor on where it is split into edges or in which direction
// it is stored. The edges of both directions stand for a candidate of either.
type tileCrossing [][]graph.EdgeCandidate

// sameWayToleranceM is how far the foot point of a candidate may lie from an
// edge of the same way in another tile. Each of the two tiles may have moved
// the line of the way by EdgeSimplifyToleranceM; the rest covers the rounding
// of stored coordinates to about 1 cm. Two passes of one way beside each other
// lie farther apart.
const sameWayToleranceM = 2*graph.EdgeSimplifyToleranceM + 0.1

// crossTiles looks up the point before a change of tiles, with its candidates
// in the old tile, in the new tile.
//
// The candidates get counterparts together or not at all. A single one without
// would make its way pay for the step while the ways beside it pass for free,
// and the track could leave the way it follows only because the new tile was
// built from other data and has a new ID or course for it. If one candidate
// has no counterpart, the step counts as unconnected for all of them, and the
// distance to the ways decides.
//
// A candidate has no counterpart when its way has no ID or is not found in the
// new tile. The same holds for all candidates of a point outside the area of
// the new tile, which reaches BorderBuffer beyond its border: the new tile
// holds some ways there and lacks others.
func crossTiles(oldTile *graph.Graph, before []graph.EdgeCandidate, at resampledPoint, newTile *graph.Graph) tileCrossing {
	unconnected := make(tileCrossing, len(before))
	area := graph.TileBBoxExpanded(newTile.TileID, graph.BorderBuffer)
	if at.lat < area[0] || at.lng < area[1] || at.lat > area[2] || at.lng > area[3] {
		return unconnected
	}
	near := graph.FindNearEdges(newTile, at.lat, at.lng)
	crossing := make(tileCrossing, len(before))
	for k, edge := range before {
		way := oldTile.EdgeOSMID(edge.EdgeIdx)
		if way == 0 {
			return unconnected
		}
		for _, other := range near {
			if newTile.EdgeOSMID(other.EdgeIdx) == way &&
				graph.DistanceToEdge(newTile, other, edge.ProjLat, edge.ProjLng) <= sameWayToleranceM {
				crossing[k] = append(crossing[k], other)
			}
		}
		if len(crossing[k]) == 0 {
			return unconnected
		}
	}
	return crossing
}

// transitionLogProb scores the step from candidate k of the point before,
// which is edge pec, to edge ec. A nil crossing is a step within one tile.
// Otherwise the best counterpart of pec counts; without one the two edges are
// not connected.
func (c tileCrossing) transitionLogProb(k int, pec, ec graph.EdgeCandidate, from, to resampledPoint) float64 {
	if c == nil {
		return transitionLogProb(pec, ec, from, to)
	}
	best := disconnectedLogProb(from, to)
	for _, edge := range c[k] {
		best = max(best, transitionLogProb(edge, ec, from, to))
	}
	return best
}
