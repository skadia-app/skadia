package routing

import (
	"encoding/json"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/routing/graph"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

func TestSameRoutingFindsValuesWithoutEffect(t *testing.T) {
	for _, tc := range []struct {
		name   string
		cfg    ProfileConfig
		change func(*ProfileConfig)
		same   bool
	}{
		{"other path cost", ProfileConfig{Profile: "mtb"}, func(p *ProfileConfig) { p.PathCost = new(float32(3)) }, false},
		{"path price for road", ProfileConfig{Profile: "road"}, func(p *ProfileConfig) { p.PathCost = new(float32(3)) }, false},
		{"ferries switched off", ProfileConfig{Profile: "hiking"}, func(p *ProfileConfig) { p.AllowFerries = new(false) }, false},
		{"ferries at their default", ProfileConfig{Profile: "hiking"}, func(p *ProfileConfig) { p.AllowFerries = new(true) }, true},
		{"steps require opt-in for mtb", ProfileConfig{Profile: "mtb"}, func(p *ProfileConfig) { p.AllowSteps = new(true) }, false},
		{"unrated via ferrata without a limit", ProfileConfig{Profile: "hiking", MaxViaFerrata: new(0)}, func(p *ProfileConfig) { p.AllowUnscaledViaFerrata = new(true) }, true},
		{"unrated via ferrata with a limit", ProfileConfig{Profile: "hiking", MaxViaFerrata: new(2)}, func(p *ProfileConfig) { p.AllowUnscaledViaFerrata = new(true) }, false},
		{"turn cost", ProfileConfig{Profile: "gravel"}, func(p *ProfileConfig) { p.TurnCost = new(float32(77)) }, false},
		{"snap distance", ProfileConfig{Profile: "gravel"}, func(p *ProfileConfig) { p.SnapThresholdM = new(float32(33)) }, false},
		{"snap distance at its default", ProfileConfig{Profile: "gravel"}, func(p *ProfileConfig) { p.SnapThresholdM = new(float32(100)) }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changed := tc.cfg
			tc.change(&changed)
			if same, err := SameRouting(tc.cfg, changed); err != nil || same != tc.same {
				t.Fatalf("SameRouting = %v, %v; want %v", same, err, tc.same)
			}
		})
	}
	if _, err := SameRouting(ProfileConfig{Profile: "ski"}, ProfileConfig{Profile: "ski"}); err == nil {
		t.Fatal("an unknown base profile passed")
	}
}

func TestSurfaceTendencyConflictsNameOwnValuesOnly(t *testing.T) {
	own := ProfileConfig{Profile: "mtb", PathCost: new(float32(4)), TurnCost: new(float32(50)), SurfaceTendency: "paved"}
	for tendency, want := range map[string][]string{"trails": {"surface_tendency"}, "paved": {}, "mixed": {"surface_tendency"}, "": {}} {
		if got, err := SurfaceTendencyConflicts(own, tendency); err != nil || !slices.Equal(got, want) {
			t.Errorf("%q = %v, %v; want %v", tendency, got, err, want)
		}
	}
	for _, name := range ValidProfileNames {
		complete, err := CompleteProfile(ProfileConfig{Profile: name})
		if err != nil {
			t.Fatal(err)
		}
		for _, tendency := range []string{"trails", "forest_roads", "paved"} {
			if got, err := SurfaceTendencyConflicts(complete, tendency); err != nil || got == nil || len(got) != 0 {
				t.Errorf("%s without own values, %q = %v, %v", name, tendency, got, err)
			}
		}
	}
}

func TestSurfaceTendencyConflictsPreservesProfileErrors(t *testing.T) {
	for _, cfg := range []ProfileConfig{
		{Profile: "unknown"},
		{Profile: "hiking", TurnCost: new(float32(math.NaN()))},
	} {
		if got, err := SurfaceTendencyConflicts(cfg, "trails"); err == nil || got != nil {
			t.Errorf("invalid profile conflicts = %v, %v; want nil and error", got, err)
		}
	}
}

func TestEffectiveValuesCoverEverySetting(t *testing.T) {
	values, err := EffectiveValues(ProfileConfig{Profile: "hiking", ForestBonus: new(float32(0.25))})
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range ProfileConfigOverrideParamKeys() {
		if _, ok := values[key]; !ok {
			t.Errorf("%s is missing", key)
		}
	}
	if values["forest_bonus"] != 0.25 {
		t.Errorf("forest_bonus = %v", values["forest_bonus"])
	}
	deviations, err := ProfileDeviations(ProfileConfig{Profile: "hiking", ForestBonus: new(float32(0.25))})
	if err != nil || len(deviations) != 1 || deviations["forest_bonus"] != 0.25 {
		t.Errorf("deviations = %v, %v", deviations, err)
	}
}

func TestStoredProfileKeepsTheBaseOfTheRow(t *testing.T) {
	cfg, err := StoredProfile("gravel", []byte(`{"profile":"road","path_cost":2}`))
	if err != nil || cfg.Profile != "gravel" || *cfg.PathCost != 2 {
		t.Fatalf("cfg = %+v, %v", cfg, err)
	}
	if cfg, err := StoredProfile("gravel", []byte(`{"path_cost":"cheap"}`)); err == nil || cfg.Profile != "gravel" {
		t.Fatalf("unreadable config = %+v, %v", cfg, err)
	}
}

func TestCheckedProfile(t *testing.T) {
	complete, err := CompleteProfile(ProfileConfig{Profile: "gravel", Name: "Own"})
	if err != nil {
		t.Fatal(err)
	}
	preds := []sport.Predicate{{Sport: "cycling"}}
	got, err := CheckedProfile(complete, &preds, &sport.ModifierFilters{IsElectric: new(true)}, []string{"hiking"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "Own" || !slices.Equal(got.SportTypes, []string{"cycling"}) || got.Predicates[0].SubType != nil || !*got.ModifierFilters.IsElectric {
		t.Fatalf("checked = %+v", got)
	}
	if got, err := CheckedProfile(complete, nil, nil, []string{"hiking"}); err != nil || got.Predicates[0].Sport != "hiking" {
		t.Fatalf("older list of sports = %+v, %v", got, err)
	}
	if _, err := CheckedProfile(complete, nil, nil, nil); err == nil {
		t.Fatal("a profile without a sport passed")
	}
	if _, err := CheckedProfile(ProfileConfig{Profile: "gravel"}, &preds, nil, nil); err == nil {
		t.Fatal("an incomplete profile passed")
	}
}

func TestStepsAcrossProfiles(t *testing.T) {
	for _, name := range ValidProfileNames {
		for _, allow := range []bool{false, true} {
			cfg, err := BuildCostConfig(ProfileConfig{Profile: name, AllowSteps: new(allow), CyclerouteBoost: new(float32(1)), HikerouteBoost: new(float32(1))})
			if err != nil {
				t.Fatal(err)
			}
			got := cfg.EdgeCost(graph.EncodeOSMTags(&graph.RawTags{Highway: "steps"}), graph.EncodeEnrichmentTags(&graph.RawEnrichment{IsCycleroute: true, IsHikeroute: true}))
			if (got.Flat < costBlocked) != allow || allow && (name == "hiking" && got.Flat >= 10 || name != "hiking" && got.Flat <= maxHighwayCost) {
				t.Errorf("%s allow=%t: %+v", name, allow, got)
			}
		}
	}
}

func TestSurfaceTendencyUsesWayAndSurface(t *testing.T) {
	for _, tc := range []struct{ choice, way, surface, other string }{
		{"paved", "track", "asphalt", "gravel"},
		{"forest_roads", "track", "gravel", "asphalt"},
		{"trails", "path", "ground", "asphalt"},
	} {
		p := ProfileConfig{Profile: "hiking", PathCost: new(float32(3)), TrackGrade4Cost: new(float32(3))}
		ApplySurfaceTendency(&p, tc.choice)
		if *p.PathCost != 3 || *p.TrackGrade4Cost != 3 {
			t.Error("lost own costs")
		}
		cfg, err := BuildCostConfig(p)
		if err != nil {
			t.Fatal(err)
		}
		cost := func(sf string) float32 {
			return cfg.EdgeCost(graph.EncodeOSMTags(&graph.RawTags{Highway: tc.way, Tracktype: "grade4", Surface: sf}), 0).Flat
		}
		if want, unknown, other := cost(tc.surface), cost(""), cost(tc.other); !(want < unknown && unknown < other && other < costBlocked) {
			t.Errorf("%s: preferred %v, unknown %v, other %v", tc.choice, want, unknown, other)
		}
	}
}

// Feed the editor's wire keys through the real profile merger. For each
// pair the second value must increase the observed cost or search budget.
func TestProfileSettingEffects(t *testing.T) {
	for _, name := range ValidProfileNames {
		for _, key := range ProfileConfigOverrideParamKeys() {
			// Imported settings and unavailable controls aren't offered by the editor.
			if (key == "path_preference" && name != "mtb") || (name != "hiking" && (key == "max_via_ferrata" || key == "allow_unscaled_via_ferrata")) {
				continue
			}
			t.Run(name+"/"+key, func(t *testing.T) {
				a, b := profileProbeValues(key)
				probe := func(value any) float32 {
					// Exercise cutoffs even when a built-in profile charges no climb cost.
					p := ProfileConfig{Profile: name, MaxViaFerrata: new(2), ElevBufferReduce: new(float32(0)), UphillCost: new(float32(7)), DownhillCost: new(float32(7)), ResidentialCost: new(float32(3))}
					raw, err := json.Marshal(map[string]any{key: value})
					if err != nil {
						t.Fatal(err)
					}
					if err := json.Unmarshal(raw, &p); err != nil {
						t.Fatal(err)
					}
					if err := ValidateProfileConfig(p); err != nil {
						t.Fatal(err)
					}
					cfg, err := BuildCostConfig(p)
					if err != nil {
						t.Fatal(err)
					}
					return profileProbe(t, key, cfg)
				}
				if x, y := probe(a), probe(b); !(x < y) {
					t.Errorf("want an increase, got %v at %v and %v at %v", x, a, y, b)
				}
			})
		}
	}
}

func profileProbeValues(key string) (any, any) {
	switch key {
	case "allow_steps", "allow_unscaled_via_ferrata", "allow_ferries":
		return true, false
	case "wet_weather":
		return false, true
	case "max_mtb_scale", "max_sac_scale":
		return -1, 0
	case "max_via_ferrata", "max_trail_visibility":
		return 3, 1
	case "sac_preferred":
		return 1, 3
	case "elev_penalty_buffer_m":
		return 8, 3
	case "elev_buffer_reduce":
		return .01, 0
	case "elev_max_buffer_m":
		return 6, 12
	case "uphill_cutoff_pct", "downhill_cutoff_pct":
		return 10, 0
	case "turn_cost":
		return 0, 90
	case "snap_threshold_m":
		return 200, 10
	case "pass0_coefficient":
		return 1, 2
	case "surface_tendency":
		return "mixed", "paved"
	case "cycleroute_boost", "hikeroute_boost", "protected_bonus":
		return 1, 0
	}
	if strings.HasSuffix(key, "_cost") {
		return 2, 4
	}
	return 0, 1
}

func profileProbe(t *testing.T, key string, cfg *CostConfig) float32 {
	t.Helper()
	tags := graph.RawTags{Highway: "residential"}
	var enrich graph.RawEnrichment
	switch key {
	case "turn_cost":
		turn, _, _ := computeTurnCost(0, 0, 0, 100, 1, 0, cfg.TurnCost, 30000)
		return turn
	case "pass0_coefficient":
		state := &SparseRouterState{nodes: map[uint64]nodeState{1: {}, 2: {EffectiveCost: 100}}}
		return segmentMaxCost(state, 1, 2, cfg)
	case "snap_threshold_m":
		if needsApproach(&VirtualEndpoint{Proj: graph.EdgeProjection{DistanceM: 70}}, cfg) {
			return 1
		}
		return 0
	case "downhill_cutoff_pct", "downhill_cost":
		return propagateHysteresis(PathState{}, -9000, 100000, cfg).ElevCost
	case "elev_max_buffer_m", "elev_buffer_reduce":
		// Exceed both buffer sizes after subtracting the profile slope cutoff.
		return propagateHysteresis(PathState{}, 18000, 100000, cfg).ElevCost
	case "uphill_cutoff_pct", "uphill_cost", "elev_penalty_buffer_m":
		return propagateHysteresis(PathState{}, 9000, 100000, cfg).ElevCost
	case "allow_steps":
		tags.Highway = "steps"
	case "allow_ferries":
		tags.Highway = "ferry"
	case "allow_unscaled_via_ferrata":
		tags.Highway = "via_ferrata"
	case "max_via_ferrata":
		tags.Highway = "via_ferrata"
		tags.ViaFerrataScale = "K2"
	case "max_mtb_scale":
		tags.MtbScale = "1"
	case "max_sac_scale", "sac_preferred":
		tags.SacScale = "hiking"
	case "max_trail_visibility", "trail_visibility_penalty":
		tags.TrailVisibility = "intermediate"
	case "surface_tendency", "wet_weather":
		tags.Highway = "track"
		tags.Surface = "mud"
	case "path_preference":
		// Competing ways get dearer as trail preference increases.
		tags.Highway = "track"
	case "cycleroute_boost":
		enrich.IsCycleroute = true
	case "hikeroute_boost":
		enrich.IsHikeroute = true
	case "noise_penalty":
		enrich.NoiseScore = 80
	case "traffic_penalty":
		enrich.TrafficClass = 6
	case "forest_bonus":
		enrich.ForestPct = 25
	case "protected_bonus":
		enrich.ProtectedArea = 3
	default:
		if !strings.HasSuffix(key, "_cost") {
			t.Fatalf("missing direction probe for %s", key)
		}
		tags.Highway = strings.TrimSuffix(key, "_cost")
		tags.Bicycle, tags.Surface = "yes", "asphalt"
		if strings.HasPrefix(tags.Highway, "track_grade") {
			tags.Tracktype = strings.TrimPrefix(tags.Highway, "track_")
			tags.Highway = "track"
		}
	}
	return cfg.EdgeCost(graph.EncodeOSMTags(&tags), graph.EncodeEdgeTags2(&tags, &enrich)).Flat
}

func TestSurfaceChoiceChangesRoute(t *testing.T) {
	// Both branches are equally long tracks. Only their surface differs.
	asphalt := int(graph.EncodeOSMTags(&graph.RawTags{Highway: "track", Tracktype: "grade2", Surface: "asphalt"}))
	gravel := int(graph.EncodeOSMTags(&graph.RawTags{Highway: "track", Tracktype: "grade2", Surface: "gravel"}))
	r := newTestRouter(makeTestGraph([][3]float64{
		{1, 1, 0}, {1.001, 1, 0}, {1.002, 1.001, 0}, {1.002, .999, 0}, {1.003, 1, 0}, {1.004, 1, 0},
	}, [][4]int{
		{0, 1, 11100, asphalt}, {1, 0, 11100, asphalt}, {4, 5, 11100, asphalt}, {5, 4, 11100, asphalt},
		{1, 2, 15700, asphalt}, {2, 1, 15700, asphalt}, {2, 4, 15700, asphalt}, {4, 2, 15700, asphalt},
		{1, 3, 15700, gravel}, {3, 1, 15700, gravel}, {3, 4, 15700, gravel}, {4, 3, 15700, gravel},
	}))
	for choice, want := range map[string]float64{"paved": 1.001, "forest_roads": .999} {
		cfg, err := BuildCostConfig(ProfileConfig{Profile: "hiking", SurfaceTendency: choice})
		if err != nil {
			t.Fatal(err)
		}
		result, err := r.Route(t.Context(), RouteRequest{FromLat: 1, FromLon: 1, ToLat: 1.004, ToLon: 1}, cfg)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(result.Coordinates, func(c LatLonEle) bool { return math.Abs(c.Lon-want) < .00001 }) {
			t.Errorf("%s took %v", choice, result.Coordinates)
		}
	}
}

func TestGradeLimitsForAllProfiles(t *testing.T) {
	for _, name := range ValidProfileNames {
		for _, limit := range []int{-1, 0, 1} {
			cost := buildEdgeCostClosure(ProfileConfig{Profile: name, MaxSacScale: &limit, MaxMtbScale: &limit})
			for _, tc := range []struct {
				sac, mtb string
				grade    int
			}{{"", "", 0}, {"", "0", 0}, {"", "1", 1}, {"hiking", "", 1}, {"mountain_hiking", "", 2}, {"", "2", 2}} {
				flat := cost(graph.EncodeOSMTags(&graph.RawTags{Highway: "cycleway", SacScale: tc.sac, MtbScale: tc.mtb}), 0).Flat
				if (flat < costBlocked) != (limit == -1 || tc.grade <= limit) {
					t.Errorf("%s limit %d for %+v: %v", name, limit, tc, flat)
				}
			}
		}
	}
}

func TestPavedRoadConnectors(t *testing.T) {
	p := newPreparedEdgeCosts(ProfileConfig{Profile: "road", SurfaceTendency: "paved"})
	for _, id := range []uint8{1, 2, 3, 4, 5, 6, 7, 32, 33, 34, 35, 36} {
		if p.surfaces[id].push || p.surfaces[id].extra != 0 || p.surfacePenalty(11, id) != 0 {
			t.Errorf("paved surface %d charged as unpaved", id)
		}
	}
}
