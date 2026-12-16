package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

type GetSegmentOptions struct {
	IncludeGeoJSON        bool
	IncludeControls       bool
	IncludeOverlaySummary bool
	VisibleAccessScopeIDs []string
}

func (db *DB) GetSegment(ctx context.Context, segmentID, userID string, isAdmin bool, includeGeoJSON bool) (*model.Segment, error) {
	return db.GetSegmentWithOptions(ctx, segmentID, userID, isAdmin, GetSegmentOptions{
		IncludeGeoJSON: includeGeoJSON,
	})
}

func (db *DB) GetSegmentWithOptions(ctx context.Context, segmentID, userID string, isAdmin bool, opts GetSegmentOptions) (*model.Segment, error) {
	var s model.Segment

	trackSelect := "NULL::text"
	if opts.IncludeGeoJSON {
		trackSelect = "ST_AsGeoJSON(sv.track)"
	}

	args := []any{segmentID, userID, isAdmin}
	resolvedScopesExpr := "NULL::uuid[]"
	if len(opts.VisibleAccessScopeIDs) > 0 {
		args = append(args, opts.VisibleAccessScopeIDs)
		resolvedScopesExpr = fmt.Sprintf("$%d::uuid[]", len(args))
	}

	query := fmt.Sprintf(`
                SELECT s.id, s.created_by, s.name, s.description, s.sport_group,
                       s.allowed_predicates,
                       s.segment_type, s.segment_type_meta,
                       s.source_activity_id, s.osm_lift_id,
                       s.distance_m, s.elevation_gain_m,
                       s.effort_count + COALESCE((
                           SELECT COUNT(*)::int
                           FROM (
                               SELECT a.visibility,
                                      ROW_NUMBER() OVER (
                                          PARTITION BY COALESCE(rg.id::text, a.id::text), se.started_at, se.elapsed_time_s, se.leaderboard_direction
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
                               WHERE se.segment_id = s.id AND a.user_id = NULLIF($2::text, '')::uuid
                                 AND se.superseded_at IS NULL
                           ) user_efforts
                           WHERE rn = 1 AND visibility != 'public'
                       ), 0) AS effort_count, s.athlete_count,
                       COALESCE((
                           SELECT COUNT(*)::int
                           FROM (
                               SELECT ROW_NUMBER() OVER (
                                          PARTITION BY COALESCE(rg.id::text, a.id::text), se.started_at, se.elapsed_time_s, se.leaderboard_direction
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
                               WHERE se.segment_id = s.id AND a.user_id = NULLIF($2::text, '')::uuid
                                 AND se.superseded_at IS NULL
                           ) user_efforts
                           WHERE rn = 1
                       ), 0) AS ridden_count,
                       EXISTS(
                           SELECT 1 FROM segment_favorites sf
                           WHERE sf.segment_id = s.id AND sf.user_id = NULLIF($2::text, '')::uuid
                       ) AS is_favorite,
                       s.visibility, s.access_scope_id,
                       `+governanceEffectiveReportPermissionsSQL("course", "s.id", "NULLIF($2::text, '')::uuid")+` AS effective_permissions,
                       s.route_hash, s.created_at,
                       %s AS track_geojson,
                       s.terrain_type, s.climb_type, s.elevation_kind, s.bidirectional,
                       s.course_kind, sv.id::text AS active_segment_version_id,
	                       cp.control_summary
	                FROM segments s
	                %s
	                LEFT JOIN checkpoint_course_projection cp
	                       ON cp.segment_id = s.id
	                      AND s.course_kind = 'checkpoint_sequence'
                WHERE s.id = $1
                  AND (`+visibleSegmentAccessWithScopesSQL("s", "NULLIF($2::text, '')::uuid", "$3", resolvedScopesExpr)+`
                       OR `+governanceTargetVisibleSQL("'course'", "s.id", "NULLIF($2::text, '')::uuid")+`)`,
		trackSelect,
		activeSegmentCourseVersionLateral("LEFT JOIN", "s.id", "s.course_kind", "NOW()", "id, track"),
	)

	var allowedPredicatesJSON []byte
	var activeSegmentVersionID *string
	var controlSummaryJSON []byte
	err := db.Pool.QueryRow(ctx, query, args...).Scan(
		&s.ID, &s.CreatedBy, &s.Name, &s.Description, &s.SportGroup,
		&allowedPredicatesJSON,
		&s.SegmentType, &s.SegmentTypeMeta,
		&s.SourceActivityID, &s.OsmLiftID,
		&s.DistanceM, &s.ElevationGainM,
		&s.EffortCount, &s.AthleteCount,
		&s.RiddenCount, &s.IsFavorite,
		&s.Visibility, &s.AccessScopeID, &s.EffectivePermissions, &s.RouteHash, &s.CreatedAt,
		&s.TrackGeoJSON,
		&s.TerrainType, &s.ClimbType, &s.ElevationKind, &s.Bidirectional,
		&s.CourseKind, &activeSegmentVersionID, &controlSummaryJSON,
	)

	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get segment: %w", err)
	}
	s.AllowedPredicates, err = decodeSegmentPredicates(allowedPredicatesJSON)
	if err != nil {
		return nil, fmt.Errorf("decode segment predicates: %w", err)
	}
	if len(controlSummaryJSON) > 0 && string(controlSummaryJSON) != "null" {
		var summary model.CheckpointControlSummary
		if err := json.Unmarshal(controlSummaryJSON, &summary); err != nil {
			return nil, fmt.Errorf("decode checkpoint control summary: %w", err)
		}
		s.ControlSummary = &summary
	}
	if opts.IncludeControls {
		if s.CourseKind != string(model.CourseKindCheckpointSequence) {
			s.Controls = []model.CheckpointControl{}
		} else {
			if activeSegmentVersionID == nil || *activeSegmentVersionID == "" {
				return nil, fmt.Errorf("%w: checkpoint course has no active version", ErrSegmentValidation)
			}
			controls, err := db.GetCheckpointControls(ctx, *activeSegmentVersionID)
			if err != nil {
				return nil, err
			}
			s.Controls = controls
		}
	}
	if opts.IncludeOverlaySummary {
		summary, err := db.GetTargetOverlaySummary(ctx, "course", s.ID, nil)
		if err != nil {
			return nil, err
		}
		s.OverlaySummary = summary
	}
	return &s, nil
}

// IsSegmentFavoriteByUser checks if a segment is favorited by a user.
func (db *DB) IsSegmentFavoriteByUser(ctx context.Context, userID, segmentID string) (bool, error) {
	var exists bool
	err := db.Pool.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM segment_favorites WHERE user_id = $1 AND segment_id = $2)`,
		userID, segmentID).Scan(&exists)
	return exists, err
}

// AddSegmentFavorite adds a favorite record for a segment.
func (db *DB) AddSegmentFavorite(ctx context.Context, userID, segmentID string) error {
	_, err := db.Pool.Exec(ctx,
		`INSERT INTO segment_favorites (user_id, segment_id) VALUES ($1, $2)
         ON CONFLICT DO NOTHING`,
		userID, segmentID)
	return err
}

// RemoveSegmentFavorite removes a favorite record for a segment.
func (db *DB) RemoveSegmentFavorite(ctx context.Context, userID, segmentID string) error {
	_, err := db.Pool.Exec(ctx,
		`DELETE FROM segment_favorites WHERE user_id = $1 AND segment_id = $2`,
		userID, segmentID)
	return err
}

// GetSegmentsForExport returns minimal segment data needed for GPX/GeoJSON export.
// Only returns segments the user can access.
func (db *DB) GetSegmentsForExport(ctx context.Context, ids []string, userID string, visibleAccessScopeIDs []string) ([]model.Segment, error) {
	return db.GetSegmentsForExportWithAccess(ctx, ids, userID, false, visibleAccessScopeIDs)
}

func (db *DB) GetSegmentsForExportWithAccess(ctx context.Context, ids []string, userID string, isAdmin bool, visibleAccessScopeIDs []string) ([]model.Segment, error) {
	result := make([]model.Segment, 0, len(ids))
	for _, id := range ids {
		seg, err := db.GetSegmentWithOptions(ctx, id, userID, isAdmin, GetSegmentOptions{
			IncludeGeoJSON:        true,
			IncludeControls:       true,
			VisibleAccessScopeIDs: visibleAccessScopeIDs,
		})
		if err != nil {
			return nil, err
		}
		if seg == nil || seg.TrackGeoJSON == nil {
			continue
		}
		result = append(result, *seg)
	}
	return result, nil
}
