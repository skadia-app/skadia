package routing

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"

	"github.com/skadia-app/skadia/services/api/internal/geo"
	"github.com/skadia-app/skadia/services/api/internal/routing/graph"
)

// ReconstructFromPlace is ReconstructAndBuildRoute for a path that begins at
// the given place instead of the node the search started from. It returns nil
// when the path has to begin at that node: because the place is there, or
// because no way from the place to the path was found that neither goes back and
// forth nor leaves out more of the path than the way to its start.
func (r *UnifiedRouter) ReconstructFromPlace(ctx context.Context, rs *reachableState,
	targetStateID uint32, place LatLon, cfg *CostConfig,
) (*RouteResult, error) {
	ve, err := r.snapToEdge(place.Lat, place.Lon, cfg)
	if err != nil {
		return nil, fmt.Errorf("snap place: %w", err)
	}
	edges, nodeIDs, target, err := reconstructPathWithNodes(rs, targetStateID)
	if err != nil {
		return nil, err
	}
	if len(nodeIDs) != len(edges)+1 {
		return nil, errors.New("reconstruction: path with missing nodes")
	}
	onWays := LatLon{Lat: ve.Proj.ProjLat, Lon: ve.Proj.ProjLon}
	if isAtNode(r.reader, place, nodeIDs[0]) || !needsApproach(ve, cfg) && isAtNode(r.reader, onWays, nodeIDs[0]) {
		return nil, nil
	}
	firstLat, firstLon, _ := r.reader.NodeCoord(nodeIDs[0])
	p := &pathFromPlace{
		r: r, cfg: cfg, ve: ve, edges: edges, nodeIDs: nodeIDs, target: target,
		stateAt: func(node int) *paretoState { return earlierState(rs, targetStateID, len(edges)-node) },
		toPlaceM: ve.Proj.DistanceM +
			geo.DistanceHaversine(place.Lat, place.Lon, float64(firstLat)/1e7, float64(firstLon)/1e7),
	}
	if route := p.overWayAtPlace(); route != nil {
		return route, nil
	}
	route, err := p.overNextNodes(ctx)
	if route == nil && err == nil {
		slog.Debug("path keeps the nearest node as its start", "node", nodeIDs[0])
	}
	return route, err
}

// pathFromPlace is a path of the reachability search and the place it should
// begin at.
type pathFromPlace struct {
	r        *UnifiedRouter
	cfg      *CostConfig
	ve       *VirtualEndpoint // the place
	edges    []EdgeHandle
	nodeIDs  []uint64
	target   *paretoState
	stateAt  func(node int) *paretoState
	toPlaceM float64 // from the first node over the place to its way
}

// overWayAtPlace joins the path where it first leads over an end of the way at
// the place, as it mostly does. When it goes back from there past the place and
// on to the other end, the place is on the path. What comes before it is left
// out. It returns nil when that is not possible.
func (p *pathFromPlace) overWayAtPlace() *RouteResult {
	node, end := firstEndOnPath(p.r.reader, p.ve, p.nodeIDs)
	if node < 0 || !p.mayJoinAt(node, p.ve.distanceToEndM(end)) {
		return nil
	}
	route, backM := p.join(p.r.routeToEnd(p.ve, end, p.cfg), node)
	if route != nil {
		return route
	}
	if other := p.ve.otherEnd(end); backM > max(sameLineM, p.ve.distanceToEndM(end)-sameLineM) &&
		nodeKey(p.r.reader, p.nodeIDs[node+1]) == nodeKey(p.r.reader, other) {
		route, _ = p.join(p.r.routeToEnd(p.ve, other, p.cfg), node+1)
	}
	return route
}

// overNextNodes joins the path at the first of its nodes that a route from the
// place reaches without going back. It returns nil when there is none.
func (p *pathFromPlace) overNextNodes(ctx context.Context) (*RouteResult, error) {
	for node := 1; node <= len(p.edges); node++ {
		start, err := p.r.routeToNode(ctx, p.ve, p.nodeIDs[node], p.cfg, p.target.cost)
		if errors.Is(err, ErrNoRoute) {
			return nil, nil
		}
		if err != nil {
			return nil, fmt.Errorf("route from place: %w", err)
		}
		// Two tiles can split the same way at different nodes. The way to a node
		// that only one of them knows can lead past the place and back.
		if !p.mayJoinAt(node, start.DistanceM) || start.DistanceM > float64(p.target.dist) || goesBackAndForth(start.Coordinates) {
			return nil, nil
		}
		if route, _ := p.join(start, node); route != nil {
			return route, nil
		}
	}
	return nil, nil
}

// mayJoinAt reports whether a path may leave out the part before a node. That
// part must not be longer than the way there from the first node by the place.
func (p *pathFromPlace) mayJoinAt(node int, fromWaysM float64) bool {
	return float64(p.stateAt(node).dist) <= p.toPlaceM+fromWaysM
}

// join leads to a node of the path and then along it. There is no route when the
// path comes back to the way to that node. When it goes back over it at once,
// join returns how far.
func (p *pathFromPlace) join(start *RouteResult, node int) (route *RouteResult, backM float64) {
	describeFirstPartialWay(start, p.ve, p.r.reader)
	if node == len(p.edges) {
		return start, 0
	}
	rest := BuildRouteResultFromEdges(p.edges[node:], p.nodeIDs[node:], stateAfter(p.target, p.stateAt(node)), p.r.reader)
	line, joint := slices.Concat(start.Coordinates, rest.Coordinates), len(start.Coordinates)-1
	if backM = sharedWayBackM(line, joint); backM > sameLineM {
		return nil, backM
	}
	// The path can also come back later, for example after a turn around a block.
	if comesBackTo(start.Coordinates, rest.Coordinates) {
		return nil, 0
	}
	return mergeLegs([]*RouteResult{start, rest}), 0
}

// comesBackTo reports whether a line leads over the way to its first point again.
// Another tile can have its own copy of that way with other nodes and points, so
// the lines are compared. Leading over the first point again is no way back.
func comesBackTo(way, line []LatLonEle) bool {
	const sameM = 1 // Two copies of a way can differ by 0.4 m each.
	joint := way[len(way)-1]
	cosLat := math.Cos(joint.Lat * math.Pi / 180)
	isOn := func(c, from, to LatLonEle) bool {
		_, _, distM := graph.ClosestPointOnSegment(c.Lat, c.Lon, from.Lat, from.Lon, to.Lat, to.Lon, cosLat)
		return distM < sameM && geo.DistanceHaversine(c.Lat, c.Lon, joint.Lat, joint.Lon) > sameLineM
	}
	for i := 1; i < len(line); i++ {
		for j := 1; j < len(way); j++ {
			if isOn(way[j-1], line[i-1], line[i]) || isOn(line[i], way[j-1], way[j]) {
				return true
			}
		}
	}
	return false
}

// isAtNode reports whether a place is at a node of the graph.
func isAtNode(reader GraphReader, place LatLon, node uint64) bool {
	lat, lon, _ := reader.NodeCoord(node)
	return geo.DistanceHaversine(place.Lat, place.Lon, float64(lat)/1e7, float64(lon)/1e7) < 1
}

// firstEndOnPath finds the first node of a path that is an end of the way at a
// place, and which end it is. The index is negative when there is none.
func firstEndOnPath(reader GraphReader, ve *VirtualEndpoint, nodeIDs []uint64) (index int, end uint64) {
	keyA, keyB := nodeKey(reader, ve.GlobalA), nodeKey(reader, ve.GlobalB)
	for i, node := range nodeIDs {
		switch nodeKey(reader, node) {
		case keyA:
			return i, ve.GlobalA
		case keyB:
			return i, ve.GlobalB
		}
	}
	return -1, 0
}

// sameLineM is the length up to which a line does not count as going back. A
// sharp bend also stays close to itself at first.
const sameLineM = 2

// goesBackAndForth reports whether a line goes back over itself at any point.
func goesBackAndForth(line []LatLonEle) bool {
	for i := range line {
		if sharedWayBackM(line, i) > sameLineM {
			return true
		}
	}
	return false
}

// sharedWayBackM returns how far a line first follows itself in the opposite
// direction after one of its points. Copies and directions of a way can keep
// different points of its line and differ by less than a metre, so the distance
// is compared, not the points.
func sharedWayBackM(line []LatLonEle, turn int) float64 {
	const sameM = 0.5
	var sharedM, gapM float64
	var beforeM, afterM float64 // from the turn to the points before and after
	before, after := turn, turn
	for before > 0 && after < len(line)-1 {
		stepBeforeM, stepAfterM := haversineSum(line[before-1:before+1]), haversineSum(line[after:after+2])
		distM := min(beforeM+stepBeforeM, afterM+stepAfterM)
		a := pointBetween(line[before], line[before-1], distM-beforeM, stepBeforeM)
		b := pointBetween(line[after], line[after+1], distM-afterM, stepAfterM)
		nextGapM := geo.DistanceHaversine(a.Lat, a.Lon, b.Lat, b.Lon)
		if nextGapM > sameM {
			// Between two points the lines drift apart evenly.
			return sharedM + (distM-sharedM)*(sameM-gapM)/(nextGapM-gapM)
		}
		sharedM, gapM = distM, nextGapM
		if beforeM+stepBeforeM <= distM {
			beforeM += stepBeforeM
			before--
		}
		if afterM+stepAfterM <= distM {
			afterM += stepAfterM
			after++
		}
	}
	return sharedM
}

// pointBetween returns the point at a distance from one point towards another
// that is lengthM away.
func pointBetween(from, to LatLonEle, distM, lengthM float64) LatLonEle {
	if lengthM <= 0 {
		return to
	}
	t := distM / lengthM
	return LatLonEle{Lat: from.Lat + (to.Lat-from.Lat)*t, Lon: from.Lon + (to.Lon-from.Lon)*t}
}

// describeFirstPartialWay adds the details of the way a route begins on. Without
// this, a route describes its ways only from its first node on.
func describeFirstPartialWay(route *RouteResult, from *VirtualEndpoint, reader GraphReader) {
	firstNode := route.LastEdgeCoordEnd - 1
	if len(route.EdgeCoordStart) > 0 {
		firstNode = route.EdgeCoordStart[0]
	}
	if firstNode <= 0 {
		return
	}
	lengthM := haversineSum(route.Coordinates[:firstNode+1])
	if lengthM < 0.01 { // The route begins at the node itself.
		route.Coordinates = route.Coordinates[firstNode:]
		route.LastEdgeCoordEnd -= firstNode
		for i := range route.Segments {
			route.Segments[i].FromIdx -= firstNode
			route.Segments[i].ToIdx -= firstNode
		}
		for i := range route.EdgeCoordStart {
			route.EdgeCoordStart[i] -= firstNode
		}
		return
	}
	for i := range route.Segments {
		route.Segments[i].FromDistM += lengthM
		route.Segments[i].ToDistM += lengthM
	}
	handle := from.Proj.EdgeHandle
	tags1, tags2 := from.Proj.EdgeTags1, reader.EdgeTags2(handle)
	way := makeSegmentFromTags(0, firstNode, tags1, tags2)
	way.ToDistM = lengthM
	route.Segments = slices.Insert(route.Segments, 0, way)
	route.EdgeCoordStart = slices.Insert(route.EdgeCoordStart, 0, 0)
	route.EdgeTags1 = slices.Insert(route.EdgeTags1, 0, tags1)
	route.EdgeTags2 = slices.Insert(route.EdgeTags2, 0, tags2)
	route.EdgeHandles = slices.Insert(route.EdgeHandles, 0, handle)
}

// earlierState returns the state a number of edges before the given one.
func earlierState(rs *reachableState, stateID uint32, edges int) *paretoState {
	for range edges {
		stateID = rs.slab.states[stateID].parentStateID
	}
	return &rs.slab.states[stateID]
}

// stateAfter returns what a path adds after one of its earlier states.
func stateAfter(target, earlier *paretoState) *paretoState {
	rest := *target
	rest.cost -= earlier.cost
	rest.dist -= earlier.dist
	rest.ascent -= earlier.ascent
	rest.descent -= earlier.descent
	rest.qualitySum -= earlier.qualitySum
	return &rest
}
