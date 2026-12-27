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
	accepted, err := db.changeTagAssignments(ctx, tagID, userID, ids, assign, before)
	return accepted, before, err
}

// AssignActivitiesToTag links multiple activities to a tag (manual assignment).
// Activity IDs not owned by userID are silently dropped before any write.
//
// For registry-backed system modifier tags (Indoor / Pendeln / virtuell /
// cycling-only E-Bike) the function flips the corresponding modifier column
// inside WithSystemModifierTagSyncSuspended and lets the resync function
// repair activities.tags, the activity_tags junction and removal records
// atomically. For E-Bike specifically, non-cycling activities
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
	return db.changeTagAssignments(ctx, tagID, userID, activityIDs, true, nil)
}

func (db *DB) UnassignActivitiesFromTag(ctx context.Context, tagID, userID string, activityIDs []string) ([]string, error) {
	return db.changeTagAssignments(ctx, tagID, userID, activityIDs, false, nil)
}

func (db *DB) changeTagAssignments(ctx context.Context, tagID, userID string, activityIDs []string, assign bool, before map[string]*model.Activity) ([]string, error) {
	if len(activityIDs) == 0 {
		return nil, nil
	}

	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("change tag assignments: begin: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	// Level 1: per-user tag/automation lifecycle lock MUST be acquired first.
	if err := LockUserTagAutomationLifecycleTx(ctx, tx, userID); err != nil {
		return nil, fmt.Errorf("change tag assignments: %w", err)
	}

	// Unlocked tag metadata lookup (safe under lifecycle lock; preserves Level 2 -> Level 3 order).
	var systemCode string
	var isSystem bool
	if err := tx.QueryRow(ctx,
		`SELECT is_system, COALESCE(system_code, '') FROM tags WHERE id = $1 AND user_id = $2`,
		tagID, userID,
	).Scan(&isSystem, &systemCode); err != nil {
		return nil, fmt.Errorf("change tag assignments: resolve tag: %w", err)
	}

	// Level 2: lock owned activities in deterministic PK order and read live sport_type under lock.
	owned, sportByID, err := ownedActivityIDsWithSportLockedTx(ctx, tx, userID, activityIDs)
	if err != nil {
		return nil, fmt.Errorf("change tag assignments: lock activities: %w", err)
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
		if err := captureModifierSnapshots(ctx, tx, userID, eligible, before); err != nil {
			return nil, err
		}
		gateStart = time.Now()
		accepted, recheckUsers, resyncRes, err = db.applyModifierFlagToActivities(
			ctx, tx, userID, eligible, ModifierKey(sync.ModifierKey), sync.OnlySportType, assign,
		)
		if err != nil {
			return nil, fmt.Errorf("change tag assignments: system modifier path: %w", err)
		}
	} else {
		accepted = owned
		_, recheckUsers, err = changePlainTagTx(ctx, tx, tagID, userID, owned, assign, false)
		if err != nil {
			return nil, err
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("change tag assignments: commit: %w", err)
	}
	if resyncRes != nil {
		db.recordAssignmentResync(gateStart, len(accepted), resyncRes)
	}
	db.StartQueuedRecompute(ctx, recheckUsers...)
	return accepted, nil
}

func captureModifierSnapshots(ctx context.Context, tx pgx.Tx, userID string, eligible []string, before map[string]*model.Activity) error {
	if before == nil {
		return nil
	}
	_, snapshots, err := loadAndLockTagSnapshotsTx(ctx, tx, userID, "", "", eligible)
	if err != nil {
		return fmt.Errorf("snapshot modifier activities: %w", err)
	}
	maps.Copy(before, snapshots)
	return nil
}

func (db *DB) recordAssignmentResync(start time.Time, count int, result *modifierResyncCounts) {
	m := db.syncMetrics
	if m == nil {
		m = defaultSyncMetrics()
	}

	m.skipGateActiveSeconds.Observe(time.Since(start).Seconds())
	m.recordResyncMetrics("bulk_modifier_assign", count, result.junctionsInserted, result.junctionsDeleted, result.tagsPromoted, result.removalsDropped, result.systemTagsSeeded)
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

var ErrAmbiguousTagName = errors.New("ambiguous tag name: use the exact spelling")

// AssignAgentTagTx requires the complete bound selection. All activities
// precede the combined target and modifier lock, even in a mixed batch.
func (db *DB) AssignAgentTagTx(ctx context.Context, tx pgx.Tx, tagID, userID string, ids []string, mode string) ([]string, []string, error) {
	if mode != "add" && mode != "remove" {
		return nil, nil, fmt.Errorf("INVALID_MODE")
	}
	if err := LockUserTagAutomationLifecycleTx(ctx, tx, userID); err != nil {
		return nil, nil, fmt.Errorf("change tag assignments: %w", err)
	}
	owned, _, err := ownedActivityIDsWithSportLockedTx(ctx, tx, userID, ids)
	if err != nil {
		return nil, nil, fmt.Errorf("change tag assignments: lock activities: %w", err)
	}
	if len(owned) != len(ids) || len(owned) == 0 {
		return nil, nil, ErrActivityNotFound
	}
	return changePlainTagTx(ctx, tx, tagID, userID, owned, mode == "add", true)
}

// TagAssignmentChanges returns only recordings whose direct link differs
// from the request. Both the tag and the IDs have already been scoped.
func TagAssignmentChanges(ctx context.Context, tx pgx.Tx, tagID string, ids []string, assign bool) ([]string, error) {
	rows, err := tx.Query(ctx, `SELECT a.id::text FROM unnest($1::uuid[]) a(id)
        WHERE EXISTS (SELECT FROM activity_tags WHERE activity_id=a.id AND tag_id=$2) <> $3::boolean
        ORDER BY a.id`, ids, tagID, assign)
	if err != nil {
		return nil, fmt.Errorf("compare tag assignments: %w", err)
	}
	changes, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("compare tag assignments: %w", err)
	}
	return changes, nil
}

type plainTagChange struct {
	tagID, userID, name               string
	system, automation, assign, agent bool
}

func changePlainTagTx(ctx context.Context, tx pgx.Tx, tagID, userID string, ids []string, assign, agent bool) ([]string, []string, error) {
	name, system, _, automation, err := lockTagWithModifiersTx(ctx, tx, tagID, userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, ErrNotFound
	}
	if err != nil {
		return nil, nil, fmt.Errorf("change tag assignments: lock tag: %w", err)
	}
	if agent {
		if system {
			return nil, nil, fmt.Errorf("SYSTEM_TAG_NOT_SUPPORTED")
		}
		ids, err = TagAssignmentChanges(ctx, tx, tagID, ids, assign)
		if err != nil || len(ids) == 0 {
			return ids, nil, err
		}
	}
	op := plainTagChange{tagID: tagID, userID: userID, name: name, system: system, automation: automation, assign: assign, agent: agent}
	changed := make([]string, 0, len(ids))
	users, err := watchValueCheckInputsOfTx(ctx, tx, userID, ids, !agent || len(ids) > 1, func() error {
		for _, id := range ids {
			didChange, err := op.changeDirectLink(ctx, tx, id)
			if err != nil {
				return err
			}
			if didChange {
				changed = append(changed, id)
			}
		}
		return nil
	})
	return changed, users, err
}

// Manual requests also repair stale names and removal records. Chat only
// touches that state when the junction changed in this transaction.
func (op plainTagChange) changeDirectLink(ctx context.Context, tx pgx.Tx, id string) (bool, error) {
	exec := func(step, query string, args ...any) error {
		if _, err := tx.Exec(ctx, query, args...); err != nil {
			return fmt.Errorf("change tag assignments: %s %s: %w", step, id, err)
		}
		return nil
	}
	if op.assign {
		source := "manual"
		if op.agent {
			source = "agent_tool"
		}
		added, err := insertActivityTag(ctx, tx, id, op.tagID, source)
		if err != nil {
			return false, fmt.Errorf("change tag assignments: link %s: %w", id, err)
		}
		if op.agent && !added {
			return false, nil
		}
		if err := exec("clear removal", `DELETE FROM activity_tag_removals WHERE activity_id=$1 AND tag_id=$2`, id, op.tagID); err != nil {
			return false, err
		}
		return added, exec("update cache", `UPDATE activities SET tags = array_append(COALESCE(tags, '{}'), $2)
        WHERE id = $1 AND user_id = $3 AND NOT ($2 = ANY(COALESCE(tags, '{}')))`, id, op.name, op.userID)
	}
	var source string
	err := tx.QueryRow(ctx, `DELETE FROM activity_tags WHERE activity_id=$1 AND tag_id=$2 RETURNING assigned_by`, id, op.tagID).Scan(&source)
	removed := err == nil
	if !removed {
		if !errors.Is(err, pgx.ErrNoRows) {
			return false, fmt.Errorf("change tag assignments: delete %s: %w", id, err)
		}
		if op.agent {
			return false, nil
		}
	}
	if removed && shouldRecordTagRemoval(op.system, op.automation, source) {
		if err := exec("record removal", `INSERT INTO activity_tag_removals (activity_id,tag_id) VALUES ($1,$2) ON CONFLICT (activity_id,tag_id) DO NOTHING`, id, op.tagID); err != nil {
			return false, err
		}
	}
	return removed, exec("update cache", `UPDATE activities SET tags=array_remove(tags,$2)
        WHERE id=$1 AND user_id=$3 AND $2=ANY(COALESCE(tags,'{}'))`, id, op.name, op.userID)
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
