package database

import (
	"context"
	"errors"
	"fmt"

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

// lockRecordingGroupCandidatesTx keeps activities from being deleted and checks
// that they belong to the user, are not fusion sources and are not legs of a
// multisport activity. The caller holds the per-user fusion lock. A merge takes
// it too, so none of them can become a source before the transaction ends.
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
// fusion lock. It returns the is_group_secondary flags from before the change
// for refreshAfterGroupMemberChange, and nil when nothing changed. groupIDs
// and activityIDs name what change can touch.
func (db *DB) changeRecordingGroupMembers(ctx context.Context, userID string, groupIDs, activityIDs []string, change func(tx pgx.Tx) (bool, error)) (*RecordingGroupFlagSnapshot, error) {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	if err := requireFusionLockTx(ctx, tx, userID); err != nil {
		return nil, err
	}
	// The deferred membership trigger settles the flags at commit, so the
	// refresh compares with the state after it.
	before, err := SnapshotRecordingGroupFlags(ctx, tx, userID, groupIDs, activityIDs)
	if err != nil {
		return nil, err
	}
	changed, err := change(tx)
	if isUniqueViolation(err, "") {
		// A data import adds members without the lock.
		return nil, ErrInOtherRecordingGroup
	}
	if err != nil || !changed {
		return nil, err
	}
	if err := AsMultisportLegError(tx.Commit(ctx)); err != nil {
		return nil, fmt.Errorf("commit recording group members: %w", err)
	}
	return &before, nil
}

// refreshAfterGroupMemberChange starts what follows a committed change of
// members: the gear totals and heatmap rows that depend on the flags, and the
// queued re-check of the members' totals.
func (db *DB) refreshAfterGroupMemberChange(ctx context.Context, before RecordingGroupFlagSnapshot, source string) {
	db.ScheduleRecordingGroupFlagRefresh(before, "source", source)
	db.StartQueuedRecompute(ctx, before.userID)
}

// GroupRecordings puts activities of the user into a new recording group. The
// automatic rule chooses the primary activity.
//
// Returns ErrFusionOperationInProgress, ErrActivityNotFound, ErrFusionSource,
// ErrMultisportLeg or ErrInOtherRecordingGroup when they cannot be grouped.
func (db *DB) GroupRecordings(ctx context.Context, userID string, activityIDs []string) (*RecordingGroup, error) {
	var groupID string
	before, err := db.changeRecordingGroupMembers(ctx, userID, nil, activityIDs, func(tx pgx.Tx) (bool, error) {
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
	db.refreshAfterGroupMemberChange(ctx, *before, "group recordings")
	// The group is committed: a client that has left must not turn it into an
	// error, which would keep the caller from what follows the change.
	return db.settledRecordingGroup(context.WithoutCancel(ctx), groupID)
}

// JoinRecordingGroup adds an activity of the user to one of the user's
// recording groups. It reports false if the activity is a member already.
//
// Returns ErrNotFound when the user has no such group, and
// ErrFusionOperationInProgress, ErrActivityNotFound, ErrFusionSource,
// ErrMultisportLeg or ErrInOtherRecordingGroup when the activity cannot join.
func (db *DB) JoinRecordingGroup(ctx context.Context, userID, groupID, activityID string) (bool, error) {
	before, err := db.changeRecordingGroupMembers(ctx, userID, []string{groupID}, []string{activityID}, func(tx pgx.Tx) (bool, error) {
		if err := lockOwnedRecordingGroupAndMembersTx(ctx, tx, userID, groupID, false); err != nil {
			return false, err
		}
		if err := lockRecordingGroupCandidatesTx(ctx, tx, userID, []string{activityID}); err != nil {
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
	if err != nil || before == nil {
		return false, err
	}
	db.refreshAfterGroupMemberChange(ctx, *before, "join recording group")
	return true, nil
}
