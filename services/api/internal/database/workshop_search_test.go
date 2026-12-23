package database

import (
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/gear"
)

func TestWorkshopMultilingualCatalogSearch(t *testing.T) {
	catalog, err := gear.MergePersonalCatalog(gear.Schema, gear.PersonalCatalog{})
	if err != nil {
		t.Fatal(err)
	}
	s := workshopSnapshot{catalog: catalog, zone: "UTC", items: []WorkshopItem{
		{Target: workshopPart("1"), TypeKey: "bike.rim_tape", Name: "A"},
		{Target: workshopPart("2"), TypeKey: "bike.rim_tape", Name: "B"},
		{Target: workshopPart("3"), TypeKey: "bike.chain", Name: "C"},
	}}
	for _, term := range []string{"dICHTband", "Felgenband", "Tubeless tape", "Fond de jante", "Nastro tubeless", "Cinta tubeless"} {
		view, err := s.view(WorkshopQuery{Search: term, Limit: 1}, time.Now())
		if err != nil || len(view.Items) != 1 || view.Counts.Items != 2 || view.NextCursor == "" {
			t.Fatalf("term %q count %d page %d: %v", term, view.Counts.Items, len(view.Items), err)
		}
	}
}
