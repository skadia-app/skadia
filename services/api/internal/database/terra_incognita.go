package database

import (
	"context"
	"fmt"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

// terraResult is the shared return type for singleflight.
type terraResult struct {
	rings       []string
	areaKm2     float64
	fingerprint string
}

// Line IDs also change when the same recording is rebuilt. Read the key
// and the expensive geometry from one snapshot when filling the cache. The
// key is a JSON document like the rings it is stored with.
const terraLinesSQL = `WITH allowed AS MATERIALIZED (
    SELECT h.id, h.activity_id
    FROM skadia_map_recordings($1, ARRAY(SELECT DISTINCT activity_id FROM heatmap_lines WHERE user_id = $1 AND activity_id IS NOT NULL)) r
    JOIN heatmap_lines h ON h.activity_id = r.activity_id AND h.user_id = $1
    WHERE r.permitted
), signature AS (
    SELECT json_build_object('fingerprint', encode(sha256(convert_to(COALESCE(string_agg(activity_id::text || ':' || id::text, ',' ORDER BY id), ''), 'UTF8')), 'hex'))::text AS fingerprint
    FROM allowed
)`

// GetTerraIncognitaCoverage computes the terra incognita explored area as
// 5 concentric ring polygons (GeoJSON) for gradient fog rendering.
//
// The rings are computed by buffering the union of all permitted map lines:
//
//	ring[0] = ST_Buffer(union, -R*0.3)   → innermost (clear boundary)
//	ring[1] = ST_Buffer(union, -R*0.15)
//	ring[2] = union (at radius R)        → the configured radius
//	ring[3] = ST_Buffer(union, +R*0.3)
//	ring[4] = ST_Buffer(union, +R*0.6)   → outermost fog boundary
//
// The union uses a divide-and-conquer strategy: 8 partial unions via
// ST_UnaryUnion(ST_Collect()) (O(n log n) per bucket), then one final
// merge of 8 results. This is dramatically faster than a naive ST_Union
// aggregate (O(n²)). The 4 extra ST_Buffer calls operate on the already-
// merged single polygon and are fast (~50ms each).
//
// The frontend stacks 5 fill layers with additive alpha compositing to create
// a smooth fog gradient. The configured radius sits at ~50% opacity.
func (db *DB) GetTerraIncognitaCoverage(ctx context.Context, userID string, radiusM int) ([]string, float64, error) {
	result, err := db.terraCoverage(ctx, userID, radiusM)
	return result.rings, result.areaKm2, err
}

func (db *DB) terraCoverage(ctx context.Context, userID string, radiusM int) (terraResult, error) {
	args := []any{userID, radiusM} // $1=userID, $2=radiusM

	emptyGeom := `{"type":"Polygon","coordinates":[]}`

	query := fmt.Sprintf(terraLinesSQL+`, snapped AS (
			SELECT ST_SimplifyPreserveTopology(geom, 0.005) AS geom
			FROM heatmap_lines h JOIN allowed a ON a.id = h.id WHERE h.user_id = $1
		),
		buffered AS (
			SELECT ST_Buffer(geom::geography, $2)::geometry AS geom,
			       ntile(16) OVER (ORDER BY ST_NPoints(geom) DESC) AS bucket
			FROM snapped
			WHERE geom IS NOT NULL
				AND ST_NumPoints(geom) >= 2
		),
		-- Divide-and-conquer: 8 Partial-Unions (je ~125 Geometrien),
		-- dann 1 Final-Union über 8 Ergebnisse.
		-- ST_UnaryUnion(ST_Collect()) nutzt Cascaded Union mit Spatial Index
		-- → O(n log n) statt O(n²) pro Bucket.
		partial AS (
			SELECT ST_UnaryUnion(ST_Collect(geom)) AS geom
			FROM buffered
			GROUP BY bucket
		),
		merged AS (
			SELECT ST_UnaryUnion(ST_Collect(geom)) AS geom
			FROM partial
		)
		SELECT
			COALESCE(NULLIF(ST_AsGeoJSON(ST_Buffer(geom::geography, -$2 * 0.30)::geometry, 4), 'null'), '%s'),
			COALESCE(NULLIF(ST_AsGeoJSON(ST_Buffer(geom::geography, -$2 * 0.15)::geometry, 4), 'null'), '%s'),
			COALESCE(ST_AsGeoJSON(geom, 4), '%s'),
			COALESCE(ST_AsGeoJSON(ST_Buffer(geom::geography,  $2 * 0.30)::geometry, 4), '%s'),
			COALESCE(ST_AsGeoJSON(ST_Buffer(geom::geography,  $2 * 0.60)::geometry, 4), '%s'),
			COALESCE(ST_Area(geom::geography) / 1000000, 0), signature.fingerprint
		FROM merged CROSS JOIN signature`,
		emptyGeom, emptyGeom, emptyGeom, emptyGeom, emptyGeom)

	var rings [5]string
	var areaKm2 float64
	var fingerprint string
	err := db.Pool.QueryRow(ctx, query, args...).Scan(
		&rings[0], &rings[1], &rings[2], &rings[3], &rings[4], &areaKm2, &fingerprint,
	)
	if err != nil {
		empty := make([]string, 5)
		for i := range empty {
			empty[i] = emptyGeom
		}
		return terraResult{rings: empty}, fmt.Errorf("exploration coverage: %w", err)
	}

	return terraResult{rings: rings[:], areaKm2: areaKm2, fingerprint: fingerprint}, nil
}

// InvalidateTerraIncognitaCache deletes the cache entry for a user.
// Call this after new heatmap_lines are inserted or the radius setting changes.
func (db *DB) InvalidateTerraIncognitaCache(ctx context.Context, userID string) {
	_ = db.InvalidateTerraIncognitaCacheErr(ctx, userID)
}

// InvalidateTerraIncognitaCacheErr deletes the cache entry for a user and
// returns any database error.
func (db *DB) InvalidateTerraIncognitaCacheErr(ctx context.Context, userID string) error {
	if _, err := db.Pool.Exec(ctx, `DELETE FROM terra_incognita_cache WHERE user_id = $1`, userID); err != nil {
		return fmt.Errorf("invalidate terra incognita cache: %w", err)
	}
	return nil
}

// GetTerraIncognitaCoverageCached runs one calculation per account and radius
// at a time. A negative count marks the versioned payload: five rings and their
// key. Older servers always miss it and replace it with a nonnegative count.
func (db *DB) GetTerraIncognitaCoverageCached(ctx context.Context, userID string, radiusM int) ([]string, float64, error) {
	// A disconnected caller must not cancel the shared calculation.
	work := dbaccount.Detach(ctx)
	var res *terraResult
	for range 2 {
		cached, key, err := db.cachedTerraCoverage(work, userID, radiusM)
		if err != nil {
			return nil, 0, err
		}
		if cached != nil {
			return cached.rings, cached.areaKm2, nil
		}
		v, err, _ := db.terraInflight.Do(fmt.Sprintf("%s:%d", userID, radiusM), func() (any, error) {
			return db.refreshTerraCoverage(work, userID, radiusM)
		})
		if err != nil {
			empty := make([]string, 5)
			for i := range empty {
				empty[i] = `{"type":"Polygon","coordinates":[]}`
			}
			return empty, 0, err
		}
		res = v.(*terraResult)
		// A calculation that was already running may have read the lines
		// before the change that this caller has to see. The next one cannot.
		if res.fingerprint == key {
			break
		}
	}
	return res.rings, res.areaKm2, nil
}

// cachedTerraCoverage returns the key of the current lines and the stored
// coverage, or nil if that belongs to other lines or another radius.
func (db *DB) cachedTerraCoverage(ctx context.Context, userID string, radiusM int) (*terraResult, string, error) {
	var res terraResult
	err := db.Pool.QueryRow(ctx, terraLinesSQL+`
		SELECT s.fingerprint, c.rings[1:5], COALESCE(c.area_km2, 0)
		FROM signature s LEFT JOIN terra_incognita_cache c
		  ON c.user_id = ($1::uuid)::text AND c.radius_m = $2 AND c.heatmap_count = -1
		  AND c.rings[6] = s.fingerprint`, userID, radiusM).Scan(&res.fingerprint, &res.rings, &res.areaKm2)
	if err != nil {
		return nil, "", fmt.Errorf("read exploration coverage key: %w", err)
	}
	if len(res.rings) != 5 {
		return nil, res.fingerprint, nil
	}
	return &res, res.fingerprint, nil
}

func (db *DB) refreshTerraCoverage(ctx context.Context, userID string, radiusM int) (*terraResult, error) {
	// The calculation before this one may have just stored the answer.
	cached, _, err := db.cachedTerraCoverage(ctx, userID, radiusM)
	if err != nil || cached != nil {
		return cached, err
	}
	result, err := db.terraCoverage(ctx, userID, radiusM)
	if err != nil {
		return nil, err
	}
	// Store the fingerprint of the geometry snapshot. A concurrent edit
	// between the lookup and this query must never mislabel the rings.
	// A failed cache write need not discard the computed coverage.
	_, _ = db.Pool.Exec(ctx, `
		INSERT INTO terra_incognita_cache (user_id, radius_m, rings, area_km2, heatmap_count, computed_at)
		VALUES ($1, $2, array_append($3::text[], $4::text), $5, -1, NOW())
		ON CONFLICT (user_id) DO UPDATE SET
			radius_m      = EXCLUDED.radius_m,
			rings         = EXCLUDED.rings,
			area_km2      = EXCLUDED.area_km2,
			heatmap_count = EXCLUDED.heatmap_count,
			computed_at   = EXCLUDED.computed_at`,
		userID, radiusM, result.rings, result.fingerprint, result.areaKm2)
	return &result, nil
}
