package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func normalizeSegmentTrackForTypeTx(ctx context.Context, tx pgx.Tx, segmentType, trackGeoJSON string) (string, error) {
	if segmentType != "lap" {
		return trackGeoJSON, nil
	}
	var gapM float64
	if err := tx.QueryRow(ctx, `
		SELECT ST_Distance(
			ST_StartPoint(ST_SetSRID(ST_GeomFromGeoJSON($1), 4326))::geography,
			ST_EndPoint(ST_SetSRID(ST_GeomFromGeoJSON($1), 4326))::geography
		)`, trackGeoJSON).Scan(&gapM); err != nil {
		return "", fmt.Errorf("check lap gap: %w", err)
	}
	if gapM > 50 {
		return "", fmt.Errorf("%w: lap segment must be a closed loop; start-end gap is %.0fm (max 50m)", ErrSegmentValidation, gapM)
	}
	if gapM <= 0.1 {
		return trackGeoJSON, nil
	}
	var normalized string
	if err := tx.QueryRow(ctx, `
		SELECT ST_AsGeoJSON(
			ST_AddPoint(
				ST_SetSRID(ST_GeomFromGeoJSON($1), 4326),
				ST_StartPoint(ST_SetSRID(ST_GeomFromGeoJSON($1), 4326))
			)
		)`, trackGeoJSON).Scan(&normalized); err != nil {
		return "", fmt.Errorf("auto-close lap track: %w", err)
	}
	return normalized, nil
}

func (db *DB) CreateSegment(ctx context.Context, userID string, create *model.SegmentCreate) (*model.Segment, error) {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback(ctx)

	s, err := db.createSegmentTx(ctx, tx, userID, create)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit: %w", err)
	}
	return s, nil
}

func (db *DB) createSegmentTx(ctx context.Context, tx pgx.Tx, userID string, create *model.SegmentCreate) (*model.Segment, error) {
	segmentTypeMeta := create.SegmentTypeMeta
	if segmentTypeMeta == nil {
		segmentTypeMeta = json.RawMessage("{}")
	}

	// Resolve bidirectional: if caller passes nil, use sport-group default (true for most).
	// We store it explicitly so later edits can override without knowing the original default.
	bidirectional := true
	if create.Bidirectional != nil {
		bidirectional = *create.Bidirectional
	}
	allowedPredicates, err := segmentPredicatesForCreate(create.SegmentType, create.AllowedPredicates)
	if err != nil {
		return nil, err
	}
	allowedPredicatesJSON, err := marshalSegmentPredicates(allowedPredicates)
	if err != nil {
		return nil, fmt.Errorf("marshal segment predicates: %w", err)
	}
	segmentSportGroup := create.SportGroup
	if segmentSportGroup == "" {
		segmentSportGroup = "generic"
	}
	if allowedPredicates != nil {
		segmentSportGroup = segmentSportGroupFromPredicates(allowedPredicates)
	}
	var elevationKind any
	if create.ElevationKind != nil {
		elevationKind = *create.ElevationKind
	}
	visibility := strings.TrimSpace(create.Visibility)
	if visibility == "" {
		visibility = "public"
	}
	if err := validateSegmentAccessScopeForOwner(ctx, tx, visibility, create.AccessScopeID, userID); err != nil {
		return nil, err
	}

	// Insert segment
	var s model.Segment
	var scannedPredicatesJSON []byte
	err = tx.QueryRow(ctx, `
			INSERT INTO segments (
				created_by, name, description, sport_group, segment_type,
				segment_type_meta, source_activity_id, terrain_type, climb_type,
				elevation_kind, visibility, access_scope_id, allowed_predicates,
				bidirectional, source_activity_publish_confirmed_at,
				source_activity_publish_confirmed_by, route_hash
			)
			VALUES (
				$1, $2, $3, $4, $5,
				$6, $7, $8, $9,
				$10, $11, $12, $13,
				$14,
				CASE WHEN $7::uuid IS NOT NULL AND $11 IN ('public', 'shared') AND $15 THEN NOW() ELSE NULL END,
				CASE WHEN $7::uuid IS NOT NULL AND $11 IN ('public', 'shared') AND $15 THEN $1::uuid ELSE NULL END,
				$16
			)
			RETURNING id, created_by, name, description, sport_group,
			          allowed_predicates,
			          segment_type, segment_type_meta,
		          source_activity_id, osm_lift_id,
		          distance_m, elevation_gain_m,
		          effort_count, athlete_count,
		          visibility, access_scope_id, route_hash, created_at,
		          terrain_type, climb_type, elevation_kind`,
		userID, create.Name, create.Description, segmentSportGroup,
		create.SegmentType, segmentTypeMeta, create.SourceActivityID,
		create.TerrainType, create.ClimbType, elevationKind, visibility, create.AccessScopeID,
		allowedPredicatesJSON, bidirectional, create.SourceActivityPublishConfirmed, create.RouteHash,
	).Scan(
		&s.ID, &s.CreatedBy, &s.Name, &s.Description, &s.SportGroup,
		&scannedPredicatesJSON,
		&s.SegmentType, &s.SegmentTypeMeta,
		&s.SourceActivityID, &s.OsmLiftID,
		&s.DistanceM, &s.ElevationGainM,
		&s.EffortCount, &s.AthleteCount,
		&s.Visibility, &s.AccessScopeID, &s.RouteHash, &s.CreatedAt,
		&s.TerrainType, &s.ClimbType, &s.ElevationKind,
	)
	if err != nil {
		return nil, fmt.Errorf("insert segment: %w", err)
	}
	s.AllowedPredicates, err = decodeSegmentPredicates(scannedPredicatesJSON)
	if err != nil {
		return nil, fmt.Errorf("decode segment predicates: %w", err)
	}

	trackGeoJSON, err := normalizeSegmentTrackForTypeTx(ctx, tx, create.SegmentType, create.GeoJSONTrack)
	if err != nil {
		return nil, err
	}

	// Insert first version with track geometry
	var versionID string
	var returnedTrackGeoJSON string
	err = tx.QueryRow(ctx, `
		WITH g AS (SELECT ST_SetSRID(ST_GeomFromGeoJSON($2), 4326) AS geom)
		INSERT INTO segment_versions (segment_id, version_number, track, start_point, end_point, valid_from, created_by)
		SELECT $1, 1, g.geom, ST_StartPoint(g.geom), ST_EndPoint(g.geom), CURRENT_DATE, $3
		FROM g
		RETURNING id, ST_AsGeoJSON(track)`,
		s.ID, trackGeoJSON, userID,
	).Scan(&versionID, &returnedTrackGeoJSON)
	if err != nil {
		return nil, fmt.Errorf("insert segment version: %w", err)
	}
	s.TrackGeoJSON = &returnedTrackGeoJSON
	if create.SourceActivityID != nil && (visibility == "public" || visibility == "shared") && create.SourceActivityPublishConfirmed {
		if _, err := tx.Exec(ctx, `
			UPDATE segments
			SET source_activity_publish_confirmed_segment_version_id = $2
			WHERE id = $1
		`, s.ID, versionID); err != nil {
			return nil, fmt.Errorf("store source activity publish confirmation version: %w", err)
		}
	}

	// Update distance_m via PostGIS
	_, err = tx.Exec(ctx, `
		UPDATE segments SET distance_m = (
			SELECT ST_Length(track::geography)
			FROM segment_versions WHERE segment_id = $1 AND version_number = 1
		) WHERE id = $1`, s.ID)
	if err != nil {
		return nil, fmt.Errorf("update distance: %w", err)
	}

	// Re-fetch distance
	if err := tx.QueryRow(ctx, `SELECT distance_m FROM segments WHERE id = $1`, s.ID).Scan(&s.DistanceM); err != nil {
		return nil, fmt.Errorf("re-fetch distance: %w", err)
	}

	if err := db.RebuildSegmentCourseEligibilityProjectionTx(ctx, tx, s.ID); err != nil {
		return nil, err
	}

	return &s, nil
}

// similarSegmentDistanceM is the Hausdorff distance in meters below which two
// segment tracks count as the same course. Their lengths may differ by the
// share similarSegmentLengthDiff, so that a course and two laps of it, or the
// way there and back, stay apart.
const (
	similarSegmentDistanceM  = 30
	similarSegmentLengthDiff = 0.2
)

// ImportSegment stores the segment of an imported file, which create.RouteHash
// identifies, and returns its ID. A segment that an earlier import created from
// the same file is returned instead. The ID is empty if another segment visible
// to the user already covers the course.
func (db *DB) ImportSegment(ctx context.Context, userID string, create *model.SegmentCreate) (id string, created bool, err error) {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return "", false, fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback(ctx)
	// Two imports at the same time must not both find nothing.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('segment_import:' || $1, 0))`, userID); err != nil {
		return "", false, fmt.Errorf("lock segment import: %w", err)
	}
	err = tx.QueryRow(ctx, `
		SELECT id FROM segments
		WHERE created_by = $1 AND route_hash = $2
		ORDER BY created_at LIMIT 1`, userID, create.RouteHash).Scan(&id)
	if err == nil || !errors.Is(err, pgx.ErrNoRows) {
		return id, false, err
	}
	similar, err := similarSegmentExistsTx(ctx, tx, userID, create.SportGroup, create.GeoJSONTrack)
	if err != nil {
		return "", false, fmt.Errorf("find similar segment: %w", err)
	}
	if similar {
		return "", false, nil
	}
	s, err := db.createSegmentTx(ctx, tx, userID, create)
	if err != nil {
		return "", false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return "", false, fmt.Errorf("commit: %w", err)
	}
	return s.ID, true, nil
}

// similarSegmentExistsTx reports whether a segment visible to the user already
// covers the track in its direction for every sport of the group. A closed
// course starts and ends at the same place either way, so the direction also
// follows from the points between: they must be closer to those of the other
// track than to those of its reverse.
func similarSegmentExistsTx(ctx context.Context, tx pgx.Tx, userID, sportGroup, trackGeoJSON string) (bool, error) {
	var exists bool
	err := tx.QueryRow(ctx, `
		WITH imported AS MATERIALIZED (
			SELECT track, ST_Length(track::geography) AS length_m,
			       -- Web Mercator stretches distances with the latitude.
			       $4 / cos(radians(ST_Y(ST_StartPoint(track)))) AS mercator_distance
			FROM (SELECT ST_SetSRID(ST_GeomFromGeoJSON($3), 4326) AS track) t
		)
		SELECT EXISTS (
			SELECT 1
			FROM imported
			JOIN segment_versions candidate ON `+segmentTracksNearSQL("candidate.track", "imported.track")+`
			JOIN segments s ON s.id = candidate.segment_id
			`+activeCourseGPSV1VersionLateral("JOIN", "s.id", "CURRENT_TIMESTAMP", "id, track")+`
			WHERE `+visibleSegmentExportSQL("s", "$1")+`
			  AND s.segment_type = 'standard' AND s.sport_group = $2 AND s.allowed_predicates IS NULL
			  AND candidate.id = sv.id
			  AND abs(ST_Length(sv.track::geography) - imported.length_m) <= $5 * imported.length_m
			  AND ST_HausdorffDistance(ST_Transform(sv.track, 3857), ST_Transform(imported.track, 3857)) < imported.mercator_distance
			  AND (s.bidirectional OR (
				ST_DistanceSphere(ST_StartPoint(sv.track), ST_StartPoint(imported.track)) < $4
				AND ST_DistanceSphere(ST_EndPoint(sv.track), ST_EndPoint(imported.track)) < $4
				AND (SELECT sum(ST_DistanceSphere(ST_LineInterpolatePoint(sv.track, part), ST_LineInterpolatePoint(imported.track, part)))
				         <= sum(ST_DistanceSphere(ST_LineInterpolatePoint(sv.track, part), ST_LineInterpolatePoint(imported.track, 1 - part)))
				     FROM unnest(ARRAY[0.1, 0.2, 0.3, 0.4, 0.6, 0.7, 0.8, 0.9]::float8[]) AS part)))
		)`, userID, sportGroup, trackGeoJSON, float64(similarSegmentDistanceM), similarSegmentLengthDiff).Scan(&exists)
	return exists, err
}

func (db *DB) DeleteSegment(ctx context.Context, userID, segmentID string, isAdmin bool) error {
	var segType string
	var osmLiftID *int64
	var createdBy string
	err := db.Pool.QueryRow(ctx,
		`SELECT segment_type, osm_lift_id, created_by FROM segments WHERE id = $1`,
		segmentID).Scan(&segType, &osmLiftID, &createdBy)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrSegmentNotFound
	}
	if err != nil {
		return fmt.Errorf("delete segment: %w", err)
	}
	if !isAdmin && createdBy != userID {
		return ErrSegmentNotAuthorized
	}
	if segType == "lift" && osmLiftID != nil {
		return ErrSegmentOSMLift
	}

	tag, err := db.Pool.Exec(ctx, `DELETE FROM segments WHERE id = $1`, segmentID)
	if err != nil {
		return fmt.Errorf("delete segment: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrSegmentNotFound
	}

	// Audit: log admin deletions of other users' segments (DSGVO Art. 5(2) Rechenschaftspflicht).
	if isAdmin && createdBy != userID {
		slog.Info("admin deleted segment", "admin_id", userID, "segment_id", segmentID, "segment_owner", createdBy)
	}

	return nil
}

// DeleteSegments bulk-deletes segments owned by userID.
// OSM-imported lift segments (segment_type='lift' AND osm_lift_id IS NOT NULL) are silently skipped.
// Returns the number of rows actually deleted.
func (db *DB) DeleteSegments(ctx context.Context, ids []string, userID string) (int64, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	res, err := db.Pool.Exec(ctx,
		`DELETE FROM segments
		 WHERE id = ANY($1::uuid[])
		   AND created_by = $2
		   AND NOT (segment_type = 'lift' AND osm_lift_id IS NOT NULL)`,
		ids, userID)
	if err != nil {
		return 0, fmt.Errorf("delete segments: %w", err)
	}
	return res.RowsAffected(), nil
}
