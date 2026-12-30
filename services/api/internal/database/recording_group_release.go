package database

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

var ErrRecordingGroupConnected = errors.New("the group contains a merged recording and its sources")

// DissolveRecordingGroup is the original, unconditional request from older
// clients. It must never separate a merged recording from its sources.
func (db *DB) DissolveRecordingGroup(ctx context.Context, userID, groupID string) error {
	_, err := db.separateRecordingGroup(ctx, userID, groupID, nil, nil)
	return err
}

// ReleaseRecordings confirms both sets and reads back the group after its
// deferred primary selection and sport comparison triggers have run.
func (db *DB) ReleaseRecordings(ctx context.Context, userID, groupID string, confirmed, release []string) (*RecordingGroupWithMembers, error) {
	if len(confirmed) == 0 || len(release) == 0 {
		return nil, ErrRecordingGroupsChanged
	}
	// Missing or unowned groups take precedence over a busy account. Recheck
	// ownership with the group lock inside the transaction.
	var exists bool
	if err := db.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT FROM recording_groups WHERE user_id=$1 AND id=$2)`, userID, groupID).Scan(&exists); err != nil {
		return nil, err
	}
	if !exists {
		return nil, ErrNotFound
	}
	return db.separateRecordingGroup(ctx, userID, groupID, confirmed, release)
}

func (db *DB) separateRecordingGroup(ctx context.Context, userID, groupID string, confirmed, release []string) (*RecordingGroupWithMembers, error) {
	var saved *RecordingGroupWithMembers
	_, err := db.changeRecordingGroupMembers(ctx, userID, func(tx pgx.Tx) (bool, error) {
		members, err := lockSeparationTx(ctx, tx, userID, groupID, confirmed, release)
		if err != nil {
			return false, err
		}
		if err := removeRecordingsTx(ctx, tx, userID, groupID, members, release); err != nil {
			return false, err
		}
		if err := FinishGroupSportTx(ctx, tx, userID); err != nil || release == nil {
			return true, err
		}
		// Read after the deferred changes but before releasing the locks.
		// A later writer must not change this response or turn it into a 404.
		groupsAfter, err := recordingGroupsTx(ctx, tx, userID, &groupID, 1, 0)
		if err != nil {
			return false, err
		}
		if len(groupsAfter) != 1 {
			return false, ErrRecordingGroupsChanged
		}
		saved = &groupsAfter[0]
		return true, CheckGroupRestoreTx(ctx, tx, userID)
	})
	if IsRecordingGroupBusy(err) {
		return nil, ErrFusionOperationInProgress
	}
	if err != nil {
		return nil, err
	}
	db.StartQueuedRecompute(ctx, userID)
	return saved, nil
}

// A dissolve request has no confirmation lists. In both paths, decide
// whether the group may be separated from the locked set of members.
func lockSeparationTx(ctx context.Context, tx pgx.Tx, userID, groupID string, confirmed, release []string) ([]string, error) {
	groups := []string{groupID}
	if err := lockSeparatingGroupsTx(ctx, tx, userID, groups); err != nil {
		return nil, err
	}
	var members confirmedMembers
	var err error
	if release == nil {
		members, err = lockCurrentMembersTx(ctx, tx, userID, groups, nil)
	} else {
		members, err = lockConfirmedMembersTx(ctx, tx, userID, groups, confirmed, nil)
	}
	if err != nil {
		return nil, err
	}
	fusions, err := loadRecordingFusions(ctx, tx, userID, members.ids)
	if err != nil {
		return nil, err
	}
	s := fusions.separation(members.ids)
	if s.Action == "blocked" {
		return nil, ErrRecordingGroupsChanged
	}
	if release == nil {
		if len(s.ConnectedIDs) > 0 {
			return nil, ErrRecordingGroupConnected
		}
	} else if s.Action != "release" || !slices.Equal(s.ReleaseIDs, slices.Sorted(slices.Values(release))) {
		return nil, ErrRecordingGroupsChanged
	}
	return members.ids, nil
}

// The account fusion lock is already held. Bound incidental waits in triggers
// as well as taking the group, membership and activity locks without waiting.
func lockSeparatingGroupsTx(ctx context.Context, tx pgx.Tx, userID string, groups []string) error {
	if err := boundSportLockWaitTx(ctx, tx); err != nil {
		return err
	}
	if err := CheckGroupRestoreTx(ctx, tx, userID); err != nil {
		return err
	}
	return lockOwnedRecordingGroupsTx(ctx, tx, userID, groups, "FOR UPDATE NOWAIT")
}

// removeRecordingsTx runs with every member locked. A nil subset dissolves
// the whole group, including when its result becomes a multisport leg.
func removeRecordingsTx(ctx context.Context, tx pgx.Tx, userID, groupID string, members, subset []string) error {
	leaving := subset
	if subset == nil {
		leaving = members
	}
	// The deferred trigger can only see those who stay.
	if _, err := tx.Exec(ctx, `UPDATE activities SET is_group_secondary=false
		WHERE user_id=$1 AND id=ANY($2::uuid[]) AND is_group_secondary`, userID, leaving); err != nil {
		return fmt.Errorf("clear secondary flags: %w", err)
	}
	if subset == nil {
		if err := DismissFusionCandidates(ctx, tx, userID, members); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM recording_groups WHERE id=$1 AND user_id=$2`, groupID, userID); err != nil {
			return err
		}
	} else {
		// The departing primary represents a different trip. Leave this set
		// through commit, when the trigger may choose a new primary.
		if err := dbaccount.SetLocal(ctx, tx, "skadia.restore_counting", "true"); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE fusion_candidates SET dismissed_at=clock_timestamp()
			WHERE user_id=$1 AND (activity_id_a=ANY($2::uuid[]) OR activity_id_b=ANY($2::uuid[]))`, userID, leaving); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM recording_group_members WHERE group_id=$1 AND activity_id=ANY($2::uuid[])`, groupID, leaving); err != nil {
			return err
		}
	}
	return queueGroupRechecksTx(ctx, tx, userID, members)
}
