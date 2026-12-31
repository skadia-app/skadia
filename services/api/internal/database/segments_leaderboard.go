package database

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

func (db *DB) GetSegmentLeaderboard(ctx context.Context, segmentID, sportType string, isReverse *bool, gearID string, onlyUserID string) ([]model.SegmentEffort, error) {
	return db.GetSegmentLeaderboardWithQuery(ctx, model.SegmentLeaderboardQuery{
		SegmentID:    segmentID,
		SportType:    sportType,
		IsReverse:    isReverse,
		GearID:       gearID,
		ViewerID:     onlyUserID,
		OnlyOwn:      onlyUserID != "",
		Scope:        "current_version",
		ElectricMode: "all",
	})
}

// GetSegmentLeaderboardWithQuery returns the first hundred people of a leaderboard
// and, after them, the viewer if their place comes later. With OnlyOwn it
// returns the hundred fastest efforts of the viewer. A query without a sport or
// direction covers several leaderboards. It returns a hundred rows in all, each
// with its place on its own leaderboard.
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
	q.SportType, q.SubType = strings.TrimSpace(q.SportType), strings.TrimSpace(q.SubType)
	if err := validateLeaderboardSubType(q.SportType, q.SubType); err != nil {
		return nil, err
	}
	scope, err := db.segmentLeaderboardScope(ctx, q)
	if err != nil {
		return nil, err
	}
	if scope == nil {
		return []model.SegmentEffort{}, nil
	}
	efforts := []model.SegmentEffort{}
	// Resolve the course and requested scope with the caller's rights before
	// calculating the rankings across its participating accounts.
	system := dbaccount.System(ctx, dbaccount.Compare)
	err = pgx.BeginTxFunc(system, db.Pool, requestReadSnapshot, func(tx pgx.Tx) error {
		cal, err := readSegmentCalendar(system, tx, q.SegmentID)
		if err != nil {
			return fmt.Errorf("read time zones: %w", err)
		}
		query, args := scope.leaderboardSQL(q, cal)
		rows, err := tx.Query(system, query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var e model.SegmentEffort
			if err := scanSegmentEffort(rows, &e, &e.VersionNumber, &e.LeaderboardEquivalenceGroupID,
				&e.ParticipantCount, &e.LocalDate); err != nil {
				return fmt.Errorf("scan effort: %w", err)
			}
			efforts = append(efforts, e)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("get leaderboard: %w", err)
	}
	return efforts, nil
}

// validateLeaderboardSubType accepts the subtypes of the sport, or of any sport
// if none is given.
func validateLeaderboardSubType(sportType, subType string) error {
	if subType == "" || subType == sport.ParentOnlySubTypeSentinel {
		return nil
	}
	sports := sport.AllSports()
	if sportType != "" {
		def, _ := sport.GetSportDef(sportType)
		sports = []sport.SportDef{def}
	}
	for _, def := range sports {
		if _, ok := def.SubTypes[subType]; ok {
			return nil
		}
	}
	return fmt.Errorf("%w: unknown leaderboard subtype", ErrSegmentValidation)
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

// conditions selects the efforts q asks for, of all efforts of the segment.
// day is the SQL for the day an activity began.
func (scope segmentLeaderboardScope) conditions(q model.SegmentLeaderboardQuery, day string, args *segmentQueryArgs) string {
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
		conditions = append(conditions, "NOT "+activityElectricSQL("act"))
	case "only_electric":
		conditions = append(conditions, activityElectricSQL("act"))
	}
	if q.SubType != "" {
		conditions = append(conditions, activitySubTypeSQL("act")+" = "+args.bind(q.SubType))
	}
	if q.Days.From != "" {
		conditions = append(conditions, day+" >= "+args.bind(q.Days.From)+"::date")
	}
	if q.Days.To != "" {
		conditions = append(conditions, day+" <= "+args.bind(q.Days.To)+"::date")
	}
	return strings.Join(conditions, " AND ")
}

func (scope segmentLeaderboardScope) leaderboardSQL(q model.SegmentLeaderboardQuery, cal OutingCalendar) (string, []any) {
	args := segmentQueryArgs{q.SegmentID}
	knownZone := cal.zoneSQL(args.bind)
	efforts := segmentEffortsSQL(effortSelection{
		columns: `se.segment_version_id, se.activity_id, se.sport_type,
		       ` + activitySubTypeSQL("act") + ` AS sub_type,
		       COALESCE(act.is_indoor, false) AS is_indoor,
		       COALESCE(act.is_virtual, false) AS is_virtual,
		       ` + activityElectricSQL("act") + ` AS is_electric,
		       act.started_at AS activity_started_at, act.timezone,
		       se.gear_id,
		       se.avg_power_w, se.avg_heart_rate, se.avg_speed_ms,
		       COALESCE(se.leaderboard_equivalence_group_id::text, '') AS leaderboard_equivalence_group_id,
		       sv.version_number,
		       se.in_leaderboard, se.created_at,
		       s.name AS segment_name,
		       u.display_name,
		       g.name AS gear_name`,
		joins: `
		JOIN public.skadia_accounts u ON u.id = se.user_id
		LEFT JOIN gear g ON g.id = se.gear_id AND g.user_id = se.user_id`,
		condition: scope.conditions(q, localDateSQL("act.started_at", knownZone("act.timezone")), &args),
		// Legs of a multisport activity can hold the same traversal in two sports.
		copies: "se.leaderboard_sport_type",
	})
	viewer := "NULLIF(" + args.bind(q.ViewerID) + ", '')::uuid"
	query := `
		WITH ranked AS (` + personPlacesSQL(efforts, sportRankingSQL) + `
		)
		SELECT id, segment_id, segment_version_id, activity_id,
		       user_id, started_at, elapsed_time_s,
		       is_reverse, sport_type, sub_type,
		       is_indoor, is_virtual, is_electric,
		       gear_id,
		       avg_power_w, avg_heart_rate, avg_speed_ms,
		       place,
		       COALESCE(own_rank = 1 AND user_id = ` + viewer + `, false),
		       CASE WHEN own_rank <= 3 AND user_id = ` + viewer + ` THEN own_rank::smallint END,
		       COALESCE(place = 1, false),
		       in_leaderboard, created_at,
		       segment_name,
		       display_name,
		       gear_name,
		       version_number,
		       leaderboard_equivalence_group_id,
		       participants,
		       ` + localDateSQL("activity_started_at", knownZone("timezone")) + `::text
		FROM ranked`

	// Apply the viewer filter after ranking so personal results keep their global ranks.
	switch {
	case q.OnlyOwn:
		query += " WHERE user_id = " + viewer
	case q.SportType != "" && q.IsReverse != nil:
		// A single leaderboard: the viewer follows if a hundred others come first.
		return query + " WHERE place <= 100 OR (is_entry AND user_id = " + viewer + ") ORDER BY " + effortOrderSQL, args
	default:
		query += " WHERE is_entry"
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
		WITH canonical AS (`+segmentEffortsSQL(effortSelection{
		columns:   "se.rank_overall, se.is_personal_best, se.personal_rank, se.is_segment_record",
		condition: "se.in_leaderboard",
		copies:    leaderboardGroupSQL,
		withHeld:  true,
	})+`
		), ranked AS (
			SELECT *,`+effortRanksSQL+`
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
		UPDATE segments SET (effort_count, athlete_count) = (
			SELECT COUNT(*), COUNT(DISTINCT user_id)
			FROM (`+segmentEffortsSQL(effortSelection{withHeld: true})+`
			) efforts
			WHERE counts AND counts_publicly
		)
		WHERE id = $1`, segmentID)
	if err != nil {
		return fmt.Errorf("update segment counts: %w", err)
	}

	return nil
}
