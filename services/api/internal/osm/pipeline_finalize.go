package osm

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/osm/osmtables"
)

// finalizeRegionImport refreshes statistics and derived geometry state.
// Maintenance failures are logged without failing the import.
func (p *Pipeline) finalizeRegionImport(ctx context.Context, regionID string, reporter ProgressReporter) {
	// === Phase 5: ANALYZE affected tables ===
	// [I4] Without ANALYZE the query planner uses stale statistics -> bad query plans
	reporter.SetPhase("analyze")
	reporter.SetProgress(0)
	tables := osmtables.All()
	for i, table := range tables {
		if _, err := p.Pool.Exec(dbaccount.MapStructure(ctx), "ANALYZE "+table.Name); err != nil {
			slog.Warn("osm import: analyze failed", "table", table.Name, "error", err)
		}
		reporter.SetProgress(int64(i + 1))
	}

	// Validate polygon geometries once instead of during each enrichment join.
	slog.Info("osm import: validating polygon geometries")
	for _, table := range tables {
		if !table.ValidateArea {
			continue
		}
		_, err := p.Pool.Exec(ctx, fmt.Sprintf(
			"UPDATE %s SET geom = "+makeValidArea+" WHERE "+invalidArea+" AND source_region = $1", table.Name), regionID)
		if err != nil {
			slog.Warn("osm import: ST_MakeValid failed (non-fatal)", "table", table.Name, "error", err)
		}
	}

	// The merge and the geometry validation rewrote osm_boundaries rows of
	// this region; index them (only rows without a current index row).
	p.refreshCountryBoundaryIndex(ctx, regionID)
}
