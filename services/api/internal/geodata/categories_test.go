package geodata

import (
	"errors"
	"slices"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/osm"
)

func TestCategoriesComparisonWithAll(t *testing.T) {
	all := osm.CategoryIDs()
	without := slices.DeleteFunc(slices.Clone(all), func(c string) bool { return c == "railways" || c == "wind_turbines" })

	if !SameCategories([]string{}, nil) {
		t.Error("'{}' differs from nil")
	}
	if !SameCategories([]string{}, all) {
		t.Error("'{}' differs from the full list")
	}
	reversed := slices.Clone(all)
	slices.Reverse(reversed)
	if !SameCategories(reversed, []string{}) {
		t.Error("order matters")
	}
	if SameCategories([]string{}, without) {
		t.Error("'{}' equals a list without two categories")
	}
	if SameCategories([]string{"ways"}, []string{"ways", "routes"}) {
		t.Error("different subsets compare equal")
	}
	if got := EffectiveCategories(nil); !slices.Equal(got, all) {
		t.Errorf("EffectiveCategories('{}') = %v", got)
	}
	if got := EffectiveCategories([]string{"routes", "ways", "gone"}); !slices.Equal(got, []string{"ways", "routes"}) {
		t.Errorf("EffectiveCategories(subset) = %v", got)
	}
	if !HasCategory(nil, "ways") || HasCategory([]string{"routes"}, "ways") {
		t.Error("HasCategory")
	}
}

func TestNormalizeCategories(t *testing.T) {
	got, err := NormalizeCategories(nil)
	if err != nil || got == nil || len(got) != 0 {
		t.Fatalf("nil = %v, %v", got, err)
	}
	got, err = NormalizeCategories([]string{"routes", "ways"})
	if err != nil || !slices.Equal(got, []string{"ways", "routes"}) {
		t.Fatalf("subset = %v, %v", got, err)
	}
	// Every category, in any order, is stored as "all".
	full := osm.CategoryIDs()
	slices.Reverse(full)
	got, err = NormalizeCategories(full)
	if err != nil || got == nil || len(got) != 0 {
		t.Fatalf("full list = %v, %v; want '{}'", got, err)
	}
	var ce *CategoryError
	if _, err := NormalizeCategories([]string{"ways", "nope"}); !errors.As(err, &ce) || ce.Code != CodeUnknownCategory {
		t.Errorf("unknown = %v", err)
	}
	if _, err := NormalizeCategories([]string{"ways", "ways"}); !errors.As(err, &ce) || ce.Code != CodeDuplicateCategory {
		t.Errorf("duplicate = %v", err)
	}
}

func TestCategoryUsesAndImpacts(t *testing.T) {
	for _, u := range CategoryUses() {
		for _, c := range u.Categories {
			if !osm.IsCategory(c) {
				t.Errorf("use %s names unknown category %q", u.Key, c)
			}
		}
		if u.Feature != "" && !u.Feature.Valid() {
			t.Errorf("use %s names unknown feature", u.Key)
		}
	}
	if got := CategoryImpacts(nil, AllFeatures); len(got) != 0 {
		t.Errorf("all categories impact %v", got)
	}
	got := CategoryImpacts([]string{"ways", "summits"}, []Feature{FeatureOSMData, FeatureRoutingBRouter, FeatureCoverage})
	want := []CategoryImpact{
		{Use: string(FeatureCoverage), Missing: []string{"settlements", "transport", "sport", "waterways", "forests", "boundaries", "landuse", "railways", "wind_turbines"}},
		{Use: UseSummitCollection, Missing: []string{"passes"}},
	}
	if len(got) != len(want) {
		t.Fatalf("impacts = %+v", got)
	}
	for i := range want {
		if got[i].Use != want[i].Use || !slices.Equal(got[i].Missing, want[i].Missing) {
			t.Errorf("impact %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestAdoptCategories(t *testing.T) {
	all := osm.CategoryIDs()
	if got := adoptCategories(nil); got == nil || len(got) != 0 {
		t.Fatalf("empty = %v", got)
	}
	if got := adoptCategories(append(slices.Clone(all), "gone")); len(got) != 0 {
		t.Fatalf("full legacy list = %v, want '{}'", got)
	}
	if got := adoptCategories([]string{"routes", "gone", "ways"}); !slices.Equal(got, []string{"ways", "routes"}) {
		t.Fatalf("subset = %v", got)
	}
	// Nothing known: the explicit list stays, it must not become "all".
	got := adoptCategories([]string{"gone", "old", "gone"})
	if !slices.Equal(got, []string{"gone", "old"}) || !CategoriesUnknown(got) {
		t.Fatalf("unknown list = %v", got)
	}
}

func TestCategoriesUnknown(t *testing.T) {
	if CategoriesUnknown(nil) || CategoriesUnknown([]string{}) {
		t.Error("'{}' is all categories")
	}
	if CategoriesUnknown([]string{"ways", "gone"}) {
		t.Error("a list with a known category")
	}
	if !CategoriesUnknown([]string{"gone"}) {
		t.Error("a list without a known category")
	}
}
