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
	ErrSegmentNotFound                 = errors.New("segment not found")
	ErrSegmentNotAuthorized            = errors.New("segment not authorized")
	ErrSegmentOSMLift                  = errors.New("lifts imported from map data are managed by the lift detection")
	ErrSegmentValidation               = errors.New("segment validation failed")
	ErrSegmentSettingsOwnerOnly        = errors.New("only the owner may change type, sports and direction of a segment or create a new version")
	ErrPrivacyZoneConfirmationRequired = errors.New("privacy zone confirmation required")
)

// Stop detection looks for geometries within trackNearDistanceM of a track
// (geodesic distance). For a ride on a course the track must pass the boxes at
// both ends, see reachesCourseEndsSQL. The import of segments measures the
// distance last, see similarSegmentExistsTx.
//
// The geodesic check alone cannot use a GiST index (the indexes are on the
// geometry columns, not on geography casts), so the queries first narrow the
// rows with bounding boxes: segmentNearBoxSQL grows a geometry's box by at
// least trackNearDistanceM in every direction outside the polar cap. North-south
// the margin is 0.001 degrees (at
// least 110 m); east-west it is 0.001/cos(latitude) degrees at the box's
// highest absolute latitude plus the north-south margin, with the latitude
// capped at 89.99 degrees. A grown box that reaches past longitude +-180 is
// also tested shifted by 360 degrees, so tracks on opposite sides of the
// antimeridian still overlap one of the two boxes.
const trackNearDistanceM = 100

// segmentNearBoxSQL returns the grown box of the geometry or box expression
// expr. The expression is repeated; pass a column or a precomputed value.
func segmentNearBoxSQL(expr string) string {
	return fmt.Sprintf(`ST_Expand(%[1]s,
			0.001 / cos(radians(LEAST(GREATEST(abs(ST_YMin(%[1]s)), abs(ST_YMax(%[1]s))) + 0.001, 89.99))),
			0.001)`, expr)
}

// segmentEndNearBoxSQL avoids narrowing the endpoint box with the longitude
// scale clamp near the poles. Keep the latitude margin but include all longitudes
// there, since even widely separated longitudes can be within the matching radius.
func segmentEndNearBoxSQL(point string) string {
	return fmt.Sprintf(`CASE WHEN abs(ST_Y(%[1]s)) + 0.001 >= 89.99
			THEN ST_MakeEnvelope(-180, GREATEST(-90, ST_Y(%[1]s) - 0.001),
				180, LEAST(90, ST_Y(%[1]s) + 0.001), ST_SRID(%[1]s))
			ELSE %[2]s END`, point, segmentNearBoxSQL(point))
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

// trackBoxNearSQL checks whether the boxes of geometry a and track b are close
// enough for a distance of trackNearDistanceM. It can use a's spatial index.
// The expression b is repeated; pass a column or a precomputed value.
func trackBoxNearSQL(a, b string) string {
	box := segmentNearBoxSQL(b)
	return segmentNearBoxesSQL(a, box, segmentNearWrappedBoxSQL(box))
}

// Within100MetersSQL checks whether geometry a is within 100 m of track b.
// The box test can use a's spatial index. Pass SQL column expressions,
// preferably a precomputed track for b since its box is used repeatedly.
func Within100MetersSQL(a, b string) string {
	return trackBoxNearSQL(a, b) + fmt.Sprintf(`
		  AND ST_DWithin(%[1]s::geography, %[2]s::geography, %[3]d)`, b, a, trackNearDistanceM)
}

// intersectsNearBoxSQL checks whether a track passes through a grown box or its
// copy across the antimeridian. The bounding box of a track alone can cover a
// wide area the rider never visited.
func intersectsNearBoxSQL(track, box string) string {
	wrapped := segmentNearWrappedBoxSQL(box)
	return "(" + segmentNearBoxesSQL(track, box, wrapped) +
		" AND (ST_Intersects(" + track + "," + box + ") OR ST_Intersects(" + track + "," + wrapped + ")))"
}

// reachesCourseEndsSQL checks whether a ride comes near both ends of the course
// of a segment version, given by its alias. Every match needs that: it has
// recorded points, which are vertices of the track, within
// SegmentEndpointProximityM of both ends. A lap only has a finish, where its
// line starts; the lines of older lap courses need not end there. The grown
// boxes reach at least trackNearDistanceM, so no match is lost. The track and
// the course must not be NULL.
//
// Do not compare a ride and a course by the geodesic distance of their lines
// instead. That takes time in proportion to the product of their numbers of
// points.
func reachesCourseEndsSQL(track, version string) string {
	return `NOT EXISTS (
		SELECT 1
		FROM (
			SELECT ` + segmentEndNearBoxSQL("p.point") + ` AS box
			FROM unnest(ARRAY[
				ST_StartPoint(` + version + `.track),
				CASE WHEN ` + version + `.eligibility_segment_type = '` + SegmentTypeLap + `'
				     THEN ST_StartPoint(` + version + `.track) ELSE ST_EndPoint(` + version + `.track) END
			]) AS p(point)
		) course_end
		WHERE NOT ` + intersectsNearBoxSQL(track, "course_end.box") + `)`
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
	TrackWKB               []byte // Segment track as WKB for in-memory matching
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

type candidateSearch struct {
	prefix, from, exact, track string
}

// Track, type and direction come from the version valid on the activity date.
// Both passes apply the same visibility and validity checks. Only the exact
// pass fetches geometries. Discard its result if the version no longer accepts
// the activity. StoreSegmentMatch also detects newly eligible versions.
func (search candidateSearch) candidates(ctx context.Context, q Querier, scope SegmentMatchScope, key string, at time.Time) ([]CandidateSegment, error) {
	args := []any{scope.ActivityID, scope.UserID, at, scope.SegmentIDs, scope.IncludeHidden}
	query := search.prefix + " SELECT " + courseRuleColumns + search.from
	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("read nearby segment rules: %w", err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var r courseRule
		if err := rows.Scan(r.fields()...); err != nil {
			return nil, err
		}
		if r.decode(ctx) && sport.CourseMatchesBucket(r.CourseEligibilityInput, key) {
			ids = append(ids, r.TargetVersionID)
		}
	}
	if err := rows.Err(); err != nil || len(ids) == 0 {
		return nil, err
	}
	query = search.prefix + " SELECT " + courseRuleColumns + ", COALESCE(s.distance_m,0), " + search.track + search.from +
		" AND sv.id = ANY($6::uuid[]) " + search.exact + " ORDER BY s.id"
	rows, err = q.Query(ctx, query, append(args, ids)...)
	if err != nil {
		return nil, fmt.Errorf("read matching versions: %w", err)
	}
	defer rows.Close()
	var candidates []CandidateSegment
	for rows.Next() {
		var r courseRule
		var c CandidateSegment
		if err := rows.Scan(append(r.fields(), &c.DistanceM, &c.TrackWKB)...); err != nil {
			return nil, err
		}
		if !r.decode(ctx) {
			continue
		}
		decision := sport.CourseEligibilityForBucket(r.CourseEligibilityInput, key)
		if !decision.MatchAllowed {
			continue
		}
		c.SegmentID, c.VersionID = r.TargetID, r.TargetVersionID
		c.SegmentType, c.SportGroup, c.Bidirectional = r.SegmentType, r.SportGroup, r.Bidirectional
		c.ActivityTraitBucketKey, c.EligibilitySourceHash = key, decision.SourceHash
		c.RankAllowed, c.CompletionAllowed = decision.RankAllowed, true
		candidates = append(candidates, c)
	}
	return candidates, rows.Err()
}

// GetSpatialCandidateSegments returns the courses whose ends the activity
// reaches, see reachesCourseEndsSQL. It checks the boxes of the lines before it reads them.
// Only lift detection stores efforts on lifts imported from map data.
func GetSpatialCandidateSegments(ctx context.Context, q Querier, scope SegmentMatchScope, activityTraitBucketKey string, activityDate time.Time) ([]CandidateSegment, error) {
	search := candidateSearch{
		prefix: `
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
			WHERE $4::uuid[] IS NULL OR v.segment_id = ANY($4)
		)
`,
		from: `
		FROM near_segment ns JOIN segments s ON s.id = ns.segment_id
		` + activeCourseGPSV1VersionLateral("JOIN", "s.id", "$3", "*") + `
		CROSS JOIN near
		WHERE ($5 OR ` + matchableSegmentSQL("s", "$2") + `)
		  AND NOT ` + ImportedLiftSQL("s") + `
		  AND sv.track IS NOT NULL
		  AND ` + segmentNearBoxesSQL("sv.track", "near.box", "near.wrapped_box"),
		track: "ST_AsBinary(sv.track)",
		exact: " AND " + reachesCourseEndsSQL("near.track_full", "sv"),
	}
	return search.candidates(ctx, q, scope, activityTraitBucketKey, activityDate)
}

func ApplyCandidateEligibilityToEffort(e *model.SegmentEffort, candidate CandidateSegment) {
	e.ActivityTraitBucketKey = candidate.ActivityTraitBucketKey
	e.EligibilityPolicyKey = sport.CourseEligibilityPolicyKey
	e.EligibilityPolicyVersion = sport.CourseEligibilityPolicyVersion
	e.EligibilitySourceHash = candidate.EligibilitySourceHash
	e.InLeaderboard = candidate.RankAllowed
}

// GetCheckpointCandidateSegments returns the checkpoint courses whose required
// controls all lie on the activity track.
func GetCheckpointCandidateSegments(ctx context.Context, q Querier, scope SegmentMatchScope, activityTraitBucketKey string, activityDate time.Time) ([]CheckpointCandidateSegment, error) {
	search := candidateSearch{
		from: `
		FROM segments s
		` + activeSegmentCourseVersionLateral("JOIN", "s.id", "s.course_kind", "$3", "*") + `
		JOIN checkpoint_course_projection cp ON cp.segment_id = s.id AND cp.active_segment_version_id = sv.id
		JOIN activity_tracks at ON at.activity_id = $1
		WHERE s.course_kind = 'checkpoint_sequence'
		  AND ($4::uuid[] IS NULL OR s.id = ANY($4))
		  AND ($5 OR ` + matchableSegmentSQL("s", "$2") + `)
		  AND at.track_full IS NOT NULL`,
		track: "NULL::bytea",
		exact: `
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
		  )
`,
	}
	candidates, err := search.candidates(ctx, q, scope, activityTraitBucketKey, activityDate)
	if err != nil || len(candidates) == 0 {
		return nil, err
	}
	result := make([]CheckpointCandidateSegment, len(candidates))
	versionIDs := make([]string, len(candidates))
	for i, c := range candidates {
		result[i].CandidateSegment = c
		versionIDs[i] = c.VersionID
	}
	controlsByVersionID, err := getCheckpointControlsByVersionIDs(ctx, q, versionIDs)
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

func getCheckpointControlsByVersionIDs(ctx context.Context, q Querier, segmentVersionIDs []string) (map[string][]model.CheckpointControl, error) {
	controlsByVersionID := make(map[string][]model.CheckpointControl, len(segmentVersionIDs))
	if len(segmentVersionIDs) == 0 {
		return controlsByVersionID, nil
	}
	rows, err := q.Query(ctx, `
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

// SegmentEndpoints holds start/end coordinates and length of a segment version.
type SegmentEndpoints struct {
	StartLat float64
	StartLng float64
	EndLat   float64
	EndLng   float64
	LengthM  float64
}

// segmentEndpointColumns are the columns of SegmentEndpoints, read from a line named track.
const segmentEndpointColumns = `ST_Y(ST_StartPoint(track)), ST_X(ST_StartPoint(track)),
	ST_Y(ST_EndPoint(track)), ST_X(ST_EndPoint(track)),
	ST_Length(track::geography)`

// GetSegmentEndpointsBatch returns the ends and the length of segment versions.
func (db *DB) GetSegmentEndpointsBatch(ctx context.Context, versionIDs []string) (map[string]*SegmentEndpoints, error) {
	if len(versionIDs) == 0 {
		return map[string]*SegmentEndpoints{}, nil
	}

	rows, err := db.Pool.Query(ctx, `
		SELECT id, `+segmentEndpointColumns+`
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

func sportGroupFromTuple(sportType, subType string) string {
	if group, ok := sport.SegmentProjectionGroupForTuple(sportType, subType); ok {
		return group
	}
	return "generic"
}
