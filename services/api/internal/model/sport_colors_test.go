package model

import (
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/sport"
)

func TestSportColorsTaxonomyAndRemoval(t *testing.T) {
	colors := map[string]any{}
	for _, category := range sport.AllCategories() {
		colors["category:"+category.Key] = "#001122"
	}
	for _, def := range sport.AllSports() {
		colors[def.SportType] = "#aBc123"
	}
	if err := ValidateSportColors(colors, false); err != nil {
		t.Fatalf("complete palette: %v", err)
	}
	colors["cycling"] = nil
	if err := ValidateSportColors(colors, true); err != nil {
		t.Fatalf("remove one sport: %v", err)
	}
	if err := ValidateSportColors(colors, false); err == nil {
		t.Fatal("snapshot accepted a removal marker")
	}
}

func TestSportColorsSubTypeKeys(t *testing.T) {
	colors := map[string]any{}
	for _, def := range sport.AllSports() {
		for subType := range def.SubTypes {
			colors[def.SportType+":"+subType] = "#001122"
		}
	}
	if err := ValidateSportColors(colors, false); err != nil {
		t.Fatalf("every subtype of the taxonomy: %v", err)
	}
	for _, key := range []string{
		"cycling:", "cycling:not_a_subtype", "not_a_sport:road", "running:road:extra",
		"category:bike:road", ":road",
	} {
		if err := ValidateSportColors(map[string]any{key: "#001122"}, true); err == nil {
			t.Errorf("accepted key %q", key)
		}
	}
}
