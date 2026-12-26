package handler

import (
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/osm/osmtest"
)

func TestOSMStatusCoversImportTables(t *testing.T) {
	var counts osmStatusCounts
	var names []string
	for _, count := range counts.tables() {
		names = append(names, count.table)
	}
	// POIs are counted exactly by category. The status has no separate
	// count for water polygons, region links or route members.
	osmtest.CheckImportTables(t, names, "osm_pois", "osm_waters",
		"osm_way_regions", "osm_route_regions", "osm_route_way_members")
}

func TestOSMDiskUsageCoversImportTables(t *testing.T) {
	var names []string
	for _, table := range osmDiskTables {
		switch table {
		case "osm_import_regions", "enrichment.raster_tiles", "planet_osm_ways", "planet_osm_nodes", "planet_osm_rels":
			// Bookkeeping, raster data and staging are part of disk usage only.
		default:
			names = append(names, table)
		}
	}
	osmtest.CheckImportTables(t, names, "osm_way_regions", "osm_route_regions", "osm_route_way_members")
}
