package database

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// The pages of a rider show their efforts on many segments at once: those of
// an activity and the lists of best times. Places, the number of people and the
// best time of a ranking come from the selection the leaderboard uses
// (segmentEffortsSQL, personPlacesSQL), computed when they are read.

// sharedPlaceLimit is the last place that is named next to a time of an
// activity and in the list of top places.
const sharedPlaceLimit = 10

// rankingSelection selects efforts for the rankings of several segments.
// segments and rider are those of effortSelection.
func rankingSelection(segments, rider string) effortSelection {
	return effortSelection{segments: segments, rider: rider, condition: rankedEffortSQL(), copies: rankingCopiesSQL}
}

// referenceGroupJoin joins the comparison group of the reference version ref_sv
// as ref_gv.
func referenceGroupJoin() string {
	return currentLeaderboardGroupJoin("ref_sv.id", "ref_gv")
}

// currentCourseSQL holds for a comparison group whose times compare with the
// course of today. It expects referenceGroupJoin.
func currentCourseSQL(group string) string {
	return "COALESCE(" + group + " = ref_gv.group_id, false)"
}

// riddenSegments are the segments a user sees among those they have current
// efforts on: their own, public ones and those shared with their account,
// unless the account of the owner is deleted.
type riddenSegments struct {
	visible []string
	// shared are those with a list that several people can be on: all but the
	// private ones.
	shared []string
}

// readRiddenSegments decides with the rights of the caller which segments the
// user sees. With an activity it covers the segments of that activity alone.
//
// Rights as an administrator, the right to manage segments and an opened share
// link add nothing here. The rule is part of the query: the row policies of the
// database let through more than a rider's own pages show.
func readRiddenSegments(ctx context.Context, q Querier, userID, activityID string) (riddenSegments, error) {
	var segments riddenSegments
	rows, err := q.Query(ctx, `
		SELECT s.id::text, s.visibility <> 'private'
		FROM segments s
		WHERE s.id IN (
			SELECT se.segment_id FROM segment_efforts se
			WHERE se.user_id = $1 AND se.superseded_at IS NULL
			  AND ($2 = '' OR se.activity_id = NULLIF($2, '')::uuid)
		) AND `+visibleSegmentAccessSQL("s", "$1::uuid", "false"), userID, activityID)
	if err != nil {
		return segments, fmt.Errorf("read visible segments: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var shared bool
		if err := rows.Scan(&id, &shared); err != nil {
			return segments, fmt.Errorf("scan visible segment: %w", err)
		}
		segments.visible = append(segments.visible, id)
		if shared {
			segments.shared = append(segments.shared, id)
		}
	}
	return segments, rows.Err()
}

// readRankings reads what the pages of a user show of their efforts. Which
// segments the user sees is decided first, with the rights of the caller
// (readRiddenSegments). read then runs with the rights to compare accounts and
// sees the same state of the database. It must return only rows of the user
// and, of a ranking, the place of the user, the number of people and the best
// time.
//
// With an activity it fails with ErrActivityNotFound unless the activity
// belongs to the user, and with ErrActivityDetailRead if a read after that
// check fails.
func (db *DB) readRankings(ctx context.Context, userID, activityID string, read func(ctx context.Context, tx pgx.Tx, segments riddenSegments) error) error {
	rankings := func(tx pgx.Tx) error {
		segments, err := readRiddenSegments(ctx, tx, userID, activityID)
		if err != nil {
			return err
		}
		return dbaccount.InSystem(ctx, tx, dbaccount.Compare, func(part context.Context) error {
			return read(part, tx, segments)
		})
	}
	return pgx.BeginTxFunc(ctx, db.Pool, requestReadSnapshot, func(tx pgx.Tx) error {
		if activityID == "" {
			return rankings(tx)
		}
		return readOwnedActivity(ctx, activityID, withActivityDetailReadError(rankings))(tx, userID)
	})
}

// effortRowColumnsSQL are the columns of an effort that a selection hands on
// for effortRowsSQL, next to those every selection has. They come with the
// ranking: reading each effort once more would cost more than ranking them.
const effortRowColumnsSQL = `se.segment_version_id, se.activity_id, se.sport_type, se.sub_type, se.gear_id,
		       se.avg_power_w, se.avg_heart_rate, se.avg_speed_ms, se.in_leaderboard, se.created_at`

// effortRowFieldsSQL names the columns of an effort in a query over a selection
// with effortRowColumnsSQL, as effortRowsSQL expects them.
func effortRowFieldsSQL(efforts string) string {
	var fields strings.Builder
	for _, column := range []string{
		"id", "segment_id", "user_id", "started_at", "elapsed_time_s", "equivalence_group_id",
		"leaderboard_sport_type", "is_reverse", "segment_version_id", "activity_id", "sport_type", "sub_type",
		"gear_id", "avg_power_w", "avg_heart_rate", "avg_speed_ms", "in_leaderboard", "created_at",
	} {
		fields.WriteString(efforts + "." + column + ", ")
	}
	return fields.String()
}

// effortRowsSQL returns the efforts of picked as the pages show them, in the
// columns of scanEffortRow. picked is a query with the columns of
// effortRowFieldsSQL, own_rank and own_best_time_s of personPlacesSQL, place
// and participants, which are NULL unless the ranking was computed among
// everyone, and visible. An effort on a segment that is not
// visible comes without what its owner may have changed since: difficulty,
// checkpoints and the periods of its courses. A segment that went with the
// deleted account of somebody else is left out. rider is the SQL for the id of
// the user, whose rows alone are returned.
func effortRowsSQL(picked, rider, order string) string {
	current := currentCourseSQL("r.equivalence_group_id")
	return `
		SELECT r.id, r.segment_id, r.segment_version_id, r.activity_id,
		       r.user_id, r.started_at, r.elapsed_time_s,
		       r.is_reverse, r.sport_type, r.sub_type,
		       COALESCE(act.is_indoor, false), COALESCE(act.is_virtual, false), ` + activityElectricSQL("act") + `,
		       r.gear_id,
		       r.avg_power_w, r.avg_heart_rate, r.avg_speed_ms,
		       r.place,
		       COALESCE(r.own_rank = 1, false),
		       CASE WHEN r.own_rank <= 3 THEN r.own_rank::smallint END,
		       COALESCE(r.place = 1, false),
		       r.in_leaderboard, r.created_at,
		       s.name, NULL::text, g.name,
		       r.own_best_time_s, r.participants,
		       COALESCE(r.leaderboard_sport_type, ''), s.segment_type, s.course_kind,
		       r.visible,
		       CASE WHEN r.visible THEN sv.segment_type_meta END,
		       cp.control_summary,
		       r.visible AND r.equivalence_group_id IS NOT NULL,
		       ` + current + `,
		       course.periods, course.version_starts
		FROM (` + picked + `
		) r
		JOIN segments s ON s.id = r.segment_id` +
		referenceSegmentCourseVersionLateral("LEFT JOIN", "s.id", "s.course_kind", "NOW()", "ref_sv", "id") + referenceGroupJoin() + `
		JOIN segment_versions sv ON sv.id = r.segment_version_id
		JOIN activities act ON act.id = r.activity_id
		LEFT JOIN gear g ON g.id = r.gear_id AND g.user_id = r.user_id
		LEFT JOIN checkpoint_course_projection cp
		       ON cp.segment_id = s.id AND s.course_kind = 'checkpoint_sequence' AND r.visible
		LEFT JOIN LATERAL (
			SELECT jsonb_agg(jsonb_build_object('from', v.valid_from_at, 'until', v.valid_until_at)
			                 ORDER BY v.valid_from_at NULLS FIRST, v.version_number)
			           FILTER (WHERE gv.group_id = r.equivalence_group_id) AS periods,
			       jsonb_agg(v.valid_from_at ORDER BY v.valid_from_at NULLS FIRST, v.version_number) AS version_starts
			FROM segment_versions v` + currentLeaderboardGroupJoin("v.id", "gv") + `
			WHERE v.segment_id = s.id AND ` + segmentTimelineSQL("v", "s.course_kind") + `
		) course ON r.visible AND r.equivalence_group_id IS NOT NULL AND NOT ` + current + `
		WHERE r.user_id = ` + rider + ` AND ` + rideOnKeptSegmentSQL("r", "s") + `
		ORDER BY ` + order
}

// rankingOrderSQL keeps the rows of one ranking together in effortRowsSQL, the
// course of today first.
const rankingOrderSQL = `r.segment_id, (r.equivalence_group_id = ref_gv.group_id) IS NOT TRUE, r.equivalence_group_id,
		         r.leaderboard_sport_type, r.is_reverse`

func scanEffortRow(row pgx.Row, e *model.SegmentEffort) error {
	var visible, ranked, current bool
	var controlSummary, periods, versionStarts []byte
	if err := scanSegmentEffort(row, e, &e.OwnBestTimeS, &e.ParticipantCount,
		&e.LeaderboardSportType, &e.SegmentType, &e.CourseKind,
		&visible, &e.SegmentTypeMeta, &controlSummary, &ranked, &current, &periods, &versionStarts); err != nil {
		return fmt.Errorf("scan effort: %w", err)
	}
	e.SegmentHidden = !visible
	if len(controlSummary) > 0 && string(controlSummary) != "null" {
		var summary model.CheckpointControlSummary
		if err := json.Unmarshal(controlSummary, &summary); err != nil {
			return fmt.Errorf("decode effort checkpoint summary: %w", err)
		}
		e.ControlSummary = &summary
	}
	if !ranked {
		return nil
	}
	e.Course = &model.SegmentEffortCourse{Current: current}
	if current {
		return nil
	}
	if len(versionStarts) > 0 {
		if err := json.Unmarshal(versionStarts, &e.Course.VersionStarts); err != nil {
			return fmt.Errorf("decode version starts: %w", err)
		}
	}
	if len(periods) > 0 {
		if err := json.Unmarshal(periods, &e.Course.Periods); err != nil {
			return fmt.Errorf("decode course periods: %w", err)
		}
	}
	return nil
}

func collectEffortRows(rows pgx.Rows) ([]model.SegmentEffort, error) {
	defer rows.Close()
	efforts := []model.SegmentEffort{}
	for rows.Next() {
		var e model.SegmentEffort
		if err := scanEffortRow(rows, &e); err != nil {
			return nil, err
		}
		efforts = append(efforts, e)
	}
	return efforts, rows.Err()
}

// activityEffortsSQL lists the efforts of the activity $1 of the user $2, each
// traversal once, with the ranks among the efforts of that user. $3 are the
// segments the user sees. Only efforts of the user are read.
//
// Of a traversal that is stored more than once, the copy that counts is shown,
// then the one of the course of today, then the one that may have a place on a
// leaderboard and the oldest. Two versions can store the same traversal in
// opposite directions, so copies are told apart by the direction that is shown.
func activityEffortsSQL() string {
	sel := rankingSelection(`IN (
			SELECT segment_id FROM segment_efforts
			WHERE activity_id = $1 AND user_id = $2 AND superseded_at IS NULL
		)`, "$2")
	sel.columns = effortRowColumnsSQL + `,
		       ` + currentCourseSQL(leaderboardGroupSQL) + ` AS current_course`
	sel.joins = referenceGroupJoin()
	return effortRowsSQL(`
			WITH own AS (`+segmentEffortsSQL(sel)+`
			), ranked AS (`+personPlacesSQL(`
				SELECT * FROM own`, courseRankingSQL)+`
			), copies AS (
				SELECT `+effortRowFieldsSQL("own")+`
				       ranked.own_rank, ranked.own_best_time_s,
				       NULL::bigint AS place, NULL::bigint AS participants,
				       COALESCE(own.segment_id = ANY($3::uuid[]), false) AS visible,
				       ROW_NUMBER() OVER (
				           PARTITION BY own.segment_id, own.started_at, own.elapsed_time_s, own.is_reverse
				           ORDER BY own.counts IS TRUE DESC, own.current_course DESC,
				                    own.in_leaderboard IS TRUE DESC, own.created_at, own.id
				       ) AS copy
				FROM own
				LEFT JOIN ranked ON ranked.id = own.id AND ranked.started_at = own.started_at
				WHERE own.activity_id = $1
			)
			SELECT * FROM copies WHERE copy = 1`, "$2", "r.started_at, r.id")
}

// activityComparisonSQL compares the efforts of the activity $3 of the user $2
// with everyone on the segments $1. It returns the rankings in which there is
// somebody to compare with: none in which the user stands alone.
func activityComparisonSQL() string {
	sel := rankingSelection("= ANY($1::uuid[])", "")
	sel.columns = "se.activity_id"
	return `
		SELECT id, CASE WHEN is_entry AND place <= ` + fmt.Sprint(sharedPlaceLimit) + ` THEN place END,
		       participants, best_time_s
		FROM (
			SELECT *, bool_or(is_entry) OVER (PARTITION BY ` + courseRankingSQL + `) AS listed
			FROM (` + personPlacesSQL(segmentEffortsSQL(sel), courseRankingSQL) + `
			) ranked
			WHERE user_id = $2
		) own
		WHERE activity_id = $3 AND participants > 0 AND NOT (participants = 1 AND listed)
		ORDER BY started_at, id`
}

// ownBestEffortsSQL lists the three fastest efforts of the user $2 in each
// ranking on the segments $1, private ones included. Only efforts of the user
// are read.
func ownBestEffortsSQL() string {
	sel := rankingSelection("= ANY($1::uuid[])", "$2")
	sel.columns = effortRowColumnsSQL
	return effortRowsSQL(`
			SELECT `+effortRowFieldsSQL("ranked")+`own_rank, own_best_time_s,
			       NULL::bigint AS place, NULL::bigint AS participants, true AS visible
			FROM (`+personPlacesSQL(segmentEffortsSQL(sel), courseRankingSQL)+`
			) ranked
			WHERE own_rank <= 3`, "$2", "s.name, "+rankingOrderSQL+", r.own_rank")
}

// topPlacesSQL lists the entries of the user $2 among the first places of the
// rankings on the segments $1, one for each ranking. A ranking with nobody else
// in it is left out.
func topPlacesSQL() string {
	sel := rankingSelection("= ANY($1::uuid[])", "")
	sel.columns = effortRowColumnsSQL
	return effortRowsSQL(`
			SELECT `+effortRowFieldsSQL("ranked")+`own_rank, own_best_time_s,
			       place, participants, true AS visible
			FROM (`+personPlacesSQL(segmentEffortsSQL(sel), courseRankingSQL)+`
			) ranked
			WHERE user_id = $2 AND is_entry AND place <= `+fmt.Sprint(sharedPlaceLimit)+` AND participants > 1`,
		"$2", "r.place, s.name, "+rankingOrderSQL)
}
