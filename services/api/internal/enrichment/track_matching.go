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
}

// matchTrack assigns every track point to an edge of the routing graph that
// graphAt serves for its position. The track analysis and the suggestion for
// a segment both match through it.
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
	for i, pt := range pts {
		if err := ctx.Err(); err != nil {
			return nil, anyGraph, err
		}
		g := graphAt(pt.lat, pt.lng)
		if g == nil {
			continue
		}
		anyGraph = true
		candidates[i] = graph.FindNearEdges(g, pt.lat, pt.lng)
	}

	matches = make([]trackPointMatch, len(pts))
	for i, edge := range viterbiMatch(pts, candidates) {
		matches[i] = trackPointMatch{EdgeCandidate: edge, OnWay: len(candidates[i]) > 0}
	}
	return matches, anyGraph, nil
}
