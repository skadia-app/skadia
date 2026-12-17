package osm

import (
	"context"
	"fmt"
	"log/slog"
)

// finalizeRegionImport refreshes statistics and derived geometry state.
// Maintenance failures are logged without failing the import.
func (p *Pipeline) finalizeRegionImport(ctx context.Context, regionID string, reporter ProgressReporter) {
	// === Phase 5: ANALYZE affected tables ===
	// [I4] Without ANALYZE the query planner uses stale statistics -> bad query plans
	reporter.SetPhase("analyze")
	reporter.SetProgress(0)
	analyzeTables := []string{
		"osm_ways", "osm_pois", "osm_forests", "osm_boundaries", "osm_landuse",
		"osm_railways", "osm_waterways", "osm_waters", "osm_glaciers",
		"osm_wetlands", "osm_pistes", "osm_piste_areas", "osm_lifts",
		"osm_routes", "osm_way_regions", "osm_route_regions", "osm_route_way_members",
	}
	for i, table := range analyzeTables {
		if _, err := p.Pool.Exec(ctx, "ANALYZE "+table); err != nil {
			slog.Warn("osm import: analyze failed", "table", table, "error", err)
		}
		reporter.SetProgress(int64(i + 1))
	}

	// Validate polygon geometries once instead of during each enrichment join.
	slog.Info("osm import: validating polygon geometries")
	for _, table := range []string{"osm_forests", "osm_boundaries", "osm_landuse", "osm_waters", "osm_wetlands", "osm_glaciers", "osm_piste_areas"} {
		_, err := p.Pool.Exec(ctx, fmt.Sprintf(
			"UPDATE %s SET geom = ST_MakeValid(geom) WHERE NOT ST_IsValid(geom) AND source_region = $1", table), regionID)
		if err != nil {
			slog.Warn("osm import: ST_MakeValid failed (non-fatal)", "table", table, "error", err)
		}
	}

	// The merge and the geometry validation rewrote osm_boundaries rows of
	// this region; index them (only rows without a current index row).
	p.refreshCountryBoundaryIndex(ctx, regionID)
}
