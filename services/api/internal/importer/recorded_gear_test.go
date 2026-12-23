package importer

import (
	"slices"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/gear"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestAssignRecordedGear(t *testing.T) {
	item := func(id, sport string) model.Gear {
		g := model.Gear{ID: id}
		if sport != "" {
			g.EffectiveSportPredicates = []gear.GearDefaultPredicate{{SportType: sport}}
		}
		return g
	}
	bike, second, shoes, bag := item("bike", "cycling"), item("second", "cycling"), item("shoes", "running"), item("bag", "")
	for name, tc := range map[string]struct {
		sports   []string
		assigned map[int][]string // before the call
		gears    []model.Gear
		want     map[int][]string
		rest     []string
		open     map[int][]string
		result   bool
		unsure   bool
		before   bool // the account cannot be asked
	}{
		"one part each":             {sports: []string{"swimming", "cycling", "running"}, gears: []model.Gear{bike, shoes}, want: map[int][]string{1: {"bike"}, 2: {"shoes"}}},
		"shoes for two runs":        {sports: []string{"running", "cycling", "running"}, gears: []model.Gear{bike, shoes}, want: map[int][]string{1: {"bike"}}, open: map[int][]string{0: {"shoes"}, 2: {"shoes"}}},
		"two runs, no journal":      {sports: []string{"running", "cycling", "running"}, gears: []model.Gear{bike, shoes}, want: map[int][]string{1: {"bike"}}, rest: []string{"shoes"}, before: true},
		"two bikes for one ride":    {sports: []string{"cycling", "running"}, gears: []model.Gear{bike, second}, want: map[int][]string{0: {"bike", "second"}}},
		"gear of a part is settled": {sports: []string{"cycling", "running"}, assigned: map[int][]string{0: {"bike"}}, gears: []model.Gear{bike, second}, want: map[int][]string{0: {"bike"}}, result: true},
		"no fitting part":           {sports: []string{"cycling", "running"}, gears: []model.Gear{bag}, rest: []string{"bag"}},
		"bag next to a bike":        {sports: []string{"cycling"}, gears: []model.Gear{bag, bike}, want: map[int][]string{0: {"bike"}}, rest: []string{"bag"}},
		"uncertain source":          {sports: []string{"cycling", "running"}, gears: []model.Gear{bike, shoes}, open: map[int][]string{0: {"bike"}, 1: {"shoes"}}, unsure: true},
		"uncertain, no journal":     {sports: []string{"cycling", "running"}, gears: []model.Gear{bike, shoes}, open: map[int][]string{0: {"bike"}, 1: {"shoes"}}, result: true, unsure: true, before: true},
	} {
		var parts []*model.ActivityData
		for i, sport := range tc.sports {
			parts = append(parts, &model.ActivityData{SportType: sport, ImportGearIDs: tc.assigned[i], ImportGearUnavailable: len(tc.assigned[i]) == 0 && len(tc.want[i]) > 0})
		}
		if rest, open := AssignRecordedGear(parts, tc.gears, !tc.unsure, !tc.before); open != tc.result || !slices.Equal(rest, tc.rest) {
			t.Errorf("%s: open = %v, rest %q", name, open, rest)
		}
		for i, part := range parts {
			if !slices.Equal(part.ImportGearIDs, tc.want[i]) || !slices.Equal(part.ImportGearCandidates, tc.open[i]) || part.ImportGearUnavailable != (len(tc.open[i]) > 0) {
				t.Errorf("%s, part %d: %q, candidates %q", name, i+1, part.ImportGearIDs, part.ImportGearCandidates)
			}
		}
	}
}
