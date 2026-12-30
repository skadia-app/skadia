package database

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

var (
	ErrRecordingGroupsChanged = errors.New("recording group members have changed")
	ErrRecordingPrimaryHidden = errors.New("the primary recording would be hidden by a fusion")
)

// MergeRecordingGroups keeps target and all recordings of both groups. The
// caller confirms their combined membership, even when there is no open pair.
func (db *DB) MergeRecordingGroups(ctx context.Context, userID, target, source string, confirmed []string) (*RecordingGroup, error) {
	var saved *RecordingGroup
	_, err := db.changeRecordingGroupMembers(ctx, userID, func(tx pgx.Tx) (bool, error) {
		var err error
		saved, err = mergeRecordingGroupsTx(ctx, tx, userID, target, source, confirmed)
		return err == nil, err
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

// The fusion lock is held. A restore writes the group, its members and its
// primary separately, so check both the job and the command-line restore mark.
func mergeRecordingGroupsTx(ctx context.Context, tx pgx.Tx, userID, target, source string, confirmed []string) (*RecordingGroup, error) {
	if err := CheckGroupRestoreTx(ctx, tx, userID); err != nil {
		return nil, err
	}
	groups := []string{target, source}
	if err := lockOwnedRecordingGroupsTx(ctx, tx, userID, groups, "FOR UPDATE NOWAIT"); err != nil {
		return nil, err
	}
	members, err := lockConfirmedMembersTx(ctx, tx, userID, groups, confirmed, nil)
	if err != nil {
		return nil, err
	}
	if err := rejectMultisportLegsTx(ctx, tx, members.ids); err != nil {
		return nil, err
	}
	keep, err := getRecordingGroup(ctx, tx, target)
	if err != nil {
		return nil, err
	}
	remove, err := getRecordingGroup(ctx, tx, source)
	if err != nil {
		return nil, err
	}
	if !members.hasPrimary(keep) || !members.hasPrimary(remove) {
		return nil, ErrRecordingGroupsChanged
	}

	if err := setMergedPrimaryTx(ctx, tx, keep, remove, members); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM recording_groups WHERE id = $1 AND user_id = $2`, source, userID); err != nil {
		return nil, fmt.Errorf("delete merged recording group: %w", err)
	}
	// The upsert below otherwise waits for a worker holding a pending recheck.
	if _, err := tx.Exec(ctx, `SELECT activity_id FROM activity_derived_recompute_queue
		WHERE user_id = $1 AND activity_id = ANY($2::uuid[]) ORDER BY activity_id FOR UPDATE NOWAIT`,
		userID, members.ids); err != nil {
		return nil, fmt.Errorf("lock pending recording checks: %w", err)
	}
	if _, err := enqueueValueRecheckIDsTx(ctx, tx, members.ids, false); err != nil {
		return nil, err
	}
	// Changing secondary flags queues workshop_flush_revisions. Claim its
	// revision row last, before flushing deferred triggers, so a busy
	// workshop cannot make the merge wait with all recordings locked.
	if _, err := tx.Exec(ctx, `SELECT FROM workshop_accounts WHERE user_id = $1 FOR NO KEY UPDATE NOWAIT`, userID); err != nil {
		return nil, fmt.Errorf("lock workshop revision for merged recordings: %w", err)
	}
	// Check the counting view only after all changes, including deferred
	// constraints. A source may be visible with its result in the same group.
	if _, err := tx.Exec(ctx, "SET CONSTRAINTS ALL IMMEDIATE"); err != nil {
		return nil, AsMultisportLegError(err)
	}
	saved, err := getRecordingGroup(ctx, tx, target)
	if err != nil {
		return nil, err
	}
	if saved == nil || saved.PrimaryActivityID == nil {
		return nil, ErrRecordingGroupsChanged
	}
	var visible bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT FROM activities a
		WHERE a.user_id = $1 AND a.id = $2 AND `+VisibleActivitySQL()+`)`, userID, *saved.PrimaryActivityID).Scan(&visible); err != nil {
		return nil, fmt.Errorf("check merged primary: %w", err)
	}
	if !visible {
		return nil, ErrRecordingPrimaryHidden
	}
	fusions, err := loadRecordingFusions(ctx, tx, userID, members.ids)
	if err != nil {
		return nil, err
	}
	saved.Separation = fusions.separation(members.ids)
	// A restore can start without the fusion lock while we are working.
	return saved, CheckGroupRestoreTx(ctx, tx, userID)
}

// CheckGroupRestoreTx checks both the import job and the command-line restore mark.
func CheckGroupRestoreTx(ctx context.Context, tx Querier, userID string) error {
	var restoring bool
	if err := tx.QueryRow(ctx, "SELECT "+workshopTakeoverDeferredSQL("$1::uuid::text", "$2"),
		userID, []string{"data_import"}).Scan(&restoring); err != nil {
		return fmt.Errorf("check account restore: %w", err)
	}
	if restoring {
		return ErrFusionOperationInProgress
	}
	return nil
}

func setMergedPrimaryTx(ctx context.Context, tx pgx.Tx, keep, remove *RecordingGroup, members confirmedMembers) error {
	previous := []string{*keep.PrimaryActivityID, *remove.PrimaryActivityID}
	choice, candidates := PrimaryChoiceAuto, members.ids
	for _, origin := range []string{PrimaryChoiceUser, PrimaryChoiceLegacy} {
		switch {
		case keep.PrimaryChoice == origin && remove.PrimaryChoice == origin:
			choice, candidates = origin, previous
		case keep.PrimaryChoice == origin:
			choice, candidates = origin, previous[:1]
		case remove.PrimaryChoice == origin:
			choice, candidates = origin, previous[1:]
		default:
			continue
		}
		break
	}
	var primary string
	if err := tx.QueryRow(ctx, `SELECT fn_recording_group_pick_primary($1::uuid[])::text`, candidates).Scan(&primary); err != nil {
		return fmt.Errorf("choose merged primary: %w", err)
	}
	origin := members.origin[primary]
	groups, err := loadRecordingSports(ctx, tx, keep.UserID, []string{origin})
	if err != nil {
		return err
	}
	winner := groups[origin]
	if winner == nil {
		return ErrRecordingGroupsChanged
	}
	// The move trigger treats all transferred members as arrivals for
	// older writers. Restore only the winning side's matched recordings.
	var matched []string
	for _, m := range winner.members {
		if m.state == "matched" {
			matched = append(matched, m.id)
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE recording_group_members SET group_id=$1 WHERE group_id=$2`,
		keep.ID, remove.ID); err != nil {
		return fmt.Errorf("move recording group members: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE recording_group_members SET
		sport_sync=CASE WHEN activity_id=ANY($2::uuid[]) THEN 'matched' ELSE 'new' END
		WHERE group_id=$1`, keep.ID, matched); err != nil {
		return fmt.Errorf("restore recording sport comparisons: %w", err)
	}
	// Carry both sets together before an automatic change can carry just
	// one of them. The trigger then finds no further companion file change.
	if _, err := tx.Exec(ctx, `SELECT public.counting_carry_exclusions($1, $2, $3::uuid[])`,
		keep.UserID, primary, previous); err != nil {
		return fmt.Errorf("carry merged exclusions: %w", err)
	}
	// Always write primary_activity_id: even when unchanged its UPDATE
	// trigger synchronizes secondary flags for the newly added recordings.
	sport := keep
	if origin == remove.ID {
		sport = remove
	}
	// A legacy manual choice lives on its members. Only an explicit
	// group decision can be carried as the sport for future arrivals.
	if winner.choice != "chosen" {
		sport.SportType, sport.SubType = nil, nil
	}
	_, err = tx.Exec(ctx, `UPDATE recording_groups SET primary_activity_id = $3, primary_choice = $4,
		sport_type = $5, sub_type = $6, is_electric = $7, is_indoor = $8, is_virtual = $9,
		sport_choice=$10, sport_retry_at=NULL, sport_attempts=0
		WHERE id = $1 AND user_id = $2`, keep.ID, keep.UserID, primary, choice,
		sport.SportType, sport.SubType, sport.IsElectric, sport.IsIndoor, sport.IsVirtual, winner.choice)
	return err
}
