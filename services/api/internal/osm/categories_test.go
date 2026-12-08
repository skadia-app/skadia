package osm

import "testing"

func TestCategoryIDsCoverPipelineMappings(t *testing.T) {
	ids := CategoryIDs()
	seen := map[string]bool{}
	for _, id := range ids {
		if seen[id] {
			t.Fatalf("duplicate category %q", id)
		}
		seen[id] = true
	}
	for id := range categoryEnvVars {
		if !IsCategory(id) {
			t.Errorf("import category %q missing from CategoryIDs", id)
		}
	}
	for _, id := range ids {
		if _, ok := categoryEnvVars[id]; !ok {
			t.Errorf("category %q has no import switch", id)
		}
	}
	ids[0] = "changed"
	if CategoryIDs()[0] == "changed" {
		t.Fatal("CategoryIDs returned the shared slice")
	}
	if IsCategory("unknown") {
		t.Fatal("IsCategory accepted an unknown id")
	}
}
