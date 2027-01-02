package graph

import (
	"iter"
	"math"
	"slices"

	"github.com/skadia-app/skadia/services/api/internal/geo"
)

// BuildSpatialIndex creates a flat grid index for O(1) nearest-node lookups.
// Nodes are grouped by row-major cell index with CSR-style CellStart offsets.
func BuildSpatialIndex(g *Graph, cellSize float64) *SpatialGrid {
	if g.NodeCount == 0 {
		return &SpatialGrid{CellSize: cellSize, CellStart: []uint32{0}, NodeOrder: nil}
	}

	minLat := float64(g.NodeLat[0]) / 1e7
	maxLat := minLat
	minLon := float64(g.NodeLon[0]) / 1e7
	maxLon := minLon
	for i := uint32(1); i < g.NodeCount; i++ {
		lat := float64(g.NodeLat[i]) / 1e7
		lon := float64(g.NodeLon[i]) / 1e7
		if lat < minLat {
			minLat = lat
		}
		if lat > maxLat {
			maxLat = lat
		}
		if lon < minLon {
			minLon = lon
		}
		if lon > maxLon {
			maxLon = lon
		}
	}

	minLat -= cellSize
	minLon -= cellSize
	rows := int(math.Ceil((maxLat-minLat)/cellSize)) + 1
	cols := int(math.Ceil((maxLon-minLon)/cellSize)) + 1

	grid := &SpatialGrid{
		CellSize: cellSize,
		MinLat:   minLat,
		MinLon:   minLon,
		Rows:     rows,
		Cols:     cols,
	}

	totalCells := rows * cols

	cellIdx := func(nodeI uint32) int {
		lat := float64(g.NodeLat[nodeI]) / 1e7
		lon := float64(g.NodeLon[nodeI]) / 1e7
		r := int((lat - minLat) / cellSize)
		c := int((lon - minLon) / cellSize)
		return r*cols + c
	}

	// Count nodes per cell, then prefix-sum for CellStart.
	cellCount := make([]int, totalCells)
	for i := uint32(0); i < g.NodeCount; i++ {
		ci := cellIdx(i)
		if ci >= 0 && ci < totalCells {
			cellCount[ci]++
		}
	}

	grid.CellStart = make([]uint32, totalCells+1)
	for i := range totalCells {
		grid.CellStart[i+1] = grid.CellStart[i] + uint32(cellCount[i])
	}

	// Place nodes into NodeOrder at correct cell positions.
	grid.NodeOrder = make([]uint32, g.NodeCount)
	cursor := make([]uint32, totalCells)
	copy(cursor, grid.CellStart[:totalCells])
	for i := uint32(0); i < g.NodeCount; i++ {
		ci := cellIdx(i)
		if ci >= 0 && ci < totalCells {
			grid.NodeOrder[cursor[ci]] = i
			cursor[ci]++
		}
	}

	return grid
}

// NearestNode finds the closest node to the given lat/lon within a 3×3 cell
// neighbourhood (~3.3km). Returns (0, 65535) when no node is found — callers
// must check bestDist against a threshold (e.g. maxSnapDist) to detect this.
func NearestNode(g *Graph, lat, lon float64) (uint32, uint16) {
	grid := g.Grid
	if grid == nil || g.NodeCount == 0 {
		return 0, 65535
	}

	centerRow := int((lat - grid.MinLat) / grid.CellSize)
	centerCol := int((lon - grid.MinLon) / grid.CellSize)

	bestNode := uint32(0)
	var bestDist uint16 = 65535

	for dr := -1; dr <= 1; dr++ {
		for dc := -1; dc <= 1; dc++ {
			r := centerRow + dr
			c := centerCol + dc
			if r < 0 || r >= grid.Rows || c < 0 || c >= grid.Cols {
				continue
			}
			ci := r*grid.Cols + c
			start := grid.CellStart[ci]
			end := grid.CellStart[ci+1]
			for idx := start; idx < end; idx++ {
				nodeI := grid.NodeOrder[idx]
				nodeLat := float64(g.NodeLat[nodeI]) / 1e7
				nodeLon := float64(g.NodeLon[nodeI]) / 1e7
				d := equirectangularDistDm(lat, lon, nodeLat, nodeLon)
				if d < bestDist {
					bestDist = d
					bestNode = nodeI
				}
			}
		}
	}

	return bestNode, bestDist
}

// NearestNodeFiltered finds the closest node that passes the filter function.
// Scans the 3×3 cell neighbourhood like NearestNode but skips nodes where
// filter returns false. Used to avoid snapping to motorway nodes when the
// profile blocks them.
func NearestNodeFiltered(g *Graph, lat, lon float64, filter func(nodeID uint32) bool) (uint32, uint16) {
	grid := g.Grid
	if grid == nil || g.NodeCount == 0 {
		return 0, 65535
	}

	centerRow := int((lat - grid.MinLat) / grid.CellSize)
	centerCol := int((lon - grid.MinLon) / grid.CellSize)

	bestNode := uint32(0)
	var bestDist uint16 = 65535

	for dr := -1; dr <= 1; dr++ {
		for dc := -1; dc <= 1; dc++ {
			r := centerRow + dr
			c := centerCol + dc
			if r < 0 || r >= grid.Rows || c < 0 || c >= grid.Cols {
				continue
			}
			ci := r*grid.Cols + c
			start := grid.CellStart[ci]
			end := grid.CellStart[ci+1]
			for idx := start; idx < end; idx++ {
				nodeI := grid.NodeOrder[idx]
				if !filter(nodeI) {
					continue
				}
				nodeLat := float64(g.NodeLat[nodeI]) / 1e7
				nodeLon := float64(g.NodeLon[nodeI]) / 1e7
				d := equirectangularDistDm(lat, lon, nodeLat, nodeLon)
				if d < bestDist {
					bestDist = d
					bestNode = nodeI
				}
			}
		}
	}

	return bestNode, bestDist
}

// NodeAt returns the node at exactly the given coordinate.
func NodeAt(g *Graph, at CoordKey) (localID uint32, found bool) {
	localID, dist := NearestNodeFiltered(g, float64(at.Lat)/1e7, float64(at.Lon)/1e7, func(node uint32) bool {
		return g.NodeLat[node] == at.Lat && g.NodeLon[node] == at.Lon
	})
	return localID, dist != math.MaxUint16
}

func mortonCode(row, col uint32) uint64 {
	return interleave(uint64(row)) | (interleave(uint64(col)) << 1)
}

func mortonDecode(code uint64) (row, col uint32) {
	return uint32(deinterleave(code)), uint32(deinterleave(code >> 1))
}

func interleave(x uint64) uint64 {
	x &= 0x00000000FFFFFFFF
	x = (x | (x << 16)) & 0x0000FFFF0000FFFF
	x = (x | (x << 8)) & 0x00FF00FF00FF00FF
	x = (x | (x << 4)) & 0x0F0F0F0F0F0F0F0F
	x = (x | (x << 2)) & 0x3333333333333333
	x = (x | (x << 1)) & 0x5555555555555555
	return x
}

func deinterleave(x uint64) uint64 {
	x &= 0x5555555555555555
	x = (x | (x >> 1)) & 0x3333333333333333
	x = (x | (x >> 2)) & 0x0F0F0F0F0F0F0F0F
	x = (x | (x >> 4)) & 0x00FF00FF00FF00FF
	x = (x | (x >> 8)) & 0x0000FFFF0000FFFF
	x = (x | (x >> 16)) & 0x00000000FFFFFFFF
	return x
}

// ---------------------------------------------------------------------------
// EdgeProjection — snap a click point to the nearest graph edge
// ---------------------------------------------------------------------------

// EdgeProjection describes the closest point on a graph edge to a query point.
type EdgeProjection struct {
	TileID     uint32  // Tile containing this edge
	EdgeIdx    uint32  // local CSR edge index within the tile
	EdgeHandle uint64  // tileID<<32 | edgeIdx (for retrack/geometry lookups)
	EdgeTags1  uint64  // Tags of the edge (for CostConfig)
	NodeA      uint32  // source node (local ID)
	NodeB      uint32  // target node (local ID)
	ProjLat    float64 // projected point latitude
	ProjLon    float64 // projected point longitude
	ProjEleDm  int32   // interpolated elevation in decimeters
	DistanceM  float64 // click point → projected point distance in meters
	FractionAB float64 // 0.0 = at NodeA, 1.0 = at NodeB
	EdgeDistM  float64 // total edge length in meters
	EleA_dm    int32   // elevation of NodeA in decimeters
	EleB_dm    int32   // elevation of NodeB in decimeters
}

// FindNearestEdgeLocal finds the closest graph edge to (lat, lon) using the
// spatial grid. It first searches a 5×5 cell neighbourhood; if nothing is found,
// it expands to 9×9. An edge is found from the cells of its two nodes, so the
// middle of a way of several kilometres can be missed. An optional filter can
// reject edges by their tags. Of the two directions of a way it returns the same one
// for every place on that way.
func (g *Graph) FindNearestEdgeLocal(lat, lon float64, filter func(tags1, tags2 uint64) bool) (EdgeProjection, bool) {
	if g.Grid == nil || g.NodeCount == 0 {
		return EdgeProjection{}, false
	}

	cosLat := math.Cos(lat * math.Pi / 180)
	from, edge, ok := g.nearestEdgeInRadius(lat, lon, cosLat, 2, filter)
	if !ok {
		if from, edge, ok = g.nearestEdgeInRadius(lat, lon, cosLat, 4, filter); !ok {
			return EdgeProjection{}, false
		}
	}
	return g.inOneDirection(g.projectOnEdge(lat, lon, from, edge), filter), true
}

// nearestEdgeInRadius returns the edge closest to (lat, lon) and its source node,
// from the grid cells within the given radius around that point.
func (g *Graph) nearestEdgeInRadius(lat, lon, cosLat float64, radius int,
	filter func(tags1, tags2 uint64) bool) (bestFrom, bestEdge uint32, found bool) {

	bestM := math.MaxFloat64
	nodeDistM := func(node uint32) float64 {
		dLat := (float64(g.NodeLat[node])/1e7 - lat) * geo.MetersPerDegreeLat
		dLon := (float64(g.NodeLon[node])/1e7 - lon) * cosLat * geo.MetersPerDegreeLat
		return math.Sqrt(dLat*dLat + dLon*dLon)
	}

	for node := range g.nodesAround(lat, lon, radius) {
		fromM := nodeDistM(node)
		for edge := g.Offsets[node]; edge < g.Offsets[node+1]; edge++ {
			// No point of a way is farther from its ends than the way is long, so
			// most ways are too far away whatever their line looks like. The
			// lengths are rounded, hence the tolerance.
			longestM := float64(g.EdgeDist[edge])/100*1.01 + 1
			if fromM-longestM >= bestM {
				continue
			}
			toNode := g.Targets[edge]
			if (fromM+nodeDistM(toNode)-longestM)/2 >= bestM || (filter != nil && !filter(g.EdgeTags1[edge], g.EdgeTags2[edge])) {
				continue
			}
			if _, _, distM := closestPointOnPolyline(lat, lon, getEdgeGeometry(g, edge, node, toNode), cosLat); distM < bestM {
				bestM, bestFrom, bestEdge, found = distM, node, edge, true
			}
		}
	}
	return bestFrom, bestEdge, found
}

// nodesAround yields the nodes in the grid cells within the given radius around
// (lat, lon), from the inside out, because a close way rules out most others.
func (g *Graph) nodesAround(lat, lon float64, radius int) iter.Seq[uint32] {
	grid := g.Grid
	centerRow := int((lat - grid.MinLat) / grid.CellSize)
	centerCol := int((lon - grid.MinLon) / grid.CellSize)
	type cell struct{ index, ring int }
	cells := make([]cell, 0, (2*radius+1)*(2*radius+1))
	for r := max(centerRow-radius, 0); r <= min(centerRow+radius, grid.Rows-1); r++ {
		for c := max(centerCol-radius, 0); c <= min(centerCol+radius, grid.Cols-1); c++ {
			cells = append(cells, cell{r*grid.Cols + c, max(r-centerRow, centerRow-r, c-centerCol, centerCol-c)})
		}
	}
	slices.SortStableFunc(cells, func(a, b cell) int { return a.ring - b.ring })
	return func(yield func(uint32) bool) {
		for _, cell := range cells {
			for _, node := range grid.NodeOrder[grid.CellStart[cell.index]:grid.CellStart[cell.index+1]] {
				if !yield(node) {
					return
				}
			}
		}
	}
}

// inOneDirection returns the place on the same direction for both edges of a
// way, which are equally close to it: the one in which the way was mapped,
// unless the filter rejects it.
func (g *Graph) inOneDirection(place EdgeProjection, filter func(tags1, tags2 uint64) bool) EdgeProjection {
	for other := g.Offsets[place.NodeB]; other < g.Offsets[place.NodeB+1]; other++ {
		tags1 := g.EdgeTags1[other]
		if g.Targets[other] != place.NodeA || tags1 > place.EdgeTags1 ||
			(tags1 == place.EdgeTags1 && other >= place.EdgeIdx) || (filter != nil && !filter(tags1, g.EdgeTags2[other])) {
			continue
		}
		if back := g.projectOnEdge(place.ProjLat, place.ProjLon, place.NodeB, other); back.IsSamePlace(place) {
			back.DistanceM = place.DistanceM
			return back
		}
	}
	return place
}

// IsSamePlace reports whether a place on two edges that join the same nodes is
// the same place on the same way: on its other direction, or on the copy that
// another tile has of it. Two different ways can join the same nodes as well and
// even have the same length and tags, such as the halves of a loop. Then the
// place is on the line of only one of them.
func (p EdgeProjection) IsSamePlace(other EdgeProjection) bool {
	const sameM = 1 // Both edges can differ from the way by 0.4 m.
	return p.EdgeDistM == other.EdgeDistM && WithoutDirection(p.EdgeTags1) == WithoutDirection(other.EdgeTags1) &&
		geo.DistanceHaversine(p.ProjLat, p.ProjLon, other.ProjLat, other.ProjLon) <= sameM
}

// projectOnEdge describes the point of an edge that is closest to (lat, lon).
func (g *Graph) projectOnEdge(lat, lon float64, from, edge uint32) EdgeProjection {
	to := g.Targets[edge]
	p := EdgeProjection{
		TileID:     g.TileID,
		EdgeIdx:    edge,
		EdgeHandle: uint64(g.TileID)<<32 | uint64(edge),
		EdgeTags1:  g.EdgeTags1[edge],
		NodeA:      from,
		NodeB:      to,
		EdgeDistM:  float64(g.EdgeDist[edge]) / 100.0,
		EleA_dm:    g.NodeEle[from],
		EleB_dm:    g.NodeEle[to],
	}
	return p.at(lat, lon, getEdgeGeometry(g, edge, from, to))
}

// At returns the point of the same edge that is closest to (lat, lon). The line
// contains all points of the edge from node A to node B, in units of 1e-7 degrees.
func (p EdgeProjection) At(lat, lon float64, line [][2]int32) EdgeProjection {
	pts := make([]geoPoint, len(line))
	for i, c := range line {
		pts[i] = geoPoint{float64(c[0]) / 1e7, float64(c[1]) / 1e7}
	}
	return p.at(lat, lon, pts)
}

func (p EdgeProjection) at(lat, lon float64, line []geoPoint) EdgeProjection {
	cosLat := math.Cos(lat * math.Pi / 180)
	p.ProjLat, p.ProjLon, p.DistanceM = closestPointOnPolyline(lat, lon, line, cosLat)
	p.FractionAB = 0
	if totalLen, fracLen := computeFractionAlongPolyline(line, p.ProjLat, p.ProjLon, cosLat); totalLen > 0 {
		p.FractionAB = fracLen / totalLen
	}
	p.ProjEleDm = int32(float64(p.EleA_dm) + p.FractionAB*float64(p.EleB_dm-p.EleA_dm))
	return p
}

// computeFractionAlongPolyline determines where along the polyline the
// projected point falls. Returns (totalLength, lengthToProjection) in meters.
func computeFractionAlongPolyline(pts []geoPoint, projLat, projLon, cosLat float64) (totalLen, fracLen float64) {
	if len(pts) < 2 {
		return 0, 0
	}

	bestSegIdx := 0
	bestSegDist := math.MaxFloat64

	// Find which segment the projection falls on.
	for i := range len(pts) - 1 {
		_, _, d := ClosestPointOnSegment(projLat, projLon,
			pts[i].lat, pts[i].lng,
			pts[i+1].lat, pts[i+1].lng,
			cosLat)
		if d < bestSegDist {
			bestSegDist = d
			bestSegIdx = i
		}
	}

	// Compute total polyline length and length up to the projection point.
	for i := range len(pts) - 1 {
		dx := (pts[i+1].lng - pts[i].lng) * cosLat * geo.MetersPerDegreeLat
		dy := (pts[i+1].lat - pts[i].lat) * geo.MetersPerDegreeLat
		segLen := math.Sqrt(dx*dx + dy*dy)

		totalLen += segLen
		if i < bestSegIdx {
			fracLen += segLen
		} else if i == bestSegIdx {
			// Distance from segment start to projection point.
			px := (projLon - pts[i].lng) * cosLat * geo.MetersPerDegreeLat
			py := (projLat - pts[i].lat) * geo.MetersPerDegreeLat
			fracLen += math.Sqrt(px*px + py*py)
		}
	}

	return totalLen, fracLen
}
