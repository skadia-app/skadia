package database

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/dbutil"
)

var (
	// ErrFusionSource means an activity was merged into another one. It is
	// hidden behind the result and cannot also be a member of a recording group.
	ErrFusionSource = errors.New("a source of a merged activity cannot be a member of a recording group")
	// ErrInOtherRecordingGroup means an activity already belongs to a recording
	// group other than the one it should join. An activity is in at most one.
	ErrInOtherRecordingGroup = errors.New("activity already belongs to another recording group")
)

// TryFusionLockTx takes the per-user lock that excludes merging, reverting a
// merge, and changing recording groups from each other. It does not wait: false
// means that another such operation of the user is running. The lock is held
// until the transaction ends.
func TryFusionLockTx(ctx context.Context, tx pgx.Tx, userID string) (bool, error) {
	var acquired bool
	err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock($1)`,
		dbutil.AdvisoryLockKey("fusion:"+userID),
	).Scan(&acquired)
	return acquired, err
}

func requireFusionLockTx(ctx context.Context, tx pgx.Tx, userID string) error {
	acquired, err := TryFusionLockTx(ctx, tx, userID)
	if err != nil {
		return fmt.Errorf("fusion advisory lock: %w", err)
	}
	if !acquired {
		return ErrFusionOperationInProgress
	}
	return nil
}

// lockRecordingGroupCandidatesTx checks ownership and keeps the recordings
// of a new group from being deleted.
func lockRecordingGroupCandidatesTx(ctx context.Context, tx pgx.Tx, userID string, activityIDs []string) error {
	// The foreign key of the membership takes the same row lock.
	rows, err := tx.Query(ctx, `SELECT id::text FROM activities
		WHERE id = ANY($1::uuid[]) AND user_id = $2 ORDER BY id FOR KEY SHARE`, activityIDs, userID)
	if err != nil {
		return fmt.Errorf("lock activities for recording group: %w", err)
	}
	owned, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("lock activities for recording group: %w", err)
	}
	if len(owned) != len(activityIDs) {
		return ErrActivityNotFound
	}
	return checkRecordingGroupCandidatesTx(ctx, tx, activityIDs)
}

type confirmedMembers struct {
	ids    []string
	origin map[string]string
}

func (m confirmedMembers) hasPrimary(g *RecordingGroup) bool {
	return g != nil && g.PrimaryActivityID != nil && m.origin[*g.PrimaryActivityID] == g.ID
}

// Group locks fence inserts. Lock the memberships against removal as well,
// and check ownership of every actual member, including ones omitted by the caller.
func lockConfirmedMembersTx(ctx context.Context, tx pgx.Tx, userID string, groups, confirmed, joining []string) (confirmedMembers, error) {
	m, err := lockCurrentMembersTx(ctx, tx, userID, groups, joining)
	if err == nil && !slices.Equal(m.ids, slices.Sorted(slices.Values(confirmed))) {
		return m, ErrRecordingGroupsChanged
	}
	return m, err
}

func lockCurrentMembersTx(ctx context.Context, tx pgx.Tx, userID string, groups, joining []string) (confirmedMembers, error) {
	var m confirmedMembers
	rows, err := tx.Query(ctx, `SELECT activity_id::text, group_id::text FROM recording_group_members
		WHERE group_id = ANY($1::uuid[]) ORDER BY activity_id FOR UPDATE NOWAIT`, groups)
	if err != nil {
		return m, err
	}
	m.origin = make(map[string]string)
	var activity, group string
	if _, err := pgx.ForEachRow(rows, []any{&activity, &group}, func() error {
		m.ids = append(m.ids, activity)
		m.origin[activity] = group
		return nil
	}); err != nil {
		return m, fmt.Errorf("lock group memberships: %w", err)
	}
	// Include the prospective member in the same activity lock order, but
	// compare only existing members. A retry may already be a member.
	activities := slices.Clone(m.ids)
	for _, id := range joining {
		if _, exists := m.origin[id]; !exists {
			activities = append(activities, id)
		}
	}
	if err := lockRecordingGroupActivitiesTx(ctx, tx, userID, nil, activities, "FOR UPDATE OF a NOWAIT"); err != nil {
		// In a merge every activity came from the groups themselves.
		// A join also has a caller-supplied activity that can disappear.
		if len(joining) == 0 && errors.Is(err, ErrActivityNotFound) {
			return m, ErrNotFound
		}
		return m, err
	}
	return m, nil
}

func lockRecordingGroupJoinTx(ctx context.Context, tx pgx.Tx, userID, groupID string, activityIDs, confirmed []string) error {
	if confirmed != nil {
		groups := []string{groupID}
		if err := lockOwnedRecordingGroupsTx(ctx, tx, userID, groups, "FOR UPDATE"); err != nil {
			return err
		}
		if _, err := lockConfirmedMembersTx(ctx, tx, userID, groups, confirmed, activityIDs); err != nil {
			if IsRecordingGroupBusy(err) {
				return ErrFusionOperationInProgress
			}
			return err
		}
	} else if err := lockOwnedRecordingGroupAndMembersTx(ctx, tx, userID, groupID, activityIDs...); err != nil {
		return err
	}
	return checkRecordingGroupCandidatesTx(ctx, tx, activityIDs)
}

// The caller holds the per-user fusion lock. A merge takes it too, so no
// candidate can become a source before the transaction ends.
func checkRecordingGroupCandidatesTx(ctx context.Context, tx pgx.Tx, activityIDs []string) error {
	var isSource bool
	if err := tx.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM activity_fusion_memberships WHERE source_id = ANY($1::uuid[]))`,
		activityIDs,
	).Scan(&isSource); err != nil {
		return fmt.Errorf("check for fusion sources: %w", err)
	}
	if isSource {
		return ErrFusionSource
	}
	return rejectMultisportLegsTx(ctx, tx, activityIDs)
}

// changeRecordingGroupMembers runs change, which adds members to a recording
// group and reports whether it did, in a transaction that holds the per-user
// fusion lock. It reports whether a change was committed; the caller then
// starts the queued re-check of the members' totals (StartQueuedRecompute).
func (db *DB) changeRecordingGroupMembers(ctx context.Context, userID string, change func(tx pgx.Tx) (bool, error)) (bool, error) {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	if err := requireFusionLockTx(ctx, tx, userID); err != nil {
		return false, err
	}
	changed, err := change(tx)
	if isUniqueViolation(err, "") {
		// A data import adds members without the lock.
		return false, ErrInOtherRecordingGroup
	}
	if err != nil || !changed {
		return false, err
	}
	if err := AsMultisportLegError(tx.Commit(ctx)); err != nil {
		return false, fmt.Errorf("commit recording group members: %w", err)
	}
	return true, nil
}

// GroupRecordings puts activities of the user into a new recording group. The
// automatic rule chooses the primary activity.
//
// Returns ErrFusionOperationInProgress, ErrActivityNotFound, ErrFusionSource,
// ErrMultisportLeg or ErrInOtherRecordingGroup when they cannot be grouped.
func (db *DB) GroupRecordings(ctx context.Context, userID string, activityIDs []string) (*RecordingGroup, error) {
	var groupID string
	_, err := db.changeRecordingGroupMembers(ctx, userID, func(tx pgx.Tx) (bool, error) {
		if err := lockRecordingGroupCandidatesTx(ctx, tx, userID, activityIDs); err != nil {
			return false, err
		}
		var err error
		groupID, err = createRecordingGroupTx(ctx, tx, userID, activityIDs, "", "")
		return err == nil, err
	})
	if err != nil {
		return nil, err
	}
	db.StartQueuedRecompute(ctx, userID)
	// The group is committed: a client that has left must not turn it into an
	// error, which would keep the caller from what follows the change.
	group, err := db.GetRecordingGroupDetails(context.WithoutCancel(ctx), userID, groupID)
	if err != nil {
		return nil, err
	}
	return &group.RecordingGroup, nil
}

// JoinRecordingGroup adds an activity of the user to one of the user's
// recording groups. It reports false if the activity is a member already.
//
// Returns ErrNotFound when the user has no such group, and
// ErrFusionOperationInProgress, ErrActivityNotFound, ErrFusionSource,
// ErrMultisportLeg or ErrInOtherRecordingGroup when the activity cannot join.
func (db *DB) JoinRecordingGroup(ctx context.Context, userID, groupID, activityID string) (bool, error) {
	return db.JoinConfirmedRecordingGroup(ctx, userID, groupID, activityID, nil)
}

// JoinConfirmedRecordingGroup compares the displayed members under lock.
// Only a nil list skips confirmation for callers without a snapshot.
func (db *DB) JoinConfirmedRecordingGroup(ctx context.Context, userID, groupID, activityID string, confirmed []string) (bool, error) {
	joined, err := db.changeRecordingGroupMembers(ctx, userID, func(tx pgx.Tx) (bool, error) {
		if err := lockRecordingGroupJoinTx(ctx, tx, userID, groupID, []string{activityID}, confirmed); err != nil {
			return false, err
		}
		var isMember bool
		err := tx.QueryRow(ctx, `SELECT group_id = $1::uuid FROM recording_group_members WHERE activity_id = $2`,
			groupID, activityID).Scan(&isMember)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return true, db.AddRecordingGroupMemberTx(ctx, tx, groupID, activityID)
		case err != nil:
			return false, fmt.Errorf("check recording group membership: %w", err)
		case !isMember:
			return false, ErrInOtherRecordingGroup
		}
		return false, nil
	})
	if err != nil || !joined {
		return false, err
	}
	db.StartQueuedRecompute(ctx, userID)
	return true, nil
}

// JoinGroupOfSecondaryTx adds newID, a part split off activityID, to the
// recording group in which activityID does not count because another recording
// of the same trip does. Otherwise the part would count next to that recording.
// Without such a group it does nothing. The group keeps its primary: chosen by
// the automatic rule, one part of the split could replace it, and the trip would
// count without the other part. The caller holds the per-user fusion
// lock (WithFusionAndActivityStreamsLock) and calls StartQueuedRecompute for
// the user after the commit.
func (db *DB) JoinGroupOfSecondaryTx(ctx context.Context, tx pgx.Tx, activityID, newID string) error {
	var groupID, choice string
	err := tx.QueryRow(ctx, `SELECT g.id::text, g.primary_choice
		FROM recording_group_members m
		JOIN activities a ON a.id = m.activity_id
		JOIN recording_groups g ON g.id = m.group_id AND g.user_id = a.user_id
		WHERE a.id = $1 AND a.is_group_secondary
		FOR NO KEY UPDATE OF g`, activityID).Scan(&groupID, &choice)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read recording group of split activity: %w", err)
	}
	setChoice := func(choice string) error {
		_, err := tx.Exec(ctx, `UPDATE recording_groups SET primary_choice = $2 WHERE id = $1`, groupID, choice)
		return err
	}
	if err := setChoice("legacy"); err != nil {
		return fmt.Errorf("keep primary of recording group: %w", err)
	}
	if err := insertMemberTx(ctx, tx, groupID, newID, recordingMemberOrigin{sourceID: &activityID}); err != nil {
		return err
	}
	// The trigger that updates the members runs now, while the choice is held,
	// and before their queue rows are locked: a trim of another member locks
	// its activity first, too.
	if _, err := tx.Exec(ctx, `SET CONSTRAINTS trg_group_members_sync IMMEDIATE`); err != nil {
		return fmt.Errorf("update recording group members: %w", err)
	}
	if _, err := tx.Exec(ctx, `SET CONSTRAINTS trg_group_members_sync DEFERRED`); err != nil {
		return fmt.Errorf("update recording group members: %w", err)
	}
	if err := setChoice(choice); err != nil {
		return fmt.Errorf("keep primary of recording group: %w", err)
	}
	_, err = enqueueGroupValueRecheckTx(ctx, tx, groupID)
	return err
}
