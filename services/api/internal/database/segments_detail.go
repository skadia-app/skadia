package database

import (
	"context"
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
                       s.effort_count + own.private_ridden_count AS effort_count, s.athlete_count,
                       own.ridden_count,
                       EXISTS(
                           SELECT 1 FROM segment_favorites sf
                           WHERE sf.segment_id = s.id AND sf.user_id = NULLIF($2::text, '')::uuid
                       ) AS is_favorite,
                       s.visibility, s.access_scope_id, `+ownZoneHiddenSQL("s", "NULLIF($2::text, '')::uuid")+`,
                       `+governanceEffectiveReportPermissionsSQL("course", "s.id", "NULLIF($2::text, '')::uuid")+` AS effective_permissions,
                       s.route_hash, s.created_at,
                       %s AS track_geojson,
                       s.terrain_type, s.climb_type, s.elevation_kind, s.bidirectional,
                       s.course_kind, cp.control_summary,
                       sv.id::text AS active_segment_version_id
	                FROM segments s
	                CROSS JOIN `+ownEffortCountsSQL("s.id", "NULLIF($2::text, '')::uuid")+` own
	                %s
	                LEFT JOIN checkpoint_course_projection cp
	                       ON cp.segment_id = s.id
	                      AND s.course_kind = 'checkpoint_sequence'
                WHERE s.id = $1
                  AND `+readableSegmentSQL("s", "NULLIF($2::text, '')::uuid", "$3", "$3", resolvedScopesExpr),
		trackSelect,
		activeSegmentCourseVersionLateral("LEFT JOIN", "s.id", "s.course_kind", "NOW()", "id, track"),
	)

	var activeSegmentVersionID *string
	s, err := scanReadSegment(db.Pool.QueryRow(ctx, query, args...), &activeSegmentVersionID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get segment: %w", err)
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

// GetSegmentVersions reads the reference and the periods in one snapshot.
// The caller checks visibility with GetSegmentWithOptions as for the leaderboard.
func (db *DB) GetSegmentVersions(ctx context.Context, segmentID string) (model.SegmentVersions, error) {
	result := model.SegmentVersions{Versions: []model.SegmentVersionPeriod{}}
	rows, err := db.Pool.Query(ctx, `
		SELECT ref_sv.id, sv.id, sv.valid_from_at, sv.valid_until_at,
		       (`+segmentVersionValidAtSQL("NOW()")+`) AS is_current,
		       COALESCE(current_gv.group_id::text, '')
		FROM segments s
		`+referenceSegmentCourseVersionLateral("JOIN", "s.id", "s.course_kind", "NOW()", "ref_sv", "id")+`
		JOIN segment_versions sv ON sv.segment_id = s.id
		`+currentLeaderboardGroupJoin("sv.id", "current_gv")+`
		WHERE s.id = $1
		  AND sv.matching_contract_key = `+segmentCourseContractSQL("s.course_kind")+`
		  AND sv.matching_contract_version = 1
		  AND sv.validity_basis <> 'rollback_retired'
		ORDER BY sv.valid_from_at NULLS FIRST, sv.version_number`, segmentID)
	if err != nil {
		return result, fmt.Errorf("get segment versions: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var v model.SegmentVersionPeriod
		if err := rows.Scan(&result.ReferenceVersionID, &v.ID, &v.ValidFromAt, &v.ValidUntilAt,
			&v.IsCurrent, &v.LeaderboardGroupID); err != nil {
			return result, fmt.Errorf("scan segment version: %w", err)
		}
		v.Position = len(result.Versions) + 1
		result.Versions = append(result.Versions, v)
	}
	return result, rows.Err()
}
