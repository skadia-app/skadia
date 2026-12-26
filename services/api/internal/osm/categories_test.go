package osm

import (
	"maps"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/osm/osmtest"
)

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
		name := id
		if id == "summits" {
			name = "peaks"
		}
		want := "SKADIA_IMPORT_" + strings.ToUpper(name)
		if flags := categoryEnvVars[id]; len(flags) != 1 || flags[0] != want {
			t.Errorf("category %q switches = %v, want %s", id, flags, want)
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

// Most categories select the identically named table. Other categories
// share a destination or write several tables together.
func categoryTargets(id string) []string {
	switch id {
	case "summits", "passes", "settlements", "gastronomy", "accommodation", "infrastructure",
		"transport", "viewpoints", "shops", "sport", "camping", "information", "landmarks", "religion", "wind_turbines":
		return []string{"osm_pois"}
	case "ferries", "climbing":
		return []string{"osm_ways"}
	case "waterways":
		return []string{"osm_waters", "osm_waterways"}
	case "pistes":
		return []string{"osm_piste_areas", "osm_pistes"}
	case "routes":
		return []string{"osm_route_way_members", "osm_routes"}
	default:
		return []string{"osm_" + id}
	}
}

func TestImportCategoriesCoverTables(t *testing.T) {
	selected := map[string]bool{}
	for _, id := range CategoryIDs() {
		for _, name := range categoryTargets(id) {
			selected[name] = true
		}
	}
	// The merge records ownership independently of category selection.
	osmtest.CheckImportTables(t, slices.Collect(maps.Keys(selected)), "osm_way_regions", "osm_route_regions")
}

func TestImportCategoryLuaTargets(t *testing.T) {
	lua, err := exec.LookPath("lua5.4")
	if err != nil {
		if os.Getenv("SKADIA_REQUIRE_OSM_TOOLS") == "1" {
			t.Fatal(err)
		}
		t.Skip(err)
	}
	ids := CategoryIDs()
	args := []string{"testdata/import_cases.lua", "--tables"}
	for _, id := range ids {
		args = append(args, categoryEnvVars[id]...)
	}
	out, err := exec.CommandContext(t.Context(), lua, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("run import callbacks: %v\n%s", err, out)
	}
	lines := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
	if len(lines) != len(ids) {
		t.Fatalf("got %d switch results for %d categories", len(lines), len(ids))
	}
	for i, id := range ids {
		if want := categoryTargets(id); !slices.Equal(strings.Fields(lines[i]), want) {
			t.Errorf("category %s (%v) wrote to %q, want %v", id, categoryEnvVars[id], lines[i], want)
		}
	}
}
