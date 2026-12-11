// services/api/internal/osm/enrichment.go
package osm

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"math/rand/v2"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/osm/coverage"
)

// validWKTRe validates that a WKT string is a safe POLYGON (defense in depth against SQL injection).
var validWKTRe = regexp.MustCompile(`^POLYGON\(\([0-9\s.,eE+-]+\)\)$`)

const defaultChunkSize int64 = 200000 // way_ids per chunk

// wayIDRange returns the min/max way_id for ways matching "highway IS NOT NULL AND <column> IS NULL".
// bboxClause is an optional SQL fragment (e.g. " AND ST_Intersects(w.geom, ...)") that restricts
// the range to a geographic bbox; pass "" for global (all ways).
// Returns (0, 0) if no matching rows exist.
func wayIDRange(ctx context.Context, conn *pgxpool.Conn, column, bboxClause string) (minID, maxID int64, err error) {
	err = conn.QueryRow(ctx, fmt.Sprintf(
		"SELECT COALESCE(min(way_id),0), COALESCE(max(way_id),0) FROM osm_ways w WHERE w.highway IS NOT NULL AND w.%s IS NULL%s", column, bboxClause),
	).Scan(&minID, &maxID)
	return
}

// chunkedExec runs a parameterized SQL in way_id range chunks.
// The SQL MUST use $1 and $2 as placeholders for the way_id range (lo, hi).
// Additional args can be passed after chunkSize — they become $3, $4, etc.
// Calls progressFn with total affected rows after each chunk.
func chunkedExec(ctx context.Context, conn *pgxpool.Conn, sql string,
	minID, maxID, chunkSize int64, name string, progressFn func(int64), args ...any) (int64, error) {
	var total int64
	for lo := minID; lo <= maxID; lo += chunkSize {
		if ctx.Err() != nil {
			return total, ctx.Err()
		}
		allArgs := append([]any{lo, lo + chunkSize - 1}, args...)
		tag, err := conn.Exec(ctx, sql, allArgs...)
		if err != nil {
			return total, fmt.Errorf("chunk [%d-%d]: %w", lo, lo+chunkSize-1, err)
		}
		affected := tag.RowsAffected()
		total += affected
		if progressFn != nil && affected > 0 {
			progressFn(affected) // delta, not cumulative
		}
	}
	if total > 0 {
		slog.Info("enrichment: chunked step complete", "step", name, "rows", total)
	}
	return total, nil
}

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
// Reports progress via progressFn(current, total) with absolute row counts.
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
			   AND w.highway != 'ferry'), 0.5))`,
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

// RunSpatialEnrichmentOpts is RunSpatialEnrichment with options.
func RunSpatialEnrichmentOpts(ctx context.Context, pool *pgxpool.Pool, regionFilter string,
	opts SpatialEnrichmentOptions, progressFn func(current, total int64)) error {
	// Build BBox clause from region filter.
	// Used to restrict the reset + all enrichment sub-functions to the affected area only.
	bboxClause, err := enrichmentBBoxClause(ctx, pool, regionFilter, opts)
	if err != nil {
		return err
	}

	// Each enrichment sub-function acquires its own pinned connection and applies
	// connection-level work_mem tuning. No top-level tuning connection needed here.

	// Resume support: skip reset if enrichment was interrupted mid-flight.
	// Completed chunks set columns to non-NULL; the reset would destroy that progress.
	// Only reset on fresh start (no enriched ways in the target BBox).
	var alreadyEnriched int
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM osm_ways w
		WHERE w.highway IS NOT NULL AND w.forest_pct IS NOT NULL`+bboxClause).Scan(&alreadyEnriched)
	if alreadyEnriched > 0 {
		slog.Info("enrichment: resuming — skipping column reset", "already_enriched", alreadyEnriched)
	} else {
		slog.Info("enrichment: fresh start — resetting enrichment columns", "region_filter", regionFilter)
		resetSQL := fmt.Sprintf(`UPDATE osm_ways w SET forest_pct = NULL, protected_area = NULL,
			landuse_class = NULL, noise_score = NULL, traffic_class = NULL,
			urbanization = NULL, river_proximity = NULL
			WHERE highway IS NOT NULL%s`, bboxClause)
		if _, err := pool.Exec(ctx, resetSQL); err != nil {
			return fmt.Errorf("enrichment: reset columns: %w", err)
		}
	}

	// Count total ways needing enrichment for progress reporting.
	// Use any NULL column (not just forest_pct) so progress works on resume too.
	var totalWays int64
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM osm_ways w
		WHERE w.highway IS NOT NULL AND (w.forest_pct IS NULL OR w.traffic_class IS NULL)`+bboxClause).Scan(&totalWays)
	slog.Info("enrichment: ways to process", "total", totalWays)
	if progressFn != nil {
		progressFn(0, totalWays)
	}

	// === Phase 1: Coverage Layer — DEPRECATED (default aus) ===
	writeCoverageToDB := os.Getenv("SKADIA_WRITE_COVERAGE_TO_DB") == "true"
	halfTotal := totalWays / 2
	if writeCoverageToDB {
		slog.Info("enrichment: phase 1 — coverage layer (opt-in, writing to DB)")
		if err := coverage.RunCoverageEnrichment(ctx, pool, bboxClause, 4, func(done, total int) {
			if total > 0 && progressFn != nil {
				progressFn(int64(done)*halfTotal/int64(total), totalWays)
			}
		}); err != nil {
			return fmt.Errorf("enrichment phase 1 (coverage): %w", err)
		}
	} else {
		slog.Info("enrichment: phase 1 — SKIPPED (coverage values computed on-the-fly by tile build)")
	}
	_ = halfTotal // used for progress reporting above

	// === Phase 2: SQL-based enrichment (landuse derivation, route membership) ===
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

// EnrichNoiseScore is replaced by coverage.RunCoverageEnrichment (noise grid).
// Kept temporarily for reference; will be removed after E2E validation.
// DEPRECATED: Do not call.
func EnrichNoiseScore(ctx context.Context, pool *pgxpool.Pool, bboxClause string, progressFn func(int64)) error {
	slog.Info("enrichment: starting noise_score")

	conn, err := pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("enrichment noise_score: acquire conn: %w", err)
	}
	defer conn.Release()

	workMemMB := max(min(availableRAMMB()*10/100, 512), 64)
	if _, err := conn.Exec(ctx, fmt.Sprintf("SET work_mem = '%dMB'", workMemMB)); err != nil {
		slog.Warn("enrichment noise_score: SET work_mem failed (non-fatal)", "error", err)
	}

	// BBox filter for noise sources: expand by 0.05° (~5km) to capture sources just outside
	// the enrichment region whose noise buffer reaches into it (max 3000m for aerodromes).
	// Uses bare "geom" (no alias) since noise_sources VIEW queries have no table alias.
	noiseBBoxFilter := ""
	if bboxClause != "" {
		noiseBBoxFilter = strings.Replace(bboxClause, "w.geom", "geom", 1)
		// Expand the bbox slightly to capture noise sources just outside the region
		noiseBBoxFilter = strings.Replace(noiseBBoxFilter, "ST_GeomFromText(", "ST_Expand(ST_GeomFromText(", 1)
		noiseBBoxFilter = strings.Replace(noiseBBoxFilter, ", 4326))", ", 4326), 0.05)", 1)
	}

	// Prüfe ob osm_railways Daten hat
	var railCount int64
	if err := pool.QueryRow(ctx, "SELECT COUNT(*) FROM osm_railways").Scan(&railCount); err != nil {
		slog.Warn("enrichment: osm_railways query failed (table may not exist)", "error", err)
		railCount = 0
	}

	railwaySQL := ""
	if railCount > 0 {
		railwaySQL = `
        UNION ALL
        SELECT geom::geometry, 'railway_heavy', 300, 0.7
        FROM osm_railways WHERE railway = 'rail'` + noiseBBoxFilter + `
        UNION ALL
        SELECT geom::geometry, 'railway_light', 150, 0.4
        FROM osm_railways WHERE railway IN ('light_rail', 'narrow_gauge', 'subway')` + noiseBBoxFilter
	} else {
		slog.Warn("enrichment: osm_railways empty — skipping railway noise sources")
	}

	// Wind turbines
	windSQL := ""
	var windCount int64
	if err := pool.QueryRow(ctx, "SELECT COUNT(*) FROM osm_pois WHERE category = 'wind_turbine'").Scan(&windCount); err == nil && windCount > 0 {
		windSQL = `
        UNION ALL
        SELECT geom::geometry, 'wind_turbine', 800, 0.5
        FROM osm_pois WHERE category = 'wind_turbine'` + noiseBBoxFilter
		slog.Info("enrichment: wind turbines found", "count", windCount)
	}

	// Shooting ranges
	shootingSQL := ""
	var shootingCount int64
	if err := pool.QueryRow(ctx, "SELECT COUNT(*) FROM osm_pois WHERE category = 'shooting_range'").Scan(&shootingCount); err == nil && shootingCount > 0 {
		shootingSQL = `
        UNION ALL
        SELECT geom::geometry, 'shooting_range', 400, 0.4
        FROM osm_pois WHERE category = 'shooting_range'` + noiseBBoxFilter
	}

	// Military areas — polygon directly (distance to nearest edge, not centroid)
	militarySQL := ""
	var militaryCount int64
	if err := pool.QueryRow(ctx, "SELECT COUNT(*) FROM osm_landuse WHERE landuse = 'military'").Scan(&militaryCount); err == nil && militaryCount > 0 {
		militarySQL = `
        UNION ALL
        SELECT geom::geometry, 'military', 500, 0.6
        FROM osm_landuse WHERE landuse = 'military'` + noiseBBoxFilter
	}

	// Vollständiger View inkl. optionaler Railway-Quellen
	viewSQL := `CREATE TEMP VIEW noise_sources AS
    SELECT geom::geometry, 'motorway' AS source_type, 500 AS buffer_m, 1.0::float AS weight
    FROM osm_ways WHERE highway IN ('motorway', 'motorway_link', 'trunk', 'trunk_link')` + noiseBBoxFilter + `
    UNION ALL
    SELECT geom::geometry, 'primary', 200, 0.6
    FROM osm_ways WHERE highway IN ('primary', 'primary_link')` + noiseBBoxFilter + `
    UNION ALL
    SELECT geom::geometry, 'secondary', 100, 0.3
    FROM osm_ways WHERE highway IN ('secondary', 'secondary_link')` + noiseBBoxFilter + `
    UNION ALL
    SELECT geom::geometry, 'aerodrome', 3000, 0.9
    FROM osm_pois WHERE category = 'aerodrome' AND subtype NOT IN ('gliding', 'hang_gliding')` + noiseBBoxFilter + windSQL + shootingSQL + militarySQL + railwaySQL

	if _, err = conn.Exec(ctx, viewSQL); err != nil {
		return fmt.Errorf("enrichment noise_score: create view: %w", err)
	}
	defer conn.Exec(ctx, "DROP VIEW IF EXISTS noise_sources") //nolint:errcheck

	// Calculate noise score (chunked).
	// osm_ways.geom is already SRID 4326 — cast directly to ::geography for meter distances.
	// AND w2.noise_score IS NULL — nur resettete Ways, verhindert Überschreiben nicht-betroffener Regionen.
	minID, maxID, err := wayIDRange(ctx, conn, "noise_score", bboxClause)
	if err != nil || maxID == 0 {
		slog.Info("enrichment: noise_score — no NULL rows, skipping")
		return nil
	}
	slog.Info("enrichment: noise_score way_id range", "min", minID, "max", maxID)

	if _, err := chunkedExec(ctx, conn, `
		UPDATE osm_ways w SET noise_score = sub.score
		FROM (
			SELECT w2.way_id,
				LEAST(100, GREATEST(0, ROUND(MAX(
					n.weight * 100.0 * (1.0 - ST_Distance(
						w2.geom::geography,
						n.geom::geography
					) / n.buffer_m)
				))))::SMALLINT AS score
			FROM osm_ways w2
			JOIN noise_sources n ON ST_DWithin(
				w2.geom::geography,
				n.geom::geography,
				n.buffer_m
			)
			WHERE w2.way_id BETWEEN $1 AND $2
			  AND w2.highway IS NOT NULL AND w2.noise_score IS NULL
			GROUP BY w2.way_id
		) sub
		WHERE w.way_id = sub.way_id
	`, minID, maxID, defaultChunkSize, "noise_score:calculate", progressFn); err != nil {
		return fmt.Errorf("enrichment noise_score: update: %w", err)
	}

	// Default 0 for ways with no nearby noise sources (chunked)
	minID, maxID, _ = wayIDRange(ctx, conn, "noise_score", bboxClause)
	if maxID > 0 {
		if _, err := chunkedExec(ctx, conn, `
			UPDATE osm_ways w SET noise_score = 0
			WHERE w.way_id BETWEEN $1 AND $2
			  AND w.noise_score IS NULL AND w.highway IS NOT NULL
		`, minID, maxID, defaultChunkSize, "noise_score:default", progressFn); err != nil {
			return fmt.Errorf("enrichment noise_score: default: %w", err)
		}
	}

	_, err = pool.Exec(ctx, "ANALYZE osm_ways")
	if err != nil {
		slog.Warn("enrichment: ANALYZE after noise_score failed", "error", err)
	}
	slog.Info("enrichment: noise_score complete")
	return nil
}

// EnrichTrafficClass is replaced by coverage.buildTrafficInputs (traffic grid).
// Kept temporarily for reference; will be removed after E2E validation.
// DEPRECATED: Do not call — traffic_class is now computed by the Coverage Layer.
func EnrichTrafficClass(ctx context.Context, pool *pgxpool.Pool, bboxClause string, progressFn func(int64)) error {
	slog.Info("enrichment: starting traffic_class")

	conn, err := pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("enrichment traffic_class: acquire conn: %w", err)
	}
	defer conn.Release()

	workMemMB := max(min(availableRAMMB()*10/100, 512), 64)
	if _, err := conn.Exec(ctx, fmt.Sprintf("SET work_mem = '%dMB'", workMemMB)); err != nil {
		slog.Warn("enrichment traffic_class: SET work_mem failed (non-fatal)", "error", err)
	}

	defer func() {
		for _, t := range []string{"cities_pop", "industrial_areas", "routing_grid",
			"motorway_density", "highway_density", "populate_factor", "industrial_factor"} {
			conn.Exec(ctx, "DROP TABLE IF EXISTS "+t)
		}
	}()

	// BBox filter for traffic temp tables: use bare "geom" (no alias) for direct table queries.
	// Expand by 0.5° (~55km) for cities (population influence at 50km) and 0.2° (~22km) for industrial.
	trafficBBoxFilter := ""
	trafficBBoxFilterWide := ""   // 0.5° expansion for cities (50km influence range)
	trafficBBoxFilterMedium := "" // 0.2° expansion for industrial areas (20km influence range)
	if bboxClause != "" {
		trafficBBoxFilter = strings.Replace(bboxClause, "w.geom", "geom", 1)
		// Wide expansion for cities (population influence reaches 50km)
		trafficBBoxFilterWide = strings.Replace(trafficBBoxFilter, "ST_GeomFromText(", "ST_Expand(ST_GeomFromText(", 1)
		trafficBBoxFilterWide = strings.Replace(trafficBBoxFilterWide, ", 4326))", ", 4326), 0.5))", 1)
		// Medium expansion for industrial areas (20km influence range)
		trafficBBoxFilterMedium = strings.Replace(trafficBBoxFilter, "ST_GeomFromText(", "ST_Expand(ST_GeomFromText(", 1)
		trafficBBoxFilterMedium = strings.Replace(trafficBBoxFilterMedium, ", 4326))", ", 4326), 0.2))", 1)
	}

	// Grid extent: use bbox-filtered extent when region filter is active, otherwise scan all ways.
	gridExtentSQL := "(SELECT ST_SetSRID(ST_Expand(ST_Extent(geom), 0.45)::geometry, 4326) FROM osm_ways WHERE highway IS NOT NULL)"
	if bboxClause != "" {
		gridExtentSQL = "(SELECT ST_SetSRID(ST_Expand(ST_Extent(w.geom), 0.45)::geometry, 4326) FROM osm_ways w WHERE w.highway IS NOT NULL" + bboxClause + ")"
	}

	steps := []struct {
		name string
		sql  string
	}{
		// osm_pois.geom is SRID 4326 — ST_Y returns latitude in degrees directly
		// Filter to bbox + 0.5° buffer (cities 50km away can influence traffic)
		{"cities_pop", `
			CREATE TEMP TABLE cities_pop AS
			SELECT osm_id, name,
				(tags->>'population')::numeric AS population,
				geom,
				COS(RADIANS(ST_Y(ST_Centroid(geom)))) AS merca_coef
			FROM osm_pois
			WHERE category = 'settlement'
			  AND (tags->>'population') ~ '^\d+$'
			  AND (tags->>'population')::numeric > 200
		` + trafficBBoxFilterWide},
		// Filter to bbox + 0.2° buffer (industrial areas influence at 20km range)
		{"industrial_areas", `
			CREATE TEMP TABLE industrial_areas AS
			SELECT osm_id, geom,
				ST_Area(geom::geography) AS area_m2,
				ST_Centroid(geom) AS centroid
			FROM osm_landuse
			WHERE landuse IN ('industrial', 'retail', 'commercial')
			  AND ST_Area(geom::geography) > 20000
		` + trafficBBoxFilterMedium},
		// SRID 4326: degrees. 0.09 ≈ 10km, 0.45 ≈ 50km at 47°N.
		// Use bbox-filtered extent when available instead of scanning all 30M ways.
		{"routing_grid", `
			CREATE TEMP TABLE routing_grid AS
			SELECT (ST_SquareGrid(0.09,
				` + gridExtentSQL + `
			)).geom
		`},
		// ST_Length via ::geography for accurate meter-based density
		{"motorway_density", `
			CREATE TEMP TABLE motorway_density AS
			SELECT g.geom AS cell,
				COALESCE(SUM(ST_Length(w.geom::geography) / 6430), 0) AS factor
			FROM routing_grid g
			LEFT JOIN osm_ways w ON ST_Intersects(w.geom, g.geom)
			  AND w.highway IN ('motorway', 'motorway_link', 'trunk', 'trunk_link')
			GROUP BY g.geom
		`},
		{"highway_density", `
			CREATE TEMP TABLE highway_density AS
			SELECT g.geom AS cell,
				COALESCE(SUM(ST_Length(w.geom::geography) / 6430), 0) AS factor
			FROM routing_grid g
			LEFT JOIN osm_ways w ON ST_Intersects(w.geom, g.geom)
			  AND w.highway IN ('primary', 'primary_link', 'secondary', 'secondary_link', 'tertiary')
			GROUP BY g.geom
		`},
		// Distance calculations use ::geography directly (geom is already 4326)
		{"populate_factor", `
			CREATE TEMP TABLE populate_factor AS
			SELECT g.geom AS cell,
				COALESCE(SUM(
					c.population * c.merca_coef / NULLIF(ST_Distance(
						ST_Centroid(g.geom)::geography,
						c.geom::geography
					) / 1000.0, 0)
				), 0) AS factor
			FROM routing_grid g
			LEFT JOIN cities_pop c ON ST_DWithin(
				ST_Centroid(g.geom)::geography,
				c.geom::geography, 50000)
			GROUP BY g.geom
		`},
		{"industrial_factor", `
			CREATE TEMP TABLE industrial_factor AS
			SELECT g.geom AS cell,
				COALESCE(SUM(
					i.area_m2 / NULLIF(ST_Distance(
						ST_Centroid(g.geom)::geography,
						i.centroid::geography
					) / 1000.0, 0)
				), 0) AS factor
			FROM routing_grid g
			LEFT JOIN industrial_areas i ON ST_DWithin(
				ST_Centroid(g.geom)::geography,
				i.centroid::geography, 20000)
			GROUP BY g.geom
		`},
		// osm_ways.geom and routing_grid are both 4326 — direct ST_Intersects
		// AND w3.traffic_class IS NULL — nur resettete Ways, verhindert Überschreiben nicht-betroffener Regionen.
		{"classify", `
			UPDATE osm_ways w SET traffic_class = sub.tc
			FROM (
				SELECT inner_q.way_id,
					-- 3 classes to fit the 2-bit packing in EncodeEnrichmentTags (clamp 0-3).
					-- 1=low, 2=medium, 3=high; 0=default for ways without a grid cell match.
					(CASE
						WHEN inner_q.traffic_raw < 6  THEN 1
						WHEN inner_q.traffic_raw < 19 THEN 2
						ELSE 3
					END)::SMALLINT AS tc
				FROM (
					SELECT w3.way_id,
						COALESCE(p.factor, 0) * 0.3
						+ COALESCE(i.factor, 0) * 0.2
						+ COALESCE(md.factor, 0) * 30.0
						+ COALESCE(hd.factor, 0) * 5.0
						AS traffic_raw
					FROM osm_ways w3
					JOIN routing_grid g ON ST_Intersects(w3.geom, g.geom)
					LEFT JOIN populate_factor p ON p.cell = g.geom
					LEFT JOIN industrial_factor i ON i.cell = g.geom
					LEFT JOIN motorway_density md ON md.cell = g.geom
					LEFT JOIN highway_density hd ON hd.cell = g.geom
					WHERE w3.highway IN ('primary','primary_link','secondary','secondary_link','tertiary')
					  AND w3.traffic_class IS NULL
				) inner_q
			) sub
			WHERE w.way_id = sub.way_id
		`},
	}

	// Execute temp table creation steps (global grid data)
	for _, step := range steps {
		if step.name == "classify" {
			break // classify step is chunked separately below
		}
		slog.Info("enrichment: traffic_class step", "step", step.name)
		if _, err := conn.Exec(ctx, step.sql); err != nil {
			return fmt.Errorf("enrichment traffic_class step %s: %w", step.name, err)
		}
	}

	// Classify step — chunked
	minID, maxID, err := wayIDRange(ctx, conn, "traffic_class", bboxClause)
	if err != nil || maxID == 0 {
		slog.Info("enrichment: traffic_class — no NULL rows, skipping classify")
	} else {
		slog.Info("enrichment: traffic_class way_id range", "min", minID, "max", maxID)
		if _, err := chunkedExec(ctx, conn, `
			UPDATE osm_ways w SET traffic_class = sub.tc
			FROM (
				SELECT inner_q.way_id,
					(CASE
						WHEN inner_q.traffic_raw < 6  THEN 1
						WHEN inner_q.traffic_raw < 19 THEN 2
						ELSE 3
					END)::SMALLINT AS tc
				FROM (
					SELECT w3.way_id,
						COALESCE(p.factor, 0) * 0.3
						+ COALESCE(i.factor, 0) * 0.2
						+ COALESCE(md.factor, 0) * 30.0
						+ COALESCE(hd.factor, 0) * 5.0
						AS traffic_raw
					FROM osm_ways w3
					JOIN routing_grid g ON ST_Intersects(w3.geom, g.geom)
					LEFT JOIN populate_factor p ON p.cell = g.geom
					LEFT JOIN industrial_factor i ON i.cell = g.geom
					LEFT JOIN motorway_density md ON md.cell = g.geom
					LEFT JOIN highway_density hd ON hd.cell = g.geom
					WHERE w3.way_id BETWEEN $1 AND $2
					  AND w3.highway IN ('primary','primary_link','secondary','secondary_link','tertiary')
					  AND w3.traffic_class IS NULL
				) inner_q
			) sub
			WHERE w.way_id = sub.way_id
		`, minID, maxID, defaultChunkSize, "traffic_class:classify", progressFn); err != nil {
			return fmt.Errorf("enrichment traffic_class: classify: %w", err)
		}
	}

	// Default 0 for ways not covered by the traffic grid (path, track, footway, etc.) — chunked
	minID, maxID, _ = wayIDRange(ctx, conn, "traffic_class", bboxClause)
	if maxID > 0 {
		if _, err := chunkedExec(ctx, conn, `
			UPDATE osm_ways w SET traffic_class = 0
			WHERE w.way_id BETWEEN $1 AND $2
			  AND w.highway IS NOT NULL AND w.traffic_class IS NULL
		`, minID, maxID, defaultChunkSize, "traffic_class:default", progressFn); err != nil {
			slog.Warn("enrichment: traffic_class null default failed", "error", err)
		}
	}

	_, err = pool.Exec(ctx, "ANALYZE osm_ways")
	if err != nil {
		slog.Warn("enrichment: ANALYZE after traffic_class failed", "error", err)
	}
	slog.Info("enrichment: traffic_class complete")
	return nil
}

// EnrichLanduseClass refines landuse_class after raster sampling:
// derives forest (1) from forest_pct and residential (3) from highway type.
// Raster sampling (SampleLanduse) runs first and sets the primary landuse class;
// this step fills in forest/residential for ways not covered by the landuse raster.
// 0=other, 1=forest, 2=agricultural, 3=residential, 4=industrial, 5=commercial, 6=quarry.
func EnrichLanduseClass(ctx context.Context, pool *pgxpool.Pool, bboxClause string, progressFn func(int64)) error {
	slog.Info("enrichment: starting landuse_class (forest + residential derivation, chunked)")

	conn, err := pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("enrichment landuse_class: acquire conn: %w", err)
	}
	defer conn.Release()

	// Use landuse_class = 0 rows as targets — wayIDRange checks IS NULL,
	// but landuse_class is already set to 0 by EnrichLanduseFromPolygons default step.
	// We need a custom range query for rows where landuse_class = 0.
	var minID, maxID int64
	_ = conn.QueryRow(ctx,
		"SELECT COALESCE(min(way_id),0), COALESCE(max(way_id),0) FROM osm_ways WHERE highway IS NOT NULL AND landuse_class = 0",
	).Scan(&minID, &maxID)
	if maxID == 0 {
		slog.Info("enrichment: landuse_class — no rows with class=0, skipping")
		return nil
	}
	slog.Info("enrichment: landuse_class way_id range", "min", minID, "max", maxID)

	// 1. Forest aus forest_pct ableiten (präziserer 10m-Raster)
	if _, err := chunkedExec(ctx, conn, `
		UPDATE osm_ways w SET landuse_class = 1
		WHERE w.way_id BETWEEN $1 AND $2
		  AND w.highway IS NOT NULL AND w.forest_pct >= 60 AND w.landuse_class = 0
	`, minID, maxID, defaultChunkSize, "landuse_class:forest", progressFn); err != nil {
		return fmt.Errorf("enrichment landuse_class: forest: %w", err)
	}

	// 2. Residential-Fallback aus highway-Typ (nur für noch unklassifizierte Ways).
	// Wege mit forest_pct >= 60 wurden bereits als Wald (1) klassifiziert —
	// ein Waldweg (highway=residential durch Wald) bleibt Wald, nicht Wohngebiet.
	if _, err := chunkedExec(ctx, conn, `
		UPDATE osm_ways w SET landuse_class = 3
		WHERE w.way_id BETWEEN $1 AND $2
		  AND w.highway IN ('residential', 'living_street') AND w.landuse_class = 0
	`, minID, maxID, defaultChunkSize, "landuse_class:residential", progressFn); err != nil {
		return fmt.Errorf("enrichment landuse_class: residential: %w", err)
	}

	slog.Info("enrichment: landuse_class complete")
	return nil
}

// EnrichRouteMembership sets is_cycleroute/is_hikeroute flags with network level
// on osm_ways by joining through the osm_route_way_members junction table
// (populated by the Lua import script) and osm_routes.
func EnrichRouteMembership(ctx context.Context, pool *pgxpool.Pool, bboxClause string) error {
	slog.Info("enrichment: starting route_membership")

	conn, err := pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("enrichment route_membership: acquire conn: %w", err)
	}
	defer conn.Release()

	workMemMB := max(min(availableRAMMB()*10/100, 512), 64)
	if _, err := conn.Exec(ctx, fmt.Sprintf("SET work_mem = '%dMB'", workMemMB)); err != nil {
		slog.Warn("enrichment route_membership: SET work_mem failed (non-fatal)", "error", err)
	}

	// Clean up orphan members (way_osm_ids not in osm_ways due to tag filtering).
	// Uses LEFT JOIN instead of NOT EXISTS — PostgreSQL can hash-join which is
	// faster than nested-loop NOT EXISTS on large tables.
	tag, err := conn.Exec(ctx, `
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

	// Set cycleroute flags with best network level.
	// JOIN path: osm_ways → osm_route_way_members → osm_routes (explicit relation membership).
	_, err = conn.Exec(ctx, `
		UPDATE osm_ways w SET
			is_cycleroute = true,
			cycleroute_network = sub.best_network
		FROM (
			SELECT m.way_osm_id,
				(ARRAY['icn','ncn','rcn','lcn'])[MIN(
					CASE r.network
						WHEN 'icn' THEN 1 WHEN 'ncn' THEN 2
						WHEN 'rcn' THEN 3 WHEN 'lcn' THEN 4
						ELSE 5
					END
				)] AS best_network
			FROM osm_route_way_members m
			JOIN osm_routes r ON r.osm_id = m.route_osm_id
			WHERE r.route = 'bicycle'
			GROUP BY m.way_osm_id
		) sub
		WHERE w.osm_id = sub.way_osm_id`+bboxClause+`
	`)
	if err != nil {
		return fmt.Errorf("enrichment route_membership: cycleroute: %w", err)
	}

	// Set hikeroute flags with best network level.
	_, err = conn.Exec(ctx, `
		UPDATE osm_ways w SET
			is_hikeroute = true,
			hikeroute_network = sub.best_network
		FROM (
			SELECT m.way_osm_id,
				(ARRAY['iwn','nwn','rwn','lwn'])[MIN(
					CASE r.network
						WHEN 'iwn' THEN 1 WHEN 'nwn' THEN 2
						WHEN 'rwn' THEN 3 WHEN 'lwn' THEN 4
						ELSE 5
					END
				)] AS best_network
			FROM osm_route_way_members m
			JOIN osm_routes r ON r.osm_id = m.route_osm_id
			WHERE r.route IN ('hiking', 'foot')
			GROUP BY m.way_osm_id
		) sub
		WHERE w.osm_id = sub.way_osm_id`+bboxClause+`
	`)
	if err != nil {
		return fmt.Errorf("enrichment route_membership: hikeroute: %w", err)
	}

	_, err = conn.Exec(ctx, "ANALYZE osm_ways")
	if err != nil {
		slog.Warn("enrichment: ANALYZE after route_membership failed", "error", err)
	}
	slog.Info("enrichment: route_membership complete")
	return nil
}

// getOSMWaysColumns and SplitAtIntersections were removed:
// osm_ways_noded is no longer consumed. BadRouter's CSR graph builder
// (routing/graph/topology.go) computes topology from osm_ways directly.

// withDeadlockRetry retries a function up to 3 times on PostgreSQL deadlock (40P01).
// The enrichment functions are idempotent (WHERE col IS NULL guards), so retry is safe.
// This is the standard PostgreSQL recommendation for deadlock handling.
func withDeadlockRetry(ctx context.Context, name string, fn func() error) error {
	const maxRetries = 3
	for attempt := range maxRetries + 1 {
		err := fn()
		if err == nil {
			return nil
		}
		if !strings.Contains(err.Error(), "40P01") || attempt == maxRetries {
			return err
		}
		backoff := time.Duration(50+rand.IntN(200)) * time.Millisecond
		slog.Warn("enrichment: deadlock detected, retrying", "step", name, "attempt", attempt+1, "backoff", backoff)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(backoff):
		}
	}
	return nil // unreachable
}

// repairEnrichmentTables attempts auto-repair on tables used by enrichment Phase 2.
// Called when a XX001 (corrupted page) error is detected.
// First tries REINDEX on all involved tables (most common: corrupted GIST index).
// A table that still cannot be read in full afterwards gets the copy-based
// table repair (repairCorruptedTable).
func repairEnrichmentTables(ctx context.Context, pool *pgxpool.Pool) error {
	tables := []string{"osm_ways", "osm_routes", "osm_route_way_members"}

	// Step 1: REINDEX — most XX001 errors are corrupted indexes, not table data.
	for _, table := range tables {
		slog.Info("enrichment: reindexing table", "table", table)
		if _, err := pool.Exec(ctx, "REINDEX TABLE "+table); err != nil {
			slog.Warn("enrichment: reindex failed (non-fatal)", "table", table, "error", err)
		}
	}

	// Step 2: table repair for the non-osm_ways tables (osm_ways is too
	// large to copy), only when a full read still fails after the REINDEX.
	for _, table := range []string{"osm_routes", "osm_route_way_members"} {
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
