package database

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// DeleteTag deletes a custom tag in a transaction, stamps any referencing
// automation rules with an invalid_reference warning, and cleans activities.tags.
func (db *DB) DeleteTag(ctx context.Context, tagID, userID string) error {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("delete tag: begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	recheckUsers, err := deleteTagTx(ctx, tx, tagID, userID)
	if err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("delete tag: commit: %w", err)
	}
	db.StartQueuedRecompute(ctx, recheckUsers...)
	return nil
}

// DeleteTagTx deletes a custom tag inside the caller's transaction. Pass
// the returned accounts to StartQueuedRecompute only after committing.
func (db *DB) DeleteTagTx(ctx context.Context, tx pgx.Tx, tagID, userID string) ([]string, error) {
	return deleteTagTx(ctx, tx, tagID, userID)
}

func deleteTagTx(ctx context.Context, tx pgx.Tx, tagID, userID string) ([]string, error) {
	if err := LockUserTagAutomationLifecycleTx(ctx, tx, userID); err != nil {
		return nil, fmt.Errorf("delete tag: %w", err)
	}

	var tagName string
	var isSystem bool
	if err := tx.QueryRow(ctx,
		`SELECT name, is_system FROM tags WHERE id = $1 AND user_id = $2`,
		tagID, userID,
	).Scan(&tagName, &isSystem); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("delete tag: load tag: %w", err)
	}
	if isSystem {
		return nil, ErrSystemTagProtected
	}

	// Deadlock-free lock order: lock affected activities in deterministic PK order BEFORE tags.
	rows, err := tx.Query(ctx, `
		SELECT id::text FROM activities
		WHERE user_id = $1
		  AND ($2 = ANY(COALESCE(tags, '{}'))
		       OR id IN (SELECT activity_id FROM activity_tags WHERE tag_id = $3))
		ORDER BY id
		FOR NO KEY UPDATE`,
		userID, tagName, tagID,
	)
	if err != nil {
		return nil, fmt.Errorf("delete tag: lock affected activities: %w", err)
	}
	affected, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("delete tag: collect affected activities: %w", err)
	}

	if _, err := tx.Exec(ctx, `SELECT 1 FROM tags WHERE id = $1 AND user_id = $2 FOR UPDATE`, tagID, userID); err != nil {
		return nil, fmt.Errorf("delete tag: lock tag: %w", err)
	}

	// Flag rules that will lose a tag reference.
	ruleRefs, err := ListTagAutomationRuleRefsTx(ctx, tx, userID, tagID)
	if err != nil {
		return nil, fmt.Errorf("delete tag: list rule refs: %w", err)
	}
	if len(ruleRefs) > 0 {
		ruleIDs := make([]string, len(ruleRefs))
		for i, r := range ruleRefs {
			ruleIDs[i] = r.ID
		}
		if _, err := tx.Exec(ctx, `
			UPDATE automation_rules
			SET last_warning_at = NOW(),
			    last_warning_code = 'invalid_reference',
			    last_warning_message = 'Referenced tag was deleted'
			WHERE id = ANY($1::uuid[])
			  AND user_id = $2
			  AND COALESCE(last_warning_code, '') IN ('', 'invalid_reference')`,
			ruleIDs, userID,
		); err != nil {
			return nil, fmt.Errorf("delete tag: mark referencing rules: %w", err)
		}
	}

	result, err := tx.Exec(ctx,
		`DELETE FROM tags WHERE id = $1 AND user_id = $2`,
		tagID, userID,
	)
	if err != nil {
		return nil, fmt.Errorf("delete tag: %w", err)
	}
	if result.RowsAffected() == 0 {
		return nil, ErrNotFound
	}

	// Clean denormalized activities.tags cache inside watchValueCheckInputsOfTx
	// with skadia.tag_rename_in_progress saved and restored safely.
	recheckUsers, err := watchValueCheckInputsOfTx(ctx, tx, userID, affected, true, func() error {
		if len(affected) == 0 {
			return nil
		}
		var prevRename string
		if err := tx.QueryRow(ctx, `SELECT COALESCE(current_setting('skadia.tag_rename_in_progress', true), '')`).Scan(&prevRename); err != nil {
			return fmt.Errorf("delete tag: read rename gate: %w", err)
		}
		if _, err := tx.Exec(ctx, `SELECT set_config('skadia.tag_rename_in_progress', 'true', true)`); err != nil {
			return fmt.Errorf("delete tag: set rename gate: %w", err)
		}
		_, execErr := tx.Exec(ctx,
			`UPDATE activities SET tags = array_remove(tags, $1) WHERE user_id = $2 AND $1 = ANY(tags)`,
			tagName, userID,
		)
		_, restoreErr := tx.Exec(ctx, `SELECT set_config('skadia.tag_rename_in_progress', $1, true)`, prevRename)
		if execErr != nil {
			return fmt.Errorf("delete tag: clean activities.tags: %w", execErr)
		}
		if restoreErr != nil {
			return fmt.Errorf("delete tag: restore rename gate: %w", restoreErr)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return recheckUsers, nil
}

type TagDeleteImpact struct {
	ActivityAssignments int  `json:"activity_assignments"`
	HasZone             bool `json:"has_zone"`
	RouteLinks          int  `json:"route_links"`
	RemovalHistory      int  `json:"removal_history"`
	AutomationRuleRefs  int  `json:"automation_rule_refs"`
}

func (db *DB) GetTagDeleteImpact(ctx context.Context, userID, tagID string) (*TagDeleteImpact, error) {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("get tag delete impact: begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	var owned bool
	var impact TagDeleteImpact
	err = tx.QueryRow(ctx, `
		SELECT
			EXISTS (SELECT 1 FROM tags WHERE id = $1 AND user_id = $2) AS owned,
			(SELECT COUNT(*)
			 FROM activity_tags at
			 JOIN activities a ON a.id = at.activity_id AND a.user_id = $2
			 WHERE at.tag_id = $1) AS activity_assignments,
			EXISTS (
			 SELECT 1
			 FROM tag_zones tz
			 JOIN tags t ON t.id = tz.tag_id AND t.user_id = $2
			 WHERE tz.tag_id = $1
			) AS has_zone,
			(SELECT COUNT(*)
			 FROM route_tags rt
			 JOIN planned_routes pr ON pr.id = rt.route_id AND pr.user_id = $2
			 WHERE rt.tag_id = $1) AS route_links,
			(SELECT COUNT(*)
			 FROM activity_tag_removals atr
			 JOIN activities a ON a.id = atr.activity_id AND a.user_id = $2
			 WHERE atr.tag_id = $1) AS removal_history`,
		tagID, userID,
	).Scan(&owned, &impact.ActivityAssignments, &impact.HasZone, &impact.RouteLinks, &impact.RemovalHistory)
	if err != nil {
		return nil, fmt.Errorf("get tag delete impact: %w", err)
	}
	if !owned {
		return nil, ErrNotFound
	}
	refs, err := ListTagAutomationRuleRefsTx(ctx, tx, userID, tagID)
	if err != nil {
		return nil, fmt.Errorf("get tag delete impact: rule refs: %w", err)
	}
	impact.AutomationRuleRefs = len(refs)
	return &impact, nil
}

// DeleteOrphanTag removes a tag name from all activities.tags TEXT[] for a user.
// Used to clean up orphan tag names that have no corresponding tags table entry.
// Refuse a stale cleanup request once the name belongs to a real tag.
func (db *DB) DeleteOrphanTag(ctx context.Context, userID, tagName string) (int64, error) {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("delete orphan tag: begin: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := LockUserTagAutomationLifecycleTx(ctx, tx, userID); err != nil {
		return 0, fmt.Errorf("delete orphan tag: %w", err)
	}
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM tags WHERE user_id = $1 AND name = $2)`, userID, tagName).Scan(&exists); err != nil {
		return 0, fmt.Errorf("check orphan tag: %w", err)
	}
	if exists {
		return 0, ErrTagNameConflict
	}
	rows, err := tx.Query(ctx,
		`SELECT id::text FROM activities WHERE user_id = $1 AND $2 = ANY(tags) ORDER BY id FOR NO KEY UPDATE`, userID, tagName)
	if err != nil {
		return 0, fmt.Errorf("delete orphan tag: affected activities: %w", err)
	}
	affected, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, fmt.Errorf("delete orphan tag: affected activities: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		SELECT 1 FROM tags
		WHERE user_id = $1
		  AND is_system IS TRUE
		  AND system_code IN ('is_indoor', 'is_commute', 'is_virtual', 'is_electric')
		ORDER BY id
		FOR NO KEY UPDATE`, userID); err != nil {
		return 0, fmt.Errorf("delete orphan tag: lock modifier tags: %w", err)
	}
	var removed int64
	recheckUsers, err := watchValueCheckInputsOfTx(ctx, tx, userID, affected, true, func() error {
		result, err := tx.Exec(ctx, `
			UPDATE activities
			SET tags = array_remove(tags, $2)
			WHERE user_id = $1 AND $2 = ANY(tags)`,
			userID, tagName,
		)
		removed = result.RowsAffected()
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("delete orphan tag: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("delete orphan tag: commit: %w", err)
	}
	db.StartQueuedRecompute(ctx, recheckUsers...)
	return removed, nil
}
