package geodata

import (
	"fmt"
	"slices"

	"github.com/skadia-app/skadia/services/api/internal/osm"
)

// Categories of an area: geo_areas.categories stores either '{}' — every
// category the running version knows — or an explicit subset (an expert
// option). Pipeline calls always receive the expanded list.

// AllCategories returns every import category of this version in the
// canonical order.
func AllCategories() []string { return osm.CategoryIDs() }

// EffectiveCategories expands a stored category list: an empty list means
// every category of this version. An explicit list is returned in canonical
// order without categories this version no longer knows.
func EffectiveCategories(stored []string) []string {
	all := osm.CategoryIDs()
	if len(stored) == 0 {
		return all
	}
	out := make([]string, 0, len(stored))
	for _, c := range all {
		if slices.Contains(stored, c) {
			out = append(out, c)
		}
	}
	return out
}

// CategoriesUnknown reports whether a stored explicit category list names
// no category this version knows: it expands to nothing, which must never be
// passed to the import (an empty list there means everything).
func CategoriesUnknown(stored []string) bool {
	return len(stored) > 0 && len(EffectiveCategories(stored)) == 0
}

// SameCategories reports whether two stored category lists select the same
// effective set ('{}' compared as the full list, order ignored).
func SameCategories(a, b []string) bool {
	return slices.Equal(EffectiveCategories(a), EffectiveCategories(b))
}

// HasCategory reports whether the effective set of stored contains id.
func HasCategory(stored []string, id string) bool {
	return slices.Contains(EffectiveCategories(stored), id)
}

// NormalizeCategories validates a requested category list and returns the
// value to store: nil, empty or every category of this version → '{}' (all,
// so that categories added by later versions are imported too), otherwise
// the list in canonical order. Unknown or repeated ids are rejected.
func NormalizeCategories(req []string) ([]string, error) {
	if len(req) == 0 {
		return []string{}, nil
	}
	seen := make(map[string]bool, len(req))
	for _, c := range req {
		if !osm.IsCategory(c) {
			return nil, &CategoryError{Code: CodeUnknownCategory, Category: c}
		}
		if seen[c] {
			return nil, &CategoryError{Code: CodeDuplicateCategory, Category: c}
		}
		seen[c] = true
	}
	return storedSelection(EffectiveCategories(req)), nil
}

// storedSelection returns the value to store for an effective selection of
// known categories: '{}' when it holds every category of this version.
func storedSelection(effective []string) []string {
	if len(effective) == len(AllCategories()) {
		return []string{}
	}
	return effective
}

// Error codes of category validation.
const (
	CodeUnknownCategory   = "unknown_category"
	CodeDuplicateCategory = "duplicate_category"
)

// CategoryError is a rejected category list.
type CategoryError struct {
	Code     string
	Category string
}

func (e *CategoryError) Error() string {
	if e.Code == CodeDuplicateCategory {
		return fmt.Sprintf("category %q named twice", e.Category)
	}
	return fmt.Sprintf("unknown category %q", e.Category)
}

// CategoryUse is something that reads OSM data of certain categories: a
// feature built from the OSM tables or a function of the server. A use whose
// categories are not all selected works with missing data.
type CategoryUse struct {
	Key        string   `json:"key"`               // feature key or UseSummitCollection
	Feature    Feature  `json:"feature,omitempty"` // set when the use is a feature
	Categories []string `json:"categories"`
}

// UseSummitCollection is the summit collection (summits and passes of
// activities and the summit map layer).
const UseSummitCollection = "summit_collection"

// categoryUses is the one mapping table from uses to the categories they
// read (coverage builder and routing tile builder queries, summit lookups).
var categoryUses = []CategoryUse{
	{Key: string(FeatureRoutingBadRouter), Feature: FeatureRoutingBadRouter, Categories: []string{"ways", "routes"}},
	{Key: string(FeatureCoverage), Feature: FeatureCoverage, Categories: []string{
		"ways", "waterways", "forests", "landuse", "boundaries", "settlements", "railways", "transport", "sport", "wind_turbines",
	}},
	{Key: UseSummitCollection, Categories: []string{"summits", "passes"}},
}

// CategoryUses returns the mapping table from uses to categories.
func CategoryUses() []CategoryUse {
	out := make([]CategoryUse, len(categoryUses))
	for i, u := range categoryUses {
		u.Categories = slices.Clone(u.Categories)
		out[i] = u
	}
	return out
}

// CategoryImpact names a use that a category selection leaves without some
// of its data.
type CategoryImpact struct {
	Use     string   `json:"use"`
	Missing []string `json:"missing"`
}

// CategoryImpacts returns, for a stored category list, every use whose
// categories are not all selected, with the missing categories in canonical
// order. Feature uses are reported only when the feature is in features.
func CategoryImpacts(stored []string, features []Feature) []CategoryImpact {
	eff := EffectiveCategories(stored)
	var out []CategoryImpact
	for _, u := range categoryUses {
		if u.Feature != "" && !slices.Contains(features, u.Feature) {
			continue
		}
		var missing []string
		for _, c := range osm.CategoryIDs() {
			if slices.Contains(u.Categories, c) && !slices.Contains(eff, c) {
				missing = append(missing, c)
			}
		}
		if len(missing) > 0 {
			out = append(out, CategoryImpact{Use: u.Key, Missing: missing})
		}
	}
	return out
}
