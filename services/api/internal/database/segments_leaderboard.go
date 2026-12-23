package database

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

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
	rows, err := db.Pool.Query(ctx, query, args...)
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
	checkpoint bool
	versionID  string
	groupID    string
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
	scope := &segmentLeaderboardScope{checkpoint: courseKind == string(model.CourseKindCheckpointSequence)}
	if q.Scope == "sport_overall" {
		if strings.TrimSpace(q.SportType) == "" {
			return nil, fmt.Errorf("%w: sport_overall leaderboard requires sport type", ErrSegmentValidation)
		}
		return scope, nil
	}
	if scope.checkpoint {
		switch q.Scope {
		case "current_version":
			if activeVersionID == "" {
				return nil, nil
			}
			scope.versionID = activeVersionID
			return scope, nil
		case "version":
			if strings.TrimSpace(q.VersionID) == "" {
				return nil, fmt.Errorf("%w: version leaderboard scope requires version id", ErrSegmentValidation)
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

func (scope segmentLeaderboardScope) leaderboardSQL(q model.SegmentLeaderboardQuery) (string, []any) {
	query := `
		WITH matching AS (
			SELECT se.id, se.segment_id, se.segment_version_id, se.activity_id,
			       se.user_id, se.started_at, se.elapsed_time_s,
			       se.is_reverse, se.sport_type, se.sub_type,
		       COALESCE(act.is_indoor, false) AS is_indoor,
		       COALESCE(act.is_virtual, false) AS is_virtual,
		       COALESCE(act.is_electric, false) AS is_electric,
		       se.gear_id,
			       se.avg_power_w, se.avg_heart_rate, se.avg_speed_ms,
			       COALESCE(se.leaderboard_equivalence_group_id::text, '') AS leaderboard_equivalence_group_id,
			       COALESCE(current_gv.group_id::text, se.leaderboard_equivalence_group_id::text, '') AS current_leaderboard_equivalence_group_id,
			       se.leaderboard_sport_type,
		       se.leaderboard_direction,
		       sv.version_number,
		       se.in_leaderboard, se.created_at,
		       s.name AS segment_name,
		       u.display_name,
		       g.name AS gear_name,
		       act.visibility,
		       ROW_NUMBER() OVER (
		           PARTITION BY COALESCE(rg.id::text, act.id::text), se.started_at, se.elapsed_time_s, se.is_reverse
		           ORDER BY
		               CASE
		                   WHEN rg.primary_activity_id IS NOT NULL AND act.id = rg.primary_activity_id THEN 0
		                   WHEN COALESCE(act.is_group_secondary, false) = false THEN 1
		                   ELSE 2
		               END,
		               se.created_at ASC,
		               se.id ASC
		       ) AS canonical_rank
		FROM segment_efforts se
		JOIN segments s ON s.id = se.segment_id
		JOIN segment_versions sv ON sv.id = se.segment_version_id
		JOIN users u ON u.id = se.user_id
		LEFT JOIN gear g ON g.id = se.gear_id AND g.user_id = se.user_id
			JOIN activities act ON act.id = se.activity_id
			LEFT JOIN segment_leaderboard_equivalence_group_versions current_gv
			       ON current_gv.segment_version_id = se.segment_version_id
			      AND current_gv.leaderboard_surface = 'default'
			      AND current_gv.retired_at IS NULL
			LEFT JOIN recording_group_members rgm ON rgm.activity_id = act.id
		LEFT JOIN recording_groups rg ON rg.id = rgm.group_id
		WHERE se.segment_id = $1 AND se.in_leaderboard = true
		  AND se.superseded_at IS NULL`
	args := segmentQueryArgs{q.SegmentID}
	if scope.versionID != "" {
		query += " AND se.segment_version_id = " + args.bind(scope.versionID)
	} else if scope.groupID != "" {
		query += " AND COALESCE(current_gv.group_id, se.leaderboard_equivalence_group_id) = " + args.bind(scope.groupID) + "::uuid"
	}
	if scope.checkpoint {
		query += " AND se.leaderboard_contract_key = 'checkpoint_sequence_v1'"
	} else {
		query += " AND se.leaderboard_contract_key = 'course_gps_v1'"
	}
	if q.SportType != "" {
		query += " AND se.leaderboard_sport_type = " + args.bind(q.SportType)
	}
	if q.IsReverse != nil {
		direction := "forward"
		if *q.IsReverse {
			direction = "reverse"
		}
		query += " AND se.leaderboard_direction = " + args.bind(direction)
	}
	if q.GearID != "" {
		query += " AND se.gear_id = " + args.bind(q.GearID)
	}
	switch q.ElectricMode {
	case "exclude_electric":
		query += " AND COALESCE(act.is_electric, false) = false"
	case "only_electric":
		query += " AND COALESCE(act.is_electric, false) = true"
	}

	query += `
		),
		global_ranked AS (
			SELECT id, started_at,
			       ROW_NUMBER() OVER (
				           PARTITION BY current_leaderboard_equivalence_group_id, segment_id, leaderboard_sport_type, leaderboard_direction
			           ORDER BY elapsed_time_s ASC
			       ) AS rank_overall,
			       (ROW_NUMBER() OVER (
				           PARTITION BY current_leaderboard_equivalence_group_id, segment_id, leaderboard_sport_type, leaderboard_direction
			           ORDER BY elapsed_time_s ASC
			       ) = 1) AS is_segment_record
			FROM matching
			WHERE canonical_rank = 1 AND visibility = 'public'
		),
		personal_ranked AS (
			SELECT id, started_at,
			       ROW_NUMBER() OVER (
				           PARTITION BY current_leaderboard_equivalence_group_id, segment_id, leaderboard_sport_type, leaderboard_direction, user_id
			           ORDER BY elapsed_time_s ASC
			       ) AS personal_rank
			FROM matching
			WHERE canonical_rank = 1
		)
		SELECT id, segment_id, segment_version_id, activity_id,
		       user_id, started_at, elapsed_time_s,
		       is_reverse, sport_type, sub_type,
		       is_indoor, is_virtual, is_electric,
		       gear_id,
		       avg_power_w, avg_heart_rate, avg_speed_ms,
		       gr.rank_overall, COALESCE(pr.personal_rank = 1, false),
		       CASE WHEN pr.personal_rank <= 3 THEN pr.personal_rank::smallint ELSE NULL END,
		       COALESCE(gr.is_segment_record, false),
		       in_leaderboard, created_at,
		       segment_name,
		       display_name,
		       gear_name,
		       version_number,
		       leaderboard_equivalence_group_id
		FROM matching
		LEFT JOIN global_ranked gr USING (id, started_at)
		LEFT JOIN personal_ranked pr USING (id, started_at)
		WHERE canonical_rank = 1`

	// Apply the viewer filter after ranking so personal results keep their global ranks.
	if q.OnlyUserID != "" {
		query += " AND user_id = " + args.bind(q.OnlyUserID)
	} else {
		query += " AND visibility = 'public'"
	}
	return query + " ORDER BY elapsed_time_s ASC LIMIT 100", args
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
		if versionID == "" {
			return "", fmt.Errorf("%w: version leaderboard scope requires version id", ErrSegmentValidation)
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
	// One update per segment at a time: the ranks are computed from what the
	// one before has stored. The callers' transactions lock the segment first too.
	if _, err := tx.Exec(ctx, `SELECT FROM segments WHERE id = $1 FOR NO KEY UPDATE`, segmentID); err != nil {
		return fmt.Errorf("lock segment for ranks: %w", err)
	}
	// Two CTEs:
	// global_ranked: ranks efforts from non-private activities only (for public leaderboard).
	// personal_ranked: ranks ALL of a user's efforts, including private activities.
	//   Intentional: a user should see their own personal best even if the activity is private.
	//   The global rank (rank_overall) will be NULL for private-activity efforts — that's correct.
	//
	// TimescaleDB note: both CTEs include started_at so the UPDATE WHERE clause can use the
	// composite PK (id, started_at) — required for efficient chunk pruning on the hypertable.
	//
	// The UPDATE leaves unchanged efforts alone: a row it does not write is not locked, so it
	// rarely meets a delete that removes the efforts of several activities at the same time.
	_, err := tx.Exec(ctx, `
		WITH
			canonical AS (
				SELECT se.id, se.started_at, se.user_id,
				       se.leaderboard_equivalence_group_id,
				       COALESCE(current_gv.group_id, se.leaderboard_equivalence_group_id) AS current_leaderboard_equivalence_group_id,
				       se.leaderboard_sport_type, se.leaderboard_direction, se.elapsed_time_s,
				       a.visibility,
				       ROW_NUMBER() OVER (
				           PARTITION BY COALESCE(current_gv.group_id, se.leaderboard_equivalence_group_id), COALESCE(rg.id::text, a.id::text), se.started_at, se.elapsed_time_s, se.leaderboard_direction
			           ORDER BY
			               CASE
			                   WHEN rg.primary_activity_id IS NOT NULL AND a.id = rg.primary_activity_id THEN 0
			                   WHEN COALESCE(a.is_group_secondary, false) = false THEN 1
			                   ELSE 2
			               END,
			               se.created_at ASC,
			               se.id ASC
			       ) AS canonical_rank
				FROM segment_efforts se
				JOIN activities a ON a.id = se.activity_id
				LEFT JOIN segment_leaderboard_equivalence_group_versions current_gv
				       ON current_gv.segment_version_id = se.segment_version_id
				      AND current_gv.leaderboard_surface = 'default'
				      AND current_gv.retired_at IS NULL
				LEFT JOIN recording_group_members rgm ON rgm.activity_id = a.id
			LEFT JOIN recording_groups rg ON rg.id = rgm.group_id
			WHERE se.segment_id = $1
			  AND se.in_leaderboard = true
			  AND se.superseded_at IS NULL
		),
		global_ranked AS (
			SELECT c.id, c.started_at,
				       ROW_NUMBER() OVER (
				           PARTITION BY c.current_leaderboard_equivalence_group_id, c.leaderboard_sport_type, c.leaderboard_direction
			           ORDER BY c.elapsed_time_s ASC
			       ) AS rk,
				       (ROW_NUMBER() OVER (
				           PARTITION BY c.current_leaderboard_equivalence_group_id, c.leaderboard_sport_type, c.leaderboard_direction
			           ORDER BY c.elapsed_time_s ASC
			       ) = 1) AS is_record
			FROM canonical c
			WHERE c.canonical_rank = 1 AND c.visibility = 'public'
		),
		personal_ranked AS (
			SELECT id, started_at,
				       ROW_NUMBER() OVER (
				           PARTITION BY current_leaderboard_equivalence_group_id, leaderboard_sport_type, leaderboard_direction, user_id
			           ORDER BY elapsed_time_s ASC
			       ) AS user_rk
			FROM canonical
			WHERE canonical_rank = 1
		),
		rank_updates AS (
			SELECT c.id, c.started_at,
			       gr.rk AS rank_overall,
			       COALESCE(pr.user_rk = 1, false) AS is_personal_best,
			       CASE WHEN pr.user_rk <= 3 THEN pr.user_rk::smallint END AS personal_rank,
			       COALESCE(gr.is_record, false) AS is_segment_record
			FROM canonical c
			LEFT JOIN personal_ranked pr ON pr.id = c.id AND pr.started_at = c.started_at
			LEFT JOIN global_ranked gr ON gr.id = c.id AND gr.started_at = c.started_at
		)
		UPDATE segment_efforts se
		SET rank_overall      = ru.rank_overall,
		    is_personal_best  = ru.is_personal_best,
		    personal_rank     = ru.personal_rank,
		    is_segment_record = ru.is_segment_record
		FROM rank_updates ru
		WHERE se.id = ru.id AND se.started_at = ru.started_at
		  AND (se.rank_overall, se.is_personal_best, se.personal_rank, se.is_segment_record)
		      IS DISTINCT FROM (ru.rank_overall, ru.is_personal_best, ru.personal_rank, ru.is_segment_record)`, segmentID)
	if err != nil {
		return fmt.Errorf("update effort ranks: %w", err)
	}

	// Update effort_count and athlete_count: public canonical efforts only.
	_, err = tx.Exec(ctx, `
		WITH canonical AS (
			SELECT se.user_id,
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
			       ) AS canonical_rank
			FROM segment_efforts se
			JOIN activities a ON a.id = se.activity_id AND a.visibility = 'public'
			LEFT JOIN recording_group_members rgm ON rgm.activity_id = a.id
			LEFT JOIN recording_groups rg ON rg.id = rgm.group_id
			WHERE se.segment_id = $1
			  AND se.superseded_at IS NULL
		)
		UPDATE segments SET
			effort_count = (
				SELECT COUNT(*) FROM canonical WHERE canonical_rank = 1
			),
			athlete_count = (
				SELECT COUNT(DISTINCT user_id) FROM canonical WHERE canonical_rank = 1
			)
		WHERE id = $1`, segmentID)
	if err != nil {
		return fmt.Errorf("update segment counts: %w", err)
	}

	return nil
}
