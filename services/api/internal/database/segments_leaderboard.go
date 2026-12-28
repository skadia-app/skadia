package database

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func (db *DB) GetSegmentLeaderboard(ctx context.Context, segmentID, sportType string, isReverse *bool, gearID string, onlyUserID string) ([]model.SegmentEffort, error) {
	return db.GetSegmentLeaderboardWithQuery(ctx, model.SegmentLeaderboardQuery{
		SegmentID:    segmentID,
		SportType:    sportType,
		IsReverse:    isReverse,
		GearID:       gearID,
		OnlyUserID:   onlyUserID,
		Scope:        "current_version",
		ElectricMode: "all",
	})
}

func (db *DB) GetSegmentLeaderboardWithQuery(ctx context.Context, q model.SegmentLeaderboardQuery) ([]model.SegmentEffort, error) {
	q.Scope = strings.TrimSpace(q.Scope)
	if q.Scope == "" {
		q.Scope = "current_version"
	}
	q.ElectricMode = strings.TrimSpace(q.ElectricMode)
	if q.ElectricMode == "" {
		q.ElectricMode = "all"
	}
	if q.ElectricMode != "all" && q.ElectricMode != "exclude_electric" && q.ElectricMode != "only_electric" {
		return nil, fmt.Errorf("%w: invalid leaderboard electric mode", ErrSegmentValidation)
	}
	scope, err := db.segmentLeaderboardScope(ctx, q)
	if err != nil {
		return nil, err
	}
	if scope == nil {
		return []model.SegmentEffort{}, nil
	}
	query, args := scope.leaderboardSQL(q)
	// Resolve the course and requested scope with the caller's rights before
	// calculating the rankings across its participating accounts.
	rows, err := db.Pool.Query(dbaccount.System(ctx, dbaccount.Compare), query, args...)
	if err != nil {
		return nil, fmt.Errorf("get leaderboard: %w", err)
	}
	defer rows.Close()

	var efforts []model.SegmentEffort
	for rows.Next() {
		var e model.SegmentEffort
		err := scanSegmentEffort(rows, &e, &e.VersionNumber, &e.LeaderboardEquivalenceGroupID)
		if err != nil {
			return nil, fmt.Errorf("scan effort: %w", err)
		}
		efforts = append(efforts, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("get segment efforts: %w", err)
	}
	if efforts == nil {
		efforts = []model.SegmentEffort{}
	}
	return efforts, nil
}

// Line courses rank equivalent versions together. Checkpoint courses use
// individual versions unless the caller explicitly requests a group.
type segmentLeaderboardScope struct {
	versionID string
	groupID   string
}

func (db *DB) segmentLeaderboardScope(ctx context.Context, q model.SegmentLeaderboardQuery) (*segmentLeaderboardScope, error) {
	var courseKind string
	var activeVersionID string
	if err := db.Pool.QueryRow(ctx, `
		SELECT s.course_kind, COALESCE(sv.id::text, '')
		FROM segments s
		`+activeSegmentCourseVersionLateral("LEFT JOIN", "s.id", "s.course_kind", "NOW()", "id")+`
		WHERE s.id = $1
	`, q.SegmentID).Scan(&courseKind, &activeVersionID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrSegmentNotFound
		}
		return nil, fmt.Errorf("load segment leaderboard course kind: %w", err)
	}
	scope := &segmentLeaderboardScope{}
	if q.Scope == "sport_overall" {
		if strings.TrimSpace(q.SportType) == "" {
			return nil, fmt.Errorf("%w: sport_overall leaderboard requires sport type", ErrSegmentValidation)
		}
		return scope, nil
	}
	if courseKind == string(model.CourseKindCheckpointSequence) {
		switch q.Scope {
		case "current_version":
			if activeVersionID == "" {
				return nil, nil
			}
			scope.versionID = activeVersionID
			return scope, nil
		case "version":
			if err := db.requireActiveSegmentVersion(ctx, q.SegmentID, q.VersionID); err != nil {
				return nil, err
			}
			scope.versionID = q.VersionID
			return scope, nil
		case "equivalence_group":
			// Resolve the requested group just as for a line course.
		default:
			return nil, fmt.Errorf("%w: unsupported checkpoint leaderboard scope", ErrSegmentValidation)
		}
	}
	groupID, err := db.resolveSegmentLeaderboardGroup(ctx, q.SegmentID, q.Scope, q.VersionID, q.LeaderboardEquivalenceGroupID)
	if err != nil || groupID == "" {
		return nil, err
	}
	scope.groupID = groupID
	return scope, nil
}

// Prefer the live membership, falling back to the group stored with the effort.
const leaderboardGroupSQL = "COALESCE(current_gv.group_id, se.leaderboard_equivalence_group_id)"

// conditions selects the efforts q asks for, of all efforts of the segment.
func (scope segmentLeaderboardScope) conditions(q model.SegmentLeaderboardQuery, args *segmentQueryArgs) string {
	conditions := []string{effortEligibleSQL("se")}
	if scope.versionID != "" {
		conditions = append(conditions, "se.segment_version_id = "+args.bind(scope.versionID))
	} else if scope.groupID != "" {
		conditions = append(conditions, leaderboardGroupSQL+" = "+args.bind(scope.groupID)+"::uuid")
	}
	if q.SportType != "" {
		conditions = append(conditions, "se.leaderboard_sport_type = "+args.bind(q.SportType))
	}
	if q.IsReverse != nil {
		conditions = append(conditions, effectiveEffortIsReverseSQL("se", "sv", "ref_sv")+" = "+args.bind(*q.IsReverse))
	}
	if q.GearID != "" {
		conditions = append(conditions, "se.gear_id = "+args.bind(q.GearID))
	}
	switch q.ElectricMode {
	case "exclude_electric":
		conditions = append(conditions, "COALESCE(act.is_electric, false) = false")
	case "only_electric":
		conditions = append(conditions, "COALESCE(act.is_electric, false) = true")
	}
	return strings.Join(conditions, " AND ")
}

func (scope segmentLeaderboardScope) leaderboardSQL(q model.SegmentLeaderboardQuery) (string, []any) {
	args := segmentQueryArgs{q.SegmentID}
	// The recording that counts is chosen before the conditions apply.
	matches := "(" + scope.conditions(q, &args) + ") IS TRUE"
	query := `
		WITH matching AS (
			SELECT se.id, se.segment_id, se.segment_version_id, se.activity_id,
			       se.user_id, se.started_at, se.elapsed_time_s,
			       ` + effectiveEffortIsReverseSQL("se", "sv", "ref_sv") + ` AS is_reverse, se.sport_type, se.sub_type,
		       COALESCE(act.is_indoor, false) AS is_indoor,
		       COALESCE(act.is_virtual, false) AS is_virtual,
		       COALESCE(act.is_electric, false) AS is_electric,
		       se.gear_id,
			       se.avg_power_w, se.avg_heart_rate, se.avg_speed_ms,
			       COALESCE(se.leaderboard_equivalence_group_id::text, '') AS leaderboard_equivalence_group_id,
			       COALESCE(` + leaderboardGroupSQL + `::text, '') AS equivalence_group_id,
			       se.leaderboard_sport_type,
		       ` + effectiveEffortDirectionSQL("se", "sv", "ref_sv") + ` AS leaderboard_direction,
		       sv.version_number,
		       se.in_leaderboard, se.created_at,
		       s.name AS segment_name,
		       u.display_name,
		       g.name AS gear_name,
		       ` + effortCountsPubliclySQL("se", "act") + ` AND ` + effortNotHeldSQL("se") + ` AS counts_publicly,
		       ` + effortCountsSQL(matches) + ` AS counts,
		       ` + matches + ` AS matches
		FROM segment_efforts se
		JOIN segments s ON s.id = se.segment_id
		JOIN segment_versions sv ON sv.id = se.segment_version_id
		` + referenceSegmentCourseVersionLateral("LEFT JOIN", "s.id", "s.course_kind", "NOW()", "ref_sv", "reversed") + `
		JOIN public.skadia_accounts u ON u.id = se.user_id
		LEFT JOIN gear g ON g.id = se.gear_id AND g.user_id = se.user_id
			JOIN activities act ON act.id = se.activity_id
			` + currentLeaderboardGroupJoin("se.segment_version_id", "current_gv") + effortCountingJoin + `
		WHERE se.segment_id = $1 AND se.superseded_at IS NULL
		),
		ranked AS (
			SELECT *,` + effortRanksSQL(q.Scope != "sport_overall") + `
			FROM matching
			WHERE matches
		)
		SELECT id, segment_id, segment_version_id, activity_id,
		       user_id, started_at, elapsed_time_s,
		       is_reverse, sport_type, sub_type,
		       is_indoor, is_virtual, is_electric,
		       gear_id,
		       avg_power_w, avg_heart_rate, avg_speed_ms,
		       public_rank, own_rank = 1,
		       CASE WHEN own_rank <= 3 THEN own_rank::smallint END,
		       COALESCE(public_rank = 1, false),
		       in_leaderboard, created_at,
		       segment_name,
		       display_name,
		       gear_name,
		       version_number,
		       leaderboard_equivalence_group_id
		FROM ranked
		WHERE counts`

	// Apply the viewer filter after ranking so personal results keep their global ranks.
	if q.OnlyUserID != "" {
		query += " AND user_id = " + args.bind(q.OnlyUserID)
	} else {
		query += " AND counts_publicly"
	}
	return query + " ORDER BY " + effortOrderSQL + " LIMIT 100", args
}

func (db *DB) requireActiveSegmentVersion(ctx context.Context, segmentID, versionID string) error {
	if strings.TrimSpace(versionID) == "" {
		return fmt.Errorf("%w: version leaderboard scope requires version id", ErrSegmentValidation)
	}
	exists, err := segmentVersionBelongs(ctx, db.Pool, segmentID, versionID)
	if err != nil {
		return fmt.Errorf("verify leaderboard segment version: %w", err)
	}
	if !exists {
		return ErrSegmentNotFound
	}
	return nil
}

func (db *DB) resolveSegmentLeaderboardGroup(ctx context.Context, segmentID, scope, versionID, groupID string) (string, error) {
	switch scope {
	case "current_version":
		err := db.Pool.QueryRow(ctx, `
			WITH active_version AS (
				SELECT id
				FROM segment_versions
					WHERE segment_id = $1
					  AND matching_contract_key = 'course_gps_v1'
					  AND matching_contract_version = 1
					  AND validity_basis <> 'rollback_retired'
					  AND (valid_from_at IS NULL OR valid_from_at <= NOW())
					  AND (valid_until_at IS NULL OR NOW() < valid_until_at)
				ORDER BY COALESCE(valid_from_at, '-infinity'::timestamptz) DESC,
				         version_number DESC
				LIMIT 1
			)
			SELECT gv.group_id
			FROM segment_leaderboard_equivalence_group_versions gv
			JOIN segment_leaderboard_equivalence_groups g ON g.id = gv.group_id
			WHERE gv.segment_version_id = (SELECT id FROM active_version)
			  AND gv.leaderboard_surface = 'default'
			  AND gv.retired_at IS NULL
			  AND g.segment_id = $1
		`, segmentID).Scan(&groupID)
		if errors.Is(err, pgx.ErrNoRows) {
			return "", nil
		}
		if err != nil {
			return "", fmt.Errorf("resolve current leaderboard group: %w", err)
		}
		return groupID, nil
	case "version":
		if err := db.requireActiveSegmentVersion(ctx, segmentID, versionID); err != nil {
			return "", err
		}
		err := db.Pool.QueryRow(ctx, `
			SELECT gv.group_id
			FROM segment_leaderboard_equivalence_group_versions gv
			JOIN segment_leaderboard_equivalence_groups g ON g.id = gv.group_id
			WHERE gv.segment_version_id = $2
			  AND gv.leaderboard_surface = 'default'
			  AND gv.retired_at IS NULL
			  AND g.segment_id = $1
		`, segmentID, versionID).Scan(&groupID)
		if errors.Is(err, pgx.ErrNoRows) {
			return "", nil
		}
		if err != nil {
			return "", fmt.Errorf("resolve version leaderboard group: %w", err)
		}
		return groupID, nil
	case "equivalence_group":
		if groupID == "" {
			return "", fmt.Errorf("%w: equivalence_group leaderboard scope requires group id", ErrSegmentValidation)
		}
		var exists bool
		if err := db.Pool.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1
				FROM segment_leaderboard_equivalence_groups
				WHERE id = $2 AND segment_id = $1
			)
		`, segmentID, groupID).Scan(&exists); err != nil {
			return "", fmt.Errorf("verify leaderboard group: %w", err)
		}
		if !exists {
			return "", ErrSegmentNotFound
		}
		return groupID, nil
	default:
		return "", fmt.Errorf("%w: invalid leaderboard scope", ErrSegmentValidation)
	}
}

func (db *DB) UpdateSegmentEffortRanks(ctx context.Context, segmentID string) error {
	return pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		return UpdateSegmentEffortRanksTx(ctx, tx, segmentID)
	})
}

func UpdateSegmentEffortRanksTx(ctx context.Context, tx pgx.Tx, segmentID string) error {
	return dbaccount.InSystem(ctx, tx, dbaccount.Compare, func(part context.Context) error {
		return updateSegmentEffortRanksTx(part, tx, segmentID)
	})
}

func updateSegmentEffortRanksTx(ctx context.Context, tx pgx.Tx, segmentID string) error {
	// One update per segment at a time: the ranks are computed from what the
	// one before has stored. The callers' transactions lock the segment first too.
	if _, err := tx.Exec(ctx, `SELECT FROM segments WHERE id = $1 FOR NO KEY UPDATE`, segmentID); err != nil {
		return fmt.Errorf("lock segment for ranks: %w", err)
	}
	// Unchanged efforts are neither locked nor written, so the update rarely
	// meets a delete that removes the efforts of several activities at the same
	// time. The others are locked in the order of their ids
	// (lockCurrentEffortsTx). started_at belongs to the key of the hypertable.
	_, err := tx.Exec(ctx, `
		WITH canonical AS (
			SELECT se.id, se.started_at, se.user_id, se.elapsed_time_s,
			       se.rank_overall, se.is_personal_best, se.personal_rank, se.is_segment_record,
			       `+leaderboardGroupSQL+` AS equivalence_group_id,
			       se.leaderboard_sport_type, se.leaderboard_direction,
			       `+effortCountsPubliclySQL("se", "a")+` AS counts_publicly,
			       se.in_leaderboard IS TRUE
			         AND `+effortCountsSQL(leaderboardGroupSQL)+` AS counts
			FROM segment_efforts se
			JOIN activities a ON a.id = se.activity_id
			`+currentLeaderboardGroupJoin("se.segment_version_id", "current_gv")+effortCountingJoin+`
			WHERE se.segment_id = $1
			  AND se.superseded_at IS NULL
		), ranked AS (
			SELECT *,`+effortRanksSQL(true)+`
			FROM canonical
		), changed AS MATERIALIZED (
			SELECT id, started_at, public_rank, own_rank
			FROM ranked
			WHERE rank_overall IS DISTINCT FROM public_rank
			   OR is_personal_best IS DISTINCT FROM COALESCE(own_rank = 1, false)
			   OR personal_rank IS DISTINCT FROM CASE WHEN own_rank <= 3 THEN own_rank END
			   OR is_segment_record IS DISTINCT FROM COALESCE(public_rank = 1, false)
		), locked AS MATERIALIZED (
			SELECT se.id
			FROM segment_efforts se
			WHERE se.segment_id = $1 AND se.id IN (SELECT id FROM changed)
			ORDER BY se.id
			FOR NO KEY UPDATE OF se
		)
		UPDATE segment_efforts se
		SET rank_overall      = c.public_rank,
		    is_personal_best  = COALESCE(c.own_rank = 1, false),
		    personal_rank     = CASE WHEN c.own_rank <= 3 THEN c.own_rank::smallint END,
		    is_segment_record = COALESCE(c.public_rank = 1, false)
		FROM changed c
		WHERE se.segment_id = $1 AND se.id = c.id AND se.started_at = c.started_at
		  AND (SELECT count(*) FROM locked) > 0`, segmentID)
	if err != nil {
		return fmt.Errorf("update effort ranks: %w", err)
	}

	// Like the leaderboard, the counts leave out a traversal whose counting
	// recording is not public, even if another recording of it is.
	_, err = tx.Exec(ctx, `
		WITH canonical AS (
			SELECT se.user_id,
			       `+effortCountsPubliclySQL("se", "a")+` AS counts_publicly,
			       `+effortCountsSQL("")+` AS counts
			FROM segment_efforts se
			JOIN activities a ON a.id = se.activity_id`+effortCountingJoin+`
			WHERE se.segment_id = $1
			  AND se.superseded_at IS NULL
		)
		UPDATE segments SET
			effort_count = (
				SELECT COUNT(*) FROM canonical WHERE counts AND counts_publicly
			),
			athlete_count = (
				SELECT COUNT(DISTINCT user_id) FROM canonical WHERE counts AND counts_publicly
			)
		WHERE id = $1`, segmentID)
	if err != nil {
		return fmt.Errorf("update segment counts: %w", err)
	}

	return nil
}
