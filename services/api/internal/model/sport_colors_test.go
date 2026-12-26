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
