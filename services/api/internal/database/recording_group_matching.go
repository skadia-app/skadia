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
// meantime are left out. Every addition must still match all its peers.
func (db *DB) GroupMatchingRecordings(ctx context.Context, userID string, sets [][]string, rules RecordingMatchRules) (int, error) {
	var ids []string
	for _, set := range sets {
		ids = append(ids, set...)
	}
	grouped, err := db.GetRecordingGroupsForActivities(ctx, ids)
	if err != nil {
		return 0, err
	}

	changed := 0
	// One refresh for the whole run, also for the part before an error.
	defer func() {
		if changed > 0 {
			db.StartQueuedRecompute(ctx, userID)
		}
	}()
	for _, set := range sets {
		if len(set) < 2 || !slices.ContainsFunc(set, func(id string) bool { return grouped[id] == nil }) {
			continue
		}
		setChanged, err := db.groupMatchingSet(ctx, userID, set, rules)
		switch {
		case err == nil:
			if setChanged {
				changed++
			}
		case ctx.Err() != nil:
			return changed, ctx.Err()
		case IsRecordingGroupBusy(err):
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

// IsRecordingGroupBusy identifies contention that warrants another attempt,
// both within a group transaction retry loop and after its deadline expires.
func IsRecordingGroupBusy(err error) bool {
	return errors.Is(err, ErrFusionOperationInProgress) || isTransientPgError(err)
}

// groupMatchingSet applies one set of GroupMatchingRecordings. It waits for
// the fusion lock without a transaction or connection of its own, and starts
// over after a deadlock, for example with the deletion of a member.
func (db *DB) groupMatchingSet(ctx context.Context, userID string, set []string, rules RecordingMatchRules) (bool, error) {
	deadline := time.Now().Add(matchingGroupLockWait)
	pause := 100 * time.Millisecond
	for {
		changed, err := db.changeRecordingGroupMembers(ctx, userID, func(tx pgx.Tx) (bool, error) {
			return db.groupMatchingSetTx(ctx, tx, userID, set, rules)
		})
		again := IsRecordingGroupBusy(err)
		if !again || time.Now().After(deadline) {
			return changed, err
		}
		timer := time.NewTimer(pause)
		select {
		case <-ctx.Done():
			timer.Stop()
			return false, ctx.Err()
		case <-timer.C:
		}
		pause = min(2*pause, time.Second)
	}
}

func (db *DB) groupMatchingSetTx(ctx context.Context, tx pgx.Tx, userID string, set []string, rules RecordingMatchRules) (bool, error) {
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
	var ungrouped []string
	var groupID string
	var id string
	var memberOf *string
	if _, err := pgx.ForEachRow(rows, []any{&id, &memberOf}, func() error {
		if excluded[id] {
			return nil
		}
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
	if len(ungrouped) == 0 || (groupID == "" && len(ungrouped) < 2) {
		return false, nil
	}

	members, err := db.lockMatchingPeers(ctx, tx, userID, groupID, ungrouped)
	if err != nil {
		return false, err
	}
	ungrouped, err = rules.matchingAdditions(ctx, tx, userID, members, ungrouped)
	if err != nil || len(ungrouped) == 0 || len(members)+len(ungrouped) < 2 {
		return false, err
	}
	// A settings change schedules a new pass, but no pass splits a group. Do
	// not group by the old threshold or time window after a long lock wait.
	settings, err := importSettingsOn(ctx, tx, userID, true)
	if err != nil || !rules.current(settings) {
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

// lockMatchingPeers locks candidates and existing members together in ID
// order, then returns the members that need a direct match. A fusion result
// represents its hidden sources, which the search never compares separately.
func (db *DB) lockMatchingPeers(ctx context.Context, tx pgx.Tx, userID, groupID string, candidates []string) ([]string, error) {
	if groupID == "" {
		return nil, lockRecordingGroupCandidatesTx(ctx, tx, userID, candidates)
	}
	if err := lockRecordingGroupJoinTx(ctx, tx, userID, groupID, candidates, nil); err != nil {
		return nil, err
	}
	members, err := db.recordingGroupMemberIDs(ctx, tx, groupID)
	if err != nil {
		return nil, err
	}
	excluded, err := ungroupableActivityIDs(ctx, tx, members)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(members, func(id string) bool { return excluded[id] }), nil
}

// matchingAdditions checks the locked group, including members outside the
// proposed clique. Existing members need not match each other in a manual
// group. Each accepted addition becomes a peer for the remaining candidates.
func (r RecordingMatchRules) matchingAdditions(ctx context.Context, tx pgx.Tx, userID string, members, candidates []string) ([]string, error) {
	pairs, err := r.pairs(ctx, tx, userID, slices.Concat(members, candidates))
	if err != nil {
		return nil, err
	}
	matches := make(map[fusionPairKey]bool, len(pairs))
	for _, p := range pairs {
		matches[fusionPairKey{p.ActivityIDA, p.ActivityIDB}] = true
	}
	first := len(members)
	for _, id := range candidates {
		if !slices.ContainsFunc(members, func(peer string) bool {
			return !matches[fusionPairKey{min(peer, id), max(peer, id)}]
		}) {
			members = append(members, id)
		}
	}
	return members[first:], nil
}

// dismissedPairs returns the pairs of the given activities that the user
// dismissed, with the smaller id first. The result of a merge stands for its
// sources: who dismissed a recording for one of them does not want it in a group
// with the result either.
func dismissedPairs(ctx context.Context, q Querier, userID string, activityIDs []string) (map[fusionPairKey]bool, error) {
	rows, err := q.Query(ctx, `
		WITH RECURSIVE part AS (
			SELECT id, id AS member FROM unnest($2::uuid[]) AS id
			UNION
			SELECT fm.source_id, part.member
			  FROM part JOIN activity_fusion_memberships fm ON fm.merged_id = part.id AND fm.user_id = $1
		)
		SELECT DISTINCT LEAST(a.member, b.member)::text, GREATEST(a.member, b.member)::text
		  FROM fusion_candidates fc
		  JOIN part a ON a.id = fc.activity_id_a
		  JOIN part b ON b.id = fc.activity_id_b AND b.member <> a.member
		 WHERE fc.user_id = $1::uuid::text AND fc.dismissed_at IS NOT NULL`, userID, activityIDs)
	pairs := make(map[fusionPairKey]bool)
	if err == nil {
		var key fusionPairKey
		_, err = pgx.ForEachRow(rows, []any{&key.a, &key.b}, func() error {
			pairs[key] = true
			return nil
		})
	}
	if err != nil {
		return nil, fmt.Errorf("load dismissed pairs: %w", err)
	}
	return pairs, nil
}
