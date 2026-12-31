package database

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

// lockTagWithModifiersTx locks tagID together with all 4 registry-backed system
// modifier tags for userID in ONE deterministic PK-ordered query
// (ORDER BY id FOR NO KEY UPDATE) so no transaction can ever lock a subset of
// tags before a trigger or resync locks the modifier superset.
func lockTagWithModifiersTx(ctx context.Context, tx pgx.Tx, tagID, userID string) (name string, isSystem bool, systemCode string, hasAutomation bool, err error) {
	rows, err := tx.Query(ctx, `
		SELECT id::text, name, is_system, COALESCE(system_code, ''), has_automation
		FROM tags
		WHERE user_id = $1
		  AND (
		      id = $2
		      OR (is_system IS TRUE AND system_code IN ('is_indoor', 'is_commute', 'is_virtual', 'is_electric'))
		  )
		ORDER BY id
		FOR NO KEY UPDATE`,
		userID, tagID,
	)
	if err != nil {
		return "", false, "", false, err
	}
	defer rows.Close()
	found := false
	for rows.Next() {
		var id, n, code string
		var sys, hasAuto bool
		if scanErr := rows.Scan(&id, &n, &sys, &code, &hasAuto); scanErr != nil {
			return "", false, "", false, scanErr
		}
		if strings.EqualFold(id, tagID) {
			name, isSystem, systemCode, hasAutomation = n, sys, code, hasAuto
			found = true
		}
	}
	if err := rows.Err(); err != nil {
		return "", false, "", false, err
	}
	if !found {
		return "", false, "", false, pgx.ErrNoRows
	}
	return name, isSystem, systemCode, hasAutomation, nil
}

// matchSystemModifierTagSync returns the registry entry whose SystemTagName
// equals tagName (case-sensitive — the registry intentionally pins exact
// strings like "E-Bike" / "virtuell"). The boolean is false when no entry
// matches.
func matchSystemModifierTagSync(tagName string) (systemModifierTagSync, bool) {
	if tagName == "" {
		return systemModifierTagSync{}, false
	}
	for _, sync := range systemModifierTagSyncs() {
		if sync.SystemTagName == tagName {
			return sync, true
		}
	}
	return systemModifierTagSync{}, false
}

// filterActivitiesForModifierAssign drops activities whose sport_type does
// not match an OnlySportType-restricted modifier (currently cycling-only
// E-Bike). For unrestricted modifiers (Indoor / Pendeln / virtuell) this
// returns owned unchanged.
func filterActivitiesForModifierAssign(owned []string, sportByID map[string]string, onlySportType string) []string {
	if onlySportType == "" {
		return owned
	}
	out := make([]string, 0, len(owned))
	for _, id := range owned {
		if sportByID[id] == onlySportType {
			out = append(out, id)
		}
	}
	return out
}

// ModifierKey identifies one of the four registry-backed system modifier
// columns on activities. Using a typed constant prevents string-typo bugs
// at the API surface.
type ModifierKey string

const (
	ModifierIndoor   ModifierKey = "is_indoor"
	ModifierCommute  ModifierKey = "is_commute"
	ModifierVirtual  ModifierKey = "is_virtual"
	ModifierElectric ModifierKey = "is_electric"
)

// Column returns the activities-table column name for this modifier key.
// The constant value is the column name verbatim. The indirection localizes
// the validation (which keys are recognized) to one place; it does NOT
// decouple the constant value from the column name.
func (k ModifierKey) Column() (string, bool) {
	switch k {
	case ModifierIndoor, ModifierCommute, ModifierVirtual, ModifierElectric:
		return string(k), true
	}
	return "", false
}

type modifierResyncCounts struct {
	junctionsInserted int
	junctionsDeleted  int
	tagsPromoted      int
	removalsDropped   int
	systemTagsSeeded  int
}

// applyModifierFlagToActivities flips a modifier column to value on the
// locked, owned, sport-filtered activity IDs inside tx (with ownership and
// sport_type enforced in the UPDATE predicate as well), then runs
// skadia_resync_system_modifier_tags on ONLY the actually matched activity IDs.
//
// Callers must already hold LockUserTagAutomationLifecycleTx(userID) and
// FOR NO KEY UPDATE locks on activityIDs in deterministic PK order.
func (db *DB) applyModifierFlagToActivities(
	ctx context.Context,
	tx pgx.Tx,
	userID string,
	activityIDs []string,
	key ModifierKey,
	onlySportType string,
	value bool,
) ([]string, []string, *modifierResyncCounts, error) {
	column, ok := key.Column()
	if !ok {
		return nil, nil, nil, fmt.Errorf("apply modifier flag: unknown modifier key %q", key)
	}

	// Level 3: lock all 4 modifier system tags in deterministic PK order BEFORE
	// setting the skip gate and running resync.
	if _, err := tx.Exec(ctx, `
		SELECT 1 FROM tags
		WHERE user_id = $1
		  AND is_system IS TRUE
		  AND system_code IN ('is_indoor', 'is_commute', 'is_virtual', 'is_electric')
		ORDER BY id
		FOR NO KEY UPDATE`,
		userID,
	); err != nil {
		return nil, nil, nil, fmt.Errorf("lock modifier tags: %w", err)
	}

	if err := dbaccount.SetLocal(ctx, tx, "skadia.skip_system_modifier_tag_sync", "true"); err != nil {
		return nil, nil, nil, fmt.Errorf("set skip flag: %w", err)
	}

	matchedSet := make(map[string]struct{}, len(activityIDs))
	recheckUsers, err := watchValueCheckInputsOfTx(ctx, tx, userID, activityIDs, true, func() error {
		var (
			rows pgx.Rows
			qErr error
		)
		if onlySportType != "" {
			query := fmt.Sprintf(
				`UPDATE activities SET %s = $1 WHERE id = ANY($2::uuid[]) AND user_id = $3 AND sport_type = $4 RETURNING id::text`,
				column,
			)
			rows, qErr = tx.Query(ctx, query, value, activityIDs, userID, onlySportType)
		} else {
			query := fmt.Sprintf(
				`UPDATE activities SET %s = $1 WHERE id = ANY($2::uuid[]) AND user_id = $3 RETURNING id::text`,
				column,
			)
			rows, qErr = tx.Query(ctx, query, value, activityIDs, userID)
		}
		if qErr != nil {
			return fmt.Errorf("update modifier column %s: %w", column, qErr)
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if scanErr := rows.Scan(&id); scanErr != nil {
				return fmt.Errorf("scan updated activity %s: %w", column, scanErr)
			}
			matchedSet[id] = struct{}{}
		}
		return rows.Err()
	})
	if err != nil {
		return nil, nil, nil, err
	}

	accepted := make([]string, 0, len(matchedSet))
	for _, id := range activityIDs {
		if _, ok := matchedSet[id]; ok {
			accepted = append(accepted, id)
		}
	}
	if len(accepted) == 0 {
		return nil, recheckUsers, nil, nil
	}
	// Only the user's own tag assignments come here.
	if err := MarkManualFieldsTx(ctx, tx, userID, accepted, []string{column}); err != nil {
		return nil, nil, nil, err
	}

	var counts modifierResyncCounts
	if err := tx.QueryRow(ctx,
		`SELECT junctions_inserted, junctions_deleted, tags_promoted, removals_dropped, system_tags_seeded
		 FROM skadia_resync_system_modifier_tags($1::uuid[])`,
		accepted,
	).Scan(
		&counts.junctionsInserted,
		&counts.junctionsDeleted,
		&counts.tagsPromoted,
		&counts.removalsDropped,
		&counts.systemTagsSeeded,
	); err != nil {
		return nil, nil, nil, fmt.Errorf("resync: %w", err)
	}
	return accepted, recheckUsers, &counts, nil
}
