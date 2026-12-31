package routing

import (
	"context"
	"math"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/paulmach/orb"
	"github.com/paulmach/orb/planar"
)

// makeReachableTestGraph creates a 4-node chain graph for reachable tests.
// Uses makeTestGraph from router_test.go (same package).
func makeReachableTestGraph(t *testing.T) GraphReader {
	t.Helper()
	nodes := [][3]float64{
		{47.05, 8.05, 500},   // node 0
		{47.051, 8.051, 510}, // node 1
		{47.052, 8.052, 520}, // node 2
		{47.053, 8.053, 530}, // node 3
	}
	edges := [][4]int{
		{0, 1, 10000, 16}, // 100m, path
		{1, 0, 10000, 16},
		{1, 2, 10000, 16},
		{2, 1, 10000, 16},
		{2, 3, 10000, 16},
		{3, 2, 10000, 16},
	}
	g := makeTestGraph(nodes, edges)
	return &SingleGraphReader{G: g, TileID: 0}
}

func TestFindReachableBasic(t *testing.T) {
	reader := makeReachableTestGraph(t)
	cfg := DefaultCostConfig()

	src, _, ok := reader.NearestNode(47.05, 8.05)
	if !ok {
		t.Fatal("no nearest node")
	}

	nodes, truncated := findReachableLegacy(context.Background(), reader, src, cfg, 100000, 10000)
	if len(nodes) == 0 {
		t.Fatal("expected reachable nodes")
	}
	if truncated {
		t.Error("should not be truncated with high budget")
	}

	// Source node should be in the result with cost 0
	srcNode, ok := nodes[src]
	if !ok {
		t.Fatal("source node should be reachable")
	}
	if srcNode.Cost != 0 {
		t.Errorf("source cost should be 0, got %f", srcNode.Cost)
	}
}

func TestFindReachableTruncation(t *testing.T) {
	reader := makeReachableTestGraph(t)
	cfg := DefaultCostConfig()

	src, _, _ := reader.NearestNode(47.05, 8.05)

	// maxExpansions=1 should truncate immediately
	nodes, truncated := findReachableLegacy(context.Background(), reader, src, cfg, 100000, 1)
	if !truncated {
		t.Error("should be truncated with maxExpansions=1")
	}
	_ = nodes
}

func TestAlphaShapeConcavity(t *testing.T) {
	points := []orb.Point{
		{14.51, 46.06}, {14.52, 46.06}, {14.53, 46.06},
		{14.53, 46.05}, {14.53, 46.04},
		{14.51, 46.04}, {14.52, 46.04},
		{14.52, 46.05},
	}
	ring := AlphaShape(points, 0)
	if ring == nil {
		t.Fatal("expected non-nil alpha shape")
	}
	if len(ring) < 4 {
		t.Errorf("expected at least 4 ring points, got %d", len(ring))
	}
}

func TestAlphaShapeTooFewPoints(t *testing.T) {
	ring := AlphaShape([]orb.Point{{0, 0}, {1, 0}}, 0)
	if ring != nil {
		t.Error("expected nil for 2 points")
	}
}

func TestAlphaShapeLargeAlpha(t *testing.T) {
	points := []orb.Point{
		{0, 0}, {1, 0}, {0.5, 1}, {0.5, 0.3},
	}
	ring := AlphaShape(points, 1e10)
	if ring == nil {
		t.Fatal("expected non-nil ring")
	}
	if len(ring) < 4 {
		t.Errorf("expected at least 4 ring points, got %d", len(ring))
	}
}

// gridPoints returns the crossings of a 0.01 degree grid that keep accepts.
func gridPoints(size int, keep func(x, y int) bool) []orb.Point {
	var points []orb.Point
	for x := range size {
		for y := range size {
			if keep(x, y) {
				points = append(points, orb.Point{8 + float64(x)/100, 47 + float64(y)/100})
			}
		}
	}
	return points
}

func TestAlphaShapeOutlines(t *testing.T) {
	const (
		cell  = 1e-4  // square degrees
		exact = 0.008 // keeps triangles within one grid cell
	)
	network := rand.New(rand.NewPCG(1, 2))
	var town []orb.Point
	for range 3000 {
		// Many places near the middle, few and distant ones around it.
		r, a := 0.1*math.Pow(network.Float64(), 2), 2*math.Pi*network.Float64()
		town = append(town, orb.Point{8 + r*math.Cos(a), 47 + r*math.Sin(a)})
	}
	for _, tc := range []struct {
		name     string
		points   []orb.Point
		alpha    float64
		min, max float64 // area in grid cells
	}{
		{"square", gridPoints(10, func(x, y int) bool { return true }), exact, 81, 81},
		{"corner", gridPoints(20, func(x, y int) bool { return x < 4 || y < 4 }), exact, 105.5, 105.5},
		{"hole", gridPoints(20, func(x, y int) bool { return x < 5 || x > 14 || y < 5 || y > 14 }), exact, 361, 361},
		{"largest of two parts", gridPoints(20, func(x, y int) bool { return x < 5 || x > 9 }), exact, 171, 171},
		{"two parts that share a corner", []orb.Point{{8, 47}, {8.01, 47.005}, {8.01, 46.995}, {7.988, 47.006}, {7.988, 46.994}}, 0.01, 0.72, 0.72},
		{"uneven network", town, 0, 267.8, 267.81},
	} {
		want := AlphaShape(tc.points, tc.alpha)
		_, state, err := IsochroneBand{Ring: want}.MeasureArea()
		area := planar.Area(want) / cell
		if err != nil || state != RingMeasured || area < tc.min-1e-6 || area > tc.max+1e-6 {
			t.Errorf("%s: state %v, %v, %v cells, want %v to %v counter-clockwise", tc.name, state, err, area, tc.min, tc.max)
		}
		for range 5 {
			// Nodes arrive in any order, some of them twice.
			again := append(slices.Clone(tc.points), tc.points[:3]...)
			network.Shuffle(len(again), func(i, j int) { again[i], again[j] = again[j], again[i] })
			if got := AlphaShape(again, tc.alpha); !slices.Equal(got, want) {
				t.Errorf("%s: another order of points gives another outline", tc.name)
			}
		}
	}
}

func TestSplitAtRepeats(t *testing.T) {
	got := splitAtRepeats([]int{1, 2, 3, 4, 5, 3, 6, 2, 7})
	want := [][]int{{3, 4, 5}, {2, 3, 6}, {1, 2, 7}}
	if !slices.EqualFunc(got, want, slices.Equal[[]int]) {
		t.Errorf("%v, want %v", got, want)
	}
}

func TestConvexHullBasic(t *testing.T) {
	points := []orb.Point{
		{0, 0}, {1, 0}, {1, 1}, {0, 1}, {0.5, 0.5},
	}
	ring := ConvexHull(points)
	if ring == nil {
		t.Fatal("expected non-nil hull")
	}
	// 4 corner points + close = 5
	if len(ring) != 5 {
		t.Errorf("expected 5 hull points, got %d", len(ring))
	}
}
