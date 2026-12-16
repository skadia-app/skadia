package database

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

type liftSegmentImportCandidate struct {
	osmID   int64
	name    *string
	geojson string
}

// ImportLiftSegments creates segment_type='lift' segments from osm_lifts.
// Idempotent: skips lifts that already have a matching segment and repairs
// missing geometry versions for existing imported lift segments.
func (db *DB) ImportLiftSegments(ctx context.Context, userID string) (int, error) {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("begin lift import: %w", err)
	}
	defer tx.Rollback(ctx)

	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('skadia_import_lift_segments'))`); err != nil {
		return 0, fmt.Errorf("lock lift import: %w", err)
	}

	rows, err := tx.Query(ctx, `
		SELECT DISTINCT ON (l.osm_id) l.osm_id, l.name, ST_AsGeoJSON(l.geom) AS geojson
		FROM osm_lifts l
		ORDER BY l.osm_id, (l.name IS NULL), (l.aerialway IS NULL), ST_Length(l.geom) DESC, COALESCE(l.source_region, '')
	`)
	if err != nil {
		return 0, fmt.Errorf("query osm_lifts: %w", err)
	}
	candidates := make([]liftSegmentImportCandidate, 0)
	for rows.Next() {
		var c liftSegmentImportCandidate
		if err := rows.Scan(&c.osmID, &c.name, &c.geojson); err != nil {
			rows.Close()
			return 0, err
		}
		candidates = append(candidates, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}

	count := 0
	for _, c := range candidates {
		segID, created, err := ensureImportedLiftSegment(ctx, tx, userID, c)
		if err != nil {
			return count, err
		}
		if err := db.RebuildSegmentCourseEligibilityProjectionTx(ctx, tx, segID); err != nil {
			return count, err
		}
		if created {
			count++
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return count, fmt.Errorf("commit lift import: %w", err)
	}
	return count, nil
}

func ensureImportedLiftSegment(ctx context.Context, tx pgx.Tx, userID string, c liftSegmentImportCandidate) (string, bool, error) {
	segID, created, err := findOrCreateImportedLiftSegment(ctx, tx, userID, c)
	if err != nil {
		return "", false, err
	}

	if _, err := tx.Exec(ctx, `
		WITH g AS (SELECT ST_SetSRID(ST_GeomFromGeoJSON($2), 4326) AS geom)
		INSERT INTO segment_versions (segment_id, version_number, track,
		                              start_point, end_point, valid_from, created_by)
		SELECT $1, 1, g.geom, ST_StartPoint(g.geom), ST_EndPoint(g.geom), CURRENT_DATE, $3
		FROM g
		WHERE NOT EXISTS (
			SELECT 1 FROM segment_versions WHERE segment_id = $1
		)
	`, segID, c.geojson, userID); err != nil {
		return "", false, fmt.Errorf("ensure lift segment version osm_id=%d: %w", c.osmID, err)
	}
	return segID, created, nil
}

func findOrCreateImportedLiftSegment(ctx context.Context, tx pgx.Tx, userID string, c liftSegmentImportCandidate) (string, bool, error) {
	var segID string
	err := tx.QueryRow(ctx, `
		SELECT s.id
		FROM segments s
		WHERE s.osm_lift_id = $1
		  AND s.segment_type = 'lift'
		ORDER BY EXISTS (
			SELECT 1 FROM segment_versions sv WHERE sv.segment_id = s.id
		) DESC, s.created_at ASC, s.id ASC
		LIMIT 1
	`, c.osmID).Scan(&segID)
	if err == nil {
		return segID, false, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", false, fmt.Errorf("lookup lift segment osm_id=%d: %w", c.osmID, err)
	}

	segName := "Lift"
	if c.name != nil && *c.name != "" {
		segName = *c.name
	}
	if err := tx.QueryRow(ctx, `
			INSERT INTO segments (created_by, name, sport_group, segment_type,
			                      terrain_type, climb_type, elevation_kind,
			                      segment_type_meta, osm_lift_id, visibility)
			VALUES ($1, $2, 'generic', 'lift', 'lift', 'bergfahrt', 'uphill', '{}', $3, 'public')
			RETURNING id
		`, userID, segName, c.osmID).Scan(&segID); err != nil {
		return "", false, fmt.Errorf("insert lift segment osm_id=%d: %w", c.osmID, err)
	}
	return segID, true, nil
}
