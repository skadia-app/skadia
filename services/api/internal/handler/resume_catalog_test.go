package handler

import (
	"maps"
	"testing"
)

func TestLegacyResumeCatalogMetadata(t *testing.T) {
	// Verify the existing resume declarations without loading or running jobs.
	want := map[string]bool{
		"segment_recompute":       false,
		"recalc_best_efforts":     true,
		"recalc_best_efforts_all": true,

		"backfill_activity_countries":   false,
		"backfill_activity_enrichments": false,
	}
	got := make(map[string]bool, len(legacyResumeCatalog))
	for kind, definition := range legacyResumeCatalog {
		got[kind] = definition.requiresBestEfforts
		if definition.resume == nil {
			t.Errorf("job %q has no resume function", kind)
		}
	}
	if !maps.Equal(got, want) {
		t.Errorf("resume types and requirements = %v, want %v", got, want)
	}
}
