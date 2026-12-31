package database

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/accesssql"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

type GetSegmentOptions struct {
	IncludeState          bool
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
	if !opts.IncludeState {
		return readSegment(ctx, db.Pool, segmentID, userID, isAdmin, opts)
	}
	var segment *model.Segment
	err := pgx.BeginTxFunc(ctx, db.Pool, requestReadSnapshot, func(tx pgx.Tx) error {
		var err error
		segment, err = readSegment(ctx, tx, segmentID, userID, isAdmin, opts)
		return err
	})
	return segment, err
}

func readSegment(ctx context.Context, q dbQueryer, segmentID, userID string, isAdmin bool, opts GetSegmentOptions) (*model.Segment, error) {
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
	                      AND cp.active_segment_version_id = sv.id
	                      AND s.course_kind = 'checkpoint_sequence'
                WHERE s.id = $1
                  AND `+accesssql.ReadableSegmentSQL("s", "NULLIF($2::text, '')::uuid", "$3", "$3", resolvedScopesExpr),
		trackSelect,
		activeSegmentCourseVersionLateral("LEFT JOIN", "s.id", "s.course_kind", "NOW()", "id, track"),
	)

	var activeSegmentVersionID *string
	s, err := scanReadSegment(q.QueryRow(ctx, query, args...), &activeSegmentVersionID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get segment: %w", err)
	}
	if opts.IncludeState {
		if err := attachSegmentEditState(ctx, q, &s, userID, isAdmin); err != nil {
			return nil, err
		}
	}
	if opts.IncludeControls {
		// Without a version valid today there are no controls to show.
		if s.CourseKind != string(model.CourseKindCheckpointSequence) || activeSegmentVersionID == nil {
			s.Controls = []model.CheckpointControl{}
		} else {
			controls, err := getCheckpointControlsTx(ctx, q, *activeSegmentVersionID)
			if err != nil {
				return nil, err
			}
			s.Controls = controls
		}
	}
	if opts.IncludeOverlaySummary {
		summary, err := getTargetOverlaySummary(ctx, q, "course", s.ID, nil)
		if err != nil {
			return nil, err
		}
		s.OverlaySummary = summary
	}
	return &s, nil
}

func attachSegmentEditState(ctx context.Context, q dbQueryer, s *model.Segment, userID string, isAdmin bool) error {
	if s.CreatedBy != userID && !isAdmin {
		return nil
	}
	state, err := readSegmentEditState(ctx, q, s.ID, userID, isAdmin, nil)
	if err != nil {
		return err
	}
	if s.CreatedBy == userID {
		s.CourseLockedReason = state.courseLockedReason
		s.CourseEditable = new(state.courseLockedReason == "")
	}
	s.State, s.VersionsReadOnly, s.CurrentVersionValidFromAt = state.token, state.readOnly, state.currentValidFromAt

	return nil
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

// The edit state and the version list must cover the same timeline.
func segmentTimelineFilterSQL() string {
	return segmentTimelineSQL("sv", "s.course_kind")
}

// segmentTimelineSQL holds for the versions that are listed as the courses of a
// segment over time.
func segmentTimelineSQL(version, courseKindExpr string) string {
	return version + `.matching_contract_key = ` + segmentCourseContractSQL(courseKindExpr) + `
		  AND ` + version + `.matching_contract_version = 1
		  AND ` + version + `.validity_basis <> 'rollback_retired'`
}

func applySegmentVersionDetails(v *model.SegmentVersionPeriod, rawMeta []byte) error {
	details, err := segmentWayDetailValues(rawMeta)
	if err != nil {
		return fmt.Errorf("decode segment version details: %w", err)
	}
	v.Surface, _ = details["surface"].(string)
	v.SACScale, _ = details["sac_scale"].(string)
	v.MTBScale, _ = details["mtb_scale"].(string)
	v.DifficultyColor, _ = details["difficulty_color"].(string)
	return nil
}

func scanSegmentVersionRow(rows pgx.Rows, canSeeNote bool, prev *model.SegmentVersionPeriod, position int) (string, model.SegmentVersionPeriod, error) {
	var refID string
	var v model.SegmentVersionPeriod
	var rawMeta []byte
	var rawNote *string
	if err := rows.Scan(&refID, &v.ID, &v.ValidFromAt, &v.ValidUntilAt,
		&v.IsCurrent, &v.LeaderboardGroupID, &rawMeta, &v.Reversed, &rawNote, &v.DistanceM, &v.TrackGeoJSON); err != nil {
		return "", v, fmt.Errorf("scan segment version: %w", err)
	}
	if err := applySegmentVersionDetails(&v, rawMeta); err != nil {
		return "", v, err
	}
	if canSeeNote && rawNote != nil {
		if trimmed := strings.TrimSpace(*rawNote); trimmed != "" {
			v.Note = &trimmed
		}
	}
	if prev != nil {
		v.ComparableWithPrevious = v.LeaderboardGroupID != "" && v.LeaderboardGroupID == prev.LeaderboardGroupID
	}
	v.Position = position
	return refID, v, nil
}

// Use the same summaries for comparison and the removal preview. Both
// queries read the same ordered timeline under a single snapshot.
func attachSegmentCourseDetailsTx(ctx context.Context, tx pgx.Tx, segmentID, viewerID string, state segmentEditState, result *model.SegmentVersions) error {
	if state.token == "" {
		return nil
	}
	// Nothing to compare: do not summarize the whole line.
	if len(result.Versions) == 1 {
		result.Versions[0].CourseDiffers = new(false)
		return nil
	}
	timeline, err := loadSegmentVersionTimelineTx(ctx, tx, segmentID, true)
	if err != nil {
		return err
	}
	ref, _, found := findSegmentVersionInTimeline(timeline, result.ReferenceVersionID)
	if !found || len(timeline) != len(result.Versions) {
		return ErrSegmentNotFound
	}
	for i, row := range timeline {
		version := &result.Versions[i]
		if version.ID != row.ID {
			return ErrSegmentNotFound
		}
		version.DistanceM = row.DistanceM
		version.CourseDiffers = new(!row.sameLine(ref.segmentLineSummary))
	}
	return attachSegmentVersionRemovalTx(ctx, tx, segmentID, viewerID, state, result.Versions, timeline)
}

// GetSegmentVersions reads periods and leaderboard choices in one snapshot.
// The caller checks visibility with GetSegmentWithOptions as for the leaderboard.
func (db *DB) GetSegmentVersions(ctx context.Context, segmentID, viewerID string, isAdmin, includeGeometry bool) (model.SegmentVersions, error) {
	result := model.SegmentVersions{Versions: []model.SegmentVersionPeriod{}, Sports: []model.SegmentLeaderboardSport{}}
	err := pgx.BeginTxFunc(ctx, db.Pool, requestReadSnapshot, func(tx pgx.Tx) error {
		state, err := readSegmentEditState(ctx, tx, segmentID, viewerID, isAdmin, nil)
		if err != nil {
			return err
		}
		result.State = state.token
		canSeeNote := state.token != ""
		if includeGeometry && !canSeeNote {
			return ErrSegmentNotAuthorized
		}
		rows, err := tx.Query(ctx, `
		SELECT ref_sv.id, sv.id, sv.valid_from_at, sv.valid_until_at,
		       (`+segmentVersionValidAtSQL("NOW()")+`) AS is_current,
		       COALESCE(current_gv.group_id::text, ''),
		       COALESCE(sv.segment_type_meta, '{}'::jsonb),
		       sv.reversed,
		       sv.change_note,
		       CASE WHEN $3 AND COUNT(*) OVER () > 1 THEN 0 ELSE ST_Length(sv.track::geography) END,
		       CASE WHEN $2 THEN ST_AsGeoJSON(sv.track) END
		FROM segments s
		`+referenceSegmentCourseVersionLateral("JOIN", "s.id", "s.course_kind", "NOW()", "ref_sv", "id")+`
		JOIN segment_versions sv ON sv.segment_id = s.id
		`+currentLeaderboardGroupJoin("sv.id", "current_gv")+`
		WHERE s.id = $1
		  AND `+segmentTimelineFilterSQL()+`
		ORDER BY sv.valid_from_at NULLS FIRST, sv.version_number`, segmentID, includeGeometry, canSeeNote)
		if err != nil {
			return fmt.Errorf("get segment versions: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var prev *model.SegmentVersionPeriod
			if len(result.Versions) > 0 {
				prev = &result.Versions[len(result.Versions)-1]
			}
			refID, v, err := scanSegmentVersionRow(rows, canSeeNote, prev, len(result.Versions)+1)
			if err != nil {
				return err
			}
			result.ReferenceVersionID = refID
			result.Versions = append(result.Versions, v)
		}
		if err := rows.Err(); err != nil || len(result.Versions) == 0 {
			return err
		}
		if err := attachSegmentCourseDetailsTx(ctx, tx, segmentID, viewerID, state, &result); err != nil {
			return err
		}
		return readLeaderboardSports(ctx, tx, segmentID, viewerID, &result)
	})
	return result, err
}

// leaderboardSportsSQL reads which leaderboards of a segment have times and what
// they can be filtered by. For the filters, the stored copies of a traversal
// count once per subtype and motor, as on the filtered leaderboard. The other
// numbers count it once.
func leaderboardSportsSQL() string {
	sel := effortSelection{
		condition: effortEligibleSQL("se"),
		copies:    "se.leaderboard_sport_type, " + leaderboardGroupSQL + ", " + effectiveEffortIsReverseSQL("se", "sv", "ref_sv"),
	}
	subType, electric := activitySubTypeSQL("act"), activityElectricSQL("act")
	sel.columns = `se.user_id = NULLIF($2, '')::uuid AS own,
		       ` + subType + ` AS sub_type, ` + electric + ` AS is_electric,
		       ` + sel.countsPerKindSQL("("+subType+" || "+electric+")") + ` AS is_choice`
	var choices strings.Builder
	for _, offered := range []string{"public_choice", "own_choice"} {
		for _, direction := range []string{"NOT is_reverse", "is_reverse"} {
			where := " FILTER (WHERE " + offered + " AND " + direction + ")"
			choices.WriteString(`,
		       array_agg(DISTINCT sub_type)` + where + `,
		       COALESCE(bool_or(is_electric)` + where + `, false),
		       COALESCE(bool_or(NOT is_electric)` + where + `, false)`)
		}
	}
	return `
		WITH efforts AS (` + segmentEffortsSQL(sel) + `
		), traits AS (
			SELECT leaderboard_sport_type, equivalence_group_id, is_reverse, sub_type, is_electric,
			       COUNT(*) FILTER (WHERE counts AND counts_publicly) AS public_count,
			       COUNT(*) FILTER (WHERE counts AND own) AS own_count,
			       COALESCE(bool_or(is_choice AND counts_publicly), false) AS public_choice,
			       COALESCE(bool_or(is_choice AND own), false) AS own_choice
			FROM efforts
			WHERE (counts OR is_choice) AND (counts_publicly OR own) AND equivalence_group_id IS NOT NULL
			GROUP BY leaderboard_sport_type, equivalence_group_id, is_reverse, sub_type, is_electric
		)
		SELECT leaderboard_sport_type, equivalence_group_id,
		       COALESCE(SUM(public_count) FILTER (WHERE NOT is_reverse), 0) > 0,
		       COALESCE(SUM(public_count) FILTER (WHERE is_reverse), 0) > 0,
		       COALESCE(SUM(own_count) FILTER (WHERE NOT is_reverse), 0)::bigint,
		       COALESCE(SUM(own_count) FILTER (WHERE is_reverse), 0)::bigint` + choices.String() + `
		FROM traits
		GROUP BY leaderboard_sport_type, equivalence_group_id
		HAVING SUM(public_count + own_count) > 0
		ORDER BY SUM(SUM(public_count)) OVER (PARTITION BY leaderboard_sport_type) DESC,
		         leaderboard_sport_type, equivalence_group_id`
}

// leaderboardChoices leaves out subtypes that do not belong to the sport. It
// returns nil if there are no times.
func leaderboardChoices(sportType string, found model.SegmentLeaderboardChoices) *model.SegmentLeaderboardChoices {
	if !found.Electric && !found.NonElectric {
		return nil
	}
	found.SubTypes = offeredSubTypes(sportType, found.SubTypes)
	return &found
}

// offeredSubTypes returns the subtypes of the sport that are in found, in the
// order of the sport list and with activities without a subtype last.
func offeredSubTypes(sportType string, found []string) []string {
	offered := []string{}
	def, _ := sport.GetSportDef(sportType)
	for _, subType := range sport.OrderedSubTypes(def) {
		if subType.SubType != sport.ParentOnlySubTypeSentinel && slices.Contains(found, subType.SubType) {
			offered = append(offered, subType.SubType)
		}
	}
	if slices.Contains(found, sport.ParentOnlySubTypeSentinel) {
		offered = append(offered, sport.ParentOnlySubTypeSentinel)
	}
	return offered
}

func readLeaderboardSports(ctx context.Context, tx pgx.Tx, segmentID, viewerID string, result *model.SegmentVersions) error {
	return dbaccount.InSystem(ctx, tx, dbaccount.Compare, func(part context.Context) error {
		return readLeaderboardSportsTx(part, tx, segmentID, viewerID, result)
	})
}

func readLeaderboardSportsTx(ctx context.Context, tx pgx.Tx, segmentID, viewerID string, result *model.SegmentVersions) error {
	rows, err := tx.Query(ctx, leaderboardSportsSQL(), segmentID, viewerID)
	if err != nil {
		return fmt.Errorf("get leaderboard sports: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var sportType string
		var group model.SegmentLeaderboardGroup
		var own model.SegmentLeaderboardCounts
		// Public forward and reverse, then the same for the viewer.
		var found [4]model.SegmentLeaderboardChoices
		dest := []any{&sportType, &group.LeaderboardGroupID, &group.Public.Forward, &group.Public.Reverse, &own.Forward, &own.Reverse}
		for i := range found {
			dest = append(dest, &found[i].SubTypes, &found[i].Electric, &found[i].NonElectric)
		}
		if err := rows.Scan(dest...); err != nil {
			return fmt.Errorf("scan leaderboard sport: %w", err)
		}
		choices := func(forward, reverse model.SegmentLeaderboardChoices) model.SegmentLeaderboardDirectionChoices {
			return model.SegmentLeaderboardDirectionChoices{
				Forward: leaderboardChoices(sportType, forward), Reverse: leaderboardChoices(sportType, reverse),
			}
		}
		group.Filters.Public = choices(found[0], found[1])
		if viewerID != "" {
			group.Own = &own
			ownChoices := choices(found[2], found[3])
			group.Filters.Own = &ownChoices
		}
		if len(result.Sports) == 0 || result.Sports[len(result.Sports)-1].SportType != sportType {
			result.Sports = append(result.Sports, model.SegmentLeaderboardSport{SportType: sportType})
		}
		last := &result.Sports[len(result.Sports)-1]
		last.Groups = append(last.Groups, group)
		all := last.SubTypes
		for _, choices := range found {
			all = append(all, choices.SubTypes...)
		}
		last.SubTypes = offeredSubTypes(sportType, all)
	}
	return rows.Err()
}
