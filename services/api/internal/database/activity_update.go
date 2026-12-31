package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

func (db *DB) UpdateActivity(ctx context.Context, id, userID string, update *model.ActivityUpdate) (*model.Activity, error) {
	_, after, err := db.UpdateActivityWithSnapshot(ctx, id, userID, update)
	return after, err
}

// UpdateActivityWithSnapshot takes the before image under the same row lock
// as the edit. A competing edit may have committed between request admission
// and this write, even if the request restores the original values.
func (db *DB) UpdateActivityWithSnapshot(ctx context.Context, id, userID string, update *model.ActivityUpdate) (*model.Activity, *model.Activity, error) {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("update activity: begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if update.GearID != nil {
		if err := lockWorkshop(ctx, tx, userID); err != nil {
			return nil, nil, err
		}
	}
	if err := LockUserTagAutomationLifecycleTx(ctx, tx, userID); err != nil {
		return nil, nil, fmt.Errorf("update activity: %w", err)
	}
	var parsedSportType, parsedSubType *string
	err = tx.QueryRow(ctx, `SELECT parsed_sport_type, parsed_sub_type FROM activities
		WHERE id = $1 AND user_id = $2 FOR NO KEY UPDATE`, id, userID).Scan(&parsedSportType, &parsedSubType)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, ErrNotFound
	}
	if err != nil {
		return nil, nil, fmt.Errorf("update activity: lock activity: %w", err)
	}
	before, err := getActivity(ctx, tx, id)
	if err != nil {
		return nil, nil, err
	}
	if before == nil {
		return nil, nil, ErrNotFound
	}
	after, err := db.updateLockedActivity(ctx, tx, before, update, parsedSportType, parsedSubType)
	return before, after, err
}

func (db *DB) updateLockedActivity(ctx context.Context, tx pgx.Tx, before *model.Activity, update *model.ActivityUpdate, parsedSportType, parsedSubType *string) (*model.Activity, error) {
	id, userID := before.ID, before.UserID
	clearSportConflict := update.SportType != nil || update.SubType != nil ||
		update.IsIndoor != nil || update.IsElectric != nil || update.IsVirtual != nil
	b, err := activityEditColumns(before, update, parsedSportType, parsedSubType)
	if err != nil {
		return nil, err
	}
	if clearSportConflict {
		b.Set("sport_conflict_pending", false)
	}

	var recheckUsers []string
	if b.HasSets() || update.Tags != nil {
		recheckUsers, err = updateActivityColumnsWithTags(ctx, tx, id, userID, b, update.Tags, before.Tags)
		if err != nil {
			return nil, err
		}
		if err := markManualEditTx(ctx, tx, before, update); err != nil {
			return nil, err
		}
	}
	impacted, err := applyPrimaryGearEdit(ctx, tx, id, userID, update.GearID)
	if err != nil {
		return nil, err
	}
	if clearSportConflict {
		if _, err := resolveImportQueueByActivity(ctx, tx, userID, id); err != nil {
			return nil, fmt.Errorf("update activity: resolve sport conflict queue: %w", err)
		}
	}
	if update.ExcludeLiftSubtraction != nil && *update.ExcludeLiftSubtraction != before.ExcludeLiftSubtraction {
		// The best efforts leave lifts out only if they are subtracted. The legs
		// of a multisport activity follow its switch.
		if _, err := enqueueDerivedRecomputeOfTx(ctx, tx, false, `SELECT id FROM activities
			WHERE user_id = $2 AND (id = $1 OR parent_id = $1) AND lift_count > 0`, id, userID); err != nil {
			return nil, fmt.Errorf("update activity: %w", err)
		}
		recheckUsers = append(recheckUsers, userID)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("update activity: commit: %w", err)
	}
	db.StartCountingRefresh(ctx, userID)
	db.StartQueuedRecompute(ctx, recheckUsers...)

	if len(impacted) > 0 {
		if err := db.RefreshDirectGearUsage(ctx, userID, impacted); err != nil {
			return nil, err
		}
	}
	if update.ExcludeLiftSubtraction != nil {
		if _, err := db.RefreshGearUsageForActivityMetricChange(ctx, id, userID); err != nil {
			return nil, fmt.Errorf("update activity: refresh gear usage: %w", err)
		}
	}

	return db.GetActivity(ctx, id)
}

// setActivitySport applies a partial sport edit to the current tuple. Both
// edit paths compare with the parsed tuple, but only the full edit accepts
// explicit modifier overrides in addition to those implied by the sport.
// questioned and chosen are the state before the edit.
func setActivitySport(b *setBuilder, update *model.ActivityUpdate, currentSport string, currentSub, parsedSport, parsedSub *string, questioned, chosen bool) (sport.ModifierPatch, error) {
	rawSport := derefOr(update.SportType, currentSport)
	rawSub := derefOr(update.SubType, derefOr(currentSub, ""))
	tuple, patch, err := sport.NormalizeSelectableSportTuple(rawSport, rawSub)
	if err != nil {
		return sport.ModifierPatch{}, err
	}
	b.Set("sport_type", tuple.SportType)
	if tuple.SubType == "" {
		b.SetExpr("sub_type = NULL")
	} else {
		b.Set("sub_type", tuple.SubType)
	}
	// An edit answers an open question, even with the recorded sport. Sending
	// the same sport again does not take the choice back.
	repeated := tuple.SportType == currentSport && tuple.SubType == derefOr(currentSub, "")
	manual := questioned || chosen && repeated || tuple.SportType != derefOr(parsedSport, "") || tuple.SubType != derefOr(parsedSub, "")
	b.SetExpr(fmt.Sprintf("sport_type_is_manual = %t", manual))
	if patch.IsIndoor == nil && sport.IsIndoor(tuple.SportType, tuple.SubType) {
		patch.IsIndoor = new(true)
	}
	return patch, nil
}

func activityEditColumns(before *model.Activity, update *model.ActivityUpdate, parsedSport, parsedSub *string) (*setBuilder, error) {
	b := newSetBuilder(3)
	if update.ClearTitle != nil && *update.ClearTitle {
		b.SetExpr("title = NULL")
		b.SetExpr("title_is_manual = false")
	} else if update.Title != nil {
		b.Set("title", *update.Title)
		b.SetExpr("title_is_manual = true")
	}
	if update.ClearDescription != nil && *update.ClearDescription {
		// Unlike NULL, an empty text keeps imports from bringing one back. Both
		// are read as a missing description.
		b.SetExpr("description = ''")
	} else if update.Description != nil {
		b.Set("description", *update.Description)
	}
	if update.SportType != nil || update.SubType != nil {
		patch, err := setActivitySport(b, update, before.SportType, before.SubType, parsedSport, parsedSub, before.SportConflictPending, before.SportTypeIsManual)
		if err != nil {
			return nil, err
		}
		if patch.IsElectric != nil {
			update.IsElectric = patch.IsElectric
		}
		if patch.IsIndoor != nil {
			update.IsIndoor = patch.IsIndoor
		}
	}
	if update.IsIndoor != nil {
		b.Set("is_indoor", *update.IsIndoor)
	}
	if update.IsElectric != nil {
		b.Set("is_electric", *update.IsElectric)
	}
	virtual := before.IsVirtual
	if update.IsVirtual != nil {
		virtual = *update.IsVirtual
		b.Set("is_virtual", virtual)
	}
	if err := setCountingColumns(b, update.Counting, virtual); err != nil {
		return nil, err
	}
	if _, explicit := update.Counting["heatmap"]; !explicit && update.IsVirtual != nil {
		b.SetExpr("exclude_from_heatmap = " + HeatmapExclusionSQL("", strconv.FormatBool(virtual)))
	}
	if update.Visibility != nil {
		b.Set("visibility", *update.Visibility)
	}
	if update.HideMap != nil {
		b.Set("hide_map", *update.HideMap)
	}
	if update.DataVisibility != nil {
		b.Set("data_visibility", update.DataVisibility)
	}
	if update.LocationLat != nil {
		b.Set("location_lat", *update.LocationLat)
	}
	if update.LocationLng != nil {
		b.Set("location_lng", *update.LocationLng)
	}
	if update.ExcludeLiftSubtraction != nil {
		b.Set("exclude_lift_subtraction", *update.ExcludeLiftSubtraction)
	}
	if update.ClearWorkoutFeel != nil && *update.ClearWorkoutFeel {
		b.SetExpr("workout_feel = NULL")
	} else if update.WorkoutFeel != nil {
		b.Set("workout_feel", *update.WorkoutFeel)
	}
	if update.ClearWorkoutRpe != nil && *update.ClearWorkoutRpe {
		b.SetExpr("workout_rpe = NULL")
	} else if update.WorkoutRpe != nil {
		b.Set("workout_rpe", *update.WorkoutRpe)
	}
	return b, nil
}

// The primary gear assignment is updated inside the activity transaction.
// An omitted or malformed value leaves it unchanged. JSON null and an
// empty string both decode to an empty ID and clear the assignment.
func applyPrimaryGearEdit(ctx context.Context, tx pgx.Tx, id, userID string, raw json.RawMessage) ([]string, error) {
	var gearID string
	if raw == nil || json.Unmarshal(raw, &gearID) != nil {
		return nil, nil
	}
	// RETURNING captures the displaced item in the statement that changes it.
	var impacted []string
	if gearID == "" {
		var oldID string
		// The deletion trigger handles existing assignments. An explicit
		// clear also confirms absence when a restore left no row to delete.
		err := tx.QueryRow(ctx, `
				WITH removed AS (
				    DELETE FROM activity_gear_assignments
				    WHERE activity_id=$1 AND user_id=$2 AND role_key='primary'
				    RETURNING gear_id
				), confirmed_empty AS (
				    UPDATE activities SET rule_unavailable_sources=array_remove(rule_unavailable_sources,'gear')
				    WHERE id=$1 AND user_id=$2 AND 'gear'=ANY(rule_unavailable_sources)
				      AND NOT EXISTS (SELECT FROM removed)
				)
				SELECT COALESCE((SELECT gear_id::text FROM removed),'')
				FROM activities WHERE id=$1 AND user_id=$2`, id, userID).Scan(&oldID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		if err != nil {
			return nil, fmt.Errorf("update activity: clear gear: %w", err)
		}
		if oldID != "" {
			impacted = []string{oldID}
			if err := recordGearRemovalsTx(ctx, tx, userID, []string{id}, impacted); err != nil {
				return nil, err
			}
		}
	} else {
		var err error
		impacted, err = SetUserPrimaryGearTx(ctx, tx, userID, gearID, []string{id})
		if err != nil {
			return nil, fmt.Errorf("update activity: assign gear: %w", err)
		}
	}
	return impacted, nil
}

// updateActivityColumnsWithTags writes the columns of b and, when newTags is
// non-nil, resolves desired tags under the unified lock hierarchy
// (lifecycle -> activities -> tags complete set) so both activities.tags and
// non-modifier activity_tags (plus atomic activity_tag_removals) derive from
// the same canonical owned-tag identity set, while preserving unresolved legacy
// tag names that were already on the activity until explicitly removed/repaired.
// Modifier tags are kept in sync by the activities BEFORE+AFTER triggers.
func updateActivityColumnsWithTags(ctx context.Context, tx pgx.Tx, id, userID string, b *setBuilder, newTags, currentTags []string) ([]string, error) {
	return watchValueCheckInputsTx(ctx, tx, id, userID, func() error {
		var tags *activityTagEdit
		if newTags != nil {
			var err error
			tags, err = lockActivityTagEdit(ctx, tx, id, userID, newTags, currentTags)
			if err != nil {
				return err
			}
			b.Set("tags", tags.names)
		}

		if b.HasSets() {
			args := append([]any{id, userID}, b.Args()...)
			if _, err := tx.Exec(ctx,
				fmt.Sprintf(`UPDATE activities SET %s WHERE id = $1 AND user_id = $2`, b.Clause()),
				args...); err != nil {
				return fmt.Errorf("update activity: %w", err)
			}
		}

		if tags != nil {
			return tags.syncLinks(ctx, tx, id, userID)
		}
		return nil
	})
}

// updateActivityColumnsTx writes the columns of b to the user's activity in
// tx. When the update changes a check input of the governed totals (see
// valueCheckInputColumns), a re-check of the activity is queued in tx. It
// returns the users to pass to StartQueuedRecompute after the commit (none
// when nothing was queued or the user has no such activity).
func updateActivityColumnsTx(ctx context.Context, tx pgx.Tx, id, userID string, b *setBuilder) ([]string, error) {
	if err := LockUserTagAutomationLifecycleTx(ctx, tx, userID); err != nil {
		return nil, fmt.Errorf("update activity: %w", err)
	}
	var exists bool
	if err := tx.QueryRow(ctx,
		`SELECT true FROM activities WHERE id = $1 AND user_id = $2 FOR NO KEY UPDATE`,
		id, userID,
	).Scan(&exists); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("update activity: lock activity: %w", err)
	}
	args := append([]any{id, userID}, b.Args()...)
	users, err := watchValueCheckInputsTx(ctx, tx, id, userID, func() error {
		_, err := tx.Exec(ctx,
			fmt.Sprintf(`UPDATE activities SET %s WHERE id = $1 AND user_id = $2`, b.Clause()),
			args...)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("update activity: %w", err)
	}
	return users, nil
}

func (db *DB) UpdateActivityMetadataTx(ctx context.Context, tx pgx.Tx, id, userID string, update *model.ActivityUpdate) (*model.Activity, error) {
	if err := LockUserTagAutomationLifecycleTx(ctx, tx, userID); err != nil {
		return nil, fmt.Errorf("update activity metadata: %w", err)
	}
	b := newSetBuilder(3)
	clearSportConflict := update.SportType != nil || update.SubType != nil
	var modifiers sport.ModifierPatch

	if update.Title != nil {
		b.Set("title", *update.Title)
		b.SetExpr("title_is_manual = true")
	}
	if update.Description != nil {
		b.Set("description", *update.Description)
	}
	if update.SportType != nil || update.SubType != nil {
		var currentSportType string
		var currentSubType, parsedSportType, parsedSubType *string
		var questioned, chosen bool
		if err := tx.QueryRow(ctx,
			`SELECT id::text, sport_type, sub_type, parsed_sport_type, parsed_sub_type, sport_conflict_pending, COALESCE(sport_type_is_manual, false) FROM activities WHERE id = $1 AND user_id = $2 FOR NO KEY UPDATE`,
			id, userID,
		).Scan(&id, &currentSportType, &currentSubType, &parsedSportType, &parsedSubType, &questioned, &chosen); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil, ErrActivityNotFound
			}
			return nil, fmt.Errorf("update activity metadata: read sport: %w", err)
		}

		var err error
		modifiers, err = setActivitySport(b, update, currentSportType, currentSubType, parsedSportType, parsedSubType, questioned, chosen)
		if err != nil {
			return nil, err
		}
		if modifiers.IsElectric != nil {
			b.Set("is_electric", *modifiers.IsElectric)
		}
		if modifiers.IsIndoor != nil {
			b.Set("is_indoor", *modifiers.IsIndoor)
		}
	}
	if clearSportConflict {
		b.Set("sport_conflict_pending", false)
	}
	if b.HasSets() {
		// A changed sport tuple queues a re-check of the totals in tx; the
		// caller calls StartQueuedRecompute after the commit.
		if _, err := updateActivityColumnsTx(ctx, tx, id, userID, b); err != nil {
			return nil, fmt.Errorf("update activity metadata: %w", err)
		}
	}
	if clearSportConflict {
		if _, err := dbaccount.FollowUp(ctx, tx, func(ctx context.Context) error {
			if _, err := resolveImportQueueByActivity(ctx, tx, userID, id); err != nil {
				return fmt.Errorf("resolve sport conflict queue: %w", err)
			}
			return MarkManualFieldsTx(ctx, tx, userID, []string{id},
				manualEditFields(&model.ActivityUpdate{IsElectric: modifiers.IsElectric, IsIndoor: modifiers.IsIndoor}))
		}); err != nil {
			return nil, fmt.Errorf("update activity metadata: %w", err)
		}
	}
	var a model.Activity
	if err := tx.QueryRow(ctx,
		`SELECT id::text, user_id::text, title, description, sport_type, sub_type
		   FROM activities WHERE id = $1 AND user_id = $2`,
		id, userID,
	).Scan(&a.ID, &a.UserID, &a.Title, &a.Description, &a.SportType, &a.SubType); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrActivityNotFound
		}
		return nil, fmt.Errorf("update activity metadata: reload: %w", err)
	}
	return &a, nil
}

// UpdateRunningForm publishes a computation only while the activity is still
// running. A nil tier denotes cleanup after leaving running. Check both cases
// in the UPDATE so an older worker cannot undo a newer sport change.
func (db *DB) UpdateRunningForm(ctx context.Context, activityID string, dutyFactor, verticalRatio, gctAsymmetry, fatigueDuty, fatigueVR *float64, tier *int) error {
	_, err := db.Pool.Exec(ctx, `
		UPDATE activities SET
			running_form_duty_factor = $2,
			running_form_vertical_ratio = $3,
			running_form_gct_asymmetry_pct = $4,
			running_form_fatigue_duty = $5,
			running_form_fatigue_vr = $6,
			running_form_tier = $7
		WHERE id = $1 AND (sport_type = 'running') = $8`,
		activityID, dutyFactor, verticalRatio, gctAsymmetry, fatigueDuty, fatigueVR, tier, tier != nil)
	return err
}
