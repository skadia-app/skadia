package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

// Sentinel errors for segment operations — use errors.Is() in handlers.
var (
	ErrSegmentNotFound                           = errors.New("segment not found")
	ErrSegmentNotAuthorized                      = errors.New("segment not authorized")
	ErrSegmentOSMLift                            = errors.New("OSM-imported lift segments cannot be deleted")
	ErrSegmentValidation                         = errors.New("segment validation failed")
	ErrSegmentPublishPrivacyConfirmationRequired = errors.New("segment publish privacy confirmation required")
)

// Segment proximity: an activity track and a segment track match when they
// pass within segmentNearDistanceM of each other (geodesic distance).
//
// The geodesic check alone cannot use a GiST index (the indexes are on the
// geometry columns, not on geography casts), so the queries first narrow the
// rows with bounding boxes: segmentNearBoxSQL grows a geometry's box by at
// least segmentNearDistanceM in every direction, so a geometry within that
// distance always overlaps it. North-south the margin is 0.001 degrees (at
// least 110 m); east-west it is 0.001/cos(latitude) degrees at the box's
// highest absolute latitude plus the north-south margin, with the latitude
// capped at 89.99 degrees. A grown box that reaches past longitude +-180 is
// also tested shifted by 360 degrees, so tracks on opposite sides of the
// antimeridian still overlap one of the two boxes.
const segmentNearDistanceM = 100

// segmentNearBoxSQL returns the grown box of the geometry or box expression
// expr. The expression is repeated; pass a column or a precomputed value.
func segmentNearBoxSQL(expr string) string {
	return fmt.Sprintf(`ST_Expand(%[1]s,
			0.001 / cos(radians(LEAST(GREATEST(abs(ST_YMin(%[1]s)), abs(ST_YMax(%[1]s))) + 0.001, 89.99))),
			0.001)`, expr)
}

// segmentNearWrappedBoxSQL returns the geometry box shifted by 360 degrees
// toward the other side of the antimeridian when it reaches past longitude
// +-180, and the box unchanged otherwise. The expression is repeated; pass a
// column or a precomputed value.
func segmentNearWrappedBoxSQL(box string) string {
	return fmt.Sprintf(`ST_Translate(%[1]s,
			CASE WHEN ST_XMax(%[1]s) > 180 THEN -360 WHEN ST_XMin(%[1]s) < -180 THEN 360 ELSE 0 END, 0)`, box)
}

// segmentNearBoxesSQL returns the box test of the geometry a against the grown
// box and its antimeridian-wrapped copy. Both operands are index-usable.
func segmentNearBoxesSQL(a, box, wrappedBox string) string {
	return fmt.Sprintf(`(%[1]s && %[2]s OR %[1]s && %[3]s)`, a, box, wrappedBox)
}

// segmentTracksNearSQL returns the exact proximity predicate between the
// tracks a and b, preceded by the cheap box test of a against b's grown box.
// b's box is computed per row, so b should be the smaller track. The result
// contains no '%' and may be concatenated into fmt format strings.
func segmentTracksNearSQL(a, b string) string {
	box := segmentNearBoxSQL(b)
	return segmentNearBoxesSQL(a, box, segmentNearWrappedBoxSQL(box)) +
		fmt.Sprintf(`
		  AND ST_DWithin(%[1]s::geography, %[2]s::geography, %[3]d)`, b, a, segmentNearDistanceM)
}

// segmentVersionsNearSQL returns the box test of the geometry column col
// against the grown box around every stored track of the segment
// segmentIDExpr. The boxes do not depend on the outer row, so the test probes
// the column's track index before the per-version check.
func segmentVersionsNearSQL(col, segmentIDExpr string) string {
	return segmentExtentNearSQL(col, fmt.Sprintf(`SELECT ST_Extent(track) AS e FROM segment_versions
			      WHERE segment_id = %s AND track IS NOT NULL`, segmentIDExpr))
}

// segmentExtentNearSQL returns the box test of col against the grown box of
// the extent e returned by extentQuery, and its antimeridian-wrapped copy.
func segmentExtentNearSQL(col, extentQuery string) string {
	from := fmt.Sprintf(`FROM (SELECT ST_SetSRID(%s::geometry, 4326) AS box
			FROM (%s) ext) b`, segmentNearBoxSQL("ext.e"), extentQuery)
	return segmentNearBoxesSQL(col,
		"(SELECT b.box "+from+")",
		"(SELECT "+segmentNearWrappedBoxSQL("b.box")+" "+from+")")
}

// CandidateSegment holds info for spatial pre-filtered segment matching.
type CandidateSegment struct {
	SegmentID              string
	VersionID              string
	SportGroup             string
	DistanceM              float64
	SegmentType            string
	TypeMeta               map[string]any
	TrackWKB               []byte // Segment track as WKB for in-memory Hausdorff
	Bidirectional          bool
	ActivityTraitBucketKey string
	RankAllowed            bool
	CompletionAllowed      bool
	EligibilitySourceHash  string
}

type CheckpointCandidateSegment struct {
	CandidateSegment
	Controls []model.CheckpointControl
}

// GetSpatialCandidateSegments returns segments whose active version passes
// within segmentNearDistanceM of the activity track, filtered by the course
// eligibility projection. The activity's grown box is computed once and
// probes the segment track index; the exact geodesic check runs only on
// segments whose box overlaps it.
func (db *DB) GetSpatialCandidateSegments(ctx context.Context, activityID, userID, activityTraitBucketKey string, activityDate time.Time) ([]CandidateSegment, error) {
	query := `
		WITH near AS MATERIALIZED (
			SELECT g.track_full, g.box, ` + segmentNearWrappedBoxSQL("g.box") + ` AS wrapped_box
			FROM (
				SELECT at.track_full, ` + segmentNearBoxSQL("at.track_full") + ` AS box
				FROM activity_tracks at
				WHERE at.activity_id = $1 AND at.track_full IS NOT NULL
			) g
		), near_segment AS MATERIALIZED (
			SELECT DISTINCT v.segment_id
			FROM near JOIN segment_versions v
			  ON ` + segmentNearBoxesSQL("v.track", "near.box", "near.wrapped_box") + `
		)
		SELECT s.id, sv.id, s.sport_group, COALESCE(s.distance_m, 0),
		       s.segment_type, COALESCE(s.segment_type_meta, '{}'),
		       ST_AsBinary(sv.track), s.bidirectional,
		       cep.activity_trait_bucket_key, cep.rank_allowed,
		       cep.completion_allowed, cep.source_hash
		FROM near_segment ns
		JOIN segments s ON s.id = ns.segment_id
		` + activeCourseGPSV1VersionLateral("JOIN", "s.id", "$4", "id, track") + `
		JOIN target_course_eligibility_projection cep
		  ON cep.target_kind = 'segment'
		 AND cep.target_id = s.id
		 AND cep.target_version_id = sv.id
		 AND cep.activity_trait_bucket_key = $3
		 AND cep.match_allowed = true
		CROSS JOIN near
		WHERE ` + visibleSegmentExportSQL("s", "$2") + `
		  AND sv.track IS NOT NULL
		  AND ` + segmentNearBoxesSQL("sv.track", "near.box", "near.wrapped_box") + `
		  AND ST_DWithin(near.track_full::geography, sv.track::geography, ` + fmt.Sprint(segmentNearDistanceM) + `)`
	rows, err := db.Pool.Query(ctx, query, activityID, userID, activityTraitBucketKey, activityDate)
	if err != nil {
		return nil, fmt.Errorf("get spatial candidate segments: %w", err)
	}
	defer rows.Close()

	var result []CandidateSegment
	for rows.Next() {
		var c CandidateSegment
		var rawMeta json.RawMessage
		if err := rows.Scan(&c.SegmentID, &c.VersionID, &c.SportGroup, &c.DistanceM,
			&c.SegmentType, &rawMeta, &c.TrackWKB, &c.Bidirectional,
			&c.ActivityTraitBucketKey, &c.RankAllowed, &c.CompletionAllowed,
			&c.EligibilitySourceHash); err != nil {
			return nil, fmt.Errorf("scan candidate segment: %w", err)
		}
		if len(rawMeta) > 0 && string(rawMeta) != "{}" {
			_ = json.Unmarshal(rawMeta, &c.TypeMeta)
		}
		result = append(result, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("get spatial candidate segments: %w", err)
	}
	return result, nil
}

func ApplyCandidateEligibilityToEffort(e *model.SegmentEffort, candidate CandidateSegment) {
	e.ActivityTraitBucketKey = candidate.ActivityTraitBucketKey
	e.EligibilityPolicyKey = courseEligibilityPolicyKey
	e.EligibilityPolicyVersion = courseEligibilityPolicyVersion
	e.EligibilitySourceHash = candidate.EligibilitySourceHash
	e.InLeaderboard = candidate.RankAllowed
}

func (db *DB) GetCheckpointCandidateSegments(ctx context.Context, activityID, userID, activityTraitBucketKey string, activityDate time.Time) ([]CheckpointCandidateSegment, error) {
	query := `
		SELECT s.id, sv.id, s.sport_group, COALESCE(s.distance_m, 0),
		       s.segment_type, COALESCE(s.segment_type_meta, '{}'),
		       s.bidirectional,
		       cep.activity_trait_bucket_key, cep.rank_allowed,
		       cep.completion_allowed, cep.source_hash
		FROM segments s
		` + activeSegmentCourseVersionLateral("JOIN", "s.id", "s.course_kind", "$4", "id") + `
		JOIN checkpoint_course_projection cp ON cp.segment_id = s.id AND cp.active_segment_version_id = sv.id
		JOIN target_course_eligibility_projection cep
		  ON cep.target_kind = 'segment'
		 AND cep.target_id = s.id
		 AND cep.target_version_id = sv.id
		 AND cep.activity_trait_bucket_key = $3
		 AND cep.match_allowed = true
		JOIN activity_tracks at ON at.activity_id = $1
		WHERE s.course_kind = 'checkpoint_sequence'
		  AND ` + visibleSegmentExportSQL("s", "$2") + `
		  AND at.track_full IS NOT NULL
		  AND NOT EXISTS (
		      SELECT 1
		      FROM course_version_controls c
		      WHERE c.segment_version_id = sv.id
		        AND c.required = true
		        AND NOT (
		            (
		                c.geometry_shape IN ('point', 'circle')
		                AND ST_DWithin(
		                    at.track_full::geography,
		                    c.geom::geography,
		                    GREATEST(COALESCE(c.hit_radius_m, c.area_radius_m, 0), 1)
		                )
		            )
		            OR (
		                c.geometry_shape IN ('polygon', 'multipolygon')
		                AND ST_Intersects(at.track_full, c.geom)
		            )
		        )
		  )`
	rows, err := db.Pool.Query(ctx, query, activityID, userID, activityTraitBucketKey, activityDate)
	if err != nil {
		return nil, fmt.Errorf("get checkpoint candidate segments: %w", err)
	}
	defer rows.Close()

	var result []CheckpointCandidateSegment
	var versionIDs []string
	for rows.Next() {
		var c CheckpointCandidateSegment
		var rawMeta json.RawMessage
		if err := rows.Scan(&c.SegmentID, &c.VersionID, &c.SportGroup, &c.DistanceM,
			&c.SegmentType, &rawMeta, &c.Bidirectional,
			&c.ActivityTraitBucketKey, &c.RankAllowed, &c.CompletionAllowed,
			&c.EligibilitySourceHash); err != nil {
			return nil, fmt.Errorf("scan checkpoint candidate segment: %w", err)
		}
		if len(rawMeta) > 0 && string(rawMeta) != "{}" {
			_ = json.Unmarshal(rawMeta, &c.TypeMeta)
		}
		result = append(result, c)
		versionIDs = append(versionIDs, c.VersionID)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("get checkpoint candidate segments: %w", err)
	}
	controlsByVersionID, err := db.getCheckpointControlsByVersionIDs(ctx, versionIDs)
	if err != nil {
		return nil, err
	}
	for i := range result {
		controls := controlsByVersionID[result[i].VersionID]
		if controls == nil {
			controls = []model.CheckpointControl{}
		}
		result[i].Controls = controls
	}
	return result, nil
}

func (db *DB) getCheckpointControlsByVersionIDs(ctx context.Context, segmentVersionIDs []string) (map[string][]model.CheckpointControl, error) {
	controlsByVersionID := make(map[string][]model.CheckpointControl, len(segmentVersionIDs))
	if len(segmentVersionIDs) == 0 {
		return controlsByVersionID, nil
	}
	rows, err := db.Pool.Query(ctx, `
		SELECT segment_version_id::text, id::text, sequence_index, role, primitive, geometry_shape, label,
		       ST_AsGeoJSON(geom), hit_radius_m, area_radius_m, required
		FROM course_version_controls
		WHERE segment_version_id = ANY($1)
		ORDER BY segment_version_id, sequence_index
	`, segmentVersionIDs)
	if err != nil {
		return nil, fmt.Errorf("batch load checkpoint controls: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var versionID string
		var control model.CheckpointControl
		var geometry string
		if err := rows.Scan(&versionID, &control.ID, &control.SequenceIndex, &control.Role, &control.Primitive,
			&control.GeometryShape, &control.Label, &geometry, &control.HitRadiusM,
			&control.AreaRadiusM, &control.Required); err != nil {
			return nil, fmt.Errorf("scan checkpoint control: %w", err)
		}
		control.Geometry = json.RawMessage(geometry)
		controlsByVersionID[versionID] = append(controlsByVersionID[versionID], control)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate checkpoint controls: %w", err)
	}
	return controlsByVersionID, nil
}

func (db *DB) GetSegmentMatchActivityContext(ctx context.Context, activityID string) (SegmentMatchActivityContext, error) {
	var result SegmentMatchActivityContext
	err := db.Pool.QueryRow(ctx, `
		SELECT COALESCE(is_indoor, false),
		       COALESCE(is_virtual, false),
		       COALESCE(is_electric, false)
		FROM activities
		WHERE id = $1`, activityID).Scan(&result.IsIndoor, &result.IsVirtual, &result.IsElectric)
	if err != nil {
		return result, fmt.Errorf("get segment match activity context: %w", err)
	}
	return result, nil
}

// SegmentEndpoints holds start/end coordinates and length of a segment version.
type SegmentEndpoints struct {
	StartLat float64
	StartLng float64
	EndLat   float64
	EndLng   float64
	LengthM  float64
}

// GetSegmentEndpoints returns start/end point coordinates and geographic length of a segment version.
func (db *DB) GetSegmentEndpoints(ctx context.Context, versionID string) (*SegmentEndpoints, error) {
	var ep SegmentEndpoints
	err := db.Pool.QueryRow(ctx, `
		SELECT ST_Y(ST_StartPoint(track)), ST_X(ST_StartPoint(track)),
		       ST_Y(ST_EndPoint(track)), ST_X(ST_EndPoint(track)),
		       ST_Length(track::geography)
		FROM segment_versions
		WHERE id = $1 AND track IS NOT NULL`, versionID,
	).Scan(&ep.StartLat, &ep.StartLng, &ep.EndLat, &ep.EndLng, &ep.LengthM)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get segment endpoints: %w", err)
	}
	return &ep, nil
}

// GetSegmentEndpointsBatch returns endpoints for multiple segment versions in a single query.
func (db *DB) GetSegmentEndpointsBatch(ctx context.Context, versionIDs []string) (map[string]*SegmentEndpoints, error) {
	if len(versionIDs) == 0 {
		return map[string]*SegmentEndpoints{}, nil
	}

	rows, err := db.Pool.Query(ctx, `
		SELECT id,
		       ST_Y(ST_StartPoint(track)), ST_X(ST_StartPoint(track)),
		       ST_Y(ST_EndPoint(track)), ST_X(ST_EndPoint(track)),
		       ST_Length(track::geography)
		FROM segment_versions
		WHERE id = ANY($1) AND track IS NOT NULL`, versionIDs,
	)
	if err != nil {
		return nil, fmt.Errorf("get segment endpoints batch: %w", err)
	}
	defer rows.Close()

	result := make(map[string]*SegmentEndpoints, len(versionIDs))
	for rows.Next() {
		var id string
		var ep SegmentEndpoints
		if err := rows.Scan(&id, &ep.StartLat, &ep.StartLng, &ep.EndLat, &ep.EndLng, &ep.LengthM); err != nil {
			return nil, fmt.Errorf("get segment endpoints batch scan: %w", err)
		}
		result[id] = &ep
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("get segment endpoints batch rows: %w", err)
	}
	return result, nil
}

// GPSStreamPoint is a lightweight GPS point with timestamp for matching.
type GPSStreamPoint struct {
	Time      time.Time
	Lat       float64
	Lng       float64
	SpeedMs   *float64 // NEW: speed in m/s (nullable)
	HeartRate *int     // NEW: heart rate in bpm (nullable)
	PowerW    *int     // NEW: power in watts (nullable)
	AltitudeM *float64 // NEW: altitude in meters (nullable)
}

// GetActivityGPSStream returns all GPS stream points (time, lat, lng) for an activity,
// ordered chronologically. Only points with valid GPS coordinates are returned.
// The load is bounded by the stored stream time range when that is valid
// (loadActivityStreamRows).
func (db *DB) GetActivityGPSStream(ctx context.Context, activityID string) ([]GPSStreamPoint, error) {
	return getActivityGPSStream(ctx, db.Pool, activityID)
}

func getActivityGPSStream(ctx context.Context, q Querier, activityID string) ([]GPSStreamPoint, error) {
	var points []GPSStreamPoint
	err := loadActivityStreamRows(ctx, q, activityID, `
		SELECT "time", lat, lng, speed_ms, heart_rate, power_w, altitude_m
		FROM activity_streams
		WHERE activity_id = $1 AND lat IS NOT NULL AND lng IS NOT NULL`, `
		ORDER BY "time" ASC`,
		nil, nil, func() { points = nil },
		func(rows pgx.Rows) error {
			var p GPSStreamPoint
			if err := rows.Scan(&p.Time, &p.Lat, &p.Lng, &p.SpeedMs, &p.HeartRate, &p.PowerW, &p.AltitudeM); err != nil {
				return fmt.Errorf("scan GPS stream point: %w", err)
			}
			points = append(points, p)
			return nil
		})
	if err != nil {
		return nil, fmt.Errorf("get activity GPS stream: %w", err)
	}
	return points, nil
}

// InsertDetectedLaps batch-inserts detected laps for an activity.
func (db *DB) InsertDetectedLaps(ctx context.Context, activityID string, laps []model.DetectedLap) error {
	return insertDetectedLaps(ctx, db.Pool, activityID, laps)
}

// ReplaceDetectedLaps only retires the previous result once detection has
// succeeded. A failed insert restores the entire previous set.
func (db *DB) ReplaceDetectedLaps(ctx context.Context, userID, activityID string, laps []model.DetectedLap) error {
	return pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		var one int
		if err := tx.QueryRow(ctx, `SELECT 1 FROM activities WHERE id=$1 AND user_id=$2 FOR NO KEY UPDATE`, activityID, userID).Scan(&one); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM activity_detected_laps WHERE activity_id=$1`, activityID); err != nil {
			return err
		}
		return insertDetectedLaps(ctx, tx, activityID, laps)
	})
}

func insertDetectedLaps(ctx context.Context, q Querier, activityID string, laps []model.DetectedLap) error {
	if len(laps) == 0 {
		return nil
	}
	for _, lap := range laps {
		_, err := q.Exec(ctx, `
			INSERT INTO activity_detected_laps (
				activity_id, lap_number, start_time, end_time, elapsed_time_s,
				distance_m, avg_speed_ms, avg_heart_rate, avg_power_w, avg_cadence,
				total_ascent_m, total_descent_m, start_lat, start_lng
			) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)`,
			activityID, lap.LapNumber, lap.StartTime, lap.EndTime, lap.ElapsedTimeS,
			lap.DistanceM, lap.AvgSpeedMs, lap.AvgHeartRate, lap.AvgPowerW, lap.AvgCadence,
			lap.TotalAscentM, lap.TotalDescentM, lap.StartLat, lap.StartLng,
		)
		if err != nil {
			return fmt.Errorf("insert detected lap %d: %w", lap.LapNumber, err)
		}
	}
	return nil
}

// GetDetectedLaps returns all detected laps for an activity, ordered by lap number.
func (db *DB) GetDetectedLaps(ctx context.Context, activityID string) ([]model.DetectedLap, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT id, activity_id, lap_number, start_time, end_time, elapsed_time_s,
		       distance_m, avg_speed_ms, avg_heart_rate, avg_power_w, avg_cadence,
		       total_ascent_m, total_descent_m, start_lat, start_lng
		FROM activity_detected_laps
		WHERE activity_id = $1
		ORDER BY lap_number ASC`, activityID)
	if err != nil {
		return nil, fmt.Errorf("get detected laps: %w", err)
	}
	defer rows.Close()

	var laps []model.DetectedLap
	for rows.Next() {
		var l model.DetectedLap
		if err := rows.Scan(
			&l.ID, &l.ActivityID, &l.LapNumber, &l.StartTime, &l.EndTime, &l.ElapsedTimeS,
			&l.DistanceM, &l.AvgSpeedMs, &l.AvgHeartRate, &l.AvgPowerW, &l.AvgCadence,
			&l.TotalAscentM, &l.TotalDescentM, &l.StartLat, &l.StartLng,
		); err != nil {
			return nil, fmt.Errorf("scan detected lap: %w", err)
		}
		laps = append(laps, l)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("get detected laps: %w", err)
	}
	if laps == nil {
		laps = []model.DetectedLap{}
	}
	return laps, nil
}

// DeleteDetectedLaps removes all detected laps for an activity.
func (db *DB) DeleteDetectedLaps(ctx context.Context, activityID string) error {
	_, err := db.Pool.Exec(ctx,
		`DELETE FROM activity_detected_laps WHERE activity_id = $1`, activityID)
	if err != nil {
		return fmt.Errorf("delete detected laps: %w", err)
	}
	return nil
}

// LapDetectionEnabled defaults to enabled only when the owner has no setting.
func (db *DB) LapDetectionEnabled(ctx context.Context, userID string) (bool, error) {
	var enabled bool
	err := db.Pool.QueryRow(ctx, `SELECT COALESCE((SELECT enable_lap_detection FROM user_enrichment_settings WHERE user_id=$1),true)`, userID).Scan(&enabled)
	return enabled, err
}

func (db *DB) IsLapDetectionEnabled(ctx context.Context, userID string) bool {
	enabled, err := db.LapDetectionEnabled(ctx, userID)
	return err == nil && enabled
}

func sportGroupFromTuple(sportType, subType string) string {
	if group, ok := sport.SegmentProjectionGroupForTuple(sportType, subType); ok {
		return group
	}
	return "generic"
}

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
