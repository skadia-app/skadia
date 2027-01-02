// router.go — UnifiedRouter backed by any GraphReader.
package routing

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/dem"
	"github.com/skadia-app/skadia/services/api/internal/geo"
	"github.com/skadia-app/skadia/services/api/internal/routing/graph"
)

// altDisabled disables the ALT heuristic when SKADIA_ALT_DISABLED=true.
// Useful for A/B comparisons and debugging.
var altDisabled = os.Getenv("SKADIA_ALT_DISABLED") == "true"

var routingBidirectional = os.Getenv("ROUTING_BIDIRECTIONAL") == "true"
var routingValleSeg = os.Getenv("ROUTING_VALLE_SEG") == "true"

// landmarkStrategy controls landmark selection. "legacy" = old BBox+pass+peak strategy.
// Default (empty) = crossing-flanks strategy.
var _ = os.Getenv("LANDMARK_STRATEGY") // read in landmark_unified.go

// ReachableState is an exported alias for reachableState so that callers
// outside the routing package (e.g. handler) can hold a reference returned
// by FindReachableWithCoords without accessing unexported internals.
type ReachableState = reachableState

// UnifiedRouter is a Router backed by any GraphReader (e.g. TiledGraphReader).
// Uses a semaphore for concurrency control instead of a pre-allocated pool.
type UnifiedRouter struct {
	reader GraphReader
	sem    chan struct{}
	isoSem chan struct{} // separate semaphore for isochrone (2 concurrent)
	demSvc dem.Servicer  // injected at boot for off-graph DEM lookups
}

// NewUnifiedRouter creates a router backed by any GraphReader.
// maxConcurrent limits simultaneous routing queries (semaphore-based).
// maxConcurrentIsochrones limits concurrent isochrone/reachability expansions
// (defaults to 2 if <= 0; override via SKADIA_ISO_CONCURRENCY env).
// demSvc is used for off-graph DEM lookups (approach/departure elevation profiles).
// Pass nil to disable DEM lookups (useful in tests).
func NewUnifiedRouter(reader GraphReader, maxConcurrent int, maxConcurrentIsochrones int, demSvc dem.Servicer) *UnifiedRouter {
	if maxConcurrentIsochrones <= 0 {
		maxConcurrentIsochrones = 2
	}
	return &UnifiedRouter{
		reader: reader,
		sem:    make(chan struct{}, maxConcurrent),
		isoSem: make(chan struct{}, maxConcurrentIsochrones),
		demSvc: demSvc,
	}
}

// VirtualEndpoint represents a point projected onto a graph edge, with
// pre-computed costs and node states for the two adjacent real nodes.
type VirtualEndpoint struct {
	Proj    graph.EdgeProjection
	GlobalA uint64
	GlobalB uint64
	CostA   float32
	CostB   float32
	StateA  nodeState
	StateB  nodeState
	OrigLat float64
	OrigLon float64
}

// IgnoresPathBans reports the effective choice after checking the profile.
func (cfg *CostConfig) IgnoresPathBans() bool { return cfg.changedUse != nil }

// Projected endpoints can leave towards either end, even on one-way
// edges. Never introduce that shortcut on a newly available one-way path.
func (cfg *CostConfig) isPlace(tags1, tags2 uint64) bool {
	if cfg.IgnoresPathBans() && graph.DecodeOneway(tags1) && graph.DecodeOnewayBicycle(tags1) && cfg.changedUse(tags1, tags2) {
		return false
	}
	return cfg.EdgeCost(tags1, tags2).isPlace()
}

// Direct routes and via legs must use the same estimate. Avoid relying on
// precomputed costs when riding may replace pushing a bike.
func (r *UnifiedRouter) landmarkEstimate(dst *VirtualEndpoint, cfg *CostConfig) *LandmarkHeuristic {
	if altDisabled || cfg.IgnoresPathBans() {
		return nil
	}
	meta := r.reader.LandmarkMeta()
	if meta == nil || meta.LandmarkCount == 0 {
		return nil
	}
	return NewDualLandmarkHeuristic(r.reader, dst.GlobalA, dst.GlobalB, dst.CostA, dst.CostB, SelectLandmarkSet(cfg, meta))
}

// snapToEdge projects (lat, lon) onto the nearest usable graph edge and
// returns a VirtualEndpoint with pre-computed partial-edge costs to both
// adjacent nodes. This is the foundation for sub-edge start/destination
// placement (edge projection routing).
func (r *UnifiedRouter) snapToEdge(lat, lon float64, cfg *CostConfig) (*VirtualEndpoint, error) {
	proj, ok := r.reader.FindNearestEdge(lat, lon, cfg.isPlace)
	if !ok {
		return nil, ErrNoRoute
	}

	ve := &VirtualEndpoint{
		Proj:    proj,
		GlobalA: MakeGlobalNodeID(proj.TileID, proj.NodeA),
		GlobalB: MakeGlobalNodeID(proj.TileID, proj.NodeB),
		OrigLat: lat,
		OrigLon: lon,
	}

	ve.CostA, ve.StateA = r.costOfPart(ve, ve.GlobalA, proj.EleA_dm, cfg)
	ve.CostB, ve.StateB = r.costOfPart(ve, ve.GlobalB, proj.EleB_dm, cfg)
	return ve, nil
}

// edgeCostAt returns the cost factors of the edge a place is on.
func (r *UnifiedRouter) edgeCostAt(place graph.EdgeProjection, cfg *CostConfig) EdgeCostFactors {
	return cfg.EdgeCost(place.EdgeTags1, r.reader.EdgeTags2(place.EdgeHandle))
}

// costOfPart returns what the way costs from one of its ends to the place, and the
// state of a search that begins at the place and reaches that end. Like the lookup,
// it leaves out what blocks a way in one direction only: the place is on the way,
// so a route has to use it.
func (r *UnifiedRouter) costOfPart(ve *VirtualEndpoint, end uint64, endEleDm int32, cfg *CostConfig) (toPlace float32, atEnd nodeState) {
	distM := ve.distanceToEndM(end)
	proj := ve.Proj
	ecf, penalty := r.edgeCostAt(proj, cfg), lookupWayPenalty(proj.EdgeHandle, r.reader, cfg.WayPenalties)
	cost := func(climbDm int32) (float32, PathState) {
		h := propagateHysteresis(PathState{}, climbDm*100, int32(distM*1000), cfg)
		return (float32(distM)*ecf.onGrade(climbDm, float32(distM)).Flat + h.ElevCost) * penalty, h.State
	}
	toPlace, _ = cost(proj.ProjEleDm - endEleDm)
	fromPlace, state := cost(endEleDm - proj.ProjEleDm)
	effective := fromPlace + state.elevationCorrection(cfg)
	endLat, endLon, _ := r.reader.NodeCoord(end)
	dx, dy := normalizeDir(float32(endLon-int32(proj.ProjLon*1e7)), float32(endLat-int32(proj.ProjLat*1e7)))
	return toPlace, nodeState{
		BestCost: fromPlace, EffectiveCost: effective, FrontierCost: effective,
		PathState: state, LastEdgeDX: dx, LastEdgeDY: dy,
		EdgeHandle: proj.EdgeHandle, EdgeTags1: proj.EdgeTags1,
		Parent: noParent,
	}
}

// distanceToEndM returns the length of the way from the place to one of its ends.
func (ve *VirtualEndpoint) distanceToEndM(end uint64) float64 {
	if end == ve.GlobalA {
		return ve.Proj.FractionAB * ve.Proj.EdgeDistM
	}
	return (1 - ve.Proj.FractionAB) * ve.Proj.EdgeDistM
}

// isAtOtherEnd reports whether the way from the place to one of its ends is the
// whole way, as for a place at a crossing.
func (ve *VirtualEndpoint) isAtOtherEnd(end uint64) bool {
	return ve.distanceToEndM(ve.otherEnd(end)) < atNodeM
}

// isWholeWayFrom reports whether the place and another one on its way are at both
// ends of the way. Then they are two crossings, and the way is only one of those
// that can join them.
func (ve *VirtualEndpoint) isWholeWayFrom(other graph.EdgeProjection) bool {
	usedM := math.Abs(ve.Proj.FractionAB-other.FractionAB) * ve.Proj.EdgeDistM
	return usedM > atNodeM && ve.Proj.EdgeDistM-usedM < atNodeM
}

// tagsBetween returns the tags of the way in the direction of travel between the
// place and one of its ends.
func (ve *VirtualEndpoint) tagsBetween(end uint64, towardsEnd bool) uint64 {
	if (end == ve.GlobalB) == towardsEnd {
		return ve.Proj.EdgeTags1
	}
	return graph.OppositeDirection(ve.Proj.EdgeTags1)
}

// otherEnd returns the end of the way that is not the given one.
func (ve *VirtualEndpoint) otherEnd(end uint64) uint64 {
	if end == ve.GlobalA {
		return ve.GlobalB
	}
	return ve.GlobalA
}

// costFromEnd returns the cost of the way from one of its ends to the place.
func (ve *VirtualEndpoint) costFromEnd(end uint64) float32 {
	if end == ve.GlobalA {
		return ve.CostA
	}
	return ve.CostB
}

// wayEnds finds the ends of the way at a place by their coordinates, because a
// node near a tile border has another ID in every tile.
type wayEnds struct {
	keyA, keyB int64
	a, b       uint64
}

func (ve *VirtualEndpoint) ends(reader GraphReader) wayEnds {
	return wayEnds{nodeKey(reader, ve.GlobalA), nodeKey(reader, ve.GlobalB), ve.GlobalA, ve.GlobalB}
}

// at returns the ID that the way itself uses for its end with the given node key.
func (w wayEnds) at(key int64) (end uint64, ok bool) {
	switch key {
	case w.keyA:
		return w.a, true
	case w.keyB:
		return w.b, true
	}
	return 0, false
}

// onWayOf returns where the place is on the edge of another place, when both are
// on the same way: tiles have their own copies of the ways that cross their border.
func (ve *VirtualEndpoint) onWayOf(reader GraphReader, other *VirtualEndpoint) (graph.EdgeProjection, bool) {
	if ve.Proj.EdgeHandle == other.Proj.EdgeHandle {
		return ve.Proj, true
	}
	own, ends := ve.ends(reader), other.ends(reader)
	if (own.keyA != ends.keyA || own.keyB != ends.keyB) && (own.keyA != ends.keyB || own.keyB != ends.keyA) {
		return graph.EdgeProjection{}, false
	}
	proj := other.Proj.At(ve.Proj.ProjLat, ve.Proj.ProjLon, edgeLine(reader, other))
	if !proj.IsSamePlace(ve.Proj) {
		return graph.EdgeProjection{}, false
	}
	proj.DistanceM = ve.Proj.DistanceM
	return proj, true
}

// edgeLine returns all points of the edge at a place, from node A to node B.
func edgeLine(reader GraphReader, ve *VirtualEndpoint) [][2]int32 {
	latA, lonA, _ := reader.NodeCoord(ve.GlobalA)
	latB, lonB, _ := reader.NodeCoord(ve.GlobalB)
	lats, lons := reader.EdgeGeometry(ve.Proj.EdgeHandle)
	line := make([][2]int32, 0, len(lats)+2)
	line = append(line, [2]int32{latA, lonA})
	for i := range lats {
		line = append(line, [2]int32{lats[i], lons[i]})
	}
	return append(line, [2]int32{latB, lonB})
}

// normalizeDir returns a unit-length direction vector. Returns (0,0) for zero-length input.
func normalizeDir(dx, dy float32) (float32, float32) {
	lenSq := dx*dx + dy*dy
	if lenSq > 0 {
		invLen := 1.0 / float32(math.Sqrt(float64(lenSq)))
		return dx * invLen, dy * invLen
	}
	return 0, 0
}

// routeSameEdge handles the special case where source and destination project
// to the same way, unless they are at both of its ends. It follows that way, even
// where the network would be cheaper for two places near its ends.
//
// Coordinates and the elevation profile are sliced together
// from the full-resolution edge data via sliceEdgeCoordsAndProfile. The unified
// vertex set guarantees len(Coordinates) == len(ElevationProfile). Ascent/
// descent are integrated over the sliced profile so non-monotonic edges
// (Stichweg/Refugio approach with intermediate humps) report correct elevation
// gain instead of the previous endpoint-only delta.
func (r *UnifiedRouter) routeSameEdge(srcVE *VirtualEndpoint, dst graph.EdgeProjection, cfg *CostConfig) *RouteResult {
	proj := srcVE.Proj
	fracFrom := srcVE.Proj.FractionAB
	fracTo := dst.FractionAB

	// Determine travel direction. fStart/fEnd are the canonical (ascending)
	// fraction bounds passed to the slicer; reversed = traveler walks B→A.
	reversed := fracFrom > fracTo
	fStart, fEnd := fracFrom, fracTo
	if reversed {
		fStart, fEnd = fracTo, fracFrom
	}

	coordsRaw := edgeLine(r.reader, srcVE)

	// Build the master profile from raw EdgeElevProf data (cm → m, NoData → nil).
	elevsDm, segDistsCm := r.reader.EdgeElevProfile(proj.EdgeHandle)
	edgeProf := buildEdgeProfFromRaw(elevsDm, segDistsCm)

	var slicedCoords []LatLonEle
	var slicedProfile []ElevationPoint
	if len(edgeProf) > 0 {
		slicedCoords, slicedProfile = sliceEdgeCoordsAndProfile(coordsRaw, edgeProf, fStart, fEnd)
	}

	usedFallback := false
	// Defensive: empty edge data (no DEM profile, single-vertex polyline). Fall
	// back to projection-point endpoints so the route still has at least the
	// two clicked positions. Profile uses ProjEleDm (best available signal).
	// The fallback is built directly in src→dst order, so we skip the reverse
	// step for it (no canonical ↔ traversal direction transformation needed).
	if len(slicedCoords) == 0 {
		usedFallback = true
		slicedCoords = []LatLonEle{
			{Lat: srcVE.Proj.ProjLat, Lon: srcVE.Proj.ProjLon, Ele: float64(srcVE.Proj.ProjEleDm) / 10.0, EleValid: true},
			{Lat: dst.ProjLat, Lon: dst.ProjLon, Ele: float64(dst.ProjEleDm) / 10.0, EleValid: true},
		}
		fallbackDist := math.Abs(fEnd-fStart) * proj.EdgeDistM
		if fallbackDist <= 1e-6 {
			// Degenerate same-edge case: src and dst project to the same fraction
			// (e.g. user clicked the same point twice). A two-point profile with
			// DistM=[0,0] would fail IsT0FormCompliant's strict-monotonicity check.
			// Emit a single anchor point instead — zero-distance route, one position.
			slicedProfile = []ElevationPoint{
				{DistM: 0, EleM: new(float64(srcVE.Proj.ProjEleDm) / 10.0)},
			}
		} else {
			slicedProfile = []ElevationPoint{
				{DistM: 0, EleM: new(float64(srcVE.Proj.ProjEleDm) / 10.0)},
				{DistM: fallbackDist, EleM: new(float64(dst.ProjEleDm) / 10.0)},
			}
		}
	}

	if reversed && !usedFallback {
		slicedCoords = reverseLatLonEle(slicedCoords)
		slicedProfile = reverseElevSlice(slicedProfile)
	}

	// directDist = master truth from the haversine cumsum (sliced profile's
	// last DistM). Falls back to the projection-fraction span on the rare
	// fallback path where the profile was synthesized from ProjEleDm above.
	directDist := slicedProfile[len(slicedProfile)-1].DistM
	if directDist <= 0 {
		directDist = math.Abs(fEnd-fStart) * proj.EdgeDistM
	}

	ascent, descent := climbOf(slicedProfile)

	// Compute cost using slope-weighted edge cost factors and hysteresis.
	// Hysteresis uses a single segment driven by the sliced
	// directDist + endpoint-elevation delta in dm. The endpoint elevations
	// come from the sliced profile (master truth) when available, falling
	// back to ProjEleDm (DEM-rounded but consistent with the snap helper).
	ecf := r.edgeCostAt(proj, cfg)
	distCm := directDist * 100

	startEleM := slicedProfile[0].EleM
	endEleM := slicedProfile[len(slicedProfile)-1].EleM
	var deltaEleDm int32
	if startEleM != nil && endEleM != nil {
		deltaEleDm = int32(math.Round((*endEleM - *startEleM) * 10))
	} else {
		// NoData on either endpoint — fall back to projection elevations.
		deltaEleDm = dst.ProjEleDm - srcVE.Proj.ProjEleDm
	}
	hyst := propagateHysteresis(PathState{}, deltaEleDm*100, int32(distCm)*10, cfg)

	// Slope-weighted cost factor interpolation.
	cf := ecf.onGrade(deltaEleDm, float32(directDist)).slopeWeighted(hyst.UpWeight, hyst.DownWeight)
	cost := float64(float32(distCm)/100.0*cf + hyst.ElevCost)

	result := &RouteResult{
		Coordinates:      slicedCoords,
		DistanceM:        directDist,
		TotalDistanceM:   directDist, // same-edge: approach-free at this stage; addApproach overrides
		AscentM:          ascent,
		DescentM:         descent,
		Cost:             cost,
		ElevationProfile: &slicedProfile, // full-resolution sliced profile
	}
	var ways lineWays
	if directDist >= minPartM {
		ways.addAfter(0, directDist, proj.EdgeTags1, r.reader.EdgeTags2(proj.EdgeHandle))
		tags1 := proj.EdgeTags1
		if reversed {
			tags1 = graph.OppositeDirection(tags1)
		}
		result.compareWay(r.reader, proj.EdgeHandle, tags1, directDist, ascent, descent, cfg)
	}
	result.describeWays(ways)
	return result
}

// Route computes a route from start to destination using edge projection
// (pass0 -> buildTrackIndexUnified -> pass1 -> retrackUnified).
func (r *UnifiedRouter) Route(ctx context.Context, req RouteRequest,
	cfg *CostConfig) (*RouteResult, error) {

	select {
	case r.sem <- struct{}{}:
		defer func() { <-r.sem }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}

	totalStart := time.Now()

	// Edge projection: snap start/destination to nearest passable edge.
	srcVE, err := r.snapToEdge(req.FromLat, req.FromLon, cfg)
	if err != nil {
		return nil, fmt.Errorf("snap source: %w", err)
	}
	dstVE, err := r.snapToEdge(req.ToLat, req.ToLon, cfg)
	if err != nil {
		return nil, fmt.Errorf("snap destination: %w", err)
	}

	// Same-edge shortcut: both places are on the same way.
	if onSrcWay, ok := dstVE.onWayOf(r.reader, srcVE); ok && !srcVE.isWholeWayFrom(onSrcWay) {
		result := r.routeSameEdge(srcVE, onSrcWay, cfg)
		r.addApproach(result, srcVE, dstVE, cfg, true, true)
		result.PassStats.TotalDurationMs = time.Since(totalStart).Milliseconds()
		return result, nil
	}

	landmarkH := r.landmarkEstimate(dstVE, cfg)

	// Bidirectional backward search with dual seeds (pruning boundary for Pass0).
	var bwd *BackwardResult
	if routingBidirectional {
		euclidDist := geo.DistanceHaversine(
			srcVE.OrigLat, srcVE.OrigLon,
			dstVE.OrigLat, dstVE.OrigLon,
		)
		// Skip backward search for short routes — overhead > benefit under 10km
		if euclidDist >= 10_000 {
			bwdStart := time.Now()
			initialUB := float32(euclidDist) * 2.0 * cfg.AvgCostPerKm / 1000.0
			bwdResult := RunBackwardSearch(r.reader,
				dstVE.GlobalA, dstVE.GlobalB, dstVE.CostA, dstVE.CostB,
				cfg, initialUB)
			bwd = &bwdResult
			slog.Info("backward search complete",
				"nodes_reached", len(bwd.LowerBound),
				"upper_bound", bwd.UpperBound,
				"duration_ms", time.Since(bwdStart).Milliseconds())
		}
	}

	// Pass 0: inadmissible A* (passCoeff > 1), with dual landmark heuristic.
	res0, err := findRouteUnified(ctx, r.reader, srcVE, dstVE, 0, 0, cfg,
		cfg.Pass0Coefficient, 0, nil, landmarkH, bwd)
	if bwd != nil && errors.Is(err, ErrNoRoute) {
		// A cost estimate based on straight-line distance can exclude
		// every path. Retry only when the backward bound was used.
		res0, err = findRouteUnified(ctx, r.reader, srcVE, dstVE, 0, 0, cfg,
			cfg.Pass0Coefficient, 0, nil, landmarkH, nil)
	}
	if err != nil {
		return nil, fmt.Errorf("pass0: %w", err)
	}

	// Free backward map before Pass1 (~120 MB)
	bwd = nil

	// === Pass1: segmented or standard ===
	var result *RouteResult
	var pass1Exp int
	var pass1Ms int64

	if routingValleSeg {
		pass0Path := res0.state.pathTo(res0.bestDstNode, noParent)
		segments := FindValleySegments(pass0Path, r.reader, 1000.0)

		if len(segments) >= 2 {
			// Valley-seg: route each segment individually.
			// First segment starts at the projected source (srcVE); last segment ends at
			// the projected destination (dstVE). Interior segments use node-to-node (nil VEs).
			var legs []*RouteResult
			allOK := true

			for i, seg := range segments {
				// Pass edge-projection endpoints only at the route boundaries so that
				// the route starts/ends at the exact clicked coordinates, not at graph nodes.
				var segSrcVE, segDstVE *VirtualEndpoint
				if i == 0 {
					segSrcVE = srcVE // first segment starts at projected source
				}
				if i == len(segments)-1 {
					segDstVE = dstVE // last segment ends at projected destination
				}

				segTrackIdx := buildTrackIndexUnified(res0.state, seg.To, seg.From)
				segMax := segmentMaxCost(res0.state, seg.From, seg.To, cfg)
				segRes, segErr := findRouteUnified(ctx, r.reader, segSrcVE, segDstVE, seg.From, seg.To, cfg,
					0, segMax, segTrackIdx, nil, nil)
				if segErr != nil {
					slog.Warn("segment failed, falling back",
						"from_idx", seg.FromIdx, "to_idx", seg.ToIdx, "error", segErr)
					allOK = false
					break
				}

				legResult := retrackUnified(r.reader, segRes.state, segRes.bestDstNode, segSrcVE, segDstVE, cfg)
				if legResult == nil {
					slog.Warn("segment retrack failed, falling back",
						"from_idx", seg.FromIdx, "to_idx", seg.ToIdx)
					allOK = false
					break
				}

				legs = append(legs, legResult)
				pass1Exp += segRes.expansions
				pass1Ms += segRes.durationMs
			}

			if allOK && len(legs) > 0 {
				result = mergeLegs(legs)
				slog.Info("segmented pass1 complete",
					"segments", len(segments),
					"expansions", pass1Exp,
					"duration_ms", pass1Ms)
			}
		}
	}

	// Unsegmented Pass1 (default or fallback from failed segmentation).
	if result == nil {
		var legErr error
		result, legErr = r.routeLegPass1(ctx, srcVE, dstVE, cfg, res0, 0)
		if legErr != nil {
			return nil, legErr
		}
		pass1Exp = result.PassStats.Pass1Expansions
		pass1Ms = result.PassStats.Pass1DurationMs
	}

	result.PassStats = PassStats{
		Pass0Expansions: res0.expansions,
		Pass0DurationMs: res0.durationMs,
		Pass1Expansions: pass1Exp,
		Pass1DurationMs: pass1Ms,
		TotalDurationMs: time.Since(totalStart).Milliseconds(),
	}

	// Approach segments for edge-projected start/destination.
	r.addApproach(result, srcVE, dstVE, cfg, true, true)

	return result, nil
}

// RouteVia computes a route through multiple waypoints using edge projection.
// Hysteresis state is NOT transferred between legs (reset at via-points, like BRouter).
// Approach segments are only added at the first and last waypoint.
func (r *UnifiedRouter) RouteVia(ctx context.Context, waypoints []LatLon,
	cfg *CostConfig) (*RouteResult, error) {

	if len(waypoints) < 2 {
		return nil, fmt.Errorf("need at least 2 waypoints")
	}

	select {
	case r.sem <- struct{}{}:
		defer func() { <-r.sem }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}

	totalStart := time.Now()

	// Snap all waypoints once upfront.
	ves := make([]*VirtualEndpoint, len(waypoints))
	for i, wp := range waypoints {
		ve, err := r.snapToEdge(wp.Lat, wp.Lon, cfg)
		if err != nil {
			return nil, fmt.Errorf("waypoint %d: no passable edge within range: %w", i, ErrNoRoute)
		}
		ves[i] = ve
	}

	// Route each leg: pass0 + routeLegPass1.
	var legs []*RouteResult
	for i := range len(waypoints) - 1 {
		srcVE := ves[i]
		dstVE := ves[i+1]

		// Same-edge shortcut.
		if onSrcWay, ok := dstVE.onWayOf(r.reader, srcVE); ok && !srcVE.isWholeWayFrom(onSrcWay) {
			leg := r.routeSameEdge(srcVE, onSrcWay, cfg)
			legs = append(legs, leg)
			continue
		}

		landmarkH := r.landmarkEstimate(dstVE, cfg)

		// Pass 0.
		res0, err := findRouteUnified(ctx, r.reader, srcVE, dstVE, 0, 0, cfg,
			cfg.Pass0Coefficient, 0, nil, landmarkH, nil)
		if err != nil {
			return nil, fmt.Errorf("leg %d pass0: %w", i, err)
		}

		// Pass 1 + retrack.
		leg, err := r.routeLegPass1(ctx, srcVE, dstVE, cfg, res0, 0)
		if err != nil {
			return nil, fmt.Errorf("leg %d: %w", i, err)
		}
		legs = append(legs, leg)
	}

	result := mergeLegs(legs)

	// Approach segments only at first and last waypoint.
	r.addApproach(result, ves[0], ves[len(ves)-1], cfg, true, true)

	// Aggregate pass stats.
	result.PassStats.TotalDurationMs = time.Since(totalStart).Milliseconds()
	return result, nil
}

// reachableFrom finds all nodes reachable within the given budget
// using Pareto-Dijkstra over (cost, ascent). Returns the full reachableState
// (for later reconstruction) + truncated flag + error.
func (r *UnifiedRouter) reachableFrom(ctx context.Context,
	lat, lon float64, cfg *CostConfig, budget reachBudget,
) (*reachableState, bool, error) {

	select {
	case r.isoSem <- struct{}{}:
		defer func() { <-r.isoSem }()
	case <-ctx.Done():
		return nil, false, ctx.Err()
	}

	src, _, ok := r.snapToNode(lat, lon, cfg)
	if !ok {
		return nil, false, ErrNoStartNode
	}

	rs, err := findReachable(ctx, r.reader, src, cfg, budget, maxExpansions)
	if err != nil {
		return rs, rs != nil && rs.truncated, err
	}
	return rs, rs.truncated, nil
}

// NodePareto is a single Pareto-optimal path to a reachable node with all
// of its per-state metrics and per-state coverage signature.
type NodePareto struct {
	// Pareto axes
	Cost   float32
	Ascent float32

	// Metrics
	Descent   float32
	DistanceM float32
	AvgFlat   float32

	// Per-state coverage (distance-weighted averages along the path)
	ForestPct      float32
	NoiseScore     float32
	ProtectedArea  float32
	Urbanization   float32
	RiverProximity float32
	TrafficClass   float32
}

// ReachableNode is the exported representation of a reachable node, built
// after findReachable completes from the active pareto front of each node.
type ReachableNode struct {
	NodeID uint64
	Lat    float64
	Lon    float64

	// Pareto-optimal states, sorted by cost ascending.
	States []NodePareto

	// Slab indices corresponding 1:1 to States[] — used by variant selection
	// to drive ReconstructPath without public API leakage.
	StateSlabIDs []uint32

	// Deprecated: Cost is an alias for States[0].Cost, preserved so that
	// isochrone handlers don't require code changes during the feature-flag
	// rollout window.
	Cost float32

	// Deprecated: coverage aliases for backward compat with isochrone.
	// Set from States[0] at export time.
	ForestPct      float32
	NoiseScore     float32
	ProtectedArea  float32
	Urbanization   float32
	RiverProximity float32
	TrafficClass   float32
}

// Reader returns the underlying GraphReader.
func (r *UnifiedRouter) Reader() GraphReader { return r.reader }

// snapToNode snaps (lat, lon) to the nearest graph node that has at
// least one non-blocked outgoing edge for cfg. Uses NearestNodeFiltered on the
// underlying graph tile to skip motorway/trunk nodes that the profile blocks.
//
// Used by round trips and isochrones. For routing,
// use snapToEdge instead (edge projection).
func (r *UnifiedRouter) snapToNode(lat, lon float64, cfg *CostConfig) (uint64, float64, bool) {
	// First try unfiltered NearestNode (fast path — works when nearest node is usable).
	nodeID, dist, ok := r.reader.NearestNode(lat, lon)
	if ok && r.nodeHasUsableEdge(nodeID, cfg) {
		return nodeID, dist, true
	}

	// Nearest node is blocked (e.g. motorway). Use filtered spatial search
	// that skips nodes whose edges are all blocked by this profile.
	g := r.reader.GraphAt(lat, lon)
	if g == nil {
		return 0, 0, false
	}

	tileID := graph.TileIDFromCoord(lat, lon)
	localID, filteredDist := graph.NearestNodeFiltered(g, lat, lon, func(nid uint32) bool {
		globalID := MakeGlobalNodeID(tileID, nid)
		return r.nodeHasUsableEdge(globalID, cfg)
	})
	if filteredDist == math.MaxUint16 {
		return 0, 0, false
	}

	globalID := MakeGlobalNodeID(tileID, localID)
	distM := float64(filteredDist) / 10.0
	slog.Info("routing: profile-aware snap used",
		"lat", lat, "lon", lon,
		"node_id", globalID, "dist_m", distM)
	return globalID, distM, true
}

// nodeHasUsableEdge checks whether at least one outgoing edge from nodeID
// is usable for the given profile.
func (r *UnifiedRouter) nodeHasUsableEdge(nodeID uint64, cfg *CostConfig) bool {
	usable := false
	r.reader.ForEachEdge(nodeID, func(ev EdgeView) {
		if usable {
			return
		}
		if cfg.isPlace(ev.Tags1, ev.Tags2) {
			usable = true
		}
	})
	return usable
}

// FindReachableWithCoords returns reachable nodes with per-state Pareto
// coverage within a fixed cost limit.
func (r *UnifiedRouter) FindReachableWithCoords(ctx context.Context,
	lat, lon float64, cfg *CostConfig, maxBudget float32,
) ([]ReachableNode, *reachableState, bool, error) {

	return r.reachableWithCoords(ctx, lat, lon, cfg, reachBudget{limit: maxBudget})
}

// FindRoundTripNodes sizes the search from the requested length of the
// entire loop. The outward path should reach half of that length.
func (r *UnifiedRouter) FindRoundTripNodes(ctx context.Context,
	lat, lon float64, cfg *CostConfig, distanceM float64,
) ([]ReachableNode, *reachableState, bool, error) {
	halfM := distanceM / 2
	return r.reachableWithCoords(ctx, lat, lon, cfg, reachBudget{
		limit:   float32(halfM/1000) * cfg.AvgCostPerKm * roundTripMargin,
		targetM: float32(halfM),
	})
}

func (r *UnifiedRouter) reachableWithCoords(ctx context.Context,
	lat, lon float64, cfg *CostConfig, budget reachBudget,
) ([]ReachableNode, *reachableState, bool, error) {
	rs, truncated, err := r.reachableFrom(ctx, lat, lon, cfg, budget)
	if err != nil {
		return nil, rs, truncated, err
	}

	result := make([]ReachableNode, 0, len(rs.fronts))
	for nodeID, front := range rs.fronts {
		if len(front.activeIDs) == 0 {
			continue
		}

		nodeLat, nodeLon, _ := r.reader.NodeCoord(nodeID)

		states := make([]NodePareto, len(front.activeIDs))
		slabIDs := make([]uint32, len(front.activeIDs))
		for i, slabID := range front.activeIDs {
			s := rs.slab.states[slabID]
			slabIDs[i] = slabID
			states[i] = NodePareto{
				Cost:      s.cost,
				Ascent:    s.ascent,
				Descent:   s.descent,
				DistanceM: s.dist,
				AvgFlat:   paretoAvgFlat(s),

				ForestPct:      paretoCovNorm(s.covForestSum, s.covDistSum),
				NoiseScore:     paretoCovNorm(s.covNoiseSum, s.covDistSum),
				ProtectedArea:  paretoCovNorm(s.covProtectedSum, s.covDistSum),
				Urbanization:   paretoCovNorm(s.covUrbanSum, s.covDistSum),
				RiverProximity: paretoCovNorm(s.covRiverSum, s.covDistSum),
				TrafficClass:   paretoCovNorm(s.covTrafficSum, s.covDistSum),
			}
		}

		minCostState := rs.slab.states[front.activeIDs[0]]

		// Set deprecated aliases from States[0] for backward compat
		rn := ReachableNode{
			NodeID:         nodeID,
			Lat:            float64(nodeLat) / 1e7,
			Lon:            float64(nodeLon) / 1e7,
			States:         states,
			StateSlabIDs:   slabIDs,
			Cost:           minCostState.cost,
			ForestPct:      states[0].ForestPct,
			NoiseScore:     states[0].NoiseScore,
			ProtectedArea:  states[0].ProtectedArea,
			Urbanization:   states[0].Urbanization,
			RiverProximity: states[0].RiverProximity,
			TrafficClass:   states[0].TrafficClass,
		}
		result = append(result, rn)
	}

	return result, rs, truncated, nil
}

func paretoAvgFlat(s paretoState) float32 {
	if s.covDistSum == 0 {
		return 0
	}
	return s.qualitySum / s.covDistSum
}

func paretoCovNorm(sum, dist float32) float32 {
	if dist == 0 {
		return 0
	}
	return sum / dist
}

// routeLegPass1 runs Pass1 + Retrack for a single leg given a Pass0 result.
// maxCost is the most that the route may cost, 0 for no limit.
func (r *UnifiedRouter) routeLegPass1(ctx context.Context,
	srcVE, dstVE *VirtualEndpoint, cfg *CostConfig,
	res0 *routeResult, maxCost float32,
) (*RouteResult, error) {
	trackIndex := buildTrackIndexUnified(res0.state, res0.bestDstNode, noParent)
	budget := res0.totalCost * cfg.Pass0Coefficient * cfg.Pass0Coefficient
	res1, err := findRouteUnified(ctx, r.reader, srcVE, dstVE, 0, res0.bestDstNode, cfg,
		0, budget, trackIndex, nil, nil)
	if errors.Is(err, ErrNoRoute) || err == nil && res1.totalCost > budget {
		// The budget is an estimate. Pass 0 only compares the elevations at the nodes,
		// and the landmarks can overrate what is left. Only a route within the budget,
		// with all of its costs, is known to be the cheapest one.
		res1, err = findRouteUnified(ctx, r.reader, srcVE, dstVE, 0, res0.bestDstNode, cfg, 0, maxCost, nil, nil, nil)
	}
	if err != nil {
		return nil, fmt.Errorf("pass1: %w", err)
	}
	result := retrackUnified(r.reader, res1.state, res1.bestDstNode, srcVE, dstVE, cfg)
	if result == nil {
		return nil, fmt.Errorf("retrack failed: broken parent chain")
	}
	result.PassStats.Pass1Expansions = res1.expansions
	result.PassStats.Pass1DurationMs = res1.durationMs
	return result, nil
}

// routeToEnd leads from a place to one of the ends of its way, with the approach
// at the start.
func (r *UnifiedRouter) routeToEnd(from *VirtualEndpoint, end uint64, cfg *CostConfig) *RouteResult {
	state := newSparseRouterState(2)
	state.seed(from)
	result := retrackUnified(r.reader, state, end, from, nil, cfg)
	r.addApproach(result, from, from, cfg, true, false)
	return result
}

// routeToNode routes from a place to a node of the graph, with the approach at
// the start. Looking the node up by its coordinate could find another way. It
// gives up with ErrNoRoute where a route would cost clearly more than maxCost.
func (r *UnifiedRouter) routeToNode(ctx context.Context, from *VirtualEndpoint, node uint64,
	cfg *CostConfig, maxCost float32,
) (*RouteResult, error) {
	select {
	case r.sem <- struct{}{}:
		defer func() { <-r.sem }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	res0, err := findRouteUnified(ctx, r.reader, from, nil, 0, node, cfg,
		cfg.Pass0Coefficient, maxCost*cfg.Pass0Coefficient, nil, nil, nil)
	if err != nil {
		return nil, fmt.Errorf("pass0: %w", err)
	}
	result, err := r.routeLegPass1(ctx, from, nil, cfg, res0, maxCost*cfg.Pass0Coefficient)
	if err != nil {
		return nil, err
	}
	r.addApproach(result, from, from, cfg, true, false)
	return result, nil
}

// approachDensifyStepM is the maximum spacing between samples along a click→
// projection straight line when the elevation profile is built. Smaller →
// smoother chart curve and finer hover-marker tracking; cost is one extra
// DEM lookup per added sample.
const approachDensifyStepM = 25

// buildDenseApproach samples points along the straight line from (srcLat,
// srcLon) to (dstLat, dstLon) at ≤approachDensifyStepM spacing, queries DEM
// for the intermediate samples (endpoints already have their elevations from
// the caller's 4-point batch), and returns the densified Coord and Profile
// arrays. The returned profile starts at DistM=0 and ends at DistM=totalM.
func (r *UnifiedRouter) buildDenseApproach(
	srcLat, srcLon float64, srcEle *float64,
	dstLat, dstLon float64, dstEle *float64,
	totalM float64,
) ([]LatLonEle, []ElevationPoint) {
	if totalM <= 0 {
		return []LatLonEle{
				{Lat: srcLat, Lon: srcLon, Ele: approachDerefOrZero(srcEle), EleValid: srcEle != nil},
			},
			[]ElevationPoint{{DistM: 0, EleM: srcEle}}
	}
	subdivisions := max(int(math.Ceil(totalM/approachDensifyStepM)), 1)
	n := subdivisions + 1

	// Resolve elevations for the n-2 intermediate samples in a single batch.
	intermediateEles := make([]*float64, n-2)
	if n > 2 && r.demSvc != nil {
		latsE7 := make([]int32, n-2)
		lonsE7 := make([]int32, n-2)
		for i := 1; i < n-1; i++ {
			t := float64(i) / float64(n-1)
			lat := srcLat + (dstLat-srcLat)*t
			lon := srcLon + (dstLon-srcLon)*t
			latsE7[i-1] = int32(math.Round(lat * 1e7))
			lonsE7[i-1] = int32(math.Round(lon * 1e7))
		}
		eles, err := r.demSvc.ElevationBatch(latsE7, lonsE7)
		if err != nil {
			slog.Warn("dem.ElevationBatch failed for densified approach", "err", err)
		} else if len(eles) == n-2 {
			for i, e := range eles {
				intermediateEles[i] = approachElevToPtrM(e)
			}
		}
	}

	coords := make([]LatLonEle, n)
	profile := make([]ElevationPoint, n)
	for i := range n {
		t := float64(i) / float64(n-1)
		lat := srcLat + (dstLat-srcLat)*t
		lon := srcLon + (dstLon-srcLon)*t
		var ele *float64
		switch i {
		case 0:
			ele = srcEle
		case n - 1:
			ele = dstEle
		default:
			ele = intermediateEles[i-1]
		}
		coords[i] = LatLonEle{
			Lat:      lat,
			Lon:      lon,
			Ele:      approachDerefOrZero(ele),
			EleValid: ele != nil,
		}
		profile[i] = ElevationPoint{DistM: totalM * t, EleM: ele}
	}
	return coords, profile
}

// needsApproach reports whether a place lies too far from its way to be shown
// as if it were on it.
func needsApproach(ve *VirtualEndpoint, cfg *CostConfig) bool {
	snapThreshold := float64(defaultSnapThresholdM)
	if cfg.SnapThresholdM > 0 {
		snapThreshold = float64(cfg.SnapThresholdM)
	}
	return ve.Proj.DistanceM > snapThreshold
}

// addApproach adds approach segments (straight lines) to a result when the
// snap distance from the original coordinate to the edge projection exceeds
// a threshold. This visualizes the gap between where the user clicked and
// where the route actually starts/ends on the graph.
//
// When r.demSvc is non-nil, click and projection elevations are resolved via
// dem.Servicer.ElevationBatch (4-point batch: clickSrc, projSrc, projDst, clickDst).
// This fixes the previous bug where both the click and projection coordinates
// received the projection-point elevation (ProjEleDm) — causing an incorrect
// elevation at the user-clicked map position.
//
// The approach polyline + profile are densified to ≤approachDensifyStepM
// spacing via buildDenseApproach so the elevation chart shows real terrain
// across the click-to-road segment instead of a 2-point straight line, and
// the hover marker on the map can track the approach smoothly.
//
// Builds ApproachFromProfile / ApproachToProfile and prepends/appends them to
// result.ElevationProfile, making the combined profile approach-inclusive:
// Profile[0].DistM==0 (click_src), Profile[last].DistM≈result.DistanceM
// (click_dst).
func (r *UnifiedRouter) addApproach(result *RouteResult, srcVE, dstVE *VirtualEndpoint,
	cfg *CostConfig, includeFrom, includeTo bool) {
	// Resolve DEM elevations for all four approach points in a single batch.
	// Order: [clickSrc, projSrc, projDst, clickDst].
	// Falls back to projection elevation (ProjEleDm) when r.demSvc is nil
	// (test paths) — EleValid is false in that case.
	var srcClickEle, srcProjEle, dstProjEle, dstClickEle *float64
	if r.demSvc != nil {
		latsE7 := []int32{
			int32(math.Round(srcVE.OrigLat * 1e7)),
			int32(math.Round(srcVE.Proj.ProjLat * 1e7)),
			int32(math.Round(dstVE.Proj.ProjLat * 1e7)),
			int32(math.Round(dstVE.OrigLat * 1e7)),
		}
		lonsE7 := []int32{
			int32(math.Round(srcVE.OrigLon * 1e7)),
			int32(math.Round(srcVE.Proj.ProjLon * 1e7)),
			int32(math.Round(dstVE.Proj.ProjLon * 1e7)),
			int32(math.Round(dstVE.OrigLon * 1e7)),
		}
		eles, err := r.demSvc.ElevationBatch(latsE7, lonsE7)
		if err != nil {
			slog.Warn("dem.ElevationBatch failed for approach", "err", err)
		} else if len(eles) == 4 {
			srcClickEle = approachElevToPtrM(eles[0])
			srcProjEle = approachElevToPtrM(eles[1])
			dstProjEle = approachElevToPtrM(eles[2])
			dstClickEle = approachElevToPtrM(eles[3])
		}
	}

	var approachFromM, approachToM float64
	if includeFrom && needsApproach(srcVE, cfg) {
		approachFromM = geo.DistanceHaversine(
			srcVE.OrigLat, srcVE.OrigLon,
			srcVE.Proj.ProjLat, srcVE.Proj.ProjLon,
		)
		result.ApproachFrom, result.ApproachFromProfile = r.buildDenseApproach(
			srcVE.OrigLat, srcVE.OrigLon, srcClickEle,
			srcVE.Proj.ProjLat, srcVE.Proj.ProjLon, srcProjEle,
			approachFromM,
		)
	}
	if includeTo && needsApproach(dstVE, cfg) {
		approachToM = geo.DistanceHaversine(
			dstVE.Proj.ProjLat, dstVE.Proj.ProjLon,
			dstVE.OrigLat, dstVE.OrigLon,
		)
		result.ApproachTo, result.ApproachToProfile = r.buildDenseApproach(
			dstVE.Proj.ProjLat, dstVE.Proj.ProjLon, dstProjEle,
			dstVE.OrigLat, dstVE.OrigLon, dstClickEle,
			approachToM,
		)
	}

	// Extend result.ElevationProfile to be approach-inclusive:
	//   [ApproachFromProfile] + [existing network+VE-tail profile] + [ApproachToProfile]
	// This makes Profile[0].DistM==0 at click_src and
	// Profile[last].DistM≈result.DistanceM at click_dst.
	//
	// Only prepend/append when the corresponding approach was added (non-nil profile).
	// Uses Variant (b): Approach-Coord elevations are already set above; the
	// combined profile is purely for the JSON elevation_profile response.
	hasFromProfile := len(result.ApproachFromProfile) > 0
	hasToProfile := len(result.ApproachToProfile) > 0
	if hasFromProfile || hasToProfile {
		var netProfile []ElevationPoint
		if result.ElevationProfile != nil {
			netProfile = *result.ElevationProfile
		}
		if len(netProfile) == 0 {
			// The ways have no elevations. They still separate the approaches.
			netProfile = []ElevationPoint{{DistM: 0}, {DistM: result.DistanceM}}
		}
		combined := joinProfileParts(
			profilePart{result.ApproachFromProfile, approachFromM},
			profilePart{netProfile, netProfile[len(netProfile)-1].DistM},
			profilePart{result.ApproachToProfile, approachToM},
		)
		if len(combined) > 0 {
			result.ElevationProfile = &combined
		}
	}

	// Approach-inclusive total distance for the response. result.DistanceM stays
	// network-only — used by cost/stat consumers; do not mutate.
	//
	// Note: joinProfileParts removes the shared boundary point
	// between ApproachFrom and the network profile (and between the network
	// profile and ApproachTo). When approach_from_m is very small, this dedup
	// compresses the first few meters visually — the chart appears to "start"
	// slightly into the approach. This is by design: the junction point is
	// identical in both segments, so keeping it would produce a duplicate DistM
	// which fails the strict-monotonicity invariant. Cosmetic artefact only.
	if result.ElevationProfile != nil && len(*result.ElevationProfile) > 0 {
		result.TotalDistanceM = (*result.ElevationProfile)[len(*result.ElevationProfile)-1].DistM
	} else {
		// Fallback: no profile means we cannot compute the inclusive distance;
		// expose network-only distance to keep the field defined.
		result.TotalDistanceM = result.DistanceM
	}
}

// approachElevToPtrM converts a DEM elevation in decimeters to *float64 in meters.
// Returns nil for the NoData sentinel (dem.NoData = -32768), which signals missing DEM coverage.
func approachElevToPtrM(e int32) *float64 {
	if e == dem.NoData {
		return nil
	}
	v := float64(e) / 10.0
	return &v
}

// approachDerefOrZero dereferences a *float64 elevation, returning 0.0 when nil.
// Used to populate LatLonEle.Ele when EleValid tracks validity separately.
func approachDerefOrZero(p *float64) float64 {
	if p == nil {
		return 0
	}
	return *p
}

// segmentMaxCost computes the pass1 max cost for a segment.
func segmentMaxCost(state *SparseRouterState, from, to uint64, cfg *CostConfig) float32 {
	fromNS, ok1 := state.nodes[from]
	toNS, ok2 := state.nodes[to]
	if !ok1 || !ok2 {
		return 0
	}
	segCost := toNS.EffectiveCost - fromNS.EffectiveCost
	if segCost <= 0 {
		segCost = toNS.BestCost - fromNS.BestCost
	}
	// segCost <= 0 can occur on strongly descending segments where elevation
	// correction reduces EffectiveCost. In findRouteUnified, maxCost=0 means
	// "unlimited" — this is safe (no budget constraint for this segment).
	return segCost * cfg.Pass0Coefficient * cfg.Pass0Coefficient
}
