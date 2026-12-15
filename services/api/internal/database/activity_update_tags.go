package database

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

type lockedActivityTag struct {
	id            string
	name          string
	isSystem      bool
	systemCode    string
	hasAutomation bool
}

// The array on the activity and the links in activity_tags must be
// derived from the same locked set. Triggers handle the modifier links.
type activityTagEdit struct {
	names                 []string
	desiredNonModifierIDs map[string]struct{}
	lockedByID            map[string]lockedActivityTag
}

func requestedTagNames(newTags []string) []string {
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

	return requested
}

func lockActivityTagEdit(ctx context.Context, tx pgx.Tx, id, userID string, newTags, currentTags []string) (*activityTagEdit, error) {
	requested := requestedTagNames(newTags)
	// After the lifecycle and activity locks, lock all requested, linked,
	// and modifier system tags in primary key order.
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
		return nil, fmt.Errorf("update activity: lock tags: %w", err)
	}
	lockedByID := make(map[string]lockedActivityTag)
	lockedByName := make(map[string]lockedActivityTag)
	for rows.Next() {
		var lt lockedActivityTag
		if err := rows.Scan(&lt.id, &lt.name, &lt.isSystem, &lt.systemCode, &lt.hasAutomation); err != nil {
			rows.Close()
			return nil, fmt.Errorf("update activity: scan locked tag: %w", err)
		}
		lockedByID[lt.id] = lt
		lockedByName[lt.name] = lt
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("update activity: iterate locked tags: %w", err)
	}

	existingRawTags := make(map[string]struct{}, len(currentTags))
	for _, cur := range currentTags {
		if cur != "" {
			existingRawTags[cur] = struct{}{}
		}
	}
	// Derive canonical activities.tags and non-modifier target IDs from
	// validated owned tags. Preserve unresolved legacy tag names that were
	// already on the activity until explicitly removed/repaired, while still
	// rejecting brand-new unknown raw tag names.
	canonicalNames := make([]string, 0, len(requested))
	desiredNonModifierIDs := make(map[string]struct{}, len(requested))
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
	return &activityTagEdit{
		names:                 canonicalNames,
		desiredNonModifierIDs: desiredNonModifierIDs,
		lockedByID:            lockedByID,
	}, nil
}

func (edit *activityTagEdit) syncLinks(ctx context.Context, tx pgx.Tx, id, userID string) error {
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
		if _, keep := edit.desiredNonModifierIDs[tagID]; !keep {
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
		lt := edit.lockedByID[tagID]
		if delErr == nil && shouldRecordTagRemoval(lt.isSystem, lt.hasAutomation, assignedBy) {
			if _, err := tx.Exec(ctx,
				`INSERT INTO activity_tag_removals (activity_id, tag_id) VALUES ($1, $2) ON CONFLICT (activity_id, tag_id) DO NOTHING`,
				id, tagID); err != nil {
				return fmt.Errorf("update activity: record tag removal: %w", err)
			}
		}
	}

	// Add links for newly added non-modifier owned tags and clear any prior removal record.
	for tagID := range edit.desiredNonModifierIDs {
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
	return nil
}
