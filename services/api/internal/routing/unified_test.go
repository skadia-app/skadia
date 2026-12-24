package routing

import (
	"context"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/routing/graph"
)

// makePassableTestGraph returns a 3-node, 2-edge graph where edges have
// highway=track (value 15, bits 0-4 of Tags1) so they pass cost config checks.
func makePassableTestGraph() *graph.Graph {
	// Highway=track is enum value 15 (0x0F), stored in Tags1 bits 0-4.
	// This is passable for all foot/bike profiles (only hw <= 4 or hw == 0 is blocked).
	const trackTags1 uint64 = 15 // highway=track
	g := &graph.Graph{
		NodeCount: 3, EdgeCount: 2,
		Offsets:         []uint32{0, 1, 2, 2},
		Targets:         []uint32{1, 2},
		EdgeDist:        []uint32{10000, 20000}, // 100m, 200m
		EdgeTags1:       []uint64{trackTags1, trackTags1},
		EdgeTags2:       []uint64{0, 0},
		EdgeOSMIdx:      []uint32{0, 0},
		OSMIDPool:       []int64{1},
		NodeLat:         []int32{470500000, 470600000, 470700000},
		NodeLon:         []int32{80500000, 80600000, 80700000},
		NodeEle:         []int32{5000, 5100, 5200},
		NodeTags:        []uint8{0, 0, 0},
		EdgeGeomOff:     []uint32{0, 0, 0},
		EdgeGeomLat:     []int32{},
		EdgeGeomLon:     []int32{},
		EdgeElevOff:     []uint32{0, 0, 0},
		EdgeElevProf:    []int32{},
		EdgeElevSegDist: []uint16{},
		IsBorder:        []bool{false, false, false},
	}
	g.Grid = graph.BuildSpatialIndex(g, 0.01)
	return g
}

// makeChainGraph creates a graph with n nodes in a chain (0→1→2→...→n-1).
// Each edge is 100m (10000 cm), with 10m ascending elevation per node (~1m/node).
// highway=track (enum 15) ensures edges are passable for all profiles.
func makeChainGraph(n int) *graph.Graph {
	if n < 2 {
		panic("makeChainGraph: need at least 2 nodes")
	}
	edgeCount := uint32(n - 1)
	const trackTags1 uint64 = 15 // highway=track, bits 0-4

	offsets := make([]uint32, n+1)
	targets := make([]uint32, edgeCount)
	dist := make([]uint32, edgeCount)
	tags1 := make([]uint64, edgeCount)
	tags2 := make([]uint64, edgeCount)
	osmIdx := make([]uint32, edgeCount)
	// EdgeGeomOff and EdgeElevOff need EdgeCount+1 entries
	geomOff := make([]uint32, edgeCount+1)
	elevOff := make([]uint32, edgeCount+1)
	nodeLat := make([]int32, n)
	nodeLon := make([]int32, n)
	nodeEle := make([]int32, n)
	nodeTags := make([]uint8, n)
	isBorder := make([]bool, n)

	for i := range n {
		// Space nodes ~100m apart in latitude (~0.0009° per 100m)
		nodeLat[i] = int32(470000000 + i*9000)
		nodeLon[i] = int32(80000000)
		// 10m ascending per node (in decimeters: 100 dm per node)
		nodeEle[i] = int32(5000 + i*100)
	}

	// offsets[i] = start index of node i's edges in Targets.
	// Each node 0..n-2 has exactly one outgoing edge (edge i).
	// Node n-1 (last node) has no outgoing edges.
	// So offsets = [0, 1, 2, ..., n-1, n-1] (length n+1).
	for i := range n - 1 {
		offsets[i] = uint32(i)
		targets[i] = uint32(i + 1)
		dist[i] = 10000 // 100m in centimeters
		tags1[i] = trackTags1
		// geomOff and elevOff remain 0 (no intermediate geometry/elevation points)
	}
	// Last node (n-1) has no outgoing edges
	offsets[n-1] = edgeCount
	offsets[n] = edgeCount
	// geomOff[edgeCount] and elevOff[edgeCount] remain 0 — all ranges are empty

	g := &graph.Graph{
		NodeCount:       uint32(n),
		EdgeCount:       edgeCount,
		Offsets:         offsets,
		Targets:         targets,
		EdgeDist:        dist,
		EdgeTags1:       tags1,
		EdgeTags2:       tags2,
		EdgeOSMIdx:      osmIdx,
		OSMIDPool:       []int64{1},
		EdgeGeomOff:     geomOff,
		EdgeGeomLat:     []int32{},
		EdgeGeomLon:     []int32{},
		EdgeElevOff:     elevOff,
		EdgeElevProf:    []int32{},
		EdgeElevSegDist: []uint16{},
		NodeLat:         nodeLat,
		NodeLon:         nodeLon,
		NodeEle:         nodeEle,
		NodeTags:        nodeTags,
		IsBorder:        isBorder,
	}
	g.Grid = graph.BuildSpatialIndex(g, 0.01)
	return g
}

// TestFindRouteUnified_MultiEdgePath verifies that findRouteUnified correctly
// routes through a 5-node chain graph and that all intermediate nodes appear
// in the parent chain, and the distance is consistent with edge distances.
func TestFindRouteUnified_MultiEdgePath(t *testing.T) {
	g := makeChainGraph(5) // nodes 0–4, edges 0→1→2→3→4
	reader := &SingleGraphReader{G: g, TileID: 0}
	cfg := DefaultCostConfig()

	src := MakeGlobalNodeID(0, 0)
	dst := MakeGlobalNodeID(0, 4)

	// Pass0
	pass0, err := findRouteUnified(context.Background(), reader, nil, nil, src, dst, cfg, cfg.Pass0Coefficient, 0, nil, nil, nil)
	if err != nil {
		t.Fatalf("pass0 failed: %v", err)
	}
	if pass0.totalCost <= 0 {
		t.Errorf("pass0 totalCost should be > 0, got %f", pass0.totalCost)
	}

	trackIndex := buildTrackIndexUnified(pass0.state, dst, noParent)
	if trackIndex == nil {
		t.Fatal("trackIndex should not be nil")
	}

	// Pass1
	pass1, err := findRouteUnified(context.Background(), reader, nil, nil, src, dst, cfg, 0, pass0.totalCost*cfg.Pass0Coefficient*cfg.Pass0Coefficient, trackIndex, nil, nil)
	if err != nil {
		t.Fatalf("pass1 failed: %v", err)
	}

	// Verify all intermediate nodes are in the parent chain
	// Walk chain from dst back to src: should pass through nodes 3, 2, 1 → 0
	visited := make(map[uint64]bool)
	cur := dst
	for cur != src {
		visited[cur] = true
		ns, ok := pass1.state.nodes[cur]
		if !ok {
			t.Fatalf("node %d missing from state during chain walk", cur)
		}
		cur = ns.Parent
	}
	visited[src] = true

	// All 5 nodes must be visited
	for localID := range uint32(5) {
		gid := MakeGlobalNodeID(0, localID)
		if !visited[gid] {
			t.Errorf("node %d not in parent chain", localID)
		}
	}

	// Retrack and check distance: 4 edges × 100m = 400m (haversine may differ slightly)
	result := retrackUnified(reader, pass1.state, pass1.bestDstNode, nil, nil, cfg)
	if result == nil {
		t.Fatal("retrack returned nil")
	}
	if len(result.Coordinates) < 5 {
		t.Errorf("expected >= 5 coordinates (one per node), got %d", len(result.Coordinates))
	}
	// Distance should be roughly 400m (4 × 100m); allow ±20% for projection differences
	const expectedDistM = 400.0
	if result.DistanceM < expectedDistM*0.8 || result.DistanceM > expectedDistM*1.2 {
		t.Errorf("expected distance ~400m, got %.1fm", result.DistanceM)
	}
}

// TestFindRouteUnified_NoRoute verifies that routing between two disconnected nodes
// returns an error containing "no route found".
func TestFindRouteUnified_NoRoute(t *testing.T) {
	// Build a graph with 2 isolated nodes and no edges.
	// Node 0 and node 1 are disconnected: neither has outgoing edges.
	g := &graph.Graph{
		NodeCount: 2, EdgeCount: 0,
		Offsets:         []uint32{0, 0, 0}, // both nodes have 0 edges
		Targets:         []uint32{},
		EdgeDist:        []uint32{},
		EdgeTags1:       []uint64{},
		EdgeTags2:       []uint64{},
		EdgeOSMIdx:      []uint32{},
		OSMIDPool:       []int64{},
		NodeLat:         []int32{470000000, 470900000},
		NodeLon:         []int32{80000000, 80000000},
		NodeEle:         []int32{5000, 5000},
		NodeTags:        []uint8{0, 0},
		EdgeGeomOff:     []uint32{0}, // EdgeCount+1 = 0+1 = 1 entry
		EdgeGeomLat:     []int32{},
		EdgeGeomLon:     []int32{},
		EdgeElevOff:     []uint32{0},
		EdgeElevProf:    []int32{},
		EdgeElevSegDist: []uint16{},
		IsBorder:        []bool{false, false},
	}
	g.Grid = graph.BuildSpatialIndex(g, 0.01)
	reader := &SingleGraphReader{G: g, TileID: 0}

	src := MakeGlobalNodeID(0, 0)
	dst := MakeGlobalNodeID(0, 1)
	cfg := DefaultCostConfig()

	_, err := findRouteUnified(context.Background(), reader, nil, nil, src, dst, cfg, cfg.Pass0Coefficient, 0, nil, nil, nil)
	if err == nil {
		t.Fatal("expected error for disconnected nodes, got nil")
	}
	if !strings.Contains(err.Error(), "no route found") {
		t.Errorf("expected error containing 'no route found', got: %v", err)
	}
}

// TestRetrackUnified_CoordinateCount verifies that retrack over a 3-edge chain
// produces exactly 4 coordinates (one per node) when edges have no intermediate
// geometry points.
func TestRetrackUnified_CoordinateCount(t *testing.T) {
	g := makeChainGraph(4) // 4 nodes, 3 edges: 0→1→2→3
	reader := &SingleGraphReader{G: g, TileID: 0}
	cfg := DefaultCostConfig()

	src := MakeGlobalNodeID(0, 0)
	dst := MakeGlobalNodeID(0, 3)

	pass0, err := findRouteUnified(context.Background(), reader, nil, nil, src, dst, cfg, cfg.Pass0Coefficient, 0, nil, nil, nil)
	if err != nil {
		t.Fatalf("pass0 failed: %v", err)
	}
	trackIndex := buildTrackIndexUnified(pass0.state, dst, noParent)

	pass1, err := findRouteUnified(context.Background(), reader, nil, nil, src, dst, cfg, 0, pass0.totalCost*cfg.Pass0Coefficient*cfg.Pass0Coefficient, trackIndex, nil, nil)
	if err != nil {
		t.Fatalf("pass1 failed: %v", err)
	}

	result := retrackUnified(reader, pass1.state, pass1.bestDstNode, nil, nil, cfg)
	if result == nil {
		t.Fatal("retrack returned nil")
	}

	// 4 nodes → exactly 4 coordinates (no intermediate geometry in makeChainGraph)
	// EdgeGeometry returns nil when ≤2 geom points, so no DP intermediates are added.
	wantCoords := 4
	if len(result.Coordinates) != wantCoords {
		t.Errorf("expected exactly %d coordinates (4 nodes, no intermediate geom points), got %d",
			wantCoords, len(result.Coordinates))
	}

	// No duplicate consecutive coordinates (lat/lon equality)
	for i := 1; i < len(result.Coordinates); i++ {
		prev, cur := result.Coordinates[i-1], result.Coordinates[i]
		if prev.Lat == cur.Lat && prev.Lon == cur.Lon {
			t.Errorf("duplicate coordinate at index %d and %d: {%.7f, %.7f}", i-1, i, cur.Lat, cur.Lon)
		}
	}
}

// TestRetrackUnified_AscentDescent verifies that a route with strictly ascending
// elevation produces AscentM > 0 and DescentM == 0.
// makeChainGraph creates ascending nodes (+10m per node), but elevation is encoded
// in NodeEle (used for DeltaEle). Full elevation profile is empty (EdgeElevProf=[]),
// so ascent/descent comes from the per-edge NodeEle delta via EdgeElevProfile fallback.
// We use a custom graph with explicit elevation profiles to guarantee ascent tracking.
func TestRetrackUnified_AscentDescent(t *testing.T) {
	// Build a 3-node ascending graph with explicit elevation profile per edge.
	// Node 0: 500m, Node 1: 510m, Node 2: 520m (ascending).
	// EdgeElevProf: two points per edge (start-node elevation, end-node elevation).
	// EdgeElevSegDist: one distance per segment (N-1 = 1 per 2-point edge).
	const trackTags1 uint64 = 15
	g := &graph.Graph{
		NodeCount: 3, EdgeCount: 2,
		Offsets:    []uint32{0, 1, 2, 2},
		Targets:    []uint32{1, 2},
		EdgeDist:   []uint32{10000, 10000}, // 100m each
		EdgeTags1:  []uint64{trackTags1, trackTags1},
		EdgeTags2:  []uint64{0, 0},
		EdgeOSMIdx: []uint32{0, 0},
		OSMIDPool:  []int64{1},
		NodeLat:    []int32{470000000, 470900000, 471800000},
		NodeLon:    []int32{80000000, 80000000, 80000000},
		// Elevation in decimeters: 5000dm=500m, 5100dm=510m, 5200dm=520m
		NodeEle:  []int32{5000, 5100, 5200},
		NodeTags: []uint8{0, 0, 0},
		// No intermediate geometry points (≤2 geom points → EdgeGeometry returns nil)
		EdgeGeomOff: []uint32{0, 0, 0},
		EdgeGeomLat: []int32{},
		EdgeGeomLon: []int32{},
		// Full elevation profiles: 2 points per edge, offset 0→2→4
		// Edge 0: [5000, 5100] dm; Edge 1: [5100, 5200] dm
		EdgeElevOff:  []uint32{0, 2, 4},
		EdgeElevProf: []int32{5000, 5100, 5100, 5200},
		// Segment distances (N-1 per edge = 1 per edge): 10000cm each
		// C05: ElevSegDist offset = elevStart - edgeIdx
		// Edge 0: elevStart=0, edgeIdx=0 → segDistStart=0, 1 entry
		// Edge 1: elevStart=2, edgeIdx=1 → segDistStart=1, 1 entry
		// Total: 2 entries
		EdgeElevSegDist: []uint16{10000, 10000},
		IsBorder:        []bool{false, false, false},
	}
	g.Grid = graph.BuildSpatialIndex(g, 0.01)
	reader := &SingleGraphReader{G: g, TileID: 0}
	cfg := DefaultCostConfig()

	src := MakeGlobalNodeID(0, 0)
	dst := MakeGlobalNodeID(0, 2)

	pass0, err := findRouteUnified(context.Background(), reader, nil, nil, src, dst, cfg, cfg.Pass0Coefficient, 0, nil, nil, nil)
	if err != nil {
		t.Fatalf("pass0 failed: %v", err)
	}
	trackIndex := buildTrackIndexUnified(pass0.state, dst, noParent)

	pass1, err := findRouteUnified(context.Background(), reader, nil, nil, src, dst, cfg, 0, pass0.totalCost*cfg.Pass0Coefficient*cfg.Pass0Coefficient, trackIndex, nil, nil)
	if err != nil {
		t.Fatalf("pass1 failed: %v", err)
	}

	result := retrackUnified(reader, pass1.state, pass1.bestDstNode, nil, nil, cfg)
	if result == nil {
		t.Fatal("retrack returned nil")
	}

	// Strictly ascending profile: AscentM > 0, DescentM == 0
	if result.AscentM <= 0 {
		t.Errorf("expected AscentM > 0 for ascending route, got %.2f", result.AscentM)
	}
	if result.DescentM != 0 {
		t.Errorf("expected DescentM == 0 for pure ascending route, got %.2f", result.DescentM)
	}
}

// TestBuildTrackIndex_RemainingCosts verifies the invariants of buildTrackIndexUnified:
// - trackIndex[src] == totalCost (maximum remaining cost at start)
// - trackIndex[dst] == 0        (no remaining cost at destination)
func TestBuildTrackIndex_RemainingCosts(t *testing.T) {
	g := makeChainGraph(4) // 4 nodes, 3 edges: 0→1→2→3
	reader := &SingleGraphReader{G: g, TileID: 0}
	cfg := DefaultCostConfig()

	src := MakeGlobalNodeID(0, 0)
	dst := MakeGlobalNodeID(0, 3)

	pass0, err := findRouteUnified(context.Background(), reader, nil, nil, src, dst, cfg, cfg.Pass0Coefficient, 0, nil, nil, nil)
	if err != nil {
		t.Fatalf("pass0 failed: %v", err)
	}

	trackIndex := buildTrackIndexUnified(pass0.state, dst, noParent)
	if trackIndex == nil {
		t.Fatal("trackIndex must not be nil")
	}

	// trackIndex[src] should equal totalCost (remaining = totalCost - 0 = totalCost)
	srcRemaining, ok := trackIndex[src]
	if !ok {
		t.Fatal("src not in trackIndex")
	}
	if srcRemaining != pass0.totalCost {
		t.Errorf("trackIndex[src]: expected %.6f (totalCost), got %.6f", pass0.totalCost, srcRemaining)
	}

	// trackIndex[dst] should equal 0 (remaining = totalCost - totalCost = 0)
	dstRemaining, ok := trackIndex[dst]
	if !ok {
		t.Fatal("dst not in trackIndex")
	}
	if dstRemaining != 0 {
		t.Errorf("trackIndex[dst]: expected 0, got %.6f", dstRemaining)
	}

	// All intermediate nodes should have remaining costs between 0 and totalCost
	for nodeID, remaining := range trackIndex {
		if remaining < 0 {
			t.Errorf("node %d has negative remaining cost: %.6f", nodeID, remaining)
		}
		if remaining > pass0.totalCost+0.001 {
			t.Errorf("node %d has remaining cost %.6f > totalCost %.6f", nodeID, remaining, pass0.totalCost)
		}
	}
}

func TestExpandedFlag_PreventsCycle(t *testing.T) {
	g := makeChainGraph(10)
	reader := &SingleGraphReader{G: g, TileID: 0}

	cfg, _ := BuildCostConfig(ProfileConfig{Profile: "gravel"})

	res, err := findRouteUnified(context.Background(), reader,
		nil, nil, MakeGlobalNodeID(0, 0), MakeGlobalNodeID(0, 9),
		cfg, 0, 0, nil, nil, nil)
	if err != nil {
		t.Fatalf("findRouteUnified failed: %v", err)
	}

	for nodeID, ns := range res.state.nodes {
		if !ns.Expanded {
			t.Errorf("node %d not marked as Expanded", nodeID)
		}
	}

	result := retrackUnified(reader, res.state,
		res.bestDstNode, nil, nil, cfg)
	if result == nil {
		t.Fatal("retrackUnified returned nil — broken parent chain")
	}
	if result.DistanceM < 800 || result.DistanceM > 1000 {
		t.Errorf("unexpected distance: %.0f m (want ~900m for 9 edges × 100m)", result.DistanceM)
	}
}

func TestFindRouteUnified_BasicRoute(t *testing.T) {
	g := makePassableTestGraph() // 3 nodes, 2 edges, highway=track
	reader := &SingleGraphReader{G: g, TileID: 0}

	src := MakeGlobalNodeID(0, 0)
	dst := MakeGlobalNodeID(0, 1) // node 1 (target of edge 0)

	cfg := DefaultCostConfig()

	// Pass0
	pass0, err := findRouteUnified(context.Background(), reader, nil, nil, src, dst, cfg, cfg.Pass0Coefficient, 0, nil, nil, nil)
	if err != nil {
		t.Fatalf("pass0 failed: %v", err)
	}
	if pass0.totalCost <= 0 {
		t.Error("pass0 cost should be > 0")
	}

	trackIndex := buildTrackIndexUnified(pass0.state, dst, noParent)
	if trackIndex == nil {
		t.Fatal("trackIndex should not be nil")
	}

	// Pass1
	pass1, err := findRouteUnified(context.Background(), reader, nil, nil, src, dst, cfg, 0, pass0.totalCost*cfg.Pass0Coefficient*cfg.Pass0Coefficient, trackIndex, nil, nil)
	if err != nil {
		t.Fatalf("pass1 failed: %v", err)
	}

	// Retrack
	result := retrackUnified(reader, pass1.state, pass1.bestDstNode, nil, nil, cfg)
	if result == nil {
		t.Fatal("retrack returned nil")
	}
	if len(result.Coordinates) < 2 {
		t.Errorf("expected >= 2 coordinates, got %d", len(result.Coordinates))
	}
	if result.DistanceM <= 0 {
		t.Error("distance should be > 0")
	}
}

// tvBits encodes a trail_visibility value (0-7) into Tags2 bits 36-38.
func tvBits(v uint8) uint64 { return uint64(v&0x7) << 36 }

func TestBuildSegmentsUnified_Tags2OutdoorSplit(t *testing.T) {
	segs := buildSegmentsUnified(2,
		[]int{0, 2}, []uint64{16, 16}, []uint64{tvBits(2), tvBits(5)}, nil, nil, 4)
	if len(segs) != 2 {
		t.Errorf("expected 2 segments on tv-split; got %d", len(segs))
	}
}

func TestBuildSegmentsUnified_Tags2NonOutdoorNoSplit(t *testing.T) {
	// forest_pct (bits 0-6) is outside outdoorTags2Mask (bits 30-38).
	segs := buildSegmentsUnified(2,
		[]int{0, 2}, []uint64{16, 16}, []uint64{uint64(50), uint64(70)}, nil, nil, 4)
	if len(segs) != 1 {
		t.Errorf("expected 1 segment on non-outdoor diff; got %d", len(segs))
	}
}

// makeElevGraph creates a 3-node, 2-edge chain graph with explicit elevation profiles.
// elevPoints[i] = decimeter elevation values for edge i.
// segDistsCm[i] = N-1 segment distances in cm for edge i (len = len(elevPoints[i])-1).
// edgeDistCm[i] = total edge distance in cm.
// highway=track (enum 15) so all edges are passable.
func makeElevGraph(elevPoints [][]int32, segDistsCm [][]uint16, edgeDistCm []uint32) *graph.Graph {
	nNodes := len(elevPoints) + 1
	nEdges := uint32(len(elevPoints))
	const trackTags1 uint64 = 15

	offsets := make([]uint32, nNodes+1)
	targets := make([]uint32, nEdges)
	dist := make([]uint32, nEdges)
	tags1 := make([]uint64, nEdges)
	tags2 := make([]uint64, nEdges)
	osmIdx := make([]uint32, nEdges)

	for i := range int(nEdges) {
		offsets[i] = uint32(i)
		targets[i] = uint32(i + 1)
		dist[i] = edgeDistCm[i]
		tags1[i] = trackTags1
	}
	offsets[nEdges] = nEdges
	offsets[nEdges+1] = nEdges // last node has no outgoing edges

	nodeLat := make([]int32, nNodes)
	nodeLon := make([]int32, nNodes)
	nodeEle := make([]int32, nNodes)
	nodeTags := make([]uint8, nNodes)
	isBorder := make([]bool, nNodes)

	for i := range nNodes {
		nodeLat[i] = int32(470000000 + i*9000)
		nodeLon[i] = int32(80000000)
		if len(elevPoints[0]) > 0 {
			nodeEle[i] = elevPoints[0][0]
		}
	}

	// Build flat elevation profile arrays with ElevOff (N+1 entries for N edges).
	geomOff := make([]uint32, nEdges+1)
	elevOff := make([]uint32, nEdges+1)
	var elevProf []int32
	var elevSegDist []uint16

	// C05: elevOff[i] = start of edge i's profile in elevProf[]
	// segDistStart = elevOff[i] - i (junction-dedup offset pattern)
	// The reader computes segDistStart = elevOff[i] - i to index into EdgeElevSegDist.
	// We need elevOff[0]=0, elevOff[1]=len(elevPoints[0]), etc.
	for i, pts := range elevPoints {
		elevOff[i] = uint32(len(elevProf))
		elevProf = append(elevProf, pts...)
		if len(pts) > 1 {
			elevSegDist = append(elevSegDist, segDistsCm[i]...)
		}
	}
	elevOff[nEdges] = uint32(len(elevProf))

	g := &graph.Graph{
		NodeCount:       uint32(nNodes),
		EdgeCount:       nEdges,
		Offsets:         offsets,
		Targets:         targets,
		EdgeDist:        dist,
		EdgeTags1:       tags1,
		EdgeTags2:       tags2,
		EdgeOSMIdx:      osmIdx,
		OSMIDPool:       []int64{1},
		EdgeGeomOff:     geomOff,
		EdgeGeomLat:     []int32{},
		EdgeGeomLon:     []int32{},
		EdgeElevOff:     elevOff,
		EdgeElevProf:    elevProf,
		EdgeElevSegDist: elevSegDist,
		NodeLat:         nodeLat,
		NodeLon:         nodeLon,
		NodeEle:         nodeEle,
		NodeTags:        nodeTags,
		IsBorder:        isBorder,
	}
	g.Grid = graph.BuildSpatialIndex(g, 0.01)
	return g
}

// retrackViaFullRoute is a test helper that runs pass0+pass1+retrack on the
// given graph from node 0 to the last node. Returns the RouteResult.
func retrackViaFullRoute(t *testing.T, g *graph.Graph) *RouteResult {
	t.Helper()
	reader := &SingleGraphReader{G: g, TileID: 0}
	cfg := DefaultCostConfig()
	src := MakeGlobalNodeID(0, 0)
	dst := MakeGlobalNodeID(0, g.NodeCount-1)

	pass0, err := findRouteUnified(context.Background(), reader, nil, nil, src, dst, cfg, cfg.Pass0Coefficient, 0, nil, nil, nil)
	if err != nil {
		t.Fatalf("pass0 failed: %v", err)
	}
	trackIndex := buildTrackIndexUnified(pass0.state, dst, noParent)

	pass1, err := findRouteUnified(context.Background(), reader, nil, nil, src, dst, cfg, 0, pass0.totalCost*cfg.Pass0Coefficient*cfg.Pass0Coefficient, trackIndex, nil, nil)
	if err != nil {
		t.Fatalf("pass1 failed: %v", err)
	}

	result := retrackUnified(reader, pass1.state, pass1.bestDstNode, nil, nil, cfg)
	if result == nil {
		t.Fatal("retrackUnified returned nil")
	}
	return result
}

// TestRetrackUnified_NoSpike_NonMonotonicEdge verifies that after T1.3 the
// ElevationProfile contains RAW non-monotone values (not the flat carriedEle).
// Edge: elevs = [5930, 7000, 9000, 15000, 18000, 17500, 17000, 18910] dm.
// Before T1.3: coord intermediates all had carriedEle=5930 (flat spike artefact).
// After T1.3: ElevationProfile[3].EleM ~= 1500.0 (raw profile value emitted).
func TestRetrackUnified_NoSpike_NonMonotonicEdge(t *testing.T) {
	elevs := []int32{5930, 7000, 9000, 15000, 18000, 17500, 17000, 18910}
	// 7 segment distances, each 1000cm = 10m
	segDists := []uint16{1000, 1000, 1000, 1000, 1000, 1000, 1000}
	edgeDist := uint32(7000) // 70m total

	g := makeElevGraph(
		[][]int32{elevs},
		[][]uint16{segDists},
		[]uint32{edgeDist},
	)
	result := retrackViaFullRoute(t, g)

	if result.ElevationProfile == nil {
		t.Fatal("expected non-nil ElevationProfile after T1.3")
	}
	prof := *result.ElevationProfile
	if len(prof) != len(elevs) {
		t.Fatalf("expected %d profile points, got %d", len(elevs), len(prof))
	}
	// Point 3 (index 3): should be 1500.0m, not 593.0m (the carriedEle).
	const wantEle3 = 1500.0
	if prof[3].EleM == nil || *prof[3].EleM != wantEle3 {
		var got float64
		if prof[3].EleM != nil {
			got = *prof[3].EleM
		}
		t.Errorf("profile[3].EleM: want %.1f (raw), got %.1f (carriedEle spike?)", wantEle3, got)
	}
	// Profile should NOT be flat (all equal to elevs[0]).
	allFlat := true
	for _, p := range prof {
		if p.EleM == nil || *p.EleM != float64(elevs[0])/10.0 {
			allFlat = false
			break
		}
	}
	if allFlat {
		t.Error("profile is entirely flat — carriedEle spike regression detected")
	}
}

// TestRetrackUnified_SegmentDistanceAxis_MatchesProfile asserts that for a
// 2-edge route the segment FromDistM/ToDistM lie on the profile distance axis
// (i.e. profile[0].DistM <= seg.FromDistM <= profile[last].DistM).
func TestRetrackUnified_SegmentDistanceAxis_MatchesProfile(t *testing.T) {
	// 2-edge route: edge0=50m, edge1=80m
	g := makeElevGraph(
		[][]int32{{5000, 5100}, {5100, 5200}},
		[][]uint16{{5000}, {8000}},
		[]uint32{5000, 8000},
	)
	result := retrackViaFullRoute(t, g)

	if result.ElevationProfile == nil {
		t.Fatal("expected non-nil ElevationProfile")
	}
	prof := *result.ElevationProfile
	if len(prof) == 0 {
		t.Fatal("empty profile")
	}
	profileEnd := prof[len(prof)-1].DistM

	for _, seg := range result.Segments {
		if seg.FromDistM < 0 || seg.FromDistM > profileEnd+0.01 {
			t.Errorf("seg.FromDistM=%.2f out of profile range [0, %.2f]", seg.FromDistM, profileEnd)
		}
		if seg.ToDistM < seg.FromDistM || seg.ToDistM > profileEnd+0.01 {
			t.Errorf("seg.ToDistM=%.2f invalid (from=%.2f, profileEnd=%.2f)", seg.ToDistM, seg.FromDistM, profileEnd)
		}
	}
}

// TestRetrackUnified_SegmentOnlyDegenerateEdges_ZeroWidthOnDistAxis tests a route
// where all edges have no DEM data (len(elevs)==0). ElevationProfile must be nil
// (degenerate-only guard), and segments should still be produced.
func TestRetrackUnified_SegmentOnlyDegenerateEdges_ZeroWidthOnDistAxis(t *testing.T) {
	// makeChainGraph uses no elevation profiles (EdgeElevProf=[])
	g := makeChainGraph(3) // 2 edges, no DEM
	result := retrackViaFullRoute(t, g)

	// No DEM → profile is nil (degenerate-only guard, Spec §6.5)
	if result.ElevationProfile != nil {
		t.Errorf("expected nil ElevationProfile for DEM-less route, got non-nil (len=%d)", len(*result.ElevationProfile))
	}
	// Segments should still exist (coord-based grouping is DEM-independent)
	if len(result.Segments) == 0 {
		t.Error("expected non-empty segments even for DEM-less route")
	}
}

// TestRetrackUnified_CoordsConsistentWithProfile verifies that after applyProfileToCoords
// the first and last coordinate elevation matches the profile endpoints.
// Uses a simple 2-point edge: elevs=[1000dm, 2000dm] = [100m, 200m].
func TestRetrackUnified_CoordsConsistentWithProfile(t *testing.T) {
	g := makeElevGraph(
		[][]int32{{1000, 2000}},
		[][]uint16{{10000}}, // 100m segment distance
		[]uint32{10000},
	)
	result := retrackViaFullRoute(t, g)

	if result.ElevationProfile == nil {
		t.Fatal("expected non-nil ElevationProfile")
	}
	prof := *result.ElevationProfile
	if len(prof) < 2 {
		t.Fatalf("expected >= 2 profile points, got %d", len(prof))
	}
	if len(result.Coordinates) < 2 {
		t.Fatalf("expected >= 2 coords, got %d", len(result.Coordinates))
	}

	// First coord Ele == profile[0].EleM (both at dist=0)
	if prof[0].EleM == nil {
		t.Fatal("prof[0].EleM is nil")
	}
	wantFirst := *prof[0].EleM
	gotFirst := result.Coordinates[0].Ele
	if gotFirst != wantFirst {
		t.Errorf("coords[0].Ele=%.2f, want %.2f (profile[0].EleM)", gotFirst, wantFirst)
	}

	// Last coord Ele == profile[last].EleM (clamp-end of applyProfileToCoords)
	lastProf := prof[len(prof)-1]
	if lastProf.EleM == nil {
		t.Fatal("prof[last].EleM is nil")
	}
	wantLast := *lastProf.EleM
	gotLast := result.Coordinates[len(result.Coordinates)-1].Ele
	if gotLast != wantLast {
		t.Errorf("coords[last].Ele=%.2f, want %.2f (profile[last].EleM)", gotLast, wantLast)
	}
}

// TestRetrackUnified_NilProfileLeavesCoordsUntouched verifies that when the
// ElevationProfile is nil (all-DEM-less route), applyProfileToCoords is NOT called
// and coord elevations retain their construction-time values.
func TestRetrackUnified_NilProfileLeavesCoordsUntouched(t *testing.T) {
	// makeChainGraph: NodeEle[0]=5000dm=500m, NodeEle[n]=5000+n*100dm
	g := makeChainGraph(3) // nodes 0,1,2 — NodeEle[0]=5000, [1]=5100, [2]=5200
	result := retrackViaFullRoute(t, g)

	if result.ElevationProfile != nil {
		t.Skip("graph has DEM data — test only applies to DEM-less routes")
	}
	// Coords should not be all-zero (they retain node elevation from construction)
	allZero := true
	for _, c := range result.Coordinates {
		if c.Ele != 0 {
			allZero = false
			break
		}
	}
	if allZero {
		t.Error("all coords have Ele=0 — applyProfileToCoords may have been incorrectly called with an empty profile")
	}
}

// TestBuildSegmentsUnified_DistanceAnchors verifies that edgeStartDistM/edgeEndDistM
// correctly populate FromDistM/ToDistM for single-group and split segments.
func TestBuildSegmentsUnified_DistanceAnchors(t *testing.T) {
	// 3 edges, all same Tags1 → 1 segment covering all 3 edges.
	// edgeStartDistM=[0, 50, 90], edgeEndDistM=[50, 90, 130]
	segs := buildSegmentsUnified(3,
		[]int{0, 2, 4},
		[]uint64{16, 16, 16},
		[]uint64{0, 0, 0},
		[]float64{0, 50, 90},
		[]float64{50, 90, 130},
		6,
	)
	if len(segs) != 1 {
		t.Fatalf("expected 1 segment (same tags), got %d", len(segs))
	}
	if segs[0].FromDistM != 0 {
		t.Errorf("FromDistM: want 0, got %.2f", segs[0].FromDistM)
	}
	if segs[0].ToDistM != 130 {
		t.Errorf("ToDistM: want 130, got %.2f", segs[0].ToDistM)
	}

	// 2 edges with different Tags1 → 2 segments.
	// edgeStartDistM=[0, 50], edgeEndDistM=[50, 90]
	segs2 := buildSegmentsUnified(2,
		[]int{0, 3},
		[]uint64{16, 17}, // different Tags1 → split
		[]uint64{0, 0},
		[]float64{0, 50},
		[]float64{50, 90},
		5,
	)
	if len(segs2) != 2 {
		t.Fatalf("expected 2 segments (diff Tags1), got %d", len(segs2))
	}
	if segs2[0].FromDistM != 0 || segs2[0].ToDistM != 50 {
		t.Errorf("seg[0] dist: want [0, 50], got [%.2f, %.2f]", segs2[0].FromDistM, segs2[0].ToDistM)
	}
	if segs2[1].FromDistM != 50 || segs2[1].ToDistM != 90 {
		t.Errorf("seg[1] dist: want [50, 90], got [%.2f, %.2f]", segs2[1].FromDistM, segs2[1].ToDistM)
	}
}

// TestApplyProfileToCoords_VESliceSkip verifies that applyProfileToCoords,
// when called with a sub-slice that excludes the VE prepend/append coords,
// leaves those VE coords untouched (Critic finding #5 fix, Spec §5.5).
//
// Layout:  coords = [srcVE0, srcVE1, net0, net1, net2, dstVE0]
// Profile covers the network slice (net0..net2), distM starting at 0.
// Pre-fix: applyProfileToCoords over all 6 coords would clamp:
//   - srcVE0, srcVE1 → profile[0].EleM  (distAccum < profile[0].DistM = 0)
//   - dstVE0        → profile[last].EleM (distAccum > profile[last].DistM)
//
// Post-fix (this test): only coords[srcVeLen:networkEnd] is passed → VE coords
// retain their extractPartialEdgeGeometry-interpolated elevations.
func TestApplyProfileToCoords_VESliceSkip(t *testing.T) {
	// Profile: 3 points at 0m, 50m, 100m with distinct elevations.
	// This simulates a 2-edge network covering 100m total.
	profile := []ElevationPoint{
		{DistM: 0, EleM: new(200.0)},
		{DistM: 50, EleM: new(250.0)},
		{DistM: 100, EleM: new(300.0)},
	}

	// Distinct sentinel elevations for VE coords so clamping would be visible.
	const srcVe0Ele = 111.1
	const srcVe1Ele = 122.2
	const dstVe0Ele = 333.3

	// coords[0..1] = srcVE prepend (2 coords), coords[2..4] = network, coords[5] = dstVE append.
	// Network coords are placed at lat=47.0°, spaced so ~50m apart (≈0.00045° latitude each).
	coords := []LatLonEle{
		{Lat: 46.999, Lon: 8.0, Ele: srcVe0Ele},  // srcVE[0] — sentinel
		{Lat: 46.9995, Lon: 8.0, Ele: srcVe1Ele}, // srcVE[1] — sentinel
		{Lat: 47.0000, Lon: 8.0, Ele: 0},         // net[0] — will get profile[0].EleM
		{Lat: 47.0005, Lon: 8.0, Ele: 0},         // net[1] — will get ~profile[1].EleM
		{Lat: 47.0009, Lon: 8.0, Ele: 0},         // net[2] — will get ~profile[2].EleM (clamp-end)
		{Lat: 47.0013, Lon: 8.0, Ele: dstVe0Ele}, // dstVE[0] — sentinel
	}

	srcVeLen := 2
	dstVeLen := 1
	networkEnd := len(coords) - dstVeLen

	// Apply profile only to the network sub-slice (the post-fix behavior).
	applyProfileToCoords(coords[srcVeLen:networkEnd], profile)

	// VE coords must be untouched.
	if coords[0].Ele != srcVe0Ele {
		t.Errorf("srcVE[0].Ele clobbered: want %.1f, got %.4f (was clamped to profile[0].EleM=%.1f?)",
			srcVe0Ele, coords[0].Ele, *profile[0].EleM)
	}
	if coords[1].Ele != srcVe1Ele {
		t.Errorf("srcVE[1].Ele clobbered: want %.1f, got %.4f (was clamped to profile[0].EleM=%.1f?)",
			srcVe1Ele, coords[1].Ele, *profile[0].EleM)
	}
	if coords[5].Ele != dstVe0Ele {
		t.Errorf("dstVE[0].Ele clobbered: want %.1f, got %.4f (was clamped to profile[last].EleM=%.1f?)",
			dstVe0Ele, coords[5].Ele, *profile[len(profile)-1].EleM)
	}

	// Network coords[2] must be profile[0].EleM (distAccum=0 at first network coord).
	if coords[2].Ele != *profile[0].EleM {
		t.Errorf("net[0].Ele: want %.1f (profile[0].EleM), got %.4f", *profile[0].EleM, coords[2].Ele)
	}

	// Network coords[4] (last) must be ≥ profile[1].EleM (ascending profile, clamp-end).
	// It should be approximately profile[2].EleM since it's ~100m into the network.
	if coords[4].Ele < *profile[1].EleM {
		t.Errorf("net[2].Ele: want >= %.1f (profile[1].EleM=250m mark), got %.4f", *profile[1].EleM, coords[4].Ele)
	}
}
