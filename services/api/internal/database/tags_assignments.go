package database

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/tags"
)

// ChangeTagAssignmentsWithSnapshots returns the accepted IDs and, for modifier
// writes, the locked before images needed to reconcile derived activity data.
func (db *DB) ChangeTagAssignmentsWithSnapshots(ctx context.Context, tagID, userID string, ids []string, assign bool) ([]string, map[string]*model.Activity, error) {
	before := make(map[string]*model.Activity)
	change := db.unassignActivitiesFromTag
	if assign {
		change = db.assignActivitiesToTag
	}
	accepted, err := change(ctx, tagID, userID, ids, before)
	return accepted, before, err
}

// AssignActivitiesToTag links multiple activities to a tag (manual assignment).
// Activity IDs not owned by userID are silently dropped before any write.
//
// For registry-backed system modifier tags (Indoor / Pendeln / virtuell /
// cycling-only E-Bike) the function flips the corresponding modifier column
// inside WithSystemModifierTagSyncSuspended and lets the resync function
// repair activities.tags, the activity_tags junction, removal records, and
// activity_count atomically. For E-Bike specifically, non-cycling activities
// are filtered out so is_electric is never set on a running/walking row.
//
// For all other tags the function inserts activity_tags rows and updates the
// activities.tags TEXT[] cache as before.
//
// Returns the list of activity IDs the operation actually accepted (after
// user-scope and sport filtering). The caller MUST scope post-write side
// effects (RecordTagRemoval clears, file-path refresh, async backfill) to
// these IDs only.
func (db *DB) AssignActivitiesToTag(ctx context.Context, tagID, userID string, activityIDs []string) ([]string, error) {
	return db.assignActivitiesToTag(ctx, tagID, userID, activityIDs, nil)
}

func (db *DB) assignActivitiesToTag(ctx context.Context, tagID, userID string, activityIDs []string, before map[string]*model.Activity) ([]string, error) {
	if len(activityIDs) == 0 {
		return nil, nil
	}

	m := db.syncMetrics
	if m == nil {
		m = defaultSyncMetrics()
	}

	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("assign activities to tag: begin: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	// Level 1: per-user tag/automation lifecycle lock MUST be acquired first.
	if err := LockUserTagAutomationLifecycleTx(ctx, tx, userID); err != nil {
		return nil, fmt.Errorf("assign activities to tag: %w", err)
	}

	// Unlocked tag metadata lookup (safe under lifecycle lock; preserves Level 2 -> Level 3 order).
	var tagName, systemCode string
	var isSystem, hasAutomation bool
	if err := tx.QueryRow(ctx,
		`SELECT name, is_system, COALESCE(system_code, ''), has_automation FROM tags WHERE id = $1 AND user_id = $2`,
		tagID, userID,
	).Scan(&tagName, &isSystem, &systemCode, &hasAutomation); err != nil {
		return nil, fmt.Errorf("assign activities to tag: resolve tag: %w", err)
	}

	// Level 2: lock owned activities in deterministic PK order and read live sport_type under lock.
	owned, sportByID, err := ownedActivityIDsWithSportLockedTx(ctx, tx, userID, activityIDs)
	if err != nil {
		return nil, fmt.Errorf("assign activities to tag: lock activities: %w", err)
	}
	if len(owned) == 0 {
		return nil, nil
	}

	var (
		accepted     []string
		recheckUsers []string
		resyncRes    *modifierResyncCounts
		gateStart    time.Time
	)

	if sync, ok := tags.SystemTagSyncByModifierKey(systemCode); ok && isSystem {
		// Recheck sport_type eligibility INSIDE the locked transaction so concurrent
		// sport changes can never receive an ineligible modifier flag.
		eligible := filterActivitiesForModifierAssign(owned, sportByID, sync.OnlySportType)
		if len(eligible) == 0 {
			return nil, nil
		}
		if before != nil {
			_, snapshots, err := loadAndLockTagSnapshotsTx(ctx, tx, userID, "", "", eligible)
			if err != nil {
				return nil, fmt.Errorf("snapshot modifier activities: %w", err)
			}
			maps.Copy(before, snapshots)
		}
		gateStart = time.Now()
		accepted, recheckUsers, resyncRes, err = db.applyModifierFlagToActivities(
			ctx, tx, userID, eligible, ModifierKey(sync.ModifierKey), sync.OnlySportType, true,
		)
		if err != nil {
			return nil, fmt.Errorf("assign activities to tag: system modifier path: %w", err)
		}
	} else {
		// Level 3: lock target tag UNION all 4 modifier system tags in one sorted query.
		tagName, _, _, _, err = lockTagWithModifiersTx(ctx, tx, tagID, userID)
		if err != nil {
			return nil, fmt.Errorf("assign activities to tag: lock tag: %w", err)
		}
		accepted = owned
		recheckUsers, err = watchValueCheckInputsOfTx(ctx, tx, userID, owned, true, func() error {
			for _, actID := range owned {
				if err := linkActivityTagNoCountExec(ctx, tx, actID, tagID, "manual"); err != nil {
					return fmt.Errorf("assign activities to tag: link %s: %w", actID, err)
				}
				if _, err := tx.Exec(ctx,
					`DELETE FROM activity_tag_removals WHERE activity_id = $1 AND tag_id = $2`,
					actID, tagID); err != nil {
					return fmt.Errorf("assign activities to tag: clear removal %s: %w", actID, err)
				}
				if _, err := tx.Exec(ctx,
					`UPDATE activities SET tags = array_append(COALESCE(tags, '{}'), $2)
					 WHERE id = $1 AND user_id = $3 AND NOT ($2 = ANY(COALESCE(tags, '{}')))`,
					actID, tagName, userID); err != nil {
					return fmt.Errorf("assign activities to tag: update cache %s: %w", actID, err)
				}
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("assign activities to tag: commit: %w", err)
	}
	if resyncRes != nil {
		if !gateStart.IsZero() {
			m.skipGateActiveSeconds.Observe(time.Since(gateStart).Seconds())
		}
		m.recordResyncMetrics("bulk_modifier_assign", len(accepted),
			resyncRes.junctionsInserted, resyncRes.junctionsDeleted, resyncRes.tagsPromoted, resyncRes.removalsDropped, resyncRes.systemTagsSeeded)
	}
	db.StartQueuedRecompute(ctx, recheckUsers...)
	return accepted, nil
}

// shouldRecordTagRemoval reports whether removing a tag assignment must record
// an activity_tag_removals row to prevent automatic re-attachment.
func shouldRecordTagRemoval(isSystem, hasAutomation bool, assignedBy string) bool {
	if isSystem || hasAutomation {
		return true
	}
	switch assignedBy {
	case "rule", "system", "enrichment", "auto", "migration":
		return true
	}
	return false
}

func (db *DB) UnassignActivitiesFromTag(ctx context.Context, tagID, userID string, activityIDs []string) ([]string, error) {
	return db.unassignActivitiesFromTag(ctx, tagID, userID, activityIDs, nil)
}

func (db *DB) unassignActivitiesFromTag(ctx context.Context, tagID, userID string, activityIDs []string, before map[string]*model.Activity) ([]string, error) {
	if len(activityIDs) == 0 {
		return nil, nil
	}

	m := db.syncMetrics
	if m == nil {
		m = defaultSyncMetrics()
	}

	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("unassign activities from tag: begin: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	// Level 1: per-user tag/automation lifecycle lock MUST be acquired first.
	if err := LockUserTagAutomationLifecycleTx(ctx, tx, userID); err != nil {
		return nil, fmt.Errorf("unassign activities from tag: %w", err)
	}

	// Unlocked tag metadata lookup (safe under lifecycle lock; preserves Level 2 -> Level 3 order).
	var tagName, systemCode string
	var isSystem, hasAutomation bool
	if err := tx.QueryRow(ctx,
		`SELECT name, is_system, COALESCE(system_code, ''), has_automation FROM tags WHERE id = $1 AND user_id = $2`,
		tagID, userID,
	).Scan(&tagName, &isSystem, &systemCode, &hasAutomation); err != nil {
		return nil, fmt.Errorf("unassign activities from tag: resolve tag: %w", err)
	}

	// Level 2: lock owned activities in deterministic PK order and read live sport_type under lock.
	owned, sportByID, err := ownedActivityIDsWithSportLockedTx(ctx, tx, userID, activityIDs)
	if err != nil {
		return nil, fmt.Errorf("unassign activities from tag: lock activities: %w", err)
	}
	if len(owned) == 0 {
		return nil, nil
	}

	var (
		accepted     []string
		recheckUsers []string
		resyncRes    *modifierResyncCounts
		gateStart    time.Time
	)

	if sync, ok := tags.SystemTagSyncByModifierKey(systemCode); ok && isSystem {
		// Recheck sport_type eligibility INSIDE the locked transaction.
		eligible := filterActivitiesForModifierAssign(owned, sportByID, sync.OnlySportType)
		if len(eligible) == 0 {
			return nil, nil
		}
		if before != nil {
			_, snapshots, err := loadAndLockTagSnapshotsTx(ctx, tx, userID, "", "", eligible)
			if err != nil {
				return nil, fmt.Errorf("snapshot modifier activities: %w", err)
			}
			maps.Copy(before, snapshots)
		}
		gateStart = time.Now()
		accepted, recheckUsers, resyncRes, err = db.applyModifierFlagToActivities(
			ctx, tx, userID, eligible, ModifierKey(sync.ModifierKey), sync.OnlySportType, false,
		)
		if err != nil {
			return nil, fmt.Errorf("unassign activities from tag: system modifier path: %w", err)
		}
	} else {
		// Level 3: lock target tag UNION all 4 modifier system tags in one sorted query.
		var liveIsSystem, liveHasAutomation bool
		tagName, liveIsSystem, _, liveHasAutomation, err = lockTagWithModifiersTx(ctx, tx, tagID, userID)
		if err != nil {
			return nil, fmt.Errorf("unassign activities from tag: lock tag: %w", err)
		}
		accepted = owned
		recheckUsers, err = watchValueCheckInputsOfTx(ctx, tx, userID, owned, true, func() error {
			for _, actID := range owned {
				var assignedBy string
				delErr := tx.QueryRow(ctx,
					`DELETE FROM activity_tags WHERE activity_id = $1 AND tag_id = $2 RETURNING assigned_by`,
					actID, tagID,
				).Scan(&assignedBy)
				if delErr != nil && !errors.Is(delErr, pgx.ErrNoRows) {
					return fmt.Errorf("unassign activities from tag: delete %s: %w", actID, delErr)
				}
				if delErr == nil && shouldRecordTagRemoval(liveIsSystem, liveHasAutomation, assignedBy) {
					if _, err := tx.Exec(ctx,
						`INSERT INTO activity_tag_removals (activity_id, tag_id) VALUES ($1, $2) ON CONFLICT (activity_id, tag_id) DO NOTHING`,
						actID, tagID); err != nil {
						return fmt.Errorf("unassign activities from tag: record removal %s: %w", actID, err)
					}
				}
				if _, err := tx.Exec(ctx,
					`UPDATE activities SET tags = array_remove(tags, $2)
					 WHERE id = $1 AND user_id = $3 AND $2 = ANY(COALESCE(tags, '{}'))`,
					actID, tagName, userID); err != nil {
					return fmt.Errorf("unassign activities from tag: update cache %s: %w", actID, err)
				}
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("unassign activities from tag: commit: %w", err)
	}
	if resyncRes != nil {
		if !gateStart.IsZero() {
			m.skipGateActiveSeconds.Observe(time.Since(gateStart).Seconds())
		}
		m.recordResyncMetrics("bulk_modifier_assign", len(accepted),
			resyncRes.junctionsInserted, resyncRes.junctionsDeleted, resyncRes.tagsPromoted, resyncRes.removalsDropped, resyncRes.systemTagsSeeded)
	}
	db.StartQueuedRecompute(ctx, recheckUsers...)
	return accepted, nil
}

// AssignActivityToTagTx adds a plain (non-system) tag to the user's activity
// or removes it, in tx. Acquires locks in global lifecycle -> activities -> tags
// (complete set including all 4 modifier system tags) order before reading live
// tag name and automation metadata, and maintains activity_tag_removals atomically.
func (db *DB) AssignActivityToTagTx(ctx context.Context, tx pgx.Tx, tagID, userID, activityID, mode string) ([]string, error) {
	if mode != "add" && mode != "remove" {
		return nil, fmt.Errorf("INVALID_MODE")
	}
	// Level 1: per-user tag/automation lifecycle lock FIRST.
	if err := LockUserTagAutomationLifecycleTx(ctx, tx, userID); err != nil {
		return nil, fmt.Errorf("agent tag activity: %w", err)
	}
	// Level 2: lock activity BEFORE tags.
	var actExists bool
	if err := tx.QueryRow(ctx,
		`SELECT true FROM activities WHERE id = $1 AND user_id = $2 FOR NO KEY UPDATE`,
		activityID, userID,
	).Scan(&actExists); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrActivityNotFound
		}
		return nil, fmt.Errorf("agent tag activity: lock activity: %w", err)
	}
	// Level 3: lock target tag UNION all 4 modifier system tags in one sorted query.
	tagName, isSystem, _, hasAutomation, err := lockTagWithModifiersTx(ctx, tx, tagID, userID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("agent tag activity: lock tag: %w", err)
	}
	if isSystem {
		return nil, fmt.Errorf("SYSTEM_TAG_NOT_SUPPORTED")
	}
	return watchValueCheckInputsTx(ctx, tx, activityID, userID, func() error {
		if mode == "add" {
			if err := linkActivityTagNoCountExec(ctx, tx, activityID, tagID, "agent_tool"); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx,
				`DELETE FROM activity_tag_removals WHERE activity_id = $1 AND tag_id = $2`,
				activityID, tagID); err != nil {
				return fmt.Errorf("agent tag activity: clear removal: %w", err)
			}
			if _, err := tx.Exec(ctx,
				`UPDATE activities SET tags = array_append(COALESCE(tags, '{}'), $2)
				 WHERE id = $1 AND user_id = $3 AND NOT ($2 = ANY(COALESCE(tags, '{}')))`,
				activityID, tagName, userID); err != nil {
				return fmt.Errorf("agent tag activity: update cache: %w", err)
			}
			return nil
		}
		var assignedBy string
		delErr := tx.QueryRow(ctx,
			`DELETE FROM activity_tags WHERE activity_id = $1 AND tag_id = $2 RETURNING assigned_by`,
			activityID, tagID,
		).Scan(&assignedBy)
		if delErr != nil && !errors.Is(delErr, pgx.ErrNoRows) {
			return fmt.Errorf("agent tag activity: delete: %w", delErr)
		}
		if delErr == nil && shouldRecordTagRemoval(isSystem, hasAutomation, assignedBy) {
			if _, err := tx.Exec(ctx,
				`INSERT INTO activity_tag_removals (activity_id, tag_id) VALUES ($1, $2) ON CONFLICT (activity_id, tag_id) DO NOTHING`,
				activityID, tagID); err != nil {
				return fmt.Errorf("agent tag activity: record removal: %w", err)
			}
		}
		if _, err := tx.Exec(ctx,
			`UPDATE activities SET tags = array_remove(tags, $2)
			 WHERE id = $1 AND user_id = $3 AND $2 = ANY(COALESCE(tags, '{}'))`,
			activityID, tagName, userID); err != nil {
			return fmt.Errorf("agent tag activity: update cache: %w", err)
		}
		return nil
	})
}

// ownedActivityIDsWithSportLockedTx locks the owned subset of activityIDs in
// deterministic PK order FOR NO KEY UPDATE inside tx and preserves input order.
func ownedActivityIDsWithSportLockedTx(ctx context.Context, tx pgx.Tx, userID string, activityIDs []string) ([]string, map[string]string, error) {
	if len(activityIDs) == 0 {
		return nil, nil, nil
	}
	rows, err := tx.Query(ctx,
		`SELECT id::text, sport_type
		 FROM activities
		 WHERE user_id = $1 AND id = ANY($2)
		 ORDER BY id
		 FOR NO KEY UPDATE`,
		userID, activityIDs,
	)
	if err != nil {
		return nil, nil, fmt.Errorf("query owned activities: %w", err)
	}
	defer rows.Close()

	sportByID := make(map[string]string, len(activityIDs))
	for rows.Next() {
		var id, sport string
		if err := rows.Scan(&id, &sport); err != nil {
			return nil, nil, fmt.Errorf("scan owned activity: %w", err)
		}
		sportByID[id] = sport
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("iterate owned activities: %w", err)
	}

	owned := make([]string, 0, len(sportByID))
	seen := make(map[string]struct{}, len(sportByID))
	for _, id := range activityIDs {
		if _, ok := sportByID[id]; !ok {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		owned = append(owned, id)
	}
	return owned, sportByID, nil
}
