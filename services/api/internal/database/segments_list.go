package database

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func (db *DB) ListSegments(ctx context.Context, p model.ListSegmentsParams) (*model.ListSegmentsResult, error) {
	if p.Limit == 0 {
		p.Limit = 50
	}
	if p.ZoneHidden && p.CourseKind == "" && len(p.CourseKinds) == 0 {
		// The owner asks for everything a zone took back.
		p.CourseKinds = []string{string(model.CourseKindLine), string(model.CourseKindCheckpointSequence)}
	}
	q := newSegmentListQuery(p)
	query := q.build(p)
	rows, err := db.Pool.Query(ctx, query, q.args...)
	if err != nil {
		return nil, fmt.Errorf("list segments: %w", err)
	}
	defer rows.Close()

	segments := []model.Segment{}
	for rows.Next() {
		segment, err := scanListedSegment(rows)
		if err != nil {
			return nil, err
		}
		segments = append(segments, segment)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list segments: %w", err)
	}
	result := &model.ListSegmentsResult{Segments: segments}
	if p.Limit > 0 && len(segments) > p.Limit {
		result.Segments = segments[:p.Limit]
		result.HasMore = true
		last := segments[p.Limit-1]
		result.NextCursor = encodeCursor(last.CreatedAt, last.ID)
	}
	if !q.inlineCounts {
		if err := db.attachListSegmentRiddenCounts(ctx, p.UserID, result.Segments); err != nil {
			return nil, err
		}
	}
	return result, nil
}

func scanListedSegment(row pgx.Row) (model.Segment, error) {
	var controlMapFeaturesJSON []byte
	s, err := scanReadSegment(row, &controlMapFeaturesJSON)
	if err != nil {
		return model.Segment{}, err
	}
	if len(controlMapFeaturesJSON) > 0 && string(controlMapFeaturesJSON) != "null" {
		if err := json.Unmarshal(controlMapFeaturesJSON, &s.ControlMapFeatures); err != nil {
			return model.Segment{}, fmt.Errorf("decode checkpoint control map features: %w", err)
		}
	}
	return s, nil
}

// scanReadSegment reads the columns that the segment list and the segment
// detail share, in the order of their SELECT, followed by the columns that only
// one of them has.
func scanReadSegment(row pgx.Row, extra ...any) (model.Segment, error) {
	var s model.Segment
	var allowedPredicatesJSON, controlSummaryJSON []byte
	err := row.Scan(append([]any{
		&s.ID, &s.CreatedBy, &s.Name, &s.Description, &s.SportGroup,
		&allowedPredicatesJSON,
		&s.SegmentType, &s.SegmentTypeMeta,
		&s.SourceActivityID, &s.OsmLiftID,
		&s.DistanceM, &s.ElevationGainM,
		&s.EffortCount, &s.AthleteCount,
		&s.RiddenCount, &s.IsFavorite,
		&s.Visibility, &s.AccessScopeID, &s.ZoneHiddenAt, &s.EffectivePermissions, &s.RouteHash, &s.CreatedAt,
		&s.TrackGeoJSON,
		&s.TerrainType, &s.ClimbType, &s.ElevationKind,
		&s.Bidirectional, &s.CourseKind, &controlSummaryJSON,
	}, extra...)...)
	if err != nil {
		return model.Segment{}, fmt.Errorf("scan segment: %w", err)
	}
	s.AllowedPredicates, err = decodeSegmentPredicates(allowedPredicatesJSON)
	if err != nil {
		return model.Segment{}, fmt.Errorf("decode segment predicates: %w", err)
	}
	if len(controlSummaryJSON) > 0 && string(controlSummaryJSON) != "null" {
		var summary model.CheckpointControlSummary
		if err := json.Unmarshal(controlSummaryJSON, &summary); err != nil {
			return model.Segment{}, fmt.Errorf("decode checkpoint control summary: %w", err)
		}
		s.ControlSummary = &summary
	}
	return s, nil
}

// segmentListQuery tracks which optional joins are needed by the selected
// columns and filters. A bounds filter can need a track even without GeoJSON.
type segmentListQuery struct {
	args             segmentQueryArgs
	line, checkpoint bool
	inlineCounts     bool
	bounds           []string
}

func newSegmentListQuery(p model.ListSegmentsParams) segmentListQuery {
	var viewer any
	if strings.TrimSpace(p.UserID) != "" {
		viewer = p.UserID
	}
	checkpoint := string(model.CourseKindCheckpointSequence)
	line := string(model.CourseKindLine)
	q := segmentListQuery{
		args:         segmentQueryArgs{viewer},
		inlineCounts: p.CompletedOnly || p.RiddenOrOwn || p.LiftsOnlyRidden,
		checkpoint:   p.CourseKind == checkpoint || slices.Contains(p.CourseKinds, checkpoint),
		line: len(p.CourseKinds) == 0 && p.CourseKind != checkpoint ||
			p.CourseKind == line || slices.Contains(p.CourseKinds, line),
	}
	if p.BBox != "" {
		if parts := strings.Split(p.BBox, ","); len(parts) == 4 {
			q.bounds = parts
		}
	}
	return q
}

func (q *segmentListQuery) build(p model.ListSegmentsParams) string {
	query := q.selectFrom(p.IncludeGeoJSON) + " WHERE " + q.visibility(p)
	query += q.courseFilters(p)
	query += q.boundsFilter()
	if p.CompletedOnly {
		query += " AND COALESCE(ue.ridden_count, 0) > 0"
	} else if p.RiddenOrOwn {
		query += " AND (COALESCE(ue.ridden_count, 0) > 0 OR (s.created_by = $1 AND NOT " + importedLiftSQL("s") + "))"
	}
	if p.LiftsOnlyRidden {
		query += " AND (s.segment_type != 'lift' OR COALESCE(ue.ridden_count, 0) > 0)"
	}
	query += q.terrainFilters(p)
	if p.Cursor != "" {
		if ts, id, err := decodeCursor(p.Cursor); err == nil {
			query += " AND (s.created_at, s.id) < (" + q.args.bind(ts) + ", " + q.args.bind(id) + ")"
		}
	}
	query += "\nORDER BY s.created_at DESC, s.id DESC"
	if p.Limit > 0 {
		query += fmt.Sprintf(" LIMIT %d", p.Limit+1)
	}
	return query
}

func (q *segmentListQuery) selectFrom(includeGeoJSON bool) string {
	cte := `
WITH user_favs AS (
    SELECT segment_id FROM segment_favorites WHERE user_id = $1
)`

	// --- SELECT ---
	selectCols := `
SELECT s.id, s.created_by, s.name, s.description, s.sport_group,
       s.allowed_predicates,
       s.segment_type, s.segment_type_meta,
       s.source_activity_id, s.osm_lift_id,
       s.distance_m, s.elevation_gain_m,
       `
	if q.inlineCounts {
		selectCols += `s.effort_count + COALESCE(ue.private_ridden_count, 0) AS effort_count, s.athlete_count,
       COALESCE(ue.ridden_count, 0) AS ridden_count,`
	} else {
		selectCols += `s.effort_count AS effort_count, s.athlete_count,
       0 AS ridden_count,`
	}
	selectCols += `
       (uf.segment_id IS NOT NULL) AS is_favorite,
       s.visibility, s.access_scope_id, ` + ownZoneHiddenSQL("s", "$1::uuid") + `,
       ` + governanceEffectiveReportPermissionsSQL("course", "s.id", "$1::uuid") + ` AS effective_permissions,
       s.route_hash, s.created_at,`

	if includeGeoJSON {
		selectCols += `
       ST_AsGeoJSON(sv.track) AS track_geojson,`
	} else {
		selectCols += `
       NULL::text AS track_geojson,`
	}

	if q.checkpoint {
		selectCols += `
       s.terrain_type, s.climb_type, s.elevation_kind,
       s.bidirectional, s.course_kind, cp.control_summary, COALESCE(cp.control_map_features, '[]'::jsonb)`
	} else {
		selectCols += `
       s.terrain_type, s.climb_type, s.elevation_kind,
       s.bidirectional, s.course_kind, NULL::jsonb AS control_summary, '[]'::jsonb AS control_map_features`
	}

	// --- FROM + JOINs ---
	from := `
FROM segments s`
	if q.inlineCounts {
		from += `
LEFT JOIN LATERAL (
    SELECT COUNT(*) FILTER (WHERE rn = 1)::int AS ridden_count,
           COUNT(*) FILTER (WHERE rn = 1 AND visibility != 'public')::int AS private_ridden_count
    FROM (
        SELECT a.visibility,
               ROW_NUMBER() OVER (
                   PARTITION BY COALESCE(rg.id::text, a.id::text), se.started_at, se.elapsed_time_s, se.is_reverse
                   ORDER BY
                       CASE
                           WHEN rg.primary_activity_id IS NOT NULL AND a.id = rg.primary_activity_id THEN 0
                           WHEN COALESCE(a.is_group_secondary, false) = false THEN 1
                           ELSE 2
                       END,
                       se.created_at ASC,
                       se.id ASC
               ) AS rn
        FROM segment_efforts se
        JOIN activities a ON se.activity_id = a.id
        LEFT JOIN recording_group_members rgm ON rgm.activity_id = a.id
        LEFT JOIN recording_groups rg ON rg.id = rgm.group_id
        WHERE se.segment_id = s.id
          AND a.user_id = $1
          AND se.superseded_at IS NULL
    ) ranked_efforts
) ue ON true`
	}
	from += `
LEFT JOIN user_favs uf ON uf.segment_id = s.id`

	if includeGeoJSON || q.bounds != nil && (q.line || !q.checkpoint) {
		from += activeSegmentCourseVersionLateral("LEFT JOIN", "s.id", "s.course_kind", "NOW()", "track")
	}

	if q.checkpoint {
		from += `
LEFT JOIN checkpoint_course_projection cp ON cp.segment_id = s.id`
	}
	return cte + selectCols + from
}

func (q *segmentListQuery) visibility(p model.ListSegmentsParams) string {
	// Bind each optional argument once, and only when its clause is present.
	admin := ""
	adminExpr := func() string {
		if admin == "" {
			admin = q.args.bind(p.IsAdmin)
		}
		return admin
	}
	scopes := ""
	scopesExpr := func() string {
		if len(p.VisibleAccessScopeIDs) == 0 {
			return "NULL::uuid[]"
		}
		if scopes == "" {
			scopes = q.args.bind(p.VisibleAccessScopeIDs) + "::uuid[]"
		}
		return scopes
	}
	if p.VisibilityFilter == "" {
		return readableSegmentSQL("s", "$1::uuid", adminExpr(), scopesExpr())
	}
	governance := governanceTargetVisibleSQL("'course'", "s.id", "$1::uuid")
	var parts []string
	for token := range strings.SplitSeq(p.VisibilityFilter, ",") {
		switch strings.TrimSpace(token) {
		case "public":
			parts = append(parts, "s.visibility = 'public'")
		case "private":
			parts = append(parts, "(s.visibility = 'private' AND (s.created_by = $1 OR "+adminExpr()+" = true OR "+governance+"))")
		case "shared":
			parts = append(parts, "("+sharedSegmentAccessWithScopesSQL("s", "$1", adminExpr(), scopesExpr())+" OR "+governance+")")
		}
	}
	if len(parts) == 0 {
		return "FALSE"
	}
	return "(" + strings.Join(parts, " OR ") + ")"
}

func (q *segmentListQuery) in(values []string) string {
	params := make([]string, len(values))
	for i, value := range values {
		params[i] = q.args.bind(value)
	}
	return " IN (" + strings.Join(params, ", ") + ")"
}

func (q *segmentListQuery) courseFilters(p model.ListSegmentsParams) string {
	var where string
	if p.ZoneHidden {
		where += " AND " + ownZoneHiddenSQL("s", "$1::uuid") + " IS NOT NULL"
	}
	if p.SportGroup != "" {
		where += " AND s.sport_group = " + q.args.bind(p.SportGroup)
	}
	switch {
	case len(p.CourseKinds) > 0:
		where += " AND s.course_kind" + q.in(p.CourseKinds)
	case p.CourseKind != "":
		where += " AND s.course_kind = " + q.args.bind(p.CourseKind)
	default:
		where += " AND s.course_kind = 'line'"
	}
	var typeFilter string
	if p.SegmentTypes != "" {
		types := strings.Split(p.SegmentTypes, ",")
		for i := range types {
			types[i] = strings.TrimSpace(types[i])
		}
		typeFilter = "s.segment_type" + q.in(types)
	} else if p.SegmentType != "" {
		typeFilter = "s.segment_type = " + q.args.bind(p.SegmentType)
	}
	if typeFilter != "" {
		if q.checkpoint {
			typeFilter = "(s.course_kind <> 'line' OR " + typeFilter + ")"
		}
		where += " AND " + typeFilter
	}
	if p.Name != "" {
		where += " AND s.name ILIKE " + q.args.bind("%"+p.Name+"%")
	}
	return where
}

func (q *segmentListQuery) boundsFilter() string {
	if q.bounds == nil {
		return ""
	}
	params := make([]string, len(q.bounds))
	for i, value := range q.bounds {
		params[i] = q.args.bind(value)
	}
	envelope := "ST_MakeEnvelope(" + strings.Join(params, ", ") + ", 4326)"
	line := "sv.track IS NOT NULL AND ST_Intersects(sv.track, " + envelope + ")"
	checkpoint := "cp.display_bounds IS NOT NULL AND ST_Intersects(cp.display_bounds, " + envelope + ")"
	switch {
	case !q.checkpoint:
		return " AND " + line
	case !q.line:
		return " AND " + checkpoint
	default:
		return " AND ((s.course_kind = 'line' AND " + line + ") OR (s.course_kind = 'checkpoint_sequence' AND " + checkpoint + "))"
	}
}

func (q *segmentListQuery) terrainFilters(p model.ListSegmentsParams) string {
	// Keep the key test and value expression aligned with the partial indexes.
	meta := func(key, values string) string {
		return "(s.segment_type_meta ? '" + key + "' AND s.segment_type_meta->>'" + key + "' = ANY(string_to_array(" + q.args.bind(values) + ", ',')))"
	}
	var difficulty []string
	if p.SacScale != "" {
		difficulty = append(difficulty, meta("sac_scale", p.SacScale))
	}
	if p.MtbScale != "" {
		difficulty = append(difficulty, meta("mtb_scale", p.MtbScale))
	}
	var where string
	if len(difficulty) > 0 {
		op := " AND "
		if p.DifficultyMatch == "any" {
			op = " OR "
		}
		where += " AND (" + strings.Join(difficulty, op) + ")"
	}
	if p.Surface != "" {
		where += " AND " + meta("surface", p.Surface)
	}
	if p.ElevationKind != "" {
		where += " AND s.elevation_kind = " + q.args.bind(p.ElevationKind)
		if !segmentTypeFilterIncludesLift(p.SegmentType, p.SegmentTypes) {
			where += " AND s.segment_type <> 'lift'"
		}
	}
	return where
}

func segmentTypeFilterIncludesLift(segmentType, segmentTypes string) bool {
	if segmentType == "lift" {
		return true
	}
	for t := range strings.SplitSeq(segmentTypes, ",") {
		if strings.TrimSpace(t) == "lift" {
			return true
		}
	}
	return false
}

func encodeCursor(t time.Time, id string) string {
	raw := t.Format(time.RFC3339Nano) + "|" + id
	return base64.StdEncoding.EncodeToString([]byte(raw))
}

func decodeCursor(cursor string) (time.Time, string, error) {
	raw, err := base64.StdEncoding.DecodeString(cursor)
	if err != nil {
		return time.Time{}, "", err
	}
	parts := strings.SplitN(string(raw), "|", 2)
	if len(parts) != 2 {
		return time.Time{}, "", fmt.Errorf("invalid cursor format")
	}
	t, err := time.Parse(time.RFC3339Nano, parts[0])
	if err != nil {
		return time.Time{}, "", err
	}
	return t, parts[1], nil
}

func (db *DB) attachListSegmentRiddenCounts(ctx context.Context, userID string, segments []model.Segment) error {
	if strings.TrimSpace(userID) == "" || len(segments) == 0 {
		return nil
	}
	segmentIDs := make([]string, 0, len(segments))
	for _, segment := range segments {
		segmentIDs = append(segmentIDs, segment.ID)
	}
	rows, err := db.Pool.Query(ctx, `
		WITH ranked_efforts AS (
			SELECT se.segment_id,
			       a.visibility,
			       ROW_NUMBER() OVER (
			           PARTITION BY se.segment_id, COALESCE(rg.id::text, a.id::text), se.started_at, se.elapsed_time_s, se.is_reverse
			           ORDER BY
			               CASE
			                   WHEN rg.primary_activity_id IS NOT NULL AND a.id = rg.primary_activity_id THEN 0
			                   WHEN COALESCE(a.is_group_secondary, false) = false THEN 1
			                   ELSE 2
			               END,
			               se.created_at ASC,
			               se.id ASC
			       ) AS rn
			FROM segment_efforts se
			JOIN activities a ON se.activity_id = a.id
			LEFT JOIN recording_group_members rgm ON rgm.activity_id = a.id
			LEFT JOIN recording_groups rg ON rg.id = rgm.group_id
			WHERE se.segment_id = ANY($1::uuid[])
			  AND a.user_id = $2
			  AND se.superseded_at IS NULL
		)
		SELECT segment_id::text,
		       COUNT(*) FILTER (WHERE rn = 1)::int AS ridden_count,
		       COUNT(*) FILTER (WHERE rn = 1 AND visibility != 'public')::int AS private_ridden_count
		FROM ranked_efforts
		GROUP BY segment_id
	`, segmentIDs, userID)
	if err != nil {
		return fmt.Errorf("list segment ridden counts: %w", err)
	}
	defer rows.Close()

	type counts struct {
		ridden  int
		private int
	}
	bySegment := make(map[string]counts, len(segments))
	for rows.Next() {
		var segmentID string
		var c counts
		if err := rows.Scan(&segmentID, &c.ridden, &c.private); err != nil {
			return fmt.Errorf("scan segment ridden count: %w", err)
		}
		bySegment[segmentID] = c
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("list segment ridden counts: %w", err)
	}
	for i := range segments {
		c := bySegment[segments[i].ID]
		segments[i].RiddenCount = c.ridden
		segments[i].EffortCount += c.private
	}
	return nil
}
