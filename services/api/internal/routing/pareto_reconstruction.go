package routing

import (
	"errors"
	"fmt"
	"slices"
)

// EdgeHandle is an opaque edge identifier used during path reconstruction.
type EdgeHandle uint64

// ReconstructPath rebuilds the edge sequence from the root state to targetStateID
// by walking the parent chain through the slab.
// Returns edges in start-to-target order, plus a pointer to the target state.
func ReconstructPath(
	rs *reachableState,
	targetStateID uint32,
) ([]EdgeHandle, *paretoState, error) {
	const maxHops = 10000

	if int(targetStateID) >= len(rs.slab.states) {
		ReconstructionFailureCount.Inc()
		return nil, nil, fmt.Errorf("reconstruction: targetStateID %d out of range (slab len %d)",
			targetStateID, len(rs.slab.states))
	}
	targetState := &rs.slab.states[targetStateID]

	var edges []EdgeHandle
	curID := targetStateID

	for range maxHops {
		if curID == rootStateID {
			slices.Reverse(edges)
			return edges, targetState, nil
		}
		if int(curID) >= len(rs.slab.states) {
			ReconstructionFailureCount.Inc()
			return nil, nil, fmt.Errorf("reconstruction: stateID %d out of range", curID)
		}
		state := &rs.slab.states[curID]
		if state.handle != 0 {
			edges = append(edges, EdgeHandle(state.handle))
		}
		curID = state.parentStateID
	}
	ReconstructionFailureCount.Inc()
	return nil, nil, errors.New("reconstruction: max hops exceeded (corrupt parent chain)")
}

// reconstructPathWithNodes rebuilds the edge sequence from root to targetStateID,
// also collecting the nodeID for each state in the path.
// Returns edges in start-to-target order, the corresponding nodeID sequence
// (length == len(edges)+1: source node IDs for each edge plus the final destination),
// and a pointer to the target state.
func reconstructPathWithNodes(
	rs *reachableState,
	targetStateID uint32,
) ([]EdgeHandle, []uint64, *paretoState, error) {
	const maxHops = 10000

	if int(targetStateID) >= len(rs.slab.states) {
		ReconstructionFailureCount.Inc()
		return nil, nil, nil, fmt.Errorf("reconstruction: targetStateID %d out of range (slab len %d)",
			targetStateID, len(rs.slab.states))
	}
	targetState := &rs.slab.states[targetStateID]

	type hop struct {
		handle EdgeHandle
		nodeID uint64 // the node this state belongs to
	}
	var hops []hop
	curID := targetStateID

	for range maxHops {
		if curID == rootStateID {
			slices.Reverse(hops)
			// Build separate edge and nodeID slices.
			// hops[0].nodeID is the root node (no incoming edge),
			// hops[i].handle (i>0) is the edge arriving at hops[i].nodeID.
			edges := make([]EdgeHandle, 0, len(hops))
			nodeIDs := make([]uint64, 0, len(hops))
			for _, h := range hops {
				nodeIDs = append(nodeIDs, h.nodeID)
				if h.handle != 0 {
					edges = append(edges, h.handle)
				}
			}
			return edges, nodeIDs, targetState, nil
		}
		if int(curID) >= len(rs.slab.states) {
			ReconstructionFailureCount.Inc()
			return nil, nil, nil, fmt.Errorf("reconstruction: stateID %d out of range", curID)
		}
		state := &rs.slab.states[curID]
		hops = append(hops, hop{
			handle: EdgeHandle(state.handle),
			nodeID: state.nodeID,
		})
		curID = state.parentStateID
	}
	ReconstructionFailureCount.Inc()
	return nil, nil, nil, errors.New("reconstruction: max hops exceeded (corrupt parent chain)")
}

// BuildRouteResultFromEdges constructs a RouteResult from a reconstructed
// edge sequence. Metrics come from the target paretoState (path-accumulated
// during findReachable). Geometry is re-read from the graph.
//
// nodeIDs must have length == len(edges)+1: nodeIDs[i] is the source node of
// edges[i], and nodeIDs[len(edges)] is the final destination node.
// Source-node coordinates are emitted before each edge's intermediate geometry
// so the output matches the retrack format used by unified.go.
//
// Segments are populated by calling buildSegmentsUnified after the geometry
// loop, mirroring the pattern in retrackUnified. EdgeTags1/EdgeTags2 are read
// via the GraphReader (both available since Phase 1). This ensures mergeLegs
// in result.go can include leg1 edges in the final user-facing segments array.
func BuildRouteResultFromEdges(
	edges []EdgeHandle,
	nodeIDs []uint64,
	targetState *paretoState,
	reader GraphReader,
) *RouteResult {
	// Convert EdgeHandle slice to uint64 slice for RouteResult.EdgeHandles.
	edgeHandles := make([]uint64, len(edges))
	edgeCoordStart := make([]int, len(edges))
	edgeTags1 := make([]uint64, len(edges))
	edgeTags2 := make([]uint64, len(edges))
	for i, e := range edges {
		edgeHandles[i] = uint64(e)
		edgeTags1[i] = reader.EdgeTags1(uint64(e))
		edgeTags2[i] = reader.EdgeTags2(uint64(e))
	}

	// Build the full-resolution elevation profile once for all edges.
	// edgeStartDistM / edgeEndDistM feed buildSegmentsUnified (FromDistM/ToDistM).
	// applyProfileToCoords (below) will overwrite all coord[2] placeholders with
	// consistent interpolated values — no elevsDm[j] DP-index bug possible.
	profile, edgeStartDistM, edgeEndDistM := buildElevationProfile(reader, edgeHandles)

	result := &RouteResult{
		DistanceM: float64(targetState.dist),
		AscentM:   float64(targetState.ascent),
		DescentM:  float64(targetState.descent),

		WholeWaysAscentM: float64(targetState.ascent),
		Cost:             float64(targetState.cost),

		DistSum:     targetState.dist,
		QualitySum:  targetState.qualitySum,
		AscentSum:   targetState.ascent,
		DescentSum:  targetState.descent,
		EdgeHandles: edgeHandles,
	}

	// Walk edges to build geometry: emit source node coord, then intermediate points.
	for i, handle := range edges {
		// Record the coordinate index where this edge begins (the network node).
		edgeCoordStart[i] = len(result.Coordinates)

		// Emit source node coordinate. Ele is a placeholder; applyProfileToCoords
		// below will overwrite it with the interpolated profile value.
		if i < len(nodeIDs) {
			lat, lon, nodeEleDm := reader.NodeCoord(nodeIDs[i])
			result.Coordinates = append(result.Coordinates, LatLonEle{
				Lat: float64(lat) / 1e7,
				Lon: float64(lon) / 1e7,
				Ele: float64(nodeEleDm) / 10.0, // Placeholder; applyProfileToCoords overwrites
			})
		}

		// Emit DP-simplified intermediate geometry (does NOT include start/end nodes).
		// elevsDm is intentionally NOT read here — the profile is built centrally via
		// buildElevationProfile (above); Ele is set to 0.0 as placeholder and will
		// be overwritten by applyProfileToCoords below.
		lats, lons := reader.EdgeGeometry(uint64(handle))
		for j := range lats {
			result.Coordinates = append(result.Coordinates, LatLonEle{
				Lat: float64(lats[j]) / 1e7,
				Lon: float64(lons[j]) / 1e7,
				Ele: 0.0, // Placeholder — overwritten by applyProfileToCoords
			})
		}
	}

	// Emit the final destination node coordinate.
	if len(nodeIDs) > len(edges) {
		lastNodeID := nodeIDs[len(nodeIDs)-1]
		lat, lon, ele := reader.NodeCoord(lastNodeID)
		result.Coordinates = append(result.Coordinates, LatLonEle{
			Lat: float64(lat) / 1e7,
			Lon: float64(lon) / 1e7,
			Ele: float64(ele) / 10.0,
		})
	}

	// After the geometry loop, attach per-edge slices to the result so handlers
	// can build CoordRanges against result.Coordinates.
	result.EdgeCoordStart = edgeCoordStart
	result.EdgeTags1 = edgeTags1
	result.EdgeTags2 = edgeTags2

	// Attach the full-resolution elevation profile.
	if len(profile) > 0 {
		profileCopy := profile
		result.ElevationProfile = &profileCopy
		// The search only knows the elevations at the nodes.
		result.AscentM, result.DescentM = climbOf(profile)
	}

	// Build Segments so mergeLegs in result.go can include leg1 outdoor tags in
	// the user-facing segments array. Mirrors retrackUnified's pattern exactly.
	// edgeStartDistM / edgeEndDistM now populated from buildElevationProfile.
	if len(edges) > 0 {
		result.Segments = buildSegmentsUnified(len(edges),
			edgeCoordStart, edgeTags1, edgeTags2,
			edgeStartDistM, edgeEndDistM,
			len(result.Coordinates)-1)
	}

	// Overwrite all coord[2] Ele placeholders with values interpolated from the
	// profile via cumulative-Haversine distance (Spec Rev 2.3 §6.5 / F1).
	// Both NodeCoord-derived placeholders and DP-geometry 0.0-placeholders are
	// replaced — this is the single source of truth for coord elevation.
	if result.ElevationProfile != nil && len(*result.ElevationProfile) > 0 {
		applyProfileToCoords(result.Coordinates, *result.ElevationProfile)
	}

	return result
}

// ExtractWayIDsFromHandles returns the set of OSM way IDs for raw edge handles.
// Used by suggestRoundTripVariant to compute WayID overlap for RouteVia results,
// where Segments[].OsmWayID is always 0 (not available through GraphReader).
func ExtractWayIDsFromHandles(handles []uint64, reader GraphReader) map[int64]bool {
	set := make(map[int64]bool, len(handles))
	for _, h := range handles {
		id := reader.EdgeOSMID(h)
		if id != 0 {
			set[id] = true
		}
	}
	return set
}

// ExtractWayIDsFromRouteResult returns the set of OSM way IDs used by this route.
func ExtractWayIDsFromRouteResult(r *RouteResult) map[int64]bool {
	set := make(map[int64]bool, len(r.Segments))
	for _, seg := range r.Segments {
		if seg.OsmWayID != 0 {
			set[seg.OsmWayID] = true
		}
	}
	return set
}

// ExtractWayIDsFromEdges returns the set of OSM way IDs for an edge-handle list.
func ExtractWayIDsFromEdges(edges []EdgeHandle, reader GraphReader) map[int64]bool {
	set := make(map[int64]bool, len(edges))
	for _, h := range edges {
		id := reader.EdgeOSMID(uint64(h))
		if id != 0 {
			set[id] = true
		}
	}
	return set
}

// ReconstructAndBuildRoute reconstructs the edge path from root to targetStateID
// and builds a full RouteResult. This avoids exporting reachableState/paretoState
// to callers outside the routing package.
func ReconstructAndBuildRoute(rs *reachableState, targetStateID uint32, reader GraphReader) (*RouteResult, []EdgeHandle, error) {
	edges, nodeIDs, targetState, err := reconstructPathWithNodes(rs, targetStateID)
	if err != nil {
		// ReconstructionFailureCount already incremented inside reconstructPathWithNodes.
		return nil, nil, err
	}
	result := BuildRouteResultFromEdges(edges, nodeIDs, targetState, reader)
	return result, edges, nil
}

// ComputeWayIDOverlap returns the overlap of two WayID sets:
// |A ∩ B| / min(|A|, |B|). Returns 0 if either set is empty.
func ComputeWayIDOverlap(a, b map[int64]bool) float64 {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	intersection := 0
	for id := range a {
		if b[id] {
			intersection++
		}
	}
	minLen := min(len(b), len(a))
	return float64(intersection) / float64(minLen)
}
