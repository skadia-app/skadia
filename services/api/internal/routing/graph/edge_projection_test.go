package graph

import (
	"math"
	"math/rand"
	"slices"
	"testing"
)

func makeEdgeProjectionTestGraph() *Graph {
	const trackTags1 uint64 = 15 // highway=track
	g := &Graph{
		NodeCount: 4, EdgeCount: 3,
		Offsets:         []uint32{0, 1, 2, 3, 3},
		Targets:         []uint32{1, 2, 3},
		EdgeDist:        []uint32{100_00, 100_00, 100_00}, // 100m in cm
		EdgeTags1:       []uint64{trackTags1, trackTags1, trackTags1},
		EdgeTags2:       []uint64{0, 0, 0},
		NodeLat:         []int32{470000000, 470100000, 470200000, 470300000},
		NodeLon:         []int32{80000000, 80100000, 80200000, 80300000},
		NodeEle:         []int32{5000, 5100, 5200, 5300},
		NodeTags:        []uint8{0, 0, 0, 0},
		EdgeGeomOff:     []uint32{0, 3, 3, 3, 3},
		EdgeGeomLat:     []int32{470000000, 470050000, 470100000},
		EdgeGeomLon:     []int32{80000000, 80050000, 80100000},
		EdgeElevOff:     []uint32{0, 0, 0, 0},
		EdgeElevProf:    []int32{},
		EdgeElevSegDist: []uint16{},
		IsBorder:        []bool{false, false, false, false},
	}
	g.Grid = BuildSpatialIndex(g, 0.01)
	return g
}

func TestFindNearestEdgeLocal_Basic(t *testing.T) {
	g := makeEdgeProjectionTestGraph()
	proj, ok := g.FindNearestEdgeLocal(47.005, 8.005, nil)
	if !ok {
		t.Fatal("expected to find an edge projection")
	}
	if proj.DistanceM > 100 {
		t.Errorf("projection distance too large: %.1f m", proj.DistanceM)
	}
	if proj.FractionAB < 0.3 || proj.FractionAB > 0.7 {
		t.Errorf("expected fraction near 0.5, got %.3f", proj.FractionAB)
	}
	if proj.EdgeIdx > g.EdgeCount {
		t.Errorf("edge index out of range: %d", proj.EdgeIdx)
	}
	if proj.NodeA >= g.NodeCount || proj.NodeB >= g.NodeCount {
		t.Errorf("node IDs out of range: A=%d, B=%d", proj.NodeA, proj.NodeB)
	}
}

func TestFindNearestEdgeLocal_Filter(t *testing.T) {
	g := makeEdgeProjectionTestGraph()
	blockAll := func(_, _ uint64) bool { return false }
	_, ok := g.FindNearestEdgeLocal(47.005, 8.005, blockAll)
	if ok {
		t.Error("expected no edge when filter blocks everything")
	}
}

func TestFindNearestEdgeLocal_AtNode(t *testing.T) {
	g := makeEdgeProjectionTestGraph()
	proj, ok := g.FindNearestEdgeLocal(47.0, 8.0, nil)
	if !ok {
		t.Fatal("expected to find an edge")
	}
	if proj.DistanceM > 10 {
		t.Errorf("expected very small distance at node, got %.1f m", proj.DistanceM)
	}
	if proj.FractionAB > 0.1 {
		t.Errorf("expected fraction near 0 at edge start, got %.3f", proj.FractionAB)
	}
}

func TestFindNearestEdgeLocal_ElevationInterpolation(t *testing.T) {
	g := makeEdgeProjectionTestGraph()
	proj, ok := g.FindNearestEdgeLocal(47.005, 8.005, nil)
	if !ok {
		t.Fatal("expected to find an edge")
	}
	if proj.ProjEleDm < 5020 || proj.ProjEleDm > 5080 {
		t.Errorf("expected interpolated elevation ~5050 dm, got %d", proj.ProjEleDm)
	}
}

// makeWays builds a graph from the lines of ways that lead in both directions.
// Lines that begin or end at the same point share a node.
func makeWays(lines ...[][2]float64) *Graph {
	const path, reverseBit uint64 = 16, 1 << 61
	g := &Graph{Offsets: []uint32{0}, EdgeGeomOff: []uint32{0}}
	nodes := map[[2]float64]uint32{}
	at := func(p [2]float64) uint32 {
		if _, ok := nodes[p]; !ok {
			nodes[p] = g.NodeCount
			g.NodeCount++
			g.NodeLat = append(g.NodeLat, int32(math.Round(p[0]*1e7)))
			g.NodeLon = append(g.NodeLon, int32(math.Round(p[1]*1e7)))
		}
		return nodes[p]
	}
	for _, line := range lines {
		at(line[0])
		at(line[len(line)-1])
	}
	g.NodeEle = make([]int32, g.NodeCount)
	for node := range g.NodeCount {
		add := func(line [][2]float64, tags1 uint64) {
			lengthM := 0.0
			for i, p := range line {
				if i > 0 {
					dLat, dLon := (p[0]-line[i-1][0])*111_195, (p[1]-line[i-1][1])*111_195*math.Cos(47*math.Pi/180)
					lengthM += math.Hypot(dLat, dLon)
				}
				g.EdgeGeomLat = append(g.EdgeGeomLat, int32(math.Round(p[0]*1e7)))
				g.EdgeGeomLon = append(g.EdgeGeomLon, int32(math.Round(p[1]*1e7)))
			}
			g.Targets = append(g.Targets, at(line[len(line)-1]))
			g.EdgeDist = append(g.EdgeDist, uint32(math.Round(lengthM*100)))
			g.EdgeTags1, g.EdgeTags2 = append(g.EdgeTags1, tags1), append(g.EdgeTags2, 0)
			g.EdgeGeomOff = append(g.EdgeGeomOff, uint32(len(g.EdgeGeomLat)))
		}
		for _, line := range lines {
			if at(line[0]) == node {
				add(line, path)
			}
			if at(line[len(line)-1]) == node {
				back := slices.Clone(line)
				slices.Reverse(back)
				add(back, path|reverseBit)
			}
		}
		g.Offsets = append(g.Offsets, uint32(len(g.Targets)))
	}
	g.EdgeCount = uint32(len(g.Targets))
	g.Grid = BuildSpatialIndex(g, 0.01)
	return g
}

func TestFindNearestEdgeLocal_PlaceOnAWayBesideAnother(t *testing.T) {
	// Two parallel ways about 8 m apart.
	g := makeWays([][2]float64{{47.0, 11.0}, {47.0, 11.002}}, [][2]float64{{47.00007, 11.0}, {47.00007, 11.002}})
	for _, lat := range []float64{47.0, 47.00007} {
		proj, ok := g.FindNearestEdgeLocal(lat, 11.001, nil)
		if !ok || proj.DistanceM > 0.1 {
			t.Errorf("place on the way at %.5f was moved by %.1f m to %.5f", lat, proj.DistanceM, proj.ProjLat)
		}
	}
}

func TestFindNearestEdgeLocal_OneDirectionForAWholeWay(t *testing.T) {
	// The way leads through several cells of the grid, so its ends are searched
	// in another order from place to place.
	g := makeWays([][2]float64{{47.03, 11.03}, {47.0, 11.0}})
	for i := range 20 {
		part := float64(i) / 19
		proj, ok := g.FindNearestEdgeLocal(47+0.03*part, 11+0.03*part, nil)
		if !ok || proj.NodeA != 0 {
			t.Fatalf("place %d is on the edge from node %d, want the one from node 0", i, proj.NodeA)
		}
	}

	onlyReverse := func(tags1, _ uint64) bool { return DecodeIsReverse(tags1) }
	if proj, ok := g.FindNearestEdgeLocal(47.01, 11.01, onlyReverse); !ok || proj.NodeA != 1 {
		t.Errorf("edge from node %d (found: %v), want the only one the filter accepts", proj.NodeA, ok)
	}
}

func TestFindNearestEdgeLocal_HalvesOfALoop(t *testing.T) {
	// Both halves join the same nodes and are equally long.
	start, turn := [2]float64{47.0, 11.0}, [2]float64{47.002, 11.0}
	g := makeWays([][2]float64{start, {47.001, 10.999}, turn}, [][2]float64{start, {47.001, 11.001}, turn})
	for _, lon := range []float64{10.9992, 10.9995, 11.0005, 11.0008} {
		lat := 47 + math.Abs(lon-11) // on the first part of a half
		proj, ok := g.FindNearestEdgeLocal(lat, lon, nil)
		if !ok || proj.DistanceM > 0.1 || math.Abs(proj.ProjLon-lon) > 1e-6 || DecodeIsReverse(proj.EdgeTags1) {
			t.Errorf("place at %.4f was moved by %.1f m to %.4f on the edge from node %d", lon, proj.DistanceM, proj.ProjLon, proj.NodeA)
		}
	}
}

func TestFindNearestEdgeLocal_MatchesAllWays(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	var lines [][][2]float64
	for range 300 {
		at, reach := [2]float64{47 + rng.Float64()*0.03, 11 + rng.Float64()*0.03}, math.Pow(10, -2-2*rng.Float64())
		line := [][2]float64{at}
		for range 1 + rng.Intn(4) {
			at = [2]float64{at[0] + (rng.Float64()-0.5)*reach/2, at[1] + (rng.Float64()-0.5)*reach/2}
			line = append(line, at)
		}
		lines = append(lines, line)
	}
	g := makeWays(lines...)
	for range 500 {
		lat, lon := 47+rng.Float64()*0.03, 11+rng.Float64()*0.03
		cosLat, wantM := math.Cos(lat*math.Pi/180), math.MaxFloat64
		for _, line := range lines {
			for i := 1; i < len(line); i++ {
				_, _, distM := ClosestPointOnSegment(lat, lon, line[i-1][0], line[i-1][1], line[i][0], line[i][1], cosLat)
				wantM = min(wantM, distM)
			}
		}
		if proj, ok := g.FindNearestEdgeLocal(lat, lon, nil); !ok || math.Abs(proj.DistanceM-wantM) > 0.05 {
			t.Fatalf("nearest way to %.6f,%.6f is %.2f m away, got %.2f m", lat, lon, wantM, proj.DistanceM)
		}
	}
}
