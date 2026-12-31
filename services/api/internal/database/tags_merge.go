package database

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/tags"
)

// MergeTag merges sourceTagID into targetTagID in a single transaction.
// Returns the surviving (target) tag on success.
func (db *DB) MergeTag(ctx context.Context, targetTagID, sourceTagID, userID string) (*model.Tag, error) {
	res, err := db.MergeTagWithResult(ctx, targetTagID, sourceTagID, userID)
	if err != nil {
		return nil, err
	}
	return res.Tag, nil
}

// MergeTagWithResult merges sourceTagID into targetTagID in a single
// transaction and returns the surviving tag plus the complete pre-merge
// activity snapshots for unbounded post-commit side-effect reconciliation.
func (db *DB) MergeTagWithResult(ctx context.Context, targetTagID, sourceTagID, userID string) (*MergeTagResult, error) {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	res, err := mergeTagTx(ctx, tx, targetTagID, sourceTagID, userID)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit merge: %w", err)
	}
	db.StartQueuedRecompute(ctx, res.RecheckUsers...)
	return res, nil
}

// MergeTagTx is MergeTag in the caller's tx.
func (db *DB) MergeTagTx(ctx context.Context, tx pgx.Tx, targetTagID, sourceTagID, userID string) (*model.Tag, error) {
	res, err := mergeTagTx(ctx, tx, targetTagID, sourceTagID, userID)
	if err != nil {
		return nil, err
	}
	return res.Tag, nil
}

// MergeTagTxWithResult merges sourceTagID into targetTagID inside tx and
// returns the surviving tag plus the complete affected activity IDs, locked
// pre-merge snapshots, and queued-recheck users for post-commit reconciliation.
func (db *DB) MergeTagTxWithResult(ctx context.Context, tx pgx.Tx, targetTagID, sourceTagID, userID string) (*MergeTagResult, error) {
	return mergeTagTx(ctx, tx, targetTagID, sourceTagID, userID)
}

// mergeTagTx merges sourceTagID into targetTagID inside tx, returning the
// surviving tag, complete locked pre-merge activity snapshots, and recheck users.
func mergeTagTx(ctx context.Context, tx pgx.Tx, targetTagID, sourceTagID, userID string) (*MergeTagResult, error) {
	if err := LockUserTagAutomationLifecycleTx(ctx, tx, userID); err != nil {
		return nil, fmt.Errorf("merge tags: %w", err)
	}
	if targetTagID == sourceTagID {
		return nil, fmt.Errorf("target and source tag must differ")
	}

	// 1. Resolve metadata of both tags and verify ownership.
	var targetName, targetCategory, sourceName string
	var targetIsSystem, sourceIsSystem bool
	var targetSystemCode *string
	if err := tx.QueryRow(ctx,
		`SELECT name, is_system, category, system_code FROM tags WHERE id = $1 AND user_id = $2`,
		targetTagID, userID,
	).Scan(&targetName, &targetIsSystem, &targetCategory, &targetSystemCode); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("target tag not found")
		}
		return nil, fmt.Errorf("get target tag: %w", err)
	}
	if err := tx.QueryRow(ctx,
		`SELECT name, is_system FROM tags WHERE id = $1 AND user_id = $2`,
		sourceTagID, userID,
	).Scan(&sourceName, &sourceIsSystem); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("source tag not found")
		}
		return nil, fmt.Errorf("get source tag: %w", err)
	}

	// Block merge if source is a system tag.
	if sourceIsSystem {
		return nil, &TagMergeConflictError{Reason: "source_is_system"}
	}

	// 2. Lock ALL affected activities in deterministic PK order BEFORE locking
	//    tags or rewriting rules, capturing complete pre-merge snapshots.
	affected, beforeSnapshots, err := loadAndLockTagSnapshotsTx(ctx, tx, userID, sourceName, sourceTagID, nil)
	if err != nil {
		return nil, err
	}

	// Lock the complete set of user tags in deterministic PK order BEFORE
	// rewriting rules, modifying junctions, resyncing modifiers, or refreshing
	// has_automation so no subset-before-superset lock inversion can occur.
	if _, err := tx.Exec(ctx,
		`SELECT 1 FROM tags WHERE user_id = $1 ORDER BY id FOR UPDATE`,
		userID,
	); err != nil {
		return nil, fmt.Errorf("merge tags: lock tags: %w", err)
	}

	// 3. Rewrite and validate referencing automation rules atomically.
	_, rewrittenRules, conflicts, err := planMergeTagRulesTx(ctx, tx, userID, sourceTagID, targetTagID, targetIsSystem, targetCategory, true)
	if err != nil {
		return nil, fmt.Errorf("merge tags: plan rules: %w", err)
	}
	if len(conflicts) > 0 {
		return nil, &TagMergeConflictError{
			Reason:           "rule_conflict",
			ConflictingRules: conflicts,
		}
	}
	for _, rw := range rewrittenRules {
		r := rw.rule
		if _, err := tx.Exec(ctx, `
			UPDATE automation_rules
			SET conditions = $1,
			    condition_groups = $2,
			    actions = $3,
			    branches = $4, version = version + 1, updated_at = NOW()
			WHERE id = $5 AND user_id = $6`,
			r.Conditions, r.ConditionGroups, r.Actions, r.Branches, r.ID, userID,
		); err != nil {
			return nil, fmt.Errorf("merge tags: rewrite rule %s: %w", r.ID, err)
		}
	}

	targetCode := ""
	if targetIsSystem && targetSystemCode != nil {
		targetCode = *targetSystemCode
	}
	targetIsModifier := IsSystemModifierCode(targetCode)

	// 4. Move activity links and denormalized tag cache under check-input watch.
	recheckUsers, err := watchValueCheckInputsOfTx(ctx, tx, userID, affected, true, func() error {
		return mergeTagActivitiesTx(ctx, tx, targetTagID, sourceTagID, targetName, sourceName, targetCode, userID, affected)
	})
	if err != nil {
		return nil, err
	}

	// 5a. Reconcile activity_tag_removals atomically with active-assignment precedence:
	//     an active target assignment always wins over removal history (no simultaneous
	//     assigned + removed state for either source->target or target->source conflict).
	if _, err := tx.Exec(ctx, `
		DELETE FROM activity_tag_removals atr
		WHERE atr.tag_id = $1
		  AND EXISTS (
		      SELECT 1 FROM activity_tags atg
		      WHERE atg.activity_id = atr.activity_id AND atg.tag_id = $1
		  )`,
		targetTagID,
	); err != nil {
		return nil, fmt.Errorf("clear conflicting target removals: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO activity_tag_removals (activity_id, tag_id, removed_at)
		SELECT atr.activity_id, $1, atr.removed_at
		FROM activity_tag_removals atr
		JOIN activities a ON a.id = atr.activity_id AND a.user_id = $3
		WHERE atr.tag_id = $2
		  AND NOT EXISTS (
		      SELECT 1 FROM activity_tags atg
		      WHERE atg.activity_id = atr.activity_id AND atg.tag_id = $1
		  )
		ON CONFLICT (activity_id, tag_id) DO NOTHING`,
		targetTagID, sourceTagID, userID,
	); err != nil {
		return nil, fmt.Errorf("migrate removals: %w", err)
	}
	if _, err := tx.Exec(ctx,
		`DELETE FROM activity_tag_removals WHERE tag_id = $1`, sourceTagID,
	); err != nil {
		return nil, fmt.Errorf("delete stale removals: %w", err)
	}

	// 5b. Migrate route_tags before deleting source tag.
	if _, err := tx.Exec(ctx, `
		INSERT INTO route_tags (route_id, tag_id)
		SELECT rt.route_id, $1
		FROM route_tags rt
		JOIN planned_routes pr ON pr.id = rt.route_id AND pr.user_id = $3
		WHERE rt.tag_id = $2
		ON CONFLICT (route_id, tag_id) DO NOTHING`,
		targetTagID, sourceTagID, userID,
	); err != nil {
		return nil, fmt.Errorf("migrate route_tags: %w", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM route_tags WHERE tag_id = $1`, sourceTagID); err != nil {
		return nil, fmt.Errorf("delete source route_tags: %w", err)
	}

	// 5c. Migrate tag_zones if target has none (preserve target zone if it already exists).
	if _, err := tx.Exec(ctx, `
		UPDATE tag_zones
		SET tag_id = $1, updated_at = NOW()
		WHERE tag_id = $2
		  AND NOT EXISTS (SELECT 1 FROM tag_zones WHERE tag_id = $1)`,
		targetTagID, sourceTagID,
	); err != nil {
		return nil, fmt.Errorf("migrate tag_zones: %w", err)
	}

	// 5d. Delete the source tag.
	if _, err := tx.Exec(ctx,
		`DELETE FROM tags WHERE id = $1 AND user_id = $2`,
		sourceTagID, userID,
	); err != nil {
		return nil, fmt.Errorf("delete source tag: %w", err)
	}

	// 5e. Recompute has_automation so targetTag reflects any rewritten rules immediately.
	if err := RefreshTagAutomationTx(ctx, tx, userID); err != nil {
		return nil, fmt.Errorf("merge tags: refresh automation state: %w", err)
	}

	// 6. Return the surviving target tag (with refreshed has_automation).
	t, err := scanTag(tx.QueryRow(ctx,
		`SELECT `+tagSelectCols+` FROM tags WHERE id = $1`,
		targetTagID,
	))
	if err != nil {
		return nil, fmt.Errorf("get merged tag: %w", err)
	}

	return &MergeTagResult{
		Tag:              &t,
		AffectedIDs:      affected,
		BeforeSnapshots:  beforeSnapshots,
		TargetIsModifier: targetIsModifier,
		RecheckUsers:     recheckUsers,
	}, nil
}

// mergeTagActivitiesTx moves the source tag's activity links and tag-cache
// entries to the target tag. When the target is a system modifier tag, respects
// modifier constraints (such as cycling-only E-Bike) and finishes with
// skadia_resync_system_modifier_tags on all affected activities. For ordinary
// targets, derives both activity_tags and activities.tags canonically for every
// affected activity (repairing both array-only and junction-only drift).
func mergeTagActivitiesTx(ctx context.Context, tx pgx.Tx, targetTagID, sourceTagID, targetName, sourceName, targetSystemCode, userID string, affected []string) error {
	if sync, isModifier := tags.SystemTagSyncByModifierKey(targetSystemCode); isModifier {
		// Remove source tag from activities.tags and activity_tags for all affected rows.
		if _, err := tx.Exec(ctx,
			`DELETE FROM activity_tags WHERE tag_id = $1`,
			sourceTagID,
		); err != nil {
			return fmt.Errorf("delete source activity_tags: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			UPDATE activities
			SET tags = array_remove(tags, $1::text)
			WHERE user_id = $2 AND $1 = ANY(tags)`,
			sourceName, userID,
		); err != nil {
			return fmt.Errorf("remove source tag from activities.tags: %w", err)
		}
		if len(affected) > 0 {
			col, ok := ModifierKey(sync.ModifierKey).Column()
			if !ok {
				return fmt.Errorf("unknown modifier column %q", sync.ModifierKey)
			}
			// Apply modifier flag only to eligible activities (e.g. cycling-only for E-Bike).
			var changed []string
			if err := tx.QueryRow(ctx, fmt.Sprintf(`WITH flagged AS (
					UPDATE activities SET %s = true
					WHERE id = ANY($1::uuid[]) AND user_id = $2 AND ($3 = '' OR sport_type = $3) RETURNING id)
				SELECT ARRAY(SELECT id::text FROM flagged)`, col), affected, userID, sync.OnlySportType).Scan(&changed); err != nil {
				return fmt.Errorf("merge tags: set modifier %s: %w", col, err)
			}
			// The user assigns the modifier with the merge.
			if _, err := dbaccount.FollowUp(ctx, tx, func(ctx context.Context) error {
				return MarkManualFieldsTx(ctx, tx, userID, changed, []string{col})
			}); err != nil {
				return fmt.Errorf("merge tags: %w", err)
			}
			if _, err := tx.Exec(ctx, `SELECT * FROM skadia_resync_system_modifier_tags($1::uuid[])`, affected); err != nil {
				return fmt.Errorf("merge tags: resync modifier tags: %w", err)
			}
		}
		return nil
	}

	// Non-modifier target tag:
	// 1. Move existing source activity_tags rows where target is not yet linked.
	if _, err := tx.Exec(ctx, `
		UPDATE activity_tags
		SET tag_id = $1
		WHERE tag_id = $2
		  AND activity_id NOT IN (
		      SELECT activity_id FROM activity_tags WHERE tag_id = $1
		  )`,
		targetTagID, sourceTagID,
	); err != nil {
		return fmt.Errorf("migrate activity_tags: %w", err)
	}
	if _, err := tx.Exec(ctx,
		`DELETE FROM activity_tags WHERE tag_id = $1`,
		sourceTagID,
	); err != nil {
		return fmt.Errorf("delete orphan activity_tags: %w", err)
	}

	// 2. Materialize target junction for any affected activity that only had
	//    sourceName in activities.tags (repairs legacy array-only drift).
	if len(affected) > 0 {
		if _, err := tx.Exec(ctx, `
			INSERT INTO activity_tags (activity_id, tag_id, assigned_by)
			SELECT a.id, $1, 'manual'
			FROM activities a
			WHERE a.id = ANY($2::uuid[]) AND a.user_id = $3
			ON CONFLICT (activity_id, tag_id) DO NOTHING`,
			targetTagID, affected, userID,
		); err != nil {
			return fmt.Errorf("materialize merged activity_tags: %w", err)
		}

		// 3. Canonically synchronize activities.tags for ALL affected activities
		//    (removing sourceName and ensuring targetName is present, repairing
		//    both array-only and junction-only drift).
		if _, err := tx.Exec(ctx, `
			UPDATE activities
			SET tags = CASE
				WHEN $2 = ANY(array_remove(COALESCE(tags, '{}'), $1::text))
					THEN array_remove(COALESCE(tags, '{}'), $1::text)
				ELSE array_append(array_remove(COALESCE(tags, '{}'), $1::text), $2::text)
			END
			WHERE id = ANY($3::uuid[]) AND user_id = $4`,
			sourceName, targetName, affected, userID,
		); err != nil {
			return fmt.Errorf("update activities.tags canonically: %w", err)
		}
	}
	return nil
}
