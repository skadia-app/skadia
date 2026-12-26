package coverage

import (
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/osm/osmtest"
)

func TestCoverageTileSourcesCoverImportTables(t *testing.T) {
	var names []string
	for _, source := range coverageTileSources {
		names = append(names, source.table)
	}
	// Route membership, winter sports and ice/wetland features do not
	// contribute to any of the coverage grids.
	osmtest.CheckImportTables(t, names,
		"osm_way_regions", "osm_route_regions", "osm_routes", "osm_route_way_members",
		"osm_lifts", "osm_pistes", "osm_piste_areas", "osm_glaciers", "osm_wetlands")
}
