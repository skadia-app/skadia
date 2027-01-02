package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"
	"github.com/paulmach/orb"

	"github.com/skadia-app/skadia/services/api/internal/accesssql"
	"github.com/skadia-app/skadia/services/api/internal/geo"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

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

const createdSegmentColumns = `id, created_by, name, description, sport_group,
	allowed_predicates, segment_type, segment_type_meta,
	source_activity_id, osm_lift_id, distance_m, elevation_gain_m,
	effort_count, athlete_count, visibility, access_scope_id,
	route_hash, created_at, terrain_type, climb_type,
	elevation_kind, bidirectional, course_kind`

// scanCreatedSegment reads createdSegmentColumns.
func scanCreatedSegment(row pgx.Row) (*model.Segment, error) {
	var s model.Segment
	var predicates []byte
	if err := row.Scan(
		&s.ID, &s.CreatedBy, &s.Name, &s.Description, &s.SportGroup,
		&predicates, &s.SegmentType, &s.SegmentTypeMeta,
		&s.SourceActivityID, &s.OsmLiftID, &s.DistanceM, &s.ElevationGainM,
		&s.EffortCount, &s.AthleteCount, &s.Visibility, &s.AccessScopeID,
		&s.RouteHash, &s.CreatedAt, &s.TerrainType, &s.ClimbType,
		&s.ElevationKind, &s.Bidirectional, &s.CourseKind,
	); err != nil {
		return nil, err
	}
	var err error
	if s.AllowedPredicates, err = decodeSegmentPredicates(predicates); err != nil {
		return nil, fmt.Errorf("decode segment predicates: %w", err)
	}
	return &s, nil
}

func (db *DB) createSegmentTx(ctx context.Context, tx pgx.Tx, userID string, create *model.SegmentCreate) (*model.Segment, error) {
	course, err := newSegmentCourse(ctx, tx, create.GeoJSONTrack)
	if err != nil {
		return nil, err
	}
	return db.insertSegmentTx(ctx, tx, userID, create, course)
}

func (db *DB) insertSegmentTx(ctx context.Context, tx pgx.Tx, userID string, create *model.SegmentCreate, course segmentCourse) (*model.Segment, error) {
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
	if create.SegmentType == SegmentTypeLap {
		bidirectional = false
		segmentTypeMeta = lapTypeMeta(segmentTypeMeta)
	}
	allowedPredicates, segmentSportGroup, err := segmentSportsForCreate(create.SegmentType, create.SportGroup, create.AllowedPredicates)
	if err != nil {
		return nil, err
	}
	allowedPredicatesJSON, err := marshalSegmentPredicates(allowedPredicates)
	if err != nil {
		return nil, fmt.Errorf("marshal segment predicates: %w", err)
	}
	var elevationKind any
	if create.ElevationKind != nil {
		elevationKind = *create.ElevationKind
	}
	visibility := model.SegmentVisibilityOrDefault(create.Visibility)
	if err := LockZonesForNewObjectsTx(ctx, tx, userID); err != nil {
		return nil, err
	}
	if err := validateSegmentAccessScopeForOwner(ctx, tx, visibility, create.AccessScopeID, userID); err != nil {
		return nil, err
	}

	// Insert segment
	s, err := scanCreatedSegment(tx.QueryRow(ctx, `
			INSERT INTO segments (
				created_by, name, description, sport_group, segment_type,
				segment_type_meta, source_activity_id, terrain_type, climb_type,
				elevation_kind, visibility, access_scope_id, allowed_predicates,
				bidirectional, route_hash
			)
			VALUES (
				$1, $2, $3, $4, $5,
				$6, $7, $8, $9,
				$10, $11, $12, $13,
				$14, $15
			)
			RETURNING `+createdSegmentColumns,
		userID, create.Name, create.Description, segmentSportGroup,
		create.SegmentType, segmentTypeMeta, create.SourceActivityID,
		create.TerrainType, create.ClimbType, elevationKind, visibility, create.AccessScopeID,
		allowedPredicatesJSON, bidirectional, create.RouteHash,
	))
	if err != nil {
		return nil, fmt.Errorf("insert segment: %w", err)
	}

	trackGeoJSON, err := normalizeSegmentTrackForType(ctx, tx, create.SegmentType, course.track)
	if err != nil {
		return nil, err
	}

	if trackGeoJSON != course.track && course.points == maxSegmentCoursePoints {
		// Closing a lap adds its first point once more.
		return nil, SegmentCourseInvalid("too_many_points")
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

	if err := confirmSegmentZoneOverlapTx(ctx, tx, s.ID, userID, create.PrivacyZoneConfirmed); err != nil {
		return nil, err
	}

	return s, nil
}

// similarSegmentDistanceM is the Hausdorff distance in meters below which two
// segment tracks count as the same course. Their lengths may differ by the
// share similarSegmentLengthDiff, so that a course and two laps of it, or the
// way there and back, stay apart.
const (
	similarSegmentDistanceM  = 30
	similarSegmentLengthDiff = 0.2
	// similarSegmentProbes is the number of parts between the points of an
	// imported course that are checked before the whole lines are compared.
	similarSegmentProbes = 8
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
	course, err := newSegmentCourse(ctx, tx, create.GeoJSONTrack)
	if err != nil {
		return "", false, err
	}
	similar, err := similarSegmentExistsTx(ctx, tx, userID, create.SportGroup, course)
	if err != nil {
		return "", false, fmt.Errorf("find similar segment: %w", err)
	}
	if similar {
		return "", false, nil
	}
	s, err := db.insertSegmentTx(ctx, tx, userID, create, course)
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
// track than to those of its reverse. ST_HausdorffDistance measures at the
// points of the tracks, so tracks with long edges are compared once more along
// the edges.
//
// Comparing two whole lines takes time in proportion to the product of their
// numbers of points. The Hausdorff distance is at least the distance of any
// point of one track to the other track, so a few points of the imported track,
// among them both ends, rule out most other courses first. They are measured
// like the Hausdorff distance, with some room for rounding. The geodesic
// distance comes last. It matters near the poles, where the projection
// stretches the limit. CASE keeps that order: the planner may reorder
// conditions joined by AND.
func similarSegmentExistsTx(ctx context.Context, tx pgx.Tx, userID, sportGroup string, course segmentCourse) (bool, error) {
	rows, err := tx.Query(ctx, `
		WITH imported AS MATERIALIZED (
			SELECT track, ST_Length(track::geography) AS length_m,
			       -- As geo.MercatorDistance.
			       $4 / cos(radians(ST_Y(ST_StartPoint(track)))) AS mercator_distance,
			       ARRAY(SELECT ST_PointN(track, 1 + part * (ST_NPoints(track) - 1) / $6::int)
			             FROM generate_series(0, $6::int) AS part) AS probes
			FROM (SELECT ST_SetSRID(ST_GeomFromGeoJSON($3), 4326) AS track) t
		)
		SELECT ST_AsBinary(sv.track), imported.mercator_distance
		FROM imported
		JOIN segment_versions candidate ON `+trackBoxNearSQL("candidate.track", "imported.track")+`
		JOIN segments s ON s.id = candidate.segment_id
		`+activeCourseGPSV1VersionLateral("JOIN", "s.id", "CURRENT_TIMESTAMP", "id, track")+`
		WHERE `+visibleSegmentAccessSQL("s", "$1", "false")+`
		  AND s.segment_type = 'standard' AND s.sport_group = $2 AND s.allowed_predicates IS NULL
		  AND candidate.id = sv.id
		  AND abs(ST_Length(sv.track::geography) - imported.length_m) <= $5 * imported.length_m
		  AND CASE
			WHEN NOT s.bidirectional AND NOT (
				ST_DistanceSphere(ST_StartPoint(sv.track), ST_StartPoint(imported.track)) < $4
				AND ST_DistanceSphere(ST_EndPoint(sv.track), ST_EndPoint(imported.track)) < $4) THEN false
			WHEN EXISTS (
				SELECT 1 FROM unnest(imported.probes) AS probe(point)
				WHERE NOT ST_DWithin(ST_Transform(probe.point, 3857), ST_Transform(sv.track, 3857), imported.mercator_distance * 1.01)) THEN false
			WHEN ST_HausdorffDistance(ST_Transform(sv.track, 3857), ST_Transform(imported.track, 3857)) < imported.mercator_distance
				THEN ST_DWithin(imported.track::geography, sv.track::geography, $7)
			ELSE false END
		  AND (s.bidirectional OR (
			SELECT sum(ST_DistanceSphere(ST_LineInterpolatePoint(sv.track, part), ST_LineInterpolatePoint(imported.track, part)))
			       <= sum(ST_DistanceSphere(ST_LineInterpolatePoint(sv.track, part), ST_LineInterpolatePoint(imported.track, 1 - part)))
			FROM unnest(ARRAY[0.1, 0.2, 0.3, 0.4, 0.6, 0.7, 0.8, 0.9]::float8[]) AS part))`,
		userID, sportGroup, course.track, float64(similarSegmentDistanceM), similarSegmentLengthDiff, similarSegmentProbes, trackNearDistanceM)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	imported := geo.LineStringToMercator(course.line)
	for rows.Next() {
		var wkb []byte
		var limit float64
		if err := rows.Scan(&wkb, &limit); err != nil {
			return false, err
		}
		existing, err := storedLine(wkb)
		if err != nil {
			return false, err
		}
		existing = geo.LineStringToMercator(existing)
		if geo.LineCoveredPlanar(existing, imported, limit) && geo.LineCoveredPlanar(imported, existing, limit) {
			return true, nil
		}
	}
	return false, rows.Err()
}

func storedLine(wkb []byte) (orb.LineString, error) {
	geometry, err := geo.UnmarshalWKB(wkb)
	if err != nil {
		return nil, fmt.Errorf("decode line: %w", err)
	}
	line, ok := geometry.(orb.LineString)
	if !ok {
		return nil, fmt.Errorf("unexpected line %T", geometry)
	}
	return line, nil
}

// ImportedLiftSQL matches lifts imported from map data.
func ImportedLiftSQL(segments string) string {
	return accesssql.ImportedLiftSQL(segments)
}

// IsImportedLift reports whether the segment is a lift imported from map data.
func IsImportedLift(ctx context.Context, q Querier, segmentID string) (bool, error) {
	var imported bool
	err := q.QueryRow(ctx, `SELECT `+ImportedLiftSQL("segments")+` FROM segments WHERE id = $1`, segmentID).Scan(&imported)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("check for imported lift: %w", err)
	}
	return imported, nil
}

func (db *DB) DeleteSegment(ctx context.Context, userID, segmentID string, isAdmin bool) error {
	var importedLift bool
	var createdBy string
	err := db.Pool.QueryRow(ctx,
		`SELECT `+ImportedLiftSQL("segments")+`, created_by FROM segments WHERE id = $1`,
		segmentID).Scan(&importedLift, &createdBy)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrSegmentNotFound
	}
	if err != nil {
		return fmt.Errorf("delete segment: %w", err)
	}
	if !isAdmin && createdBy != userID {
		return ErrSegmentNotAuthorized
	}
	if importedLift {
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
// Lifts imported from map data are silently skipped.
// Returns the number of rows actually deleted.
func (db *DB) DeleteSegments(ctx context.Context, ids []string, userID string) (int64, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	res, err := db.Pool.Exec(ctx,
		`DELETE FROM segments
		 WHERE id = ANY($1::uuid[])
		   AND created_by = $2
		   AND NOT `+ImportedLiftSQL("segments"),
		ids, userID)
	if err != nil {
		return 0, fmt.Errorf("delete segments: %w", err)
	}
	return res.RowsAffected(), nil
}
