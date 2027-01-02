package graph

import (
	"log/slog"

	"github.com/skadia-app/skadia/services/api/internal/dem"
)

// finishElevations turns the sampled heights of the nodes and edge profiles of g
// into the stored ones. Up to here, dem.NoData marks a place without a
// measurement, so that leveling the bridges, tunnels and ferries can tell it from
// a place at sea level. What is still missing then counts as sea level.
// For loaded see levelStructures.
func finishElevations(g *Graph, loaded *[4]float64) {
	levelStructures(g, loaded)
	missing := 0
	for _, heights := range [][]int32{g.NodeEle, g.EdgeElevProf} {
		for i, v := range heights {
			if v == dem.NoData {
				heights[i] = 0
				missing++
			}
		}
	}
	if missing > 0 {
		slog.Info("DEM no-data points replaced with 0",
			"count", missing, "total", len(g.NodeEle)+len(g.EdgeElevProf))
	}
}

// SampleElevationFromReader queries elevations using a dem.Reader.
// Returns elevations in decimeters, dem.NoData where there is none.
func SampleElevationFromReader(reader dem.Reader, lats, lons []int32,
	progressFn func(done, total int)) []int32 {

	elevations := reader.ElevationBatch(lats, lons)
	if progressFn != nil {
		progressFn(len(lats), len(lats))
	}
	return elevations
}

// SampleEdgeElevationProfilesFromReader fills edge elevation profiles using a
// dem.Reader, with dem.NoData where there is no elevation.
func SampleEdgeElevationProfilesFromReader(reader dem.Reader, g *Graph) {
	totalGeomPoints := len(g.EdgeGeomLat)
	if totalGeomPoints == 0 {
		for i := uint32(0); i <= g.EdgeCount; i++ {
			g.EdgeElevOff[i] = 0
		}
		return
	}

	g.EdgeElevProf = make([]int32, totalGeomPoints)
	copy(g.EdgeElevProf, reader.ElevationBatch(g.EdgeGeomLat, g.EdgeGeomLon))
	copy(g.EdgeElevOff, g.EdgeGeomOff)
}
