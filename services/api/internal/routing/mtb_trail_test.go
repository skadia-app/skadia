package routing

import (
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/routing/graph"
)

func TestMTBTrailPreference(t *testing.T) {
	cost := costsOf(t, ProfileConfig{Profile: "mtb"})
	trail := cost(encodeTagsFull(&graph.RawTags{Highway: "path", MtbScale: "1"}), 0)
	track := cost(encodeTags("track", ""), 0)
	if trail.CostMin() < 1 || track.Flat <= trail.Flat || track.Down <= trail.Down {
		t.Errorf("trail %+v, track %+v", trail, track)
	}
	off := costsOf(t, ProfileConfig{Profile: "mtb", PathPreference: new(float32(0))})
	if got := off(encodeTags("track", ""), 0); got.Flat != trail.Flat || got.Down != trail.Down {
		t.Errorf("preference off: track %+v, trail %+v", got, trail)
	}
	path := encodeTags("path", "")
	unknown := cost(path, 0).Flat
	if unknown <= trail.Flat || unknown > trail.Flat+0.6 {
		t.Errorf("unrated path %v, trail %v", unknown, trail.Flat)
	}
	for _, way := range []graph.RawTags{{TrailVisibility: "bad"}, {Width: "0.4"}} {
		if got := cost(path, graph.EncodeEdgeTags2(&way, &graph.RawEnrichment{})).Flat; got < unknown+1 {
			t.Errorf("%+v: %v vs unrated %v", way, got, unknown)
		}
	}
}

func TestMTBTrailDirection(t *testing.T) {
	cfg, err := BuildCostConfig(ProfileConfig{Profile: "mtb", UphillCost: new(float32(0))})
	if err != nil {
		t.Fatal(err)
	}
	// A single edge isolates the trail surcharge from turn and elevation costs.
	price := func(way graph.RawTags, rise int32, dist uint32) float32 {
		t.Helper()
		g := makeChainGraph(2)
		g.NodeEle[1] = g.NodeEle[0] + rise
		g.EdgeDist[0] = dist
		g.EdgeTags1[0] = encodeTagsFull(&way)
		g.EdgeTags2[0] = graph.EncodeEdgeTags2(&way, &graph.RawEnrichment{})
		reader := &SingleGraphReader{G: g}
		back := RunBackwardSearch(reader, 1, 1, 0, 0, cfg, 100000)
		want, ok := back.LowerBound[0]
		if !ok {
			t.Fatalf("unexpected block for %+v", way)
		}
		for _, pass := range []float32{0, cfg.Pass0Coefficient} {
			r, err := findRouteUnified(t.Context(), reader, nil, nil, 0, 1, cfg, pass, 0, nil, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if r.totalCost != want {
				t.Errorf("pass %v got %v, backward %v", pass, r.totalCost, want)
			}
		}
		return want / (float32(dist) / 100)
	}
	path := graph.RawTags{Highway: "path"}
	easy := graph.RawTags{Highway: "path", MtbScale: "0"}
	hard := graph.RawTags{Highway: "path", MtbScale: "1"}
	up := graph.RawTags{Highway: "path", MtbScale: "0", MtbScaleUphill: "4"}
	track := graph.RawTags{Highway: "track"}
	if price(track, 60, 10000) != price(track, 0, 10000) {
		t.Error("trail preference should not make a climbing forest road cheaper")
	}
	if price(easy, 60, 10000) != price(track, 60, 10000) {
		t.Error("gentle uphill should not prefer S0")
	}
	for _, way := range []graph.RawTags{hard, up} {
		if price(way, 60, 10000) < 2 || price(way, -60, 10000) != price(easy, -60, 10000) {
			t.Errorf("climb penalty should apply only uphill on %+v", way)
		}
	}
	if price(easy, 240, 10000) < 2 || price(path, -240, 10000) < 2 {
		t.Error("missing steep trail penalty")
	}
	if price(hard, 50, 18000) != price(easy, 50, 18000) {
		t.Error("one small height reversal can outweigh the whole descent")
	}
	if price(path, 300, 20000) < price(hard, 300, 20000) {
		t.Error("sustained steep unrated climb cheaper than rated S1")
	}
	if price(hard, 300, 10000) != price(easy, 300, 10000) {
		t.Error("steep technical climb charged twice")
	}
	if price(path, -100, 5000) >= price(path, -200, 10000) {
		t.Error("short descent treated as reliable as a longer one at the same grade")
	}
	if price(hard, 20, 500) > price(hard, 0, 500)+0.1 {
		t.Error("small height reversal treated as a technical climb")
	}
	if price(path, 20, 500) > price(path, 0, 500)+0.1 {
		t.Error("short rise treated as sustained grade")
	}
}

func TestMTBPartialTrail(t *testing.T) {
	g := makeChainGraph(2)
	g.NodeEle[1] = g.NodeEle[0] + 160 // Each half rises beyond the noise margin.
	g.EdgeTags1[0] = encodeTagsFull(&graph.RawTags{Highway: "path", MtbScale: "1"})
	r := &UnifiedRouter{reader: &SingleGraphReader{G: g}}
	cfg, err := BuildCostConfig(ProfileConfig{Profile: "mtb", UphillCost: new(float32(0))})
	if err != nil {
		t.Fatal(err)
	}
	snap := func(fraction float64) *VirtualEndpoint {
		t.Helper()
		lat := float64(g.NodeLat[0]) + fraction*float64(g.NodeLat[1]-g.NodeLat[0])
		ve, err := r.snapToEdge(lat/1e7, float64(g.NodeLon[0])/1e7, cfg)
		if err != nil {
			t.Fatal(err)
		}
		return ve
	}
	mid := snap(.5)
	if mid.CostA <= mid.StateA.BestCost || mid.CostB >= mid.StateB.BestCost {
		t.Error("partial climb should cost more than the same descent")
	}
	low, high := snap(.1), snap(.9)
	up, down := r.routeSameEdge(low, high.Proj, cfg), r.routeSameEdge(high, low.Proj, cfg)
	if up.Cost <= down.Cost || up.QualitySum <= down.QualitySum {
		t.Errorf("same-edge climb vs descent: cost %v/%v, quality %v/%v", up.Cost, down.Cost, up.QualitySum, down.QualitySum)
	}
}

// A small trail detour is worthwhile on level ground. The same detour
// over a rise should depend on how the profile values climbing.
func TestMTBTrailDetour(t *testing.T) {
	trail := int(encodeTagsFull(&graph.RawTags{Highway: "path", MtbScale: "0"}))
	for _, tc := range []struct {
		name              string
		riseDm            int
		preference, climb *float32
		wantTrail         bool
	}{
		{"flat", 0, nil, nil, true},
		{"flat, no preference", 0, new(float32(0)), nil, false},
		{"over a hill", 100, nil, nil, false},
		{"over a hill, free climbing", 100, nil, new(float32(0)), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := makeTestGraph([][3]float64{{45, 9, 0}, {45.0008, 9, 0}, {45.0004, 9.0003, float64(tc.riseDm)}}, [][4]int{
				{0, 1, 10000, int(graph.HighwayTrack)}, {0, 2, 5200, trail}, {2, 1, 5200, trail},
			})
			cfg, err := BuildCostConfig(ProfileConfig{Profile: "mtb", TurnCost: new(float32(0)), PathPreference: tc.preference, UphillCost: tc.climb})
			if err != nil {
				t.Fatal(err)
			}
			got, err := findRouteUnified(t.Context(), &SingleGraphReader{G: g}, nil, nil, 0, 1, cfg, 0, 0, nil, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			path := got.state.pathTo(1, noParent)
			if (len(path) == 3) != tc.wantTrail {
				t.Errorf("path %v, want trail %t", path, tc.wantTrail)
			}
		})
	}
}

func TestMTBPavedWaysKeepTheirPrices(t *testing.T) {
	standard := costsOf(t, ProfileConfig{Profile: "mtb"})
	for _, surface := range []string{"asphalt", "concrete", "paving_stones", "chipseal"} {
		path := encodeTagsFull(&graph.RawTags{Highway: "path", Surface: surface, Bicycle: "yes"})
		if standard(encodeTags("footway", surface), 0).Flat <= standard(path, 0).Flat {
			t.Errorf("%s footway without bike access tag should cost more than a released path", surface)
		}
		for hw, profile := range map[string]ProfileConfig{
			"path":     {Profile: "mtb", PathCost: new(float32(50))},
			"footway":  {Profile: "mtb", FootwayCost: new(float32(50))},
			"cycleway": {Profile: "mtb", CyclewayCost: new(float32(50))},
		} {
			tags := encodeTagsFull(&graph.RawTags{Highway: hw, Surface: surface, Bicycle: "yes"})
			if costsOf(t, profile)(tags, 0).Flat <= standard(tags, 0).Flat {
				t.Errorf("%s %s ignores its own price", surface, hw)
			}
			rated := encodeTagsFull(&graph.RawTags{Highway: hw, Surface: surface, Bicycle: "yes", MtbScale: "2"})
			flat := standard(tags, 0)
			if flat.grade.trail || standard(rated, 0).onGrade(300, 100) != flat || standard(rated, 0).onGrade(-300, 100) != flat {
				t.Errorf("%s %s priced as a trail", surface, hw)
			}
		}
	}
}

func TestMTBUnratedTrails(t *testing.T) {
	// Compare the same trail rules at equal way prices.
	cost := costsOf(t, ProfileConfig{Profile: "mtb", FootwayCost: new(float32(.8)), BridlewayCost: new(float32(.8))})
	price := func(w graph.RawTags) EdgeCostFactors {
		return cost(encodeTagsFull(&w), graph.EncodeEdgeTags2(&w, &graph.RawEnrichment{}))
	}
	for _, hw := range []string{"path", "footway", "bridleway"} {
		for _, w := range []graph.RawTags{{Surface: "ground"}, {Width: "0.4"}, {TrailVisibility: "bad"}, {MtbScale: "2"}, {MtbScale: "1", Smoothness: "very_horrible"}} {
			w.Highway, w.Bicycle = "path", "yes"
			path := price(w)
			w.Highway = hw
			if got := price(w); got != path {
				t.Fatalf("%+v priced differently from a path: %+v vs %+v", w, got, path)
			}
		}
		for _, smooth := range []string{"", "horrible", "very_horrible"} {
			w := graph.RawTags{Highway: hw, Surface: "ground", Bicycle: "yes", Smoothness: smooth}
			unknown := price(w)
			w.MtbScale = "1"
			rated := price(w)
			for _, dist := range []int32{10, 25, 40, 100, 200, 600} {
				for pct := int32(-60); pct <= 60; pct++ {
					rise := pct * dist / 10
					a, b := unknown.onGrade(rise, float32(dist)), rated.onGrade(rise, float32(dist))
					if a.Flat < b.Flat || a.Up < b.Up || a.Down < b.Down {
						t.Fatalf("%s at %d%% over %dm (%s) cheaper without rating: %+v vs S1 %+v", hw, pct, dist, smooth, a, b)
					}
				}
			}
		}
	}
}

func TestMTBRatedTrailCondition(t *testing.T) {
	cost := costsOf(t, ProfileConfig{Profile: "mtb"})
	for _, hw := range []string{"path", "footway", "bridleway"} {
		w := graph.RawTags{Highway: hw, MtbScale: "1", Surface: "ground"}
		flat := cost(encodeTagsFull(&w), 0).Flat
		for _, condition := range []string{"horrible", "very_horrible"} {
			w.Smoothness = condition
			if got := cost(encodeTagsFull(&w), 0).onGrade(-200, 100).Flat; got <= flat || got > flat+.2 {
				t.Errorf("%+v: %v vs %v", w, got, flat)
			}
		}
		w.Smoothness = "impassable"
		if !cost(encodeTagsFull(&w), 0).Blocked() {
			t.Errorf("%s accepts impassable trail", hw)
		}
	}
}

func TestMTBTrailSurfaceChoice(t *testing.T) {
	cost := costsOf(t, ProfileConfig{Profile: "mtb", SurfaceTendency: "trails", FootwayCost: new(float32(.8)), BridlewayCost: new(float32(.8))})
	price := func(hw string) float32 {
		return cost(graph.EncodeOSMTags(&graph.RawTags{Highway: hw, Surface: "ground", MtbScale: "1"}), 0).Flat
	}
	for _, hw := range []string{"footway", "bridleway"} {
		if got, want := price(hw), price("path"); got != want {
			t.Errorf("%s with trail preference = %v, want %v", hw, got, want)
		}
	}
}
