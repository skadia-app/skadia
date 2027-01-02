package routing

import (
	"math"
	"slices"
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
		{"path is blocked for road", ProfileConfig{Profile: "road"}, func(p *ProfileConfig) { p.PathCost = new(float32(3)) }, true},
		{"ferries have no cost", ProfileConfig{Profile: "hiking"}, func(p *ProfileConfig) { p.AllowFerries = new(false) }, true},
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
	own := ProfileConfig{Profile: "mtb", PathCost: new(float32(4)), TurnCost: new(float32(50))}
	for tendency, want := range map[string][]string{"trails": {"path_cost"}, "paved": {"path_cost"}, "mixed": {}, "": {}} {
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
