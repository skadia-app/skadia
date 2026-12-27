// services/api/internal/osm/enrichment.go
package osm

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/osm/coverage"
	"github.com/skadia-app/skadia/services/api/internal/osm/osmtables"
)

// validWKTRe validates that a WKT string is a safe POLYGON (defense in depth against SQL injection).
var validWKTRe = regexp.MustCompile(`^POLYGON\(\([0-9\s.,eE+-]+\)\)$`)

// ErrEmptyEnrichmentExtent is returned by RunSpatialEnrichmentOpts with
// NoGlobalFallback when the region filter selects no ways (or is empty): the
// enrichment would otherwise run over every way in the database.
var ErrEmptyEnrichmentExtent = errors.New("enrichment: region has no ways; refusing global enrichment")

// SpatialEnrichmentOptions tunes RunSpatialEnrichmentOpts.
type SpatialEnrichmentOptions struct {
	// NoGlobalFallback turns the fallback to a global enrichment (all ways)
	// into ErrEmptyEnrichmentExtent: an empty region filter, a region without
	// ways and an unusable extent are errors.
	NoGlobalFallback bool
	// Extent, when set, is the extent of the enrichment instead of the
	// expanded extent of the regions' ways: the ways intersecting it. A
	// rectangle area passes its rectangle with a margin.
	Extent *ExtractBBox
}

// RunSpatialEnrichment runs all enrichment sub-phases on osm_ways using direct polygon joins.
// Must be called BEFORE intersection splitting (enrichment values are inherited by split segments).
// regionFilter: "" = global (all ways), "germany" = only DE + 50km buffer,
// "germany,austria" = union of both + buffer.
// Reports progress in ways for database coverage writes or as one route step otherwise.
//
// When the extent of the regions cannot be computed (no ways) it enriches
// globally; RunSpatialEnrichmentOpts with NoGlobalFallback refuses instead.
func RunSpatialEnrichment(ctx context.Context, pool *pgxpool.Pool, regionFilter string, progressFn func(current, total int64)) error {
	return RunSpatialEnrichmentOpts(ctx, pool, regionFilter, SpatialEnrichmentOptions{}, progressFn)
}

// enrichmentBBoxClause returns the SQL clause restricting osm_ways w to
// opts.Extent, else to the expanded extent of the regions' ways ("" =
// global).
func enrichmentBBoxClause(ctx context.Context, pool *pgxpool.Pool, regionFilter string, opts SpatialEnrichmentOptions) (string, error) {
	if e := opts.Extent; e != nil {
		vals := []float64{e.MinLon, e.MinLat, e.MaxLon, e.MaxLat}
		if slices.ContainsFunc(vals, func(v float64) bool { return math.IsNaN(v) || math.IsInf(v, 0) }) ||
			e.MinLon >= e.MaxLon || e.MinLat >= e.MaxLat {
			return "", fmt.Errorf("%w (invalid extent %s)", ErrEmptyEnrichmentExtent, e)
		}
		f := func(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }
		wkt := fmt.Sprintf("POLYGON((%[1]s %[2]s,%[3]s %[2]s,%[3]s %[4]s,%[1]s %[4]s,%[1]s %[2]s))",
			f(e.MinLon), f(e.MinLat), f(e.MaxLon), f(e.MaxLat))
		slog.Info("enrichment: BBox-filtered enrichment active", "regions", regionFilter, "bbox", wkt)
		return fmt.Sprintf(` AND ST_Intersects(w.geom, ST_GeomFromText('%s', 4326))`, wkt), nil
	}
	if regionFilter == "" {
		if opts.NoGlobalFallback {
			return "", ErrEmptyEnrichmentExtent
		}
		return "", nil
	}
	regions := strings.Split(regionFilter, ",")
	for i := range regions {
		regions[i] = strings.TrimSpace(regions[i])
	}
	var bboxWKT *string
	err := pool.QueryRow(ctx, `
		SELECT ST_AsText(ST_Expand(
			(SELECT ST_Extent(w.geom) FROM osm_ways w
			 JOIN osm_way_regions wr ON w.osm_id = wr.osm_id
			 WHERE wr.region_id = ANY($1::text[])
			   AND w.`+nonFerry+`), 0.5))`,
		regions).Scan(&bboxWKT)
	switch {
	case err != nil && opts.NoGlobalFallback:
		return "", fmt.Errorf("enrichment: compute extent of %s: %w", regionFilter, err)
	case err != nil || bboxWKT == nil || *bboxWKT == "":
		if opts.NoGlobalFallback {
			return "", fmt.Errorf("%w (regions %s)", ErrEmptyEnrichmentExtent, regionFilter)
		}
		slog.Warn("enrichment: BBox computation failed, falling back to global", "regions", regionFilter, "error", err)
		return "", nil
	case !validWKTRe.MatchString(*bboxWKT):
		if opts.NoGlobalFallback {
			return "", fmt.Errorf("%w (invalid extent %q)", ErrEmptyEnrichmentExtent, *bboxWKT)
		}
		slog.Warn("enrichment: invalid BBox WKT, falling back to global", "wkt", *bboxWKT)
		return "", nil
	}
	slog.Info("enrichment: BBox-filtered enrichment active", "regions", regionFilter, "bbox", *bboxWKT)
	return fmt.Sprintf(` AND ST_Intersects(w.geom, ST_GeomFromText('%s', 4326))`, *bboxWKT), nil
}

// Keep completed coverage chunks on resume. A failed probe must never
// be mistaken for an empty region and trigger a reset.
func prepareCoverageWrites(ctx context.Context, pool *pgxpool.Pool, bboxClause string) (int64, error) {
	var resume bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM osm_ways w
		WHERE w.highway IS NOT NULL AND w.forest_pct IS NOT NULL`+bboxClause+`)`).Scan(&resume); err != nil {
		return 0, fmt.Errorf("enrichment: check coverage progress: %w", err)
	}
	if !resume {
		if _, err := pool.Exec(ctx, `UPDATE osm_ways w SET forest_pct = NULL, protected_area = NULL,
			landuse_class = NULL, noise_score = NULL, traffic_class = NULL,
			urbanization = NULL, river_proximity = NULL
			WHERE w.highway IS NOT NULL AND NOT (ROW(w.forest_pct, w.protected_area,
				w.landuse_class, w.noise_score, w.traffic_class, w.urbanization, w.river_proximity) IS NULL)`+bboxClause); err != nil {
			return 0, fmt.Errorf("enrichment: reset columns: %w", err)
		}
	}
	var total int64
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM osm_ways w
		WHERE w.highway IS NOT NULL AND (w.forest_pct IS NULL OR w.traffic_class IS NULL)`+bboxClause).Scan(&total); err != nil {
		return 0, fmt.Errorf("enrichment: count remaining ways: %w", err)
	}
	return max(1, total), nil
}

// RunSpatialEnrichmentOpts is RunSpatialEnrichment with options.
func RunSpatialEnrichmentOpts(ctx context.Context, pool *pgxpool.Pool, regionFilter string,
	opts SpatialEnrichmentOptions, progressFn func(current, total int64)) error {
	// Build BBox clause from region filter.
	// Used to restrict the reset + all enrichment sub-functions to the affected area only.
	bboxClause, err := enrichmentBBoxClause(ctx, pool, regionFilter, opts)
	if err != nil {
		return err
	}

	// Without database coverage writes, route membership is the only step.
	// Counting or clearing coverage columns would scan every way for no work.
	totalWays := int64(1)
	writeCoverageToDB := os.Getenv("SKADIA_WRITE_COVERAGE_TO_DB") == "true"
	if writeCoverageToDB {
		totalWays, err = prepareCoverageWrites(ctx, pool, bboxClause)
		if err != nil {
			return err
		}
	}
	if progressFn != nil {
		progressFn(0, totalWays)
	}

	if writeCoverageToDB {
		halfTotal := totalWays / 2
		if err := coverage.RunCoverageEnrichment(ctx, pool, bboxClause, 4, func(done, total int) {
			if total > 0 && progressFn != nil {
				progressFn(int64(done)*halfTotal/int64(total), totalWays)
			}
		}); err != nil {
			return fmt.Errorf("enrichment phase 1 (coverage): %w", err)
		}
	}

	// Route membership is independent of database coverage writes.
	// traffic_class is now computed by the Coverage Layer (coverage/traffic.go).
	slog.Info("enrichment: phase 2 — SQL-based enrichment")
	phase2Steps := []struct {
		name string
		fn   func(context.Context, *pgxpool.Pool) error
	}{
		{"route_membership", func(ctx context.Context, p *pgxpool.Pool) error {
			return EnrichRouteMembership(ctx, p, bboxClause)
		}},
	}
	for _, step := range phase2Steps {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("enrichment cancelled before %s: %w", step.name, err)
		}
		slog.Info("enrichment: step starting", "step", step.name)
		if err := step.fn(ctx, pool); err != nil {
			if strings.Contains(err.Error(), "XX001") {
				slog.Warn("enrichment: corrupted page detected, attempting auto-repair", "step", step.name, "error", err)
				if repairErr := repairEnrichmentTables(ctx, pool); repairErr != nil {
					slog.Error("enrichment: auto-repair failed", "error", repairErr)
					return fmt.Errorf("enrichment step %s (corrupt + repair failed): %w", step.name, err)
				}
				// Retry once after repair
				slog.Info("enrichment: retrying step after repair", "step", step.name)
				if err := step.fn(ctx, pool); err != nil {
					return fmt.Errorf("enrichment step %s (after repair): %w", step.name, err)
				}
			} else {
				return fmt.Errorf("enrichment step %s: %w", step.name, err)
			}
		}
		slog.Info("enrichment: step complete", "step", step.name)
	}

	// === Final ANALYZE ===
	if _, err := pool.Exec(ctx, "ANALYZE osm_ways"); err != nil {
		slog.Warn("enrichment: final ANALYZE failed", "error", err)
	}
	if progressFn != nil {
		progressFn(totalWays, totalWays)
	}

	slog.Info("enrichment: all phases complete")
	return nil
}

func routeWorkMem(sharedBytes int64) string {
	if sharedBytes <= 0 {
		return ""
	}
	mb := min(128, max(32, sharedBytes/32/mib))
	return fmt.Sprintf("SET LOCAL work_mem = '%dMB';", mb)
}

// EnrichRouteMembership sets is_cycleroute/is_hikeroute flags with network level
// on osm_ways by joining through the osm_route_way_members junction table
// (populated by the Lua import script) and osm_routes.
func EnrichRouteMembership(ctx context.Context, pool *pgxpool.Pool, bboxClause string) error {
	slog.Info("enrichment: starting route_membership")

	// A timed-out settings query can close its connection. Let the pool
	// replace it before acquiring the session for the actual updates.
	tuning := routeWorkMem(readPGSettings(ctx, pool).PGSharedBuffersBytes)
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("enrichment route_membership: acquire conn: %w", err)
	}
	defer conn.Release()

	// Each argument-free Exec sends one simple query. SET LOCAL lasts only
	// for that query's implicit transaction, including on error or cancel.
	// Keep orphan cleanup and the update in separate transactions.
	// Clean up orphan members (way_osm_ids not in osm_ways due to tag filtering).
	// Uses LEFT JOIN instead of NOT EXISTS — PostgreSQL can hash-join which is
	// faster than nested-loop NOT EXISTS on large tables.
	tag, err := conn.Exec(ctx, tuning+`
		DELETE FROM osm_route_way_members m
		USING (
			SELECT m2.route_osm_id, m2.way_osm_id FROM osm_route_way_members m2
			LEFT JOIN osm_ways w ON w.osm_id = m2.way_osm_id
			WHERE w.osm_id IS NULL
		) orphans
		WHERE m.route_osm_id = orphans.route_osm_id AND m.way_osm_id = orphans.way_osm_id`)
	if err != nil {
		slog.Warn("enrichment: cleanup orphan route members failed", "error", err)
	} else if tag.RowsAffected() > 0 {
		slog.Info("enrichment: cleaned orphan route members", "deleted", tag.RowsAffected())
	}

	// Include previous members so removing the last route clears the flag.
	// Membership and network are independent: an unranked route still counts.
	previous := `UNION ALL
			SELECT w.osm_id, '', NULL FROM osm_ways w
			WHERE (w.is_cycleroute OR w.is_hikeroute OR w.cycleroute_network IS NOT NULL
				OR w.hikeroute_network IS NOT NULL)` + bboxClause
	_, err = conn.Exec(ctx, tuning+`
		WITH best AS (`+routeFlags("", previous)+`)
		UPDATE osm_ways w SET is_cycleroute = b.cycle, cycleroute_network = b.cycle_net,
			is_hikeroute = b.hike, hikeroute_network = b.hike_net
		FROM best b
		WHERE w.osm_id = b.way_osm_id
		  AND (w.is_cycleroute, w.cycleroute_network, w.is_hikeroute, w.hikeroute_network)
			IS DISTINCT FROM (b.cycle, b.cycle_net, b.hike, b.hike_net)`+bboxClause)
	if err != nil {
		return fmt.Errorf("enrichment route_membership: update: %w", err)
	}
	slog.Info("enrichment: route_membership complete")
	return nil
}

// repairEnrichmentTables attempts auto-repair on tables used by enrichment Phase 2.
// Called when a XX001 (corrupted page) error is detected.
// First tries REINDEX on all involved tables (most common: corrupted GIST index).
// A table that still cannot be read in full afterwards gets the copy-based
// table repair (repairCorruptedTable).
func repairEnrichmentTables(ctx context.Context, pool *pgxpool.Pool) error {
	tables := append(osmtables.Names(osmtables.ViaJunction), osmtables.Names(osmtables.ViaRoute)...)

	// Step 1: REINDEX — most XX001 errors are corrupted indexes, not table data.
	for _, table := range tables {
		slog.Info("enrichment: reindexing table", "table", table)
		if _, err := pool.Exec(ctx, "REINDEX TABLE "+table); err != nil {
			slog.Warn("enrichment: reindex failed (non-fatal)", "table", table, "error", err)
		}
	}

	// Step 2: table repair for the non-osm_ways tables (osm_ways is too
	// large to copy), only when a full read still fails after the REINDEX.
	for _, table := range tables {
		if table == "osm_ways" {
			continue
		}
		var rows int64
		probeErr := pool.QueryRow(ctx, "SELECT count(*) FROM "+table).Scan(&rows)
		if probeErr == nil {
			continue
		}
		if !isCorruptionError(probeErr) {
			slog.Warn("enrichment: table probe failed, not repaired", "table", table, "error", probeErr)
			continue
		}
		slog.Warn("enrichment: table still unreadable after REINDEX, repairing", "table", table, "error", probeErr)
		before, after, err := repairCorruptedTable(ctx, pool, table)
		if err != nil {
			slog.Warn("enrichment: table repair failed (non-fatal)", "table", table, "error", err)
			continue
		}
		if before != after {
			slog.Warn("enrichment: table repaired with data loss",
				"table", table, "rows_before", before, "rows_after", after)
		}
	}
	return nil
}

const nonFerry = "highway <> 'ferry'"

// The refresh also considers previous memberships, so it clears removed
// flags. A first import only needs the rows in the staging schema.
func routeFlags(schema, previous string) string {
	if schema != "" {
		schema += "."
	}
	memberships := `SELECT m.way_osm_id, r.route, r.network
			FROM ` + schema + `osm_route_way_members m
			JOIN ` + schema + `osm_routes r ON r.osm_id = m.route_osm_id
			WHERE r.route IN ('bicycle', 'hiking', 'foot') ` + previous
	return `SELECT way_osm_id,
				bool_or(route = 'bicycle') AS cycle,
				bool_or(route IN ('hiking', 'foot')) AS hike,
				(ARRAY['icn','ncn','rcn','lcn'])[min(array_position(ARRAY['icn','ncn','rcn','lcn'], network))
					FILTER (WHERE route = 'bicycle')] AS cycle_net,
				(ARRAY['iwn','nwn','rwn','lwn'])[min(array_position(ARRAY['iwn','nwn','rwn','lwn'], network))
					FILTER (WHERE route IN ('hiking','foot'))] AS hike_net
			FROM (` + memberships + `) memberships GROUP BY way_osm_id`
}
