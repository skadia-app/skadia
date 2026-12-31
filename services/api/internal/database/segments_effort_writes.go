package database

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/sport"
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
	if len(efforts) == 0 {
		return nil
	}

	query, args := segmentEffortInsert(efforts)
	if _, err := db.Pool.Exec(ctx, query, args...); err != nil {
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
		e.EligibilityPolicyKey == sport.CourseEligibilityPolicyKey &&
		e.EligibilityPolicyVersion == sport.CourseEligibilityPolicyVersion &&
		e.EligibilitySourceHash != "" {
		return true
	}
	return e.EligibilityPolicyKey == "legacy_leaderboard_bypass" && e.EligibilitySourceHash != ""
}

func segmentEffortEligibilityPolicyKey(e *model.SegmentEffort) string {
	if e.EligibilityPolicyKey == "" {
		return sport.CourseEligibilityPolicyKey
	}
	return e.EligibilityPolicyKey
}

func segmentEffortEligibilityPolicyVersion(e *model.SegmentEffort) int {
	if e.EligibilityPolicyVersion == 0 {
		return sport.CourseEligibilityPolicyVersion
	}
	return e.EligibilityPolicyVersion
}

// LockSegmentEffortReplacementTx serializes delete+insert replacement for one
// activity's segment efforts. segment_efforts has UUID primary keys, so without
// this lock concurrent matcher runs for the same activity can interleave and
// recreate logical duplicates.
//
// The activity comes first: whoever changes or deletes it holds its row before
// anything else. The lock is as strong as an update of the row needs, because
// two transactions that both strengthen a weaker one block each other.
func LockSegmentEffortReplacementTx(ctx context.Context, tx pgx.Tx, activityID, userID string) error {
	if _, err := tx.Exec(ctx, `SELECT 1 FROM activities WHERE id = $1 FOR NO KEY UPDATE`, activityID); err != nil {
		return fmt.Errorf("lock activity of segment efforts: %w", err)
	}
	if err := LockZonesForEffortsTx(ctx, tx, userID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('segment_efforts:' || $1, 0))`, activityID); err != nil {
		return fmt.Errorf("lock segment effort replacement: %w", err)
	}
	return nil
}

// lockCurrentEffortsTx locks the current efforts matching filter, a condition on
// se, in the order of their ids. Zone marks, a new match and the removal of a
// version update several efforts each and can meet on the same ones: some work
// through an activity, others through a segment. Without a common order they
// could block each other.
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

// LockImportedLiftEffortsTx prepares tx for removing the efforts of an activity
// on lifts imported from map data and for storing some on the lifts in stored.
// The locks have the order of StoreSegmentMatch. It returns the lifts on which
// the activity has current efforts.
func LockImportedLiftEffortsTx(ctx context.Context, tx pgx.Tx, activityID, userID string, stored ...string) ([]string, error) {
	if err := LockSegmentEffortReplacementTx(ctx, tx, activityID, userID); err != nil {
		return nil, err
	}
	liftIDs, err := ImportedLiftSegmentIDs(ctx, tx, activityID)
	if err != nil {
		return nil, err
	}
	return liftIDs, lockSegmentsOfEffortsTx(ctx, tx, slices.Concat(liftIDs, stored))
}

// GetAffectedSegmentIDs returns the segments with current efforts of the
// activity. Ordinary matching asks without imported lifts, whose efforts belong
// to the lift detection.
func (db *DB) GetAffectedSegmentIDs(ctx context.Context, activityID string, withImportedLifts bool) ([]string, error) {
	return affectedSegmentIDs(ctx, db.Pool, activityID, withImportedLifts)
}

func affectedSegmentIDs(ctx context.Context, q Querier, activityID string, withImportedLifts bool) ([]string, error) {
	rows, err := q.Query(ctx,
		`SELECT DISTINCT se.segment_id::text
		 FROM segment_efforts se
		 JOIN segments s ON s.id = se.segment_id
		 WHERE se.activity_id = $1
		   AND se.superseded_at IS NULL
		   AND ($2 OR NOT `+ImportedLiftSQL("s")+`)`, activityID, withImportedLifts)
	if err != nil {
		return nil, fmt.Errorf("get affected segment IDs: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("get affected segment IDs: %w", err)
	}
	return ids, nil
}

// SegmentEffortAttempts is how often an operation touching segment efforts is
// tried when another change causes a deadlock.
const SegmentEffortAttempts = 3

// RetireActivitySegments replaces all active efforts for an activity whose
// new recording has no GPS, even on deployments without a matcher. Such a
// recording has no lift rides either.
func (db *DB) RetireActivitySegments(ctx context.Context, userID, activityID string) error {
	var ids []string
	retire := func(tx pgx.Tx) error {
		ids = nil
		err := LockSegmentEffortReplacementTx(ctx, tx, activityID, userID)
		if err != nil {
			return err
		}
		if ids, err = affectedSegmentIDs(ctx, tx, activityID, true); err != nil || len(ids) == 0 {
			return err
		}
		slices.Sort(ids)
		if err := lockSegmentsOfEffortsTx(ctx, tx, ids); err != nil {
			return err
		}
		_, err = SupersedeSegmentEffortsForActivitySegmentsWithCheckpointTx(ctx, tx, activityID, userID, ids, nil, nil, nil)
		return err
	}
	if err := db.beginWithDeadlockRetry(ctx, pgx.TxOptions{}, SegmentEffortAttempts, retire); err != nil {
		return fmt.Errorf("retire segment efforts of activity: %w", err)
	}
	return db.RefreshSegmentResults(ctx, ids...)
}
