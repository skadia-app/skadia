package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"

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
	b := newSetBuilder(3)
	clearSportConflict := update.SportType != nil || update.SubType != nil ||
		update.IsIndoor != nil || update.IsElectric != nil || update.IsVirtual != nil

	if update.ClearTitle != nil && *update.ClearTitle {
		b.SetExpr("title = NULL")
		b.SetExpr("title_is_manual = false")
	} else if update.Title != nil {
		b.Set("title", *update.Title)
		b.SetExpr("title_is_manual = true")
	}
	if update.ClearDescription != nil && *update.ClearDescription {
		b.SetExpr("description = NULL")
	} else if update.Description != nil {
		b.Set("description", *update.Description)
	}
	if update.SportType != nil || update.SubType != nil {
		rawSportType := before.SportType
		if update.SportType != nil {
			rawSportType = *update.SportType
		}
		rawSubType := derefOr(before.SubType, "")
		if update.SubType != nil {
			rawSubType = *update.SubType
		}
		tuple, patch, err := sport.NormalizeSelectableSportTuple(rawSportType, rawSubType)
		if err != nil {
			return nil, err
		}
		b.Set("sport_type", tuple.SportType)
		if tuple.SubType == "" {
			b.SetExpr("sub_type = NULL")
		} else {
			b.Set("sub_type", tuple.SubType)
		}
		if patch.IsElectric != nil {
			update.IsElectric = patch.IsElectric
		}
		if patch.IsIndoor != nil {
			update.IsIndoor = patch.IsIndoor
		} else if sport.IsIndoor(tuple.SportType, tuple.SubType) {
			v := true
			update.IsIndoor = &v
		}

		// Determine if the effective values differ from parsed values.
		parsedST := derefOr(parsedSportType, "")
		parsedSub := derefOr(parsedSubType, "")
		isManual := tuple.SportType != parsedST || tuple.SubType != parsedSub
		b.SetExpr(fmt.Sprintf("sport_type_is_manual = %t", isManual))
	}
	if update.IsIndoor != nil {
		b.Set("is_indoor", *update.IsIndoor)
	}
	if update.IsElectric != nil {
		b.Set("is_electric", *update.IsElectric)
	}
	if update.IsVirtual != nil {
		b.Set("is_virtual", *update.IsVirtual)
		if *update.IsVirtual {
			b.Set("exclude_from_heatmap", true)
		} else if update.ExcludeFromHeatmap == nil {
			b.Set("exclude_from_heatmap", false)
		}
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
	// gear_id is no longer a column on activities; it is derived from
	// activity_gear_assignments (primary role). We capture the desired state
	// here and apply it after the activities UPDATE finishes.
	var (
		clearPrimaryGear bool
		setPrimaryGearID string
	)
	if update.GearID != nil {
		if string(update.GearID) == "null" {
			clearPrimaryGear = true
		} else {
			var gearID string
			if err := json.Unmarshal(update.GearID, &gearID); err == nil && gearID != "" {
				setPrimaryGearID = gearID
			} else if err == nil {
				// Empty string explicitly sent → treat as clear.
				clearPrimaryGear = true
			}
		}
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
	if update.ExcludeFromHeatmap != nil {
		skipExplicitHeatmap := false
		if update.IsVirtual != nil && *update.IsVirtual {
			if !*update.ExcludeFromHeatmap {
				return nil, ErrVirtualHeatmapRequired
			}
			skipExplicitHeatmap = true
		}
		if !skipExplicitHeatmap && !*update.ExcludeFromHeatmap {
			effectiveVirtual := before.IsVirtual
			if update.IsVirtual != nil {
				effectiveVirtual = *update.IsVirtual
			}
			if effectiveVirtual {
				return nil, ErrVirtualHeatmapRequired
			}
		}
		if !skipExplicitHeatmap {
			b.Set("exclude_from_heatmap", *update.ExcludeFromHeatmap)
		}
	}
	if update.ExcludeFromStats != nil {
		b.Set("exclude_from_stats", *update.ExcludeFromStats)
	}
	if clearSportConflict {
		b.Set("sport_conflict_pending", false)
	}

	var recheckUsers []string
	if b.HasSets() || update.Tags != nil {
		var err error
		recheckUsers, err = updateActivityColumnsWithTags(ctx, tx, id, userID, b, update.Tags, before.Tags)
		if err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("update activity: commit: %w", err)
	}
	db.StartQueuedRecompute(ctx, recheckUsers...)
	if clearSportConflict {
		if err := db.ResolveImportQueueByActivity(ctx, userID, id); err != nil {
			slog.Warn("update activity: failed to resolve sport conflict queue", "activity_id", id, "user_id", userID, "error", err)
		}
	}

	// RETURNING captures the displaced item in the statement that changes it.
	if clearPrimaryGear || setPrimaryGearID != "" {
		var impacted []string
		if clearPrimaryGear {
			var oldID string
			// The deletion trigger handles existing assignments. An explicit
			// clear also confirms absence when a restore left no row to delete.
			err := db.Pool.QueryRow(ctx, `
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
			}
		} else {
			var err error
			impacted, err = SetUserPrimaryGearTx(ctx, db.Pool, userID, setPrimaryGearID, []string{id})
			if err != nil {
				return nil, fmt.Errorf("update activity: assign gear: %w", err)
			}
		}
		if err := db.RefreshDirectGearUsage(ctx, userID, impacted); err != nil {
			return nil, fmt.Errorf("update activity: refresh assigned gear: %w", err)
		}
	}
	if update.ExcludeLiftSubtraction != nil {
		if _, err := db.RefreshGearUsageForActivityMetricChange(ctx, id, userID); err != nil {
			return nil, fmt.Errorf("update activity: refresh gear usage: %w", err)
		}
	}

	return db.GetActivity(ctx, id)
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
		type lockedTag struct {
			id            string
			name          string
			isSystem      bool
			systemCode    string
			hasAutomation bool
		}
		var (
			lockedByID            map[string]lockedTag
			desiredNonModifierIDs map[string]struct{}
		)
		if newTags != nil {
			requested := make([]string, 0, len(newTags))
			seenReq := make(map[string]struct{}, len(newTags))
			for _, n := range newTags {
				if n == "" {
					continue
				}
				if _, dup := seenReq[n]; dup {
					continue
				}
				seenReq[n] = struct{}{}
				requested = append(requested, n)
			}

			existingRawTags := make(map[string]struct{}, len(currentTags))
			for _, cur := range currentTags {
				if cur != "" {
					existingRawTags[cur] = struct{}{}
				}
			}

			// Level 3: lock all relevant user tags (requested, currently linked,
			// and all 4 modifier system tags) in one deterministic PK-ordered query.
			rows, err := tx.Query(ctx, `
				SELECT id::text, name, is_system, COALESCE(system_code, ''), has_automation
				FROM tags
				WHERE user_id = $1
				  AND (
				      name = ANY($2::text[])
				      OR id IN (SELECT tag_id FROM activity_tags WHERE activity_id = $3)
				      OR (is_system IS TRUE AND system_code IN ('is_indoor', 'is_commute', 'is_virtual', 'is_electric'))
				  )
				ORDER BY id
				FOR NO KEY UPDATE`,
				userID, requested, id,
			)
			if err != nil {
				return fmt.Errorf("update activity: lock tags: %w", err)
			}
			lockedByID = make(map[string]lockedTag)
			lockedByName := make(map[string]lockedTag)
			for rows.Next() {
				var lt lockedTag
				if err := rows.Scan(&lt.id, &lt.name, &lt.isSystem, &lt.systemCode, &lt.hasAutomation); err != nil {
					rows.Close()
					return fmt.Errorf("update activity: scan locked tag: %w", err)
				}
				lockedByID[lt.id] = lt
				lockedByName[lt.name] = lt
			}
			if err := rows.Err(); err != nil {
				return fmt.Errorf("update activity: iterate locked tags: %w", err)
			}

			// Derive canonical activities.tags and non-modifier target IDs from
			// validated owned tags. Preserve unresolved legacy tag names that were
			// already on the activity until explicitly removed/repaired, while still
			// rejecting brand-new unknown raw tag names.
			canonicalNames := make([]string, 0, len(requested))
			desiredNonModifierIDs = make(map[string]struct{}, len(requested))
			for _, reqName := range requested {
				if lt, ok := lockedByName[reqName]; ok {
					canonicalNames = append(canonicalNames, lt.name)
					if !lt.isSystem || !IsSystemModifierCode(lt.systemCode) {
						desiredNonModifierIDs[lt.id] = struct{}{}
					}
					continue
				}
				if _, wasPresent := existingRawTags[reqName]; wasPresent {
					canonicalNames = append(canonicalNames, reqName)
				}
			}
			b.Set("tags", canonicalNames)
		}

		if b.HasSets() {
			args := append([]any{id, userID}, b.Args()...)
			if _, err := tx.Exec(ctx,
				fmt.Sprintf(`UPDATE activities SET %s WHERE id = $1 AND user_id = $2`, b.Clause()),
				args...); err != nil {
				return fmt.Errorf("update activity: %w", err)
			}
		}

		if newTags != nil {
			// Load existing non-modifier activity_tags rows for this activity.
			existingRows, err := tx.Query(ctx, `
				SELECT atg.tag_id::text, atg.assigned_by
				FROM activity_tags atg
				JOIN tags t ON t.id = atg.tag_id AND t.user_id = $2
				WHERE atg.activity_id = $1
				  AND NOT (t.is_system IS TRUE AND COALESCE(t.system_code, '') IN ('is_indoor', 'is_commute', 'is_virtual', 'is_electric'))`,
				id, userID,
			)
			if err != nil {
				return fmt.Errorf("update activity: list existing activity_tags: %w", err)
			}
			existingIDs := make(map[string]struct{})
			var toRemove []string
			for existingRows.Next() {
				var tagID, assignedBy string
				if err := existingRows.Scan(&tagID, &assignedBy); err != nil {
					existingRows.Close()
					return fmt.Errorf("update activity: scan existing activity_tag: %w", err)
				}
				existingIDs[tagID] = struct{}{}
				if _, keep := desiredNonModifierIDs[tagID]; !keep {
					toRemove = append(toRemove, tagID)
				}
			}
			if err := existingRows.Err(); err != nil {
				return fmt.Errorf("update activity: iterate existing activity_tags: %w", err)
			}

			// Remove links no longer present, recording activity_tag_removals atomically
			// using the live locked tag metadata.
			for _, tagID := range toRemove {
				var assignedBy string
				delErr := tx.QueryRow(ctx,
					`DELETE FROM activity_tags WHERE activity_id = $1 AND tag_id = $2 RETURNING assigned_by`,
					id, tagID,
				).Scan(&assignedBy)
				if delErr != nil && !errors.Is(delErr, pgx.ErrNoRows) {
					return fmt.Errorf("update activity: delete activity_tag: %w", delErr)
				}
				lt := lockedByID[tagID]
				if delErr == nil && shouldRecordTagRemoval(lt.isSystem, lt.hasAutomation, assignedBy) {
					if _, err := tx.Exec(ctx,
						`INSERT INTO activity_tag_removals (activity_id, tag_id) VALUES ($1, $2) ON CONFLICT (activity_id, tag_id) DO NOTHING`,
						id, tagID); err != nil {
						return fmt.Errorf("update activity: record tag removal: %w", err)
					}
				}
			}

			// Add links for newly added non-modifier owned tags and clear any prior removal record.
			for tagID := range desiredNonModifierIDs {
				if _, had := existingIDs[tagID]; had {
					continue
				}
				if err := linkActivityTagNoCountExec(ctx, tx, id, tagID, "manual"); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx,
					`DELETE FROM activity_tag_removals WHERE activity_id = $1 AND tag_id = $2`,
					id, tagID); err != nil {
					return fmt.Errorf("update activity: clear tag removal: %w", err)
				}
			}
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
		_ = tx.QueryRow(ctx,
			`SELECT sport_type, sub_type, parsed_sport_type, parsed_sub_type FROM activities WHERE id = $1 AND user_id = $2`,
			id, userID,
		).Scan(&currentSportType, &currentSubType, &parsedSportType, &parsedSubType)

		rawSportType := currentSportType
		if update.SportType != nil {
			rawSportType = *update.SportType
		}
		rawSubType := derefOr(currentSubType, "")
		if update.SubType != nil {
			rawSubType = *update.SubType
		}
		tuple, patch, err := sport.NormalizeSelectableSportTuple(rawSportType, rawSubType)
		if err != nil {
			return nil, err
		}
		b.Set("sport_type", tuple.SportType)
		if tuple.SubType == "" {
			b.SetExpr("sub_type = NULL")
		} else {
			b.Set("sub_type", tuple.SubType)
		}
		if patch.IsElectric != nil {
			b.Set("is_electric", *patch.IsElectric)
		}
		if patch.IsIndoor != nil {
			b.Set("is_indoor", *patch.IsIndoor)
		} else if sport.IsIndoor(tuple.SportType, tuple.SubType) {
			b.Set("is_indoor", true)
		}
		parsedST := derefOr(parsedSportType, "")
		parsedSub := derefOr(parsedSubType, "")
		b.SetExpr(fmt.Sprintf("sport_type_is_manual = %t", tuple.SportType != parsedST || tuple.SubType != parsedSub))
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
