package routing

import (
	"math"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/routing/graph"
)

func TestPathBanSearch(t *testing.T) {
	p := ProfileConfig{Profile: "mtb", MaxMtbScale: new(1), MaxSacScale: new(1)}
	normal := builtCosts(t, p)
	cfg, err := RouteCosts(p, true)
	if err != nil {
		t.Fatal(err)
	}
	const verified uint64 = 1 << 63
	path := graph.RawTags{Highway: "path", Access: "no", Foot: "yes"}
	old := graph.EncodeOSMTags(&path)
	if cfg.EdgeCost(old, 0) != normal.EdgeCost(old|verified, 0) || !cfg.changedUse(old|verified, 0) || cfg.EdgeCost(old|verified, 0).Blocked() {
		t.Fatal("only a verified ban with an explicit request may open")
	}
	for _, raw := range []graph.RawTags{{MtbScale: "2"}, {SacScale: "mountain_hiking"}, {ViaFerrataScale: "K1"}, {Smoothness: "impassable"}} {
		raw.Highway, raw.Access, raw.Foot = "path", "no", "yes"
		if !cfg.EdgeCost(graph.EncodeOSMTags(&raw)|verified, graph.EncodeEdgeTags2(&raw, &graph.RawEnrichment{})).Blocked() {
			t.Errorf("opened %+v", raw)
		}
	}
	one := graph.EncodeOSMTags(&graph.RawTags{Highway: "path", Bicycle: "no", Oneway: true, OnewayBicycle: true}) | verified
	if cfg.EdgeCost(one, 0).Blocked() || !cfg.EdgeCost(graph.OppositeDirection(one), 0).Blocked() || cfg.isPlace(one, 0) {
		t.Error("one-way path must allow only forward travel, without a two-ended snap")
	}
	nodes := [][2]float64{{1, 1}, {1, 1.005}, {1, 1.015}, {1, 1.02}}
	g := makeWays(nodes, []testWay{{from: 0, to: 1}, {from: 1, to: 2, tags: &path}, {from: 2, to: 3}})
	for i, v := range g.EdgeTags1 {
		if graph.WithoutDirection(v) == old {
			g.EdgeTags1[i] |= verified
		}
	}
	r := newTestRouter(g)
	if BuildLandmarkEdgeCostClosure()(old|verified, 0).Blocked() {
		t.Fatal("an eligible path must already be open to walkers")
	}
	g.LandmarkMeta = &graph.LandmarkMetaData{LandmarkCount: 1}
	via, err := r.snapToEdge(1, 1.01, cfg)
	if err != nil || !graph.DecodePlainBan(via.Proj.EdgeTags1) {
		t.Fatalf("missed path: %v", err)
	}
	if r.landmarkEstimate(via, cfg) != nil {
		t.Fatal("used distances which omit the path")
	}
	route, err := r.RouteVia(t.Context(), []LatLon{{1, 1.002}, {1, 1.01}, {1, 1.018}}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if m := *route.IgnoredPathBansM(cfg); math.Abs(m-1112) > 3 {
		t.Fatalf("ignored %f m, want both parts of the path", m)
	}
	if route.IgnoredPathBansM(normal) != nil {
		t.Error("ordinary route returned a ban distance")
	}
}

func TestPathBanDistance(t *testing.T) {
	cfg, err := RouteCosts(ProfileConfig{Profile: "trekking"}, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		kind string
		want float64
	}{{"footway", 0}, {"bridleway", 0}, {"path", 30}} {
		tags := graph.EncodeOSMTags(&graph.RawTags{Highway: tc.kind, Bicycle: "no"}) | 1<<63
		r := RouteResult{Coordinates: make([]LatLonEle, 2)}
		r.describeWays(lineWays{firstPoint: []int{0}, tags1: []uint64{tags}, tags2: []uint64{0}, fromM: []float64{0}, toM: []float64{30}})
		if got := *r.IgnoredPathBansM(cfg); got != tc.want {
			t.Errorf("%s: got %f, want %f", tc.kind, got, tc.want)
		}
	}
}

func TestPathBanRequiresWalking(t *testing.T) {
	for _, tc := range []struct {
		general, foot string
		opens         bool
	}{
		{"no", "", false}, {"no", "no", false}, {"yes", "no", false},
		{"no", "private", false}, {"no", "destination", false},
		{"no", "customers", false}, {"customers", "", false},
		{"no", "yes", true}, {"no", "permissive", true}, {"no", "designated", true},
		{"", "", true},
	} {
		tags := graph.RawTags{Highway: "path", Access: tc.general, Foot: tc.foot, Bicycle: "no"}
		word := graph.EncodeOSMTags(&tags) | 1<<63
		normal := byBike.useOf(word, 0, false, false, false)
		got := byBike.useOf(word, 0, false, false, true)
		if tc.opens && got != wayOpen || !tc.opens && got != normal {
			t.Errorf("access=%q foot=%q: normal %d, exception %d, want opened %v", tc.general, tc.foot, normal, got, tc.opens)
		}
	}
}
