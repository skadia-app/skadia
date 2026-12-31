package database

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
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
		ElectricMode: "all",
		ViewerID:     onlyUserID,
		OnlyOwn:      onlyUserID != "",
		Scope:        "current_version",
	})
}

// GetSegmentLeaderboardWithQuery returns the first hundred people of a
// leaderboard, or as many as the query asks for in its order, and after them the
// viewer if they are not among them. With OnlyOwn it returns the hundred fastest
// efforts of the viewer. A query without a sport or direction covers several
// leaderboards. It returns a hundred rows in all, each with its place on its own
// leaderboard.
func (db *DB) GetSegmentLeaderboardWithQuery(ctx context.Context, q model.SegmentLeaderboardQuery) ([]model.SegmentEffort, error) {
	q.Scope = strings.TrimSpace(q.Scope)
	if q.Scope == "" {
		q.Scope = "current_version"
	}
	q.SportType = strings.TrimSpace(q.SportType)
	if err := checkEffortFilter(&q.SegmentEffortFilter, q.SportType); err != nil {
		return nil, err
	}
	if err := checkLeaderboardRows(&q); err != nil {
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
				&e.ParticipantCount, &e.LocalDate, &e.BestTimeS); err != nil {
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

// onlyLeaderboard is true if q asks for the people of a single leaderboard.
func onlyLeaderboard(q model.SegmentLeaderboardQuery) bool {
	return q.SportType != "" && q.IsReverse != nil && !q.OnlyOwn
}

// checkLeaderboardRows checks the order and number of rows and fills in the
// defaults.
func checkLeaderboardRows(q *model.SegmentLeaderboardQuery) error {
	if (q.Sort != "" || q.Order != "" || q.Limit != 0) && !onlyLeaderboard(*q) {
		return fmt.Errorf("%w: sort, order and limit require one sport and direction of the shared leaderboard", ErrSegmentValidation)
	}
	q.Sort, q.Order, q.Limit = cmp.Or(q.Sort, "time"), cmp.Or(q.Order, "asc"), cmp.Or(q.Limit, 100)
	if q.Sort != "time" && q.Sort != "date" {
		return fmt.Errorf("%w: invalid leaderboard sort", ErrSegmentValidation)
	}
	if q.Order != "asc" && q.Order != "desc" {
		return fmt.Errorf("%w: invalid leaderboard order", ErrSegmentValidation)
	}
	if q.Limit < 1 || q.Limit > model.MaxLeaderboardRows {
		return fmt.Errorf("%w: leaderboard limit must be between 1 and %d", ErrSegmentValidation, model.MaxLeaderboardRows)
	}
	return nil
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

// conditions selects the efforts q asks for, of all efforts of the segment, and
// returns the join this needs. day is the SQL for the day an activity began.
func (scope segmentLeaderboardScope) conditions(q model.SegmentLeaderboardQuery, day string, args *segmentQueryArgs) (condition, join string) {
	conditions := []string{effortEligibleSQL("se")}
	if scope.versionID != "" {
		conditions = append(conditions, "se.segment_version_id = "+args.bind(scope.versionID))
	} else if scope.groupID != "" {
		conditions = append(conditions, leaderboardGroupSQL+" = "+args.bind(scope.groupID)+"::uuid")
	}
	if q.SportType != "" {
		conditions = append(conditions, "se.leaderboard_sport_type = "+args.bind(q.SportType))
	}
	filters, join := effortFilterSQL(q.SegmentEffortFilter, day, args)
	return strings.Join(append(conditions, filters...), " AND "), join
}

func (scope segmentLeaderboardScope) leaderboardSQL(q model.SegmentLeaderboardQuery, cal OutingCalendar) (string, []any) {
	args := segmentQueryArgs{q.SegmentID}
	knownZone := cal.zoneSQL(args.bind)
	condition, filterJoin := scope.conditions(q, localDateSQL("act.started_at", knownZone("act.timezone")), &args)
	efforts := segmentEffortsSQL(effortSelection{
		columns: `se.segment_version_id, se.activity_id, se.sport_type,
		       ` + activitySubTypeSQL("act") + ` AS sub_type,
		       COALESCE(act.is_indoor, false) AS is_indoor,
		       COALESCE(act.is_virtual, false) AS is_virtual,
		       ` + activityElectricSQL("act") + ` AS is_electric,
		       act.started_at AS activity_started_at, act.timezone,
		       se.avg_power_w, se.avg_heart_rate, se.avg_speed_ms,
		       COALESCE(se.leaderboard_equivalence_group_id::text, '') AS leaderboard_equivalence_group_id,
		       sv.version_number,
		       se.in_leaderboard, se.created_at,
		       s.name AS segment_name,
		       u.display_name`,
		joins: `
		JOIN public.skadia_accounts u ON u.id = se.user_id` + filterJoin,
		condition: condition,
		// Legs of a multisport activity can hold the same traversal in two sports.
		copies: "se.leaderboard_sport_type",
	})
	viewer := "NULLIF(" + args.bind(q.ViewerID) + ", '')::uuid"
	day := localDateSQL("activity_started_at", knownZone("timezone"))
	// Apply the viewer filter after ranking so personal results keep their global ranks.
	ranked := personPlacesSQL(efforts, sportRankingSQL)
	var chosen string
	switch {
	case onlyLeaderboard(q):
		// The viewer follows if the limit leaves them out. Descending is the exact
		// reverse of ascending.
		position := "place"
		if q.Sort == "date" {
			position = "ROW_NUMBER() OVER (ORDER BY " + day + ", started_at, place)"
		}
		if q.Order == "desc" {
			position = "participants + 1 - " + position
		}
		chosen = `
			SELECT * FROM (
				SELECT *, ` + position + ` AS position
				FROM (` + ranked + `
				) ranked
				WHERE is_entry
			) entries
			WHERE position <= ` + args.bind(q.Limit) + ` OR user_id = ` + viewer
	case q.OnlyOwn:
		chosen = fastestSQL(ranked, "user_id = "+viewer)
	default:
		chosen = fastestSQL(ranked, "is_entry")
	}
	return `
		SELECT id, segment_id, segment_version_id, activity_id,
		       user_id, started_at, elapsed_time_s,
		       is_reverse, sport_type, sub_type,
		       is_indoor, is_virtual, is_electric,
		       used_gear.gear_id,
		       avg_power_w, avg_heart_rate, avg_speed_ms,
		       place,
		       COALESCE(own_rank = 1 AND user_id = ` + viewer + `, false),
		       CASE WHEN own_rank <= 3 AND user_id = ` + viewer + ` THEN own_rank::smallint END,
		       COALESCE(place = 1, false),
		       in_leaderboard, created_at,
		       segment_name,
		       display_name,
		       used_gear.gear_name,
		       version_number,
		       leaderboard_equivalence_group_id,
		       participants,
		       ` + day + `::text,
		       best_time_s
		FROM (` + chosen + `
		) chosen` + effortGearJoinSQL("chosen") + `
		ORDER BY position`, args
}

// fastestSQL returns the hundred fastest efforts of ranked that meet condition,
// in order of position.
func fastestSQL(ranked, condition string) string {
	return `
			SELECT *, ROW_NUMBER() OVER (ORDER BY ` + effortOrderSQL + `) AS position
			FROM (` + ranked + `
			) ranked
			WHERE ` + condition + `
			ORDER BY position LIMIT 100`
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
		parsed, err := uuid.Parse(groupID)
		if err != nil {
			return "", fmt.Errorf("%w: invalid leaderboard group id", ErrSegmentValidation)
		}
		groupID = parsed.String()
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

// UpdateSegmentCounts stores how many efforts and people everyone sees on a
// segment. The places are not stored: every reader computes them
// (personPlacesSQL).
func (db *DB) UpdateSegmentCounts(ctx context.Context, segmentID string) error {
	return pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		return UpdateSegmentCountsTx(ctx, tx, segmentID)
	})
}

func UpdateSegmentCountsTx(ctx context.Context, tx pgx.Tx, segmentID string) error {
	return dbaccount.InSystem(ctx, tx, dbaccount.Compare, func(part context.Context) error {
		return updateSegmentCountsTx(part, tx, segmentID)
	})
}

func updateSegmentCountsTx(ctx context.Context, tx pgx.Tx, segmentID string) error {
	// One update per segment at a time. The callers' transactions lock the
	// segment first too.
	if _, err := tx.Exec(ctx, `SELECT FROM segments WHERE id = $1 FOR NO KEY UPDATE`, segmentID); err != nil {
		return fmt.Errorf("lock segment for counts: %w", err)
	}
	// Like the leaderboard, the counts leave out a traversal whose counting
	// recording is not public, even if another recording of it is.
	_, err := tx.Exec(ctx, `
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
