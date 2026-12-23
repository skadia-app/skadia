package database

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

// matchingGroupLockWait bounds how long GroupMatchingRecordings waits for the
// per-user fusion lock before one change, and how long it repeats a change that
// lost a race for row locks. A merge holds the lock for seconds.
const matchingGroupLockWait = time.Minute

// GroupMatchingRecordings groups recordings that were found to cover the same
// trip. Each set names such recordings: its ungrouped ones join the group that
// the first grouped one is in, or form a new group with an automatically
// chosen primary. It returns how many groups were created or extended, also
// when it ends early with an error.
//
// It is for background jobs. Every group is changed in its own transaction
// under the per-user fusion lock, which it waits for. The sets may be older
// than that: activities that were deleted, merged or grouped otherwise in the
// meantime are left out, and so is a set in which a pair was dismissed.
func (db *DB) GroupMatchingRecordings(ctx context.Context, userID string, sets [][]string) (int, error) {
	var ids []string
	for _, set := range sets {
		ids = append(ids, set...)
	}
	grouped, err := db.GetRecordingGroupsForActivities(ctx, ids)
	if err != nil {
		return 0, err
	}

	changed := 0
	before := RecordingGroupFlagSnapshot{userID: userID, flags: map[string]bool{}}
	// One refresh for the whole run, also for the part before an error.
	defer func() {
		if changed > 0 {
			db.refreshAfterGroupMemberChange(ctx, before, "group matching recordings")
		}
	}()
	for _, set := range sets {
		if len(set) < 2 || !slices.ContainsFunc(set, func(id string) bool { return grouped[id] == nil }) {
			continue
		}
		setBefore, err := db.groupMatchingSet(ctx, userID, set)
		switch {
		case err == nil:
			if setBefore != nil {
				changed++
				before.extend(*setBefore)
			}
		case ctx.Err() != nil:
			return changed, ctx.Err()
		case errors.Is(err, ErrFusionOperationInProgress):
			return changed, err
		case errors.Is(err, ErrActivityNotFound), errors.Is(err, ErrNotFound), errors.Is(err, ErrFusionSource),
			errors.Is(err, ErrMultisportLeg), errors.Is(err, ErrInOtherRecordingGroup):
			// Changed between the reads of the transaction by something that
			// does not take the fusion lock, such as a delete or an import.
			slog.Debug("group matching recordings: skipped a changed set", "user_id", userID, "error", err)
		default:
			slog.Warn("group matching recordings: group not changed", "user_id", userID, "error", err)
		}
	}
	return changed, nil
}

// groupMatchingSet applies one set of GroupMatchingRecordings. It waits for
// the fusion lock without a transaction or connection of its own, and starts
// over after a deadlock, for example with the deletion of a member.
func (db *DB) groupMatchingSet(ctx context.Context, userID string, set []string) (*RecordingGroupFlagSnapshot, error) {
	deadline := time.Now().Add(matchingGroupLockWait)
	pause := 100 * time.Millisecond
	for {
		before, err := db.changeRecordingGroupMembers(ctx, userID, nil, set, func(tx pgx.Tx) (bool, error) {
			return db.groupMatchingSetTx(ctx, tx, userID, set)
		})
		again := errors.Is(err, ErrFusionOperationInProgress) || isTransientPgError(err)
		if !again || time.Now().After(deadline) {
			return before, err
		}
		timer := time.NewTimer(pause)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
		pause = min(2*pause, time.Second)
	}
}

func (db *DB) groupMatchingSetTx(ctx context.Context, tx pgx.Tx, userID string, set []string) (bool, error) {
	excluded, err := ungroupableActivityIDs(ctx, tx, set)
	if err != nil {
		return false, err
	}
	rows, err := tx.Query(ctx, `
		SELECT a.id::text, m.group_id::text
		  FROM unnest($1::uuid[]) WITH ORDINALITY AS s(id, position)
		  JOIN activities a ON a.id = s.id AND a.user_id = $2
		  LEFT JOIN recording_group_members m ON m.activity_id = a.id
		 ORDER BY s.position`, set, userID)
	if err != nil {
		return false, fmt.Errorf("load recordings to group: %w", err)
	}
	var usable, ungrouped []string
	var groupID string
	var id string
	var memberOf *string
	if _, err := pgx.ForEachRow(rows, []any{&id, &memberOf}, func() error {
		if excluded[id] {
			return nil
		}
		usable = append(usable, id)
		switch {
		case memberOf == nil:
			ungrouped = append(ungrouped, id)
		case groupID == "":
			groupID = *memberOf
		}
		return nil
	}); err != nil {
		return false, fmt.Errorf("load recordings to group: %w", err)
	}
	if len(ungrouped) == 0 || len(usable) < 2 {
		return false, nil
	}

	var dismissed bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM fusion_candidates
		 WHERE user_id = $1 AND dismissed_at IS NOT NULL
		   AND activity_id_a = ANY($2::uuid[]) AND activity_id_b = ANY($2::uuid[])
		   AND (activity_id_a = ANY($3::uuid[]) OR activity_id_b = ANY($3::uuid[])))`,
		userID, usable, ungrouped).Scan(&dismissed); err != nil {
		return false, fmt.Errorf("check for dismissed pairs: %w", err)
	}
	if dismissed {
		return false, nil
	}

	if groupID != "" {
		if err := lockOwnedRecordingGroupAndMembersTx(ctx, tx, userID, groupID, false); err != nil {
			return false, err
		}
	}
	if err := lockRecordingGroupCandidatesTx(ctx, tx, userID, ungrouped); err != nil {
		return false, err
	}
	if groupID == "" {
		_, err := createRecordingGroupTx(ctx, tx, userID, ungrouped, "", "")
		return err == nil, err
	}
	slices.Sort(ungrouped)
	for _, activityID := range ungrouped {
		if err := db.AddRecordingGroupMemberTx(ctx, tx, groupID, activityID); err != nil {
			return false, err
		}
	}
	return true, nil
}
