package database

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func (db *DB) InsertSegmentEffort(ctx context.Context, effort *model.SegmentEffort) error {
	query, args := segmentEffortInsert([]*model.SegmentEffort{effort})
	_, err := db.Pool.Exec(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("insert segment effort: %w", err)
	}
	return nil
}

// InsertSegmentEffortsBatch inserts multiple segment efforts in a single multi-row INSERT.
func (db *DB) InsertSegmentEffortsBatch(ctx context.Context, efforts []*model.SegmentEffort) error {
	return insertSegmentEffortsBatch(ctx, db.Pool, efforts)
}

// InsertSegmentEffortsBatchTx inserts segment efforts inside an existing transaction.
// The caller is responsible for committing or rolling back the transaction.
// This is the transactional counterpart of InsertSegmentEffortsBatch, used by
// recomputeSegmentEffortsForActivity to atomically DELETE + re-INSERT efforts.
func InsertSegmentEffortsBatchTx(ctx context.Context, tx pgx.Tx, efforts []*model.SegmentEffort) error {
	return insertSegmentEffortsBatch(ctx, tx, efforts)
}

// insertSegmentEffortsBatch is the shared implementation for InsertSegmentEffortsBatch
// and InsertSegmentEffortsBatchTx. It accepts any Querier (pool or transaction).
func insertSegmentEffortsBatch(ctx context.Context, conn Querier, efforts []*model.SegmentEffort) error {
	if len(efforts) == 0 {
		return nil
	}

	query, args := segmentEffortInsert(efforts)
	if _, err := conn.Exec(ctx, query, args...); err != nil {
		return fmt.Errorf("batch insert segment efforts: %w", err)
	}
	return nil
}

// Single and batch writes must use the same column order and eligibility rules.
func segmentEffortInsert(efforts []*model.SegmentEffort) (string, []any) {
	var values strings.Builder
	args := make([]any, 0, len(efforts)*44)
	for _, e := range efforts {
		base := len(args)
		args = append(args,
			e.SegmentID, e.SegmentVersionID, e.ActivityID, e.UserID,
			e.StartedAt, e.ElapsedTimeS, e.IsReverse,
			e.SportType, e.SubType, e.GearID,
			e.AvgSpeedMs, e.AvgHeartRate, e.AvgPowerW,
			e.DistanceM, e.ElevationGainM,
			nullableString(e.MatchingContractKey), nullableInt(e.MatchingContractVersion),
			nullableString(e.MatchSourceType), nullableString(e.MatchSourceID), nullableString(e.MatchIdentityKey),
			e.OccurrenceIndex, e.OccurrenceHash, e.SupersededByEffortID,
			e.SupersededAt, e.SupersededReason, e.SupersededByRecalculationRunID,
			e.CreatedByRecalculationRunID, nullableString(e.LeaderboardEquivalenceGroupID),
			nullableString(e.LeaderboardSportType), nullableString(e.LeaderboardSubType),
			nullableString(e.LeaderboardEquipmentClass), nullableString(e.LeaderboardAssistClass),
			nullableString(e.LeaderboardIndoorPolicyState), nullableString(e.LeaderboardVirtualPolicyState),
			nullableString(e.LeaderboardElectricPolicyState), nullableString(e.LeaderboardDirection),
			nullableString(e.LeaderboardVersionPolicyKey),
			nullableString(e.LeaderboardContractKey), nullableInt(e.LeaderboardContractVersion),
			nullableString(e.ActivityTraitBucketKey), segmentEffortEligibilityPolicyKey(e),
			segmentEffortEligibilityPolicyVersion(e), nullableString(e.EligibilitySourceHash),
			segmentEffortInLeaderboard(e),
		)

		if base > 0 {
			values.WriteString(", ")
		}
		values.WriteByte('(')
		for i := base; i < len(args); i++ {
			if i > base {
				values.WriteByte(',')
			}
			values.WriteByte('$')
			values.WriteString(strconv.Itoa(i + 1))
		}
		values.WriteByte(')')
	}

	query := `INSERT INTO segment_efforts
		(segment_id, segment_version_id, activity_id, user_id,
		 started_at, elapsed_time_s, is_reverse,
		 sport_type, sub_type, gear_id,
		 avg_speed_ms, avg_heart_rate, avg_power_w,
		 distance_m, elevation_gain_m,
		 matching_contract_key, matching_contract_version,
		 match_source_type, match_source_id, match_identity_key,
		 occurrence_index, occurrence_hash, superseded_by_effort_id,
		 superseded_at, superseded_reason, superseded_by_recalculation_run_id,
		 created_by_recalculation_run_id, leaderboard_equivalence_group_id,
		 leaderboard_sport_type, leaderboard_sub_type,
		 leaderboard_equipment_class, leaderboard_assist_class,
		 leaderboard_indoor_policy_state, leaderboard_virtual_policy_state,
		 leaderboard_electric_policy_state, leaderboard_direction,
		 leaderboard_version_policy_key,
		 leaderboard_contract_key, leaderboard_contract_version,
		 activity_trait_bucket_key, eligibility_policy_key,
		 eligibility_policy_version, eligibility_source_hash,
		 in_leaderboard)
		VALUES ` + values.String() + `
		ON CONFLICT DO NOTHING`

	return query, args
}

func segmentEffortInLeaderboard(e *model.SegmentEffort) bool {
	if !e.InLeaderboard {
		return false
	}
	if e.LeaderboardContractKey == CheckpointSequenceV1Key {
		return true
	}
	if e.ActivityTraitBucketKey != "" &&
		e.EligibilityPolicyKey == courseEligibilityPolicyKey &&
		e.EligibilityPolicyVersion == courseEligibilityPolicyVersion &&
		e.EligibilitySourceHash != "" {
		return true
	}
	return e.EligibilityPolicyKey == "legacy_leaderboard_bypass" && e.EligibilitySourceHash != ""
}

func segmentEffortEligibilityPolicyKey(e *model.SegmentEffort) string {
	if e.EligibilityPolicyKey == "" {
		return courseEligibilityPolicyKey
	}
	return e.EligibilityPolicyKey
}

func segmentEffortEligibilityPolicyVersion(e *model.SegmentEffort) int {
	if e.EligibilityPolicyVersion == 0 {
		return courseEligibilityPolicyVersion
	}
	return e.EligibilityPolicyVersion
}

// LockSegmentEffortReplacementTx serializes delete+insert replacement for one
// activity's segment efforts. segment_efforts has UUID primary keys, so without
// this lock concurrent matcher runs for the same activity can interleave and
// recreate logical duplicates.
func LockSegmentEffortReplacementTx(ctx context.Context, tx pgx.Tx, activityID, userID string) error {
	if err := LockZonesForEffortsTx(ctx, tx, userID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('segment_efforts:' || $1, 0))`, activityID); err != nil {
		return fmt.Errorf("lock segment effort replacement: %w", err)
	}
	return nil
}

// lockCurrentEffortsTx locks the current efforts matching filter, a condition on
// se, in the order of their ids. The updates of ranks and zone marks and the
// replacement of efforts run often and at the same time; without a common order
// they could block each other.
func lockCurrentEffortsTx(ctx context.Context, tx pgx.Tx, filter string, args ...any) error {
	if _, err := tx.Exec(ctx, `
		SELECT 1 FROM segment_efforts se
		WHERE se.superseded_at IS NULL AND `+filter+`
		ORDER BY se.id
		FOR NO KEY UPDATE`, args...); err != nil {
		return fmt.Errorf("lock segment efforts: %w", err)
	}
	return nil
}

// ReplaceSegmentEffortsForActivitySegments atomically replaces the matched efforts
// for one activity across the provided segment IDs. It keeps repeated matcher runs
// idempotent even though segment_efforts uses UUID primary keys.
func (db *DB) ReplaceSegmentEffortsForActivitySegments(ctx context.Context, activityID, userID string, segmentIDs []string, efforts []*model.SegmentEffort) error {
	if _, err := db.SupersedeSegmentEffortsForActivitySegments(ctx, activityID, userID, segmentIDs, efforts, nil, nil, nil); err != nil {
		return err
	}
	return nil
}

// DeleteSegmentEffortsByActivity removes all segment efforts for a given activity.
func (db *DB) DeleteSegmentEffortsByActivity(ctx context.Context, activityID string) error {
	_, err := db.Pool.Exec(ctx,
		`DELETE FROM segment_efforts WHERE activity_id = $1`, activityID)
	if err != nil {
		return fmt.Errorf("delete segment efforts by activity: %w", err)
	}
	return nil
}

// DeleteSegmentEffortsBySegment removes all efforts for a segment by a specific user.
func (db *DB) DeleteSegmentEffortsBySegment(ctx context.Context, segmentID, userID string) error {
	_, err := db.Pool.Exec(ctx,
		`DELETE FROM segment_efforts WHERE segment_id = $1 AND user_id = $2`, segmentID, userID)
	if err != nil {
		return fmt.Errorf("delete segment efforts by segment: %w", err)
	}
	return nil
}

// DeleteSegmentEffortsBySegmentForActivities removes efforts only for the
// activity set that will be recomputed. Historical efforts outside the current
// backfill candidate set remain attached to their original segment version.
func (db *DB) DeleteSegmentEffortsBySegmentForActivities(ctx context.Context, segmentID, userID string, activityIDs []string) error {
	if len(activityIDs) == 0 {
		return nil
	}
	_, err := db.Pool.Exec(ctx,
		`DELETE FROM segment_efforts
		 WHERE segment_id = $1
		   AND user_id = $2
		   AND activity_id = ANY($3::uuid[])`,
		segmentID, userID, activityIDs)
	if err != nil {
		return fmt.Errorf("delete segment efforts by segment activities: %w", err)
	}
	return nil
}

// ImportedLiftSegmentIDs returns the lifts imported from map data on which the
// activity has current efforts.
func ImportedLiftSegmentIDs(ctx context.Context, q Querier, activityID string) ([]string, error) {
	rows, err := q.Query(ctx, `
		SELECT DISTINCT se.segment_id::text
		FROM segment_efforts se
		JOIN segments s ON s.id = se.segment_id
		WHERE se.activity_id = $1
		  AND se.superseded_at IS NULL
		  AND `+ImportedLiftSQL("s"), activityID)
	if err != nil {
		return nil, fmt.Errorf("get lifts of activity: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("get lifts of activity: %w", err)
	}
	return ids, nil
}

// GetAffectedSegmentIDs returns the segments with current efforts of the
// activity. Ordinary matching asks without imported lifts, whose efforts belong
// to the lift detection.
func (db *DB) GetAffectedSegmentIDs(ctx context.Context, activityID string, withImportedLifts bool) ([]string, error) {
	rows, err := db.Pool.Query(ctx,
		`SELECT DISTINCT se.segment_id
		 FROM segment_efforts se
		 JOIN segments s ON s.id = se.segment_id
		 WHERE se.activity_id = $1
		   AND se.superseded_at IS NULL
		   AND ($2 OR NOT `+ImportedLiftSQL("s")+`)`, activityID, withImportedLifts)
	if err != nil {
		return nil, fmt.Errorf("get affected segment IDs: %w", err)
	}
	defer rows.Close()

	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan segment ID: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list segment IDs: %w", err)
	}
	return ids, nil
}

// DeleteAllSegmentEffortsBySegment removes ALL efforts for a segment across all users.
// Used when publishing a previously private segment (full recompute).
func (db *DB) DeleteAllSegmentEffortsBySegment(ctx context.Context, segmentID string) error {
	_, err := db.Pool.Exec(ctx,
		`DELETE FROM segment_efforts WHERE segment_id = $1`, segmentID)
	if err != nil {
		return fmt.Errorf("delete all segment efforts by segment: %w", err)
	}
	return nil
}

// DeleteAllSegmentEffortsBySegmentForActivities removes efforts for a segment
// only inside the activity set scheduled for publish recompute.
func (db *DB) DeleteAllSegmentEffortsBySegmentForActivities(ctx context.Context, segmentID string, activityIDs []string) error {
	if len(activityIDs) == 0 {
		return nil
	}
	_, err := db.Pool.Exec(ctx,
		`DELETE FROM segment_efforts
		 WHERE segment_id = $1
		   AND activity_id = ANY($2::uuid[])`,
		segmentID, activityIDs)
	if err != nil {
		return fmt.Errorf("delete all segment efforts by segment activities: %w", err)
	}
	return nil
}

// RetireActivitySegments replaces all active efforts for an activity whose
// new recording has no GPS, even on deployments without a matcher. Such a
// recording has no lift rides either.
func (db *DB) RetireActivitySegments(ctx context.Context, userID, activityID string) error {
	ids, err := db.GetAffectedSegmentIDs(ctx, activityID, true)
	if err != nil || len(ids) == 0 {
		return err
	}
	slices.Sort(ids)
	if _, err := db.SupersedeSegmentEffortsForActivitySegmentsWithCheckpoint(ctx, activityID, userID, ids, nil, nil, nil, nil, nil); err != nil {
		return err
	}
	return db.RefreshSegmentResults(ctx, ids...)
}
