package enrichment

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/osm/pois"
	"golang.org/x/sync/errgroup"
)

// GeoEnrichmentSettings contains the per-user flags that gate individual
// geo-enrichment modules. All flags default to true so that callers which
// don't have settings available can pass a zero-value struct (all false
// would skip everything, so always use allGeoEnabled or populate from
// model.EnrichmentSettings).
type GeoEnrichmentSettings struct {
	EnableSummitDetection     bool
	EnableSettlementDetection bool
	EnableForestDetection     bool
	EnableWaterDetection      bool
	EnableBorderDetection     bool
	EnableSurfaceDetection    bool
	SummitDetectionRadiusM    float64 // [10, 150], default 80

	// RuleUserID is set under the post-process lock to publish completed
	// rule inputs independently, even if a sibling module fails.
	RuleUserID string
}

// geoSettingsFromModel converts a model.EnrichmentSettings into the smaller
// GeoEnrichmentSettings struct used by RunGeoEnrichment.
func geoSettingsFromModel(s *model.EnrichmentSettings) GeoEnrichmentSettings {
	return GeoEnrichmentSettings{
		EnableSummitDetection:     s.EnableSummitDetection,
		EnableSettlementDetection: s.EnableSettlementDetection,
		EnableForestDetection:     s.EnableForestDetection,
		EnableWaterDetection:      s.EnableWaterDetection,
		EnableBorderDetection:     s.EnableBorderDetection,
		EnableSurfaceDetection:    s.EnableSurfaceDetection,
		SummitDetectionRadiusM:    s.SummitDetectionRadiusM,
	}
}

// allGeoEnabled returns a GeoEnrichmentSettings with every flag set to true,
// used as a fallback when no user settings are available.
func allGeoEnabled() GeoEnrichmentSettings {
	return GeoEnrichmentSettings{
		EnableSummitDetection:     true,
		EnableSettlementDetection: true,
		EnableForestDetection:     true,
		EnableWaterDetection:      true,
		EnableBorderDetection:     true,
		EnableSurfaceDetection:    true,
		SummitDetectionRadiusM:    80.0,
	}
}

// geoEnrichSem is a global semaphore that limits concurrent geo-enrichment
// runs to 1. Without this limit two simultaneous enrichments (e.g. bulk
// re-enrichment) each spawn up to 6 parallel PostGIS queries, totalling 12+
// heavy geometry operations that saturate the CPU and freeze the WebUI.
var geoEnrichSem = make(chan struct{}, 1)

// RunGeoEnrichment executes geo-enrichment queries directly in Go SQL.
// It covers peaks, settlements, forests, water, and borders.
// Lifts are handled by the Python ML service (segment matching + heuristic detection).
// Each module is gated by the corresponding flag in settings; pass
// allGeoEnabled() to run every module regardless of user preferences.
// Failures are logged per module and do not abort subsequent modules.
//
// All enabled modules run in parallel (max 3 concurrent) via errgroup to
// prevent DB connection pool exhaustion.
//
// At most 1 activity is geo-enriched at a time (geoEnrichSem) to prevent
// CPU saturation when multiple enrichment jobs run concurrently.
//
// Track source: activity_tracks.track_full (identical to the Python code).
// Queries use ST_Simplify(track_full, 0.00005) (~5.5 m tolerance) to reduce
// 40k-point tracks to ~4-6k points for spatial lookups — the stored track is
// never modified. Tolerance chosen to be safe for tightest DWithin (water: 50m).
func RunGeoEnrichment(ctx context.Context, db *database.DB, activityID string, settings GeoEnrichmentSettings) error {
	// Acquire global slot — blocks until the currently running enrichment
	// (if any) finishes, or until ctx is cancelled.
	select {
	case geoEnrichSem <- struct{}{}:
		defer func() { <-geoEnrichSem }()
	case <-ctx.Done():
		return ctx.Err()
	}
	slog.Info("running geo enrichment (Go SQL)", "activity_id", activityID)

	type module struct {
		name    string
		enabled bool
		fn      func(context.Context, *database.DB, string) error
	}
	// summitsFn captures settings.SummitDetectionRadiusM and forwards it to
	// enrichGeoTagsSummits, which uses FindSummitsAlongActivityTrack internally.
	summitsFn := func(ctx context.Context, db *database.DB, activityID string) error {
		return enrichGeoTagsSummits(ctx, db, activityID, settings.SummitDetectionRadiusM)
	}
	modules := []module{
		{"summits", settings.EnableSummitDetection, summitsFn},
		{"settlements", settings.EnableSettlementDetection, enrichGeoTagsSettlements},
		{"forests", settings.EnableForestDetection, enrichGeoTagsForests},
		{"water", settings.EnableWaterDetection, enrichGeoTagsWater},
		{"borders", settings.EnableBorderDetection, enrichGeoTagsBorders},
	}

	var g errgroup.Group
	sem := make(chan struct{}, 3) // max 3 parallel — prevent connection pool exhaustion

	for _, m := range modules {
		if !m.enabled {
			slog.Debug("geo enrichment module disabled, skipping",
				"module", m.name,
				"activity_id", activityID,
			)
			continue
		}
		g.Go(func() error {
			sem <- struct{}{}
			defer func() { <-sem }()
			if err := m.fn(ctx, db, activityID); err != nil {
				slog.Warn("geo enrichment module failed",
					"module", m.name,
					"activity_id", activityID,
					"error", err,
				)
				return err
			}
			if settings.RuleUserID != "" && (m.name == "summits" || m.name == "borders") {
				return db.SetRuleSourcesUnavailable(ctx, settings.RuleUserID, activityID, false, m.name)
			}
			return nil
		})
	}

	return g.Wait()
}

// enrichGeoTagsSummits finds summits and passes within radiusM of the track
// using FindSummitsAlongActivityTrack. The radius is user-configurable
// (GeoEnrichmentSettings.SummitDetectionRadiusM, range [10, 150], default 80 m).
// Categories: 'summit' or 'pass'.
func enrichGeoTagsSummits(ctx context.Context, db *database.DB, activityID string, radiusM float64) error {
	if _, err := db.Pool.Exec(ctx,
		"DELETE FROM activity_geo_tags WHERE activity_id = $1 AND category IN ('summit', 'pass')",
		activityID,
	); err != nil {
		return fmt.Errorf("summits: delete existing tags: %w", err)
	}

	summits, err := database.FindSummitsAlongActivityTrack(ctx, db.Pool, activityID, radiusM)
	if err != nil {
		return fmt.Errorf("summits: query: %w", err)
	}

	batch := &pgx.Batch{}
	for _, s := range summits {
		category := "summit"
		if s.Category == "pass" {
			category = "pass"
		}
		batch.Queue(`
			INSERT INTO activity_geo_tags
			    (activity_id, category, name, osm_type, osm_id, map_type,
			     lat, lng, map_point_lat, map_point_lon, ele_m, dist_m)
			VALUES ($1, $2, $3, $4, $5, 'point', $6, $7, $8, $9, $10, $11)
		`, activityID, category, s.Name, s.OsmType, s.OsmID, s.Lat, s.Lng, s.Lat, s.Lng, s.EleM, s.DistM)
	}

	if batch.Len() > 0 {
		if err := db.Pool.SendBatch(ctx, batch).Close(); err != nil {
			return fmt.Errorf("summits: batch insert failed: %w", err)
		}
	}
	return nil
}

// enrichGeoTagsSettlements finds settlements using a hybrid approach:
// 1. Administrative boundaries currently indexed at admin_level=8 with >=200m track overlap.
// 2. POI fallback (500m ST_DWithin) for places not covered by those boundaries.
// Deduplication is geometry-based: a POI is excluded if its marker falls inside an
// admin_level=8 boundary. Do not derive a user-facing type label from this level:
// OSM admin_level semantics are country-specific.
func enrichGeoTagsSettlements(ctx context.Context, db *database.DB, activityID string) error {
	if _, err := db.Pool.Exec(ctx,
		"DELETE FROM activity_geo_tags WHERE activity_id = $1 AND category = 'settlement'",
		activityID,
	); err != nil {
		return fmt.Errorf("settlements: delete existing tags: %w", err)
	}

	rows, err := db.Pool.Query(ctx, `
		WITH route AS (
			SELECT ST_Simplify(track_full, 0.00005) AS geom
			FROM activity_tracks WHERE activity_id = $1
		),
		from_boundaries AS (
			SELECT DISTINCT ON (b.osm_id) b.osm_id,
			       -- The import fills osm_boundaries from relations only, with the
			       -- positive relation id, while osm_pois stores relations negated.
			       -- The same relation can therefore appear as ('R', +id) here and
			       -- as ('R', -id) from from_poi; place POIs inside an admin_level 8
			       -- boundary are excluded below, so both rarely meet on one track.
			       'R'::text AS osm_type,
			       b.name, 'boundary'::text AS source, 8::smallint AS admin_level,
			       ST_Y(ST_Centroid(b.geom)) AS center_lat,
			       ST_X(ST_Centroid(b.geom)) AS center_lon
			FROM osm_boundaries b, route
			WHERE ST_Intersects(route.geom, b.geom)
			  AND b.boundary_type = 'administrative'
			  AND b.admin_level = 8
			  AND ST_Length(ST_Intersection(route.geom, b.geom)::geography) >= 200
			ORDER BY b.osm_id
		),
		from_poi AS (
			SELECT DISTINCT ON (p.osm_type, p.osm_id) p.osm_id, p.osm_type, p.name, 'poi'::text AS source, NULL::smallint AS admin_level,
			       ST_Y(`+pois.PointSQL+`) AS center_lat,
			       ST_X(`+pois.PointSQL+`) AS center_lon
			FROM osm_pois p, route
			WHERE p.geom && ST_Expand(route.geom, 0.007)
			  AND ST_DWithin(route.geom::geography, p.geom::geography, 500)
			  AND p.category = 'settlement'
			  AND NOT EXISTS (
			      SELECT 1 FROM osm_boundaries b
			      WHERE b.admin_level = 8
			        AND b.boundary_type = 'administrative'
			        AND ST_Contains(b.geom, `+pois.PointSQL+`)
			  )
			ORDER BY p.osm_type, p.osm_id
		)
		SELECT osm_id, osm_type, name, source, admin_level, center_lat, center_lon
		FROM from_boundaries
		UNION ALL
		SELECT osm_id, osm_type, name, source, admin_level, center_lat, center_lon
		FROM from_poi
		ORDER BY name
	`, activityID)
	if err != nil {
		return fmt.Errorf("settlements: query: %w", err)
	}
	defer rows.Close()

	batch := &pgx.Batch{}
	for rows.Next() {
		var osmID int64
		var osmType, name, source string
		var adminLevel *int16
		var centerLat, centerLon float64

		if err := rows.Scan(&osmID, &osmType, &name, &source, &adminLevel, &centerLat, &centerLon); err != nil {
			return fmt.Errorf("settlements: scan: %w", err)
		}

		batch.Queue(`
			INSERT INTO activity_geo_tags
			    (activity_id, category, name, osm_type, osm_id, map_type,
			     lat, lng, map_point_lat, map_point_lon, source, admin_level)
			VALUES ($1, 'settlement', $2, $3, $4, 'point', $5, $6, $7, $8, $9, $10)
		`, activityID, name, osmType, osmID, centerLat, centerLon, centerLat, centerLon, source, adminLevel)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("settlements: rows iteration: %w", err)
	}

	if batch.Len() > 0 {
		if err := db.Pool.SendBatch(ctx, batch).Close(); err != nil {
			return fmt.Errorf("settlements: batch insert failed: %w", err)
		}
	}
	return nil
}

// enrichGeoTagsForests finds named forests intersected by the track (min 200 m).
// Category: 'forest'. Mirrors forests.py.
func enrichGeoTagsForests(ctx context.Context, db *database.DB, activityID string) error {
	if _, err := db.Pool.Exec(ctx,
		"DELETE FROM activity_geo_tags WHERE activity_id = $1 AND category = 'forest'",
		activityID,
	); err != nil {
		return fmt.Errorf("forests: delete existing tags: %w", err)
	}

	rows, err := db.Pool.Query(ctx, `
		WITH route AS (
			SELECT ST_Simplify(track_full, 0.00005) AS geom
			FROM activity_tracks WHERE activity_id = $1
		),
		intersected AS (
			SELECT f.osm_id, f.name,
			       ROUND(ST_Length(ST_Intersection(route.geom, f.geom)::geography))::int AS length_m,
			       ST_XMin(f.geom) AS bbox_west, ST_YMin(f.geom) AS bbox_south,
			       ST_XMax(f.geom) AS bbox_east, ST_YMax(f.geom) AS bbox_north
			FROM osm_forests f, route
			WHERE ST_Intersects(f.geom, route.geom)
			  AND f.name IS NOT NULL
			  AND f.name != ''
		),
		filtered AS (
			SELECT osm_id, name, length_m,
			       bbox_west, bbox_south, bbox_east, bbox_north
			FROM intersected
			WHERE length_m >= 200
		),
		osm_deduped AS (
			SELECT DISTINCT ON (osm_id) osm_id, name, length_m,
			       bbox_west, bbox_south, bbox_east, bbox_north
			FROM filtered
			ORDER BY osm_id, length_m DESC
		),
		deduped AS (
			SELECT DISTINCT ON (name) osm_id, name, length_m,
			       bbox_west, bbox_south, bbox_east, bbox_north
			FROM osm_deduped
			ORDER BY name, length_m DESC
		)
		SELECT osm_id, name, length_m,
		       bbox_west, bbox_south, bbox_east, bbox_north
		FROM deduped
		ORDER BY length_m DESC
	`, activityID)
	if err != nil {
		return fmt.Errorf("forests: query: %w", err)
	}
	defer rows.Close()

	batch := &pgx.Batch{}
	for rows.Next() {
		var osmID int64
		var name string
		var lengthM int
		var bboxWest, bboxSouth, bboxEast, bboxNorth float64

		if err := rows.Scan(&osmID, &name, &lengthM, &bboxWest, &bboxSouth, &bboxEast, &bboxNorth); err != nil {
			return fmt.Errorf("forests: scan: %w", err)
		}

		batch.Queue(`
			INSERT INTO activity_geo_tags
			    (activity_id, category, name, osm_id, map_type,
			     map_bbox_west, map_bbox_south, map_bbox_east, map_bbox_north, length_m)
			VALUES ($1, 'forest', $2, $3, 'bbox', $4, $5, $6, $7, $8)
		`, activityID, name, osmID, bboxWest, bboxSouth, bboxEast, bboxNorth, lengthM)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("forests: rows iteration: %w", err)
	}

	if batch.Len() > 0 {
		if err := db.Pool.SendBatch(ctx, batch).Close(); err != nil {
			return fmt.Errorf("forests: batch insert failed: %w", err)
		}
	}
	return nil
}

// enrichGeoTagsWater finds water bodies and waterways within 50 m of the track.
// Still water (osm_waters) → category 'still_water'.
// Flowing water (osm_waterways) → category 'flowing_water'.
// Mirrors water.py.
func enrichGeoTagsWater(ctx context.Context, db *database.DB, activityID string) error {
	if _, err := db.Pool.Exec(ctx,
		"DELETE FROM activity_geo_tags WHERE activity_id = $1 AND category IN ('still_water', 'flowing_water')",
		activityID,
	); err != nil {
		return fmt.Errorf("water: delete existing tags: %w", err)
	}

	// --- Still water (lakes, reservoirs) ---
	stillRows, err := db.Pool.Query(ctx, `
		WITH route AS (
			SELECT ST_Simplify(track_full, 0.00005) AS geom
			FROM activity_tracks WHERE activity_id = $1
		)
		SELECT DISTINCT ON (name) osm_id, name, min_dist_m,
		       bbox_west, bbox_south, bbox_east, bbox_north
		FROM (
			SELECT DISTINCT ON (w.osm_id) w.osm_id, w.name,
			       ROUND(ST_Distance(route.geom::geography, w.geom::geography))::int AS min_dist_m,
			       ST_XMin(w.geom) AS bbox_west, ST_YMin(w.geom) AS bbox_south,
			       ST_XMax(w.geom) AS bbox_east, ST_YMax(w.geom) AS bbox_north
			FROM osm_waters w, route
			WHERE w.geom && ST_Expand(route.geom, 0.001)
			  AND ST_DWithin(route.geom::geography, w.geom::geography, 50)
			  AND w.name IS NOT NULL
			ORDER BY w.osm_id, min_dist_m
		) osm_deduped
		ORDER BY name, min_dist_m
	`, activityID)
	if err != nil {
		return fmt.Errorf("water: still_water query: %w", err)
	}
	defer stillRows.Close()

	batch := &pgx.Batch{}
	for stillRows.Next() {
		var osmID int64
		var name string
		var distM int
		var bboxWest, bboxSouth, bboxEast, bboxNorth float64

		if err := stillRows.Scan(&osmID, &name, &distM, &bboxWest, &bboxSouth, &bboxEast, &bboxNorth); err != nil {
			return fmt.Errorf("water: still_water scan: %w", err)
		}

		batch.Queue(`
			INSERT INTO activity_geo_tags
			    (activity_id, category, name, osm_id, map_type,
			     map_bbox_west, map_bbox_south, map_bbox_east, map_bbox_north, dist_m)
			VALUES ($1, 'still_water', $2, $3, 'bbox', $4, $5, $6, $7, $8)
		`, activityID, name, osmID, bboxWest, bboxSouth, bboxEast, bboxNorth, distM)
	}
	if err := stillRows.Err(); err != nil {
		return fmt.Errorf("water: still_water rows iteration: %w", err)
	}

	// Flush still_water batch before querying flowing water.
	// Keeping the two batches separate ensures that a geometry-type error in a
	// flowing_water row (MULTILINESTRING vs. LINESTRING constraint) does not
	// roll back the already-collected still_water inserts.
	if batch.Len() > 0 {
		if err := db.Pool.SendBatch(ctx, batch).Close(); err != nil {
			return fmt.Errorf("water: still_water batch insert failed: %w", err)
		}
	}

	// --- Flowing water (rivers, streams) ---
	flowRows, err := db.Pool.Query(ctx, `
		WITH route AS (
			SELECT ST_Simplify(track_full, 0.00005) AS geom
			FROM activity_tracks WHERE activity_id = $1
		)
		SELECT DISTINCT ON (name) osm_id, name, waterway, min_dist_m, nearby_section
		FROM (
			SELECT DISTINCT ON (ww.osm_id) ww.osm_id, ww.name, ww.waterway,
			       ROUND(ST_Distance(route.geom::geography, ww.geom::geography))::int AS min_dist_m,
			       ST_AsBinary(ST_Intersection(
			           ST_Buffer(route.geom::geography, 50)::geometry, ww.geom
			       )) AS nearby_section
			FROM osm_waterways ww, route
			WHERE ww.geom && ST_Expand(route.geom, 0.001)
			  AND ST_DWithin(route.geom::geography, ww.geom::geography, 50)
			  AND ww.name IS NOT NULL
			ORDER BY ww.osm_id, min_dist_m
		) osm_deduped
		ORDER BY name, min_dist_m
	`, activityID)
	if err != nil {
		return fmt.Errorf("water: flowing_water query: %w", err)
	}
	defer flowRows.Close()

	flowBatch := &pgx.Batch{}
	for flowRows.Next() {
		var osmID int64
		var name string
		var waterway *string
		var distM int
		var nearbySection []byte // WKB geometry

		if err := flowRows.Scan(&osmID, &name, &waterway, &distM, &nearbySection); err != nil {
			return fmt.Errorf("water: flowing_water scan: %w", err)
		}

		flowBatch.Queue(`
			INSERT INTO activity_geo_tags
			    (activity_id, category, name, osm_type, osm_id, map_type,
			     map_section, dist_m)
			VALUES ($1, 'flowing_water', $2, 'W', $3, 'section',
			        ST_LineMerge(ST_GeomFromWKB($4, 4326)), $5)
		`, activityID, name, osmID, nearbySection, distM)
	}
	if err := flowRows.Err(); err != nil {
		return fmt.Errorf("water: flowing_water rows iteration: %w", err)
	}

	if flowBatch.Len() > 0 {
		if err := db.Pool.SendBatch(ctx, flowBatch).Close(); err != nil {
			return fmt.Errorf("water: flowing_water batch insert failed: %w", err)
		}
	}
	return nil
}

// enrichGeoTagsBorders detects country/state/region border crossings along the track.
// Category: 'border'. Mirrors borders.py.
func enrichGeoTagsBorders(ctx context.Context, db *database.DB, activityID string) error {
	if _, err := db.Pool.Exec(ctx,
		"DELETE FROM activity_geo_tags WHERE activity_id = $1 AND category = 'border'",
		activityID,
	); err != nil {
		return fmt.Errorf("borders: delete existing tags: %w", err)
	}

	// A border crossing means the track actually crosses the boundary line,
	// not merely that the track lies within the boundary polygon. Using the
	// polygon directly (ST_Intersects(route, b.geom)) was previously firing for
	// any activity inside a Bundesland, producing false-positive "Grenzquerung"
	// tags on purely in-country rides.
	//
	// Query-plan notes (finding #60):
	//   ST_Boundary(b.geom) is expensive per row — it materializes the outline
	//   of the polygon. Without a bbox pre-filter the planner has no choice but
	//   to evaluate it for every b in osm_boundaries with matching admin_level.
	//   The added `route.geom && b.geom` clause lets PostGIS use the GIST index
	//   on osm_boundaries.geom to reject non-overlapping polygons first; only
	//   candidates that actually overlap the route bbox are passed to the
	//   expensive ST_Boundary / ST_Intersects refinement.
	//
	//   EXPLAIN (ANALYZE, BUFFERS) on a 165 km track against 168 boundaries at
	//   admin_level 2/4/5 (measured 2026-04-14):
	//     OLD (no bbox prefilter):
	//       Parallel Seq Scan on osm_boundaries b, 3 workers
	//       Buffers: shared hit=20825 — Execution: 202 ms
	//     NEW (bbox prefilter):
	//       Index Scan using idx_osm_boundaries_geom
	//       Buffers: shared hit=1200 read=177 — Execution: 117 ms
	//   → 17× fewer buffers, 1.7× faster on cold/hot mix. Absolute gain grows
	//   with osm_boundaries size (EU-wide imports have 10k+ level-4 rows).
	//
	// Store regional boundaries for the activity detail UI. Rule evaluation
	// narrows border_crossing_count to admin_level=2 in GetActivityAsMap.
	rows, err := db.Pool.Query(ctx, `
		WITH route AS (
			SELECT ST_Simplify(track_full, 0.00005) AS geom
			FROM activity_tracks WHERE activity_id = $1
		)
		SELECT DISTINCT ON (b.name, b.admin_level) b.name, b.admin_level,
		       ST_AsBinary(ST_Intersection(route.geom, ST_Boundary(b.geom))) AS crossing_geom
		FROM osm_boundaries b, route
		WHERE route.geom && b.geom
		  AND ST_Intersects(route.geom, ST_Boundary(b.geom))
		  AND b.admin_level = ANY($2::int[])
		ORDER BY b.name, b.admin_level
	`, activityID, borderCrossingAdminLevels())
	if err != nil {
		return fmt.Errorf("borders: query: %w", err)
	}
	defer rows.Close()

	batch := &pgx.Batch{}
	for rows.Next() {
		var name *string
		var adminLevel int
		var crossingGeom []byte // WKB geometry

		if err := rows.Scan(&name, &adminLevel, &crossingGeom); err != nil {
			return fmt.Errorf("borders: scan: %w", err)
		}

		displayName := "Grenze"
		if name != nil && *name != "" {
			displayName = *name
		}

		batch.Queue(`
			INSERT INTO activity_geo_tags
			    (activity_id, category, name, map_type, map_section, source, admin_level)
			VALUES ($1, 'border', $2, 'section', ST_GeomFromWKB($3, 4326), 'boundary', $4)
		`, activityID, displayName, crossingGeom, adminLevel)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("borders: rows iteration: %w", err)
	}

	if batch.Len() > 0 {
		if err := db.Pool.SendBatch(ctx, batch).Close(); err != nil {
			return fmt.Errorf("borders: batch insert failed: %w", err)
		}
	}
	return nil
}

func borderCrossingAdminLevels() []int32 {
	return []int32{2, 4, 5}
}
