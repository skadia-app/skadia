package routing

import (
	"context"
	"errors"
	"math"
	"testing"

	"github.com/paulmach/orb"
	"github.com/paulmach/orb/planar"

	"github.com/skadia-app/skadia/services/api/internal/routing/graph"
)

// isochroneManager serves four connected places around a start node, each
// about 140 m or 240 m away from the start.
func isochroneManager(lat, lon float64) *GraphManager {
	return &GraphManager{unifiedRouter: newTestRouter(isochroneGraph(lat, lon))}
}

func isochroneGraph(lat, lon float64) *graph.Graph {
	return makeTestGraph([][3]float64{
		{lat, lon, 5000}, {lat + 0.001, lon + 0.001, 5000}, {lat + 0.002, lon - 0.001, 5000}, {lat - 0.001, lon + 0.002, 5000},
	}, [][4]int{
		{0, 1, 14000, 16}, {1, 0, 14000, 16}, {0, 2, 24000, 16}, {2, 0, 24000, 16}, {0, 3, 24000, 16}, {3, 0, 24000, 16},
	})
}

func hike(minutes ...int) IsochroneRequest {
	return IsochroneRequest{Lat: 47.05, Lon: 8.05, Profile: "hiking", Minutes: minutes}
}

func TestIsochroneBands(t *testing.T) {
	asked := []int{1, 180, 30}
	iso, err := isochroneManager(47.05, 8.05).Isochrone(t.Context(), hike(asked...))
	if err != nil {
		t.Fatal(err)
	}
	if asked[0] != 1 || len(iso.Bands) != 3 || iso.Bands[0].Minutes != 180 || iso.Bands[1].Minutes != 30 || iso.Bands[2].Minutes != 1 {
		t.Fatalf("bands %+v from %v", iso.Bands, asked)
	}
	if iso, err := isochroneManager(47.05, 8.05).Isochrone(t.Context(), hike(math.MaxInt, -1)); err != nil || iso.MaxMinutes != math.MaxInt {
		t.Errorf("extreme limits: %+v, %v", iso, err)
	}
	if iso.Truncated || iso.MaxMinutes != 180 || len(iso.Reachable) != 4 {
		t.Errorf("unexpected result %+v", iso)
	}
	for _, band := range iso.Bands[:2] {
		if km2, state, err := band.MeasureArea(); err != nil || state != RingMeasured || km2 < 0.01 || km2 > 0.1 {
			t.Errorf("%d minutes: %v, %v, %v", band.Minutes, km2, state, err)
		}
	}
	if band := iso.Bands[2]; band.Ring != nil || band.Err != nil {
		t.Errorf("one minute: %+v, want no outline and no error", band)
	}
}

func TestIsochroneFailures(t *testing.T) {
	unknown := hike(30)
	unknown.Profile = "unknown"
	empty := &GraphManager{unifiedRouter: newTestRouter(makeTestGraph([][3]float64{{47.05, 8.05, 0}}, nil))}
	for _, tc := range []struct {
		name string
		m    *GraphManager
		req  IsochroneRequest
		want error
	}{
		{"no manager", nil, hike(30), ErrNoRouter},
		{"no graph", &GraphManager{}, unknown, ErrNoRouter},
		{"unknown profile", isochroneManager(47.05, 8.05), unknown, ErrUnknownProfile},
		{"no ways at the start", empty, hike(30), ErrNoStartNode},
	} {
		if _, err := tc.m.Isochrone(t.Context(), tc.req); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, err, tc.want)
		}
	}
	if _, err := isochroneManager(47.05, 8.05).Isochrone(t.Context(), hike()); err == nil {
		t.Error("accepted a request without a time limit")
	}
}

func TestIsochroneUsesTheCurrentGraph(t *testing.T) {
	dir := t.TempDir()
	m := &GraphManager{}
	reload := func(lat, lon float64) {
		tileID := graph.TileIDFromCoord(lat, lon)
		g := isochroneGraph(lat, lon)
		g.TileID = tileID
		if err := graph.Serialize(g, graph.TileFilePath(dir, tileID)); err != nil {
			t.Fatal(err)
		}
		if ok, err := m.Reload(dir, 100_000_000); err != nil || !ok {
			t.Fatalf("Reload = %v, %v", ok, err)
		}
	}
	reload(47.05, 8.05)
	before, err := m.Isochrone(t.Context(), hike(30))
	if err != nil {
		t.Fatal(err)
	}
	reload(47.051, 8.051)
	after, err := m.Isochrone(t.Context(), hike(30))
	if err != nil {
		t.Fatal(err)
	}
	if before.Bands[0].Ring.Bound() == after.Bands[0].Ring.Bound() {
		t.Error("the second search still used the replaced graph")
	}
}

func TestIsochroneCancelledWhileWaiting(t *testing.T) {
	m := isochroneManager(47.05, 8.05)
	for range cap(m.unifiedRouter.isoSem) {
		m.unifiedRouter.isoSem <- struct{}{}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := m.Isochrone(ctx, hike(30)); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want cancelled", err)
	}
}

// cancelledAfter reports a cancellation from the given check on.
type cancelledAfter struct {
	context.Context
	checks int
}

func (c *cancelledAfter) Err() error {
	if c.checks--; c.checks < 0 {
		return context.Canceled
	}
	return nil
}

func TestIsochroneCancelledAfterTheSearch(t *testing.T) {
	// The search of this small graph checks once, then every band and the end.
	for checks, want := range map[int]error{1: context.Canceled, 2: context.Canceled, 3: context.Canceled, 4: nil} {
		iso, err := isochroneManager(47.05, 8.05).Isochrone(&cancelledAfter{t.Context(), checks}, hike(180, 30))
		if !errors.Is(err, want) || (want != nil && iso != nil) {
			t.Errorf("%d checks: %+v, %v, want %v", checks, iso, err, want)
		}
	}
}

func reached(cost float32, points ...orb.Point) []ReachableNode {
	var nodes []ReachableNode
	for _, p := range points {
		nodes = append(nodes, ReachableNode{Lon: p[0], Lat: p[1], States: []NodePareto{{Cost: cost}}})
	}
	return nodes
}

func TestIsochroneBandOutline(t *testing.T) {
	band := func(nodes []ReachableNode) IsochroneBand {
		return isochroneBand(&Isochrone{Reachable: nodes, Budget: 2, MaxMinutes: 30}, 30, true)
	}
	// A flat triangle is dropped from the concave outline.
	flat := []orb.Point{{8, 47}, {8.01, 47.0001}, {8.02, 47}}
	if AlphaShape(flat, 0) != nil {
		t.Fatal("the flat triangle no longer needs the convex outline")
	}
	if _, state, err := band(reached(1, flat...)).MeasureArea(); err != nil || state != RingMeasured {
		t.Errorf("convex outline: %v, %v", state, err)
	}
	line := band(reached(1, orb.Point{8.1, 47.1}, orb.Point{8.2, 47.2}, orb.Point{8.3, 47.3}))
	if _, state, err := line.MeasureArea(); err != nil || state != RingNoArea || line.Ring == nil {
		t.Errorf("nodes on a line: %+v, %v, %v", line, state, err)
	}
	var grid []orb.Point
	for i := range 20 {
		for j := range 20 {
			if i < 4 || j < 4 {
				grid = append(grid, orb.Point{8 + float64(i)/100, 47 + float64(j)/100})
			}
		}
	}
	if ring := band(reached(1, grid...)).Ring; planar.RingContains(ring, orb.Point{8.1, 47.1}) || !planar.RingContains(ring, orb.Point{8.01, 47.01}) {
		t.Error("the outline does not follow the indentation")
	}
	for name, nodes := range map[string][]ReachableNode{
		"cost":      append(reached(1, flat...), reached(float32(math.NaN()), orb.Point{8, 47.1})...),
		"position":  append(reached(1, flat...), reached(1, orb.Point{8, math.Inf(1)})...),
		"lost tile": append(reached(1, flat...), reached(1, orb.Point{0, 0})...),
		"too few":   reached(float32(math.NaN()), flat...),
	} {
		if _, _, err := band(nodes).MeasureArea(); !errors.Is(err, ErrInvalidBand) {
			t.Errorf("%s: %v, want unusable numbers", name, err)
		}
	}
}
