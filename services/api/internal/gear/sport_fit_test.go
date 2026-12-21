package gear

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/sport"
)

// The gear picker's tests read the same cases.
func TestSportFitSharedCases(t *testing.T) {
	raw, err := os.ReadFile("testdata/sport_fit.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name       string                 `json:"name"`
		Predicates []GearDefaultPredicate `json:"predicates"`
		SportType  string                 `json:"sport_type"`
		SubType    string                 `json:"sub_type"`
		Fit        string                 `json:"fit"`
		Grouped    bool                   `json:"grouped"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil || len(cases) == 0 {
		t.Fatalf("read shared cases: %d, %v", len(cases), err)
	}
	names := map[sportFit]string{fitOther: "other", fitUnrestricted: "unrestricted", fitMatching: "matching"}
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			activity, known := resolveActivitySport(tc.SportType, tc.SubType)
			if got := names[activity.gearFit(tc.Predicates)]; got != tc.Fit {
				t.Errorf("fit = %s, want %s", got, tc.Fit)
			}
			if got := known && activity.groupsGear(); got != tc.Grouped {
				t.Errorf("grouped = %v, want %v", got, tc.Grouped)
			}
		})
	}
}

func TestSelectPrimary(t *testing.T) {
	item := func(id, gearType string) PrimaryCandidate {
		return PrimaryCandidate{ID: id, Type: gearType, SportPredicates: EffectiveSportPredicates(nil, gearType, nil)}
	}
	other, bike, runShoes, skis := item("other", "other"), item("bike", "bike.road"), item("run shoes", "shoes.running"), item("skis", "ski")
	indoor := PrimaryCandidate{ID: "indoor bike", Type: "bike", SportPredicates: []GearDefaultPredicate{{SportType: "cycling", SubType: new("indoor_cycling")}}}
	for _, tc := range []struct {
		name, sport, sub string
		items            []PrimaryCandidate
		want             string
	}{
		{"single item", "running", "", []PrimaryCandidate{bike}, "bike"},
		{"matching sport before unrestricted gear", "cycling", "", []PrimaryCandidate{other, runShoes, bike}, "bike"},
		{"matching shoes before another sport's bike", "running", "trail", []PrimaryCandidate{bike, runShoes}, "run shoes"},
		{"unrestricted gear before another sport's gear", "swimming", "", []PrimaryCandidate{bike, other}, "other"},
		{"broad fallback sport", "skiing", "", []PrimaryCandidate{other, bike, skis}, "skis"},
		{"fallback sport named by its sub-type", "fitness_equipment", "indoor_cycling", []PrimaryCandidate{other, bike}, "bike"},
		{"exact sub-type among matching gear", "cycling", "indoor_cycling", []PrimaryCandidate{{ID: "gravel", Type: "bike", SportPredicates: []GearDefaultPredicate{{SportType: "cycling", SubType: new("gravel_cycling")}}}, indoor}, "indoor bike"},
		{"input order without a sport match", "swimming", "", []PrimaryCandidate{skis, bike}, "skis"},
		{"generic sport: usual role before unrestricted gear", "generic", "", []PrimaryCandidate{runShoes, bike, other}, "bike"},
		{"generic sport: input order among equal roles", "generic", "", []PrimaryCandidate{bike, other}, "bike"},
		{"unknown sport", "unknown", "", []PrimaryCandidate{runShoes, bike, other}, "bike"},
		{"no sport", "", "", []PrimaryCandidate{runShoes, bike, other}, "bike"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.items[SelectPrimary(tc.items, tc.sport, tc.sub, sport.ModifierValues{})].ID; got != tc.want {
				t.Errorf("primary = %q, want %q", got, tc.want)
			}
		})
	}
}
