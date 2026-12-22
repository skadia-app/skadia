package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	gearpkg "github.com/skadia-app/skadia/services/api/internal/gear"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

// SetPrimaryGearForActivityTx upserts the primary activity_gear_assignments row
// for activityID to point at gearID. The activity's user_id is read from the
// activities table (never from caller input) so the multi-user invariant holds:
// the activity_gear_assignments_user_match trigger requires
// aga.user_id = activities.user_id = gear.user_id.
//
// If a primary aga row already exists for the activity, it is updated in place
// (gear_id, source, updated_at). Otherwise a new row is inserted. The partial
// unique index idx_activity_gear_assignments_one_primary on
// (activity_id) WHERE role_key='primary' enforces single-primary semantics.
//
// Caller-supplied source must be one of: 'user', 'rule', 'import', 'legacy',
// 'fusion'. Use 'user' for direct UI assignments, 'rule' for automation,
// 'fusion' for fusion-merge gear inheritance, 'import' for GDPR import.
//
// gearID must be a non-empty UUID string. Use ClearPrimaryGearForActivityTx
// to remove the primary assignment.
func SetPrimaryGearForActivityTx(ctx context.Context, q Querier, activityID, gearID, source string) error {
	if gearID == "" {
		return fmt.Errorf("SetPrimaryGearForActivityTx: gearID must not be empty")
	}
	if source == "" {
		source = "user"
	}
	_, err := q.Exec(ctx, `
		INSERT INTO activity_gear_assignments
			(id, user_id, activity_id, gear_id, role_key, source, quantity)
		SELECT gen_random_uuid(), a.user_id, a.id, $2::uuid, 'primary', $3, 1
		FROM activities a
		WHERE a.id = $1::uuid
		ON CONFLICT (activity_id) WHERE role_key = 'primary'
		DO UPDATE SET
			gear_id    = EXCLUDED.gear_id,
			source     = EXCLUDED.source,
			updated_at = now()
	`, activityID, gearID, source)
	if err != nil {
		return fmt.Errorf("set primary gear assignment: %w", err)
	}
	return nil
}

// ClearPrimaryGearForActivityTx removes the primary activity_gear_assignments
// row for the given activity. No-op when none exists.
func ClearPrimaryGearForActivityTx(ctx context.Context, q Querier, activityID string) error {
	_, err := q.Exec(ctx, `
		DELETE FROM activity_gear_assignments
		 WHERE activity_id = $1::uuid AND role_key = 'primary'
	`, activityID)
	if err != nil {
		return fmt.Errorf("clear primary gear assignment: %w", err)
	}
	return nil
}

// SetPrimaryGearForActivityIfUnsetTx upserts primary aga only when no primary
// row currently exists. Used by automation rules so manual assignments are not
// overwritten by rule-driven defaults.
func SetPrimaryGearForActivityIfUnsetTx(ctx context.Context, q Querier, activityID, gearID, source string) error {
	var owner string
	if err := q.QueryRow(ctx, `SELECT user_id::text FROM activities WHERE id=$1 FOR UPDATE`, activityID).Scan(&owner); err != nil {
		return fmt.Errorf("lock activity for default gear: %w", err)
	}
	_, _, err := setAutomaticPrimaryGear(ctx, q, activityID, owner, gearID, source, true)
	return err
}

// protectedPrimaryGearSources lists activity_gear_assignments.source values
// that automated rule or import writes must not overwrite or clear:
//   - "user": explicit manual assignment in the UI.
//   - "fusion": primary gear explicitly chosen or inherited during activity fusion.
var protectedPrimaryGearSources = []string{"user", "fusion"}

// ProtectedPrimaryGearSources returns a copy of the primary gear assignment
// sources that automated rules and imports must not overwrite or clear.
func ProtectedPrimaryGearSources() []string {
	return slices.Clone(protectedPrimaryGearSources)
}

// IsProtectedPrimaryGearSource reports whether an existing primary
// activity_gear_assignments.source must be preserved against automated writes.
func IsProtectedPrimaryGearSource(source string) bool {
	return slices.Contains(protectedPrimaryGearSources, source)
}

// SetPrimaryGearForActivityRespectingUserTx upserts the rule-driven primary
// gear for the user's activity without overwriting a protected primary
// assignment (source in ProtectedPrimaryGearSources: 'user' or 'fusion').
// The target gear must belong to the activity owner. changed is true only when
// a row was inserted or updated; oldGearID is the previous primary gear (""
// when none existed).
func SetPrimaryGearForActivityRespectingUserTx(ctx context.Context, q Querier, activityID, userID, gearID, source string) (changed bool, oldGearID string, err error) {
	return setAutomaticPrimaryGear(ctx, q, activityID, userID, gearID, source, false)
}

// Imported gear is optional. Roll back only the automatic assignment change
// on conflicting usage evidence; keep the outer import's gear registration.
func setImportPrimaryGear(ctx context.Context, tx pgx.Tx, userID, activityID, gearID, source string) (bool, error) {
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = savepoint.Rollback(ctx) }()
	changed, _, err := SetPrimaryGearForActivityRespectingUserTx(ctx, savepoint, activityID, userID, gearID, source)
	if err != nil {
		conflict, ok := errors.AsType[*GearAssignmentConflict](err)
		if !ok {
			return false, err
		}
		if err := savepoint.Rollback(ctx); err != nil {
			return false, fmt.Errorf("roll back conflicting import gear: %w", err)
		}
		slog.WarnContext(ctx, "skipped conflicting automatic gear assignment during import",
			"activity_id", activityID, "field", conflict.Field, "source", source)
		return false, nil
	}
	if err := savepoint.Commit(ctx); err != nil {
		return false, err
	}
	return changed, nil
}

// linkImportedGearTx links the gear an import resolved for one activity and
// reports whether any assignment changed. Callers hold the activity and gear
// locks, so items deleted since the import read them drop out before the
// primary item is chosen for the stored sport. That is the file's sport, or the
// one the user set. A protected primary gear stays; the import then lists its
// own best match next to it like the other items, unless it knows only one
// item. Existing assignments are reused, so usage counts each item once.
// Items the user took off the activity stay away. If the best match is one of
// them, only a comparable item takes its place, so a helmet does not become
// the primary gear of a ride without its bike.
func linkImportedGearTx(ctx context.Context, tx pgx.Tx, userID, activityID string, gearIDs []string) (changed bool, err error) {
	items, removed, err := importedGearCandidates(ctx, tx, userID, activityID, gearIDs)
	if err != nil {
		return false, err
	}
	isRemoved := func(item gearpkg.PrimaryCandidate) bool { return slices.Contains(removed, item.ID) }
	available := slices.DeleteFunc(slices.Clone(items), isRemoved)
	if len(available) == 0 {
		return false, nil
	}
	// Count resolved items before removals; exclusions must not turn a
	// multi-item import into a single-item primary replacement.
	if len(items) == 1 {
		return setImportPrimaryGear(ctx, tx, userID, activityID, available[0].ID, "import")
	}
	var sportType, subType string
	var modifiers sport.ModifierValues
	if err := tx.QueryRow(ctx, `
		SELECT COALESCE(sport_type,''), COALESCE(sub_type,''), COALESCE(is_electric,false),
		       COALESCE(is_indoor,false), COALESCE(is_virtual,false)
		  FROM activities WHERE id=$1 AND user_id=$2`, activityID, userID).
		Scan(&sportType, &subType, &modifiers.IsElectric, &modifiers.IsIndoor, &modifiers.IsVirtual); err != nil {
		return false, fmt.Errorf("load activity sport for imported gear: %w", err)
	}
	candidates := available
	if best := items[gearpkg.SelectPrimary(items, sportType, subType, modifiers)]; isRemoved(best) {
		candidates = slices.DeleteFunc(slices.Clone(available), func(item gearpkg.PrimaryCandidate) bool {
			return !canReplacePrimaryGear(best.Type, item.Type)
		})
	}
	if len(candidates) > 0 {
		primary := candidates[gearpkg.SelectPrimary(candidates, sportType, subType, modifiers)]
		if changed, err = setImportPrimaryGear(ctx, tx, userID, activityID, primary.ID, "import"); err != nil {
			return false, err
		}
	}
	for _, item := range available {
		_, added, err := addSecondaryGearTx(ctx, tx, userID, activityID, item.ID, secondaryActivityGearRole(item.Type), "import", false)
		if err != nil {
			return false, fmt.Errorf("add imported gear: %w", err)
		}
		changed = changed || added
	}
	return changed, nil
}

// canReplacePrimaryGear reports whether an item of another type can take the
// place of a removed primary item. Both need the same usual role. Roles other
// than primary cover unlike gear such as shoes and helmets, so these items
// must also belong to the same family of types.
func canReplacePrimaryGear(removedType, otherType string) bool {
	role := defaultActivityGearRole(removedType)
	if role != defaultActivityGearRole(otherType) {
		return false
	}
	return role == "primary" || gearpkg.Schema.GearTypeRoot(removedType) == gearpkg.Schema.GearTypeRoot(otherType)
}

// importedGearCandidates loads the user's still existing items in the given
// order. removed names those the user took off the activity.
func importedGearCandidates(ctx context.Context, tx pgx.Tx, userID, activityID string, gearIDs []string) (items []gearpkg.PrimaryCandidate, removed []string, err error) {
	if len(gearIDs) == 0 {
		return nil, nil, nil
	}
	rows, err := tx.Query(ctx, `SELECT id::text, type, applicable_sport_predicates, modifiers,
		       EXISTS (SELECT FROM activity_gear_removals WHERE activity_id=$3 AND gear_id=g.id)
		FROM gear g WHERE user_id=$1 AND id=ANY($2::uuid[])
		ORDER BY array_position($2::uuid[], id)`, userID, gearIDs, activityID)
	if err != nil {
		return nil, nil, fmt.Errorf("load imported gear: %w", err)
	}
	items, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (gearpkg.PrimaryCandidate, error) {
		var item gearpkg.PrimaryCandidate
		var stored []gearpkg.GearDefaultPredicate
		var modifiers map[string]any
		var isRemoved bool
		err := row.Scan(&item.ID, &item.Type, &stored, &modifiers, &isRemoved)
		if isRemoved {
			removed = append(removed, item.ID)
		}
		item.SportPredicates = gearpkg.EffectiveSportPredicates(stored, item.Type, modifiers)
		return item, err
	})
	if err != nil {
		return nil, nil, fmt.Errorf("load imported gear: %w", err)
	}
	return items, removed, nil
}

// RecordingGearAssigned reports whether any gear is linked to a multisport
// recording as a whole, and whether any is linked to one of its legs.
func (db *DB) RecordingGearAssigned(ctx context.Context, userID, parentID string) (recording, legs bool, err error) {
	err = db.Pool.QueryRow(ctx, `
		SELECT COALESCE(bool_or(a.id = $2), false), COALESCE(bool_or(a.parent_id = $2), false)
		  FROM activity_gear_assignments g JOIN activities a ON a.id = g.activity_id
		 WHERE g.user_id = $1 AND a.user_id = $1 AND (a.id = $2 OR a.parent_id = $2)`,
		userID, parentID).Scan(&recording, &legs)
	if err != nil {
		return false, false, fmt.Errorf("check recording gear: %w", err)
	}
	return recording, legs, nil
}

// BackfillActivityGear links imported gear to an activity without any gear
// and refreshes usage without delivering rules. The activity is locked before
// the callback, whose own statement therefore sees assignments committed while
// waiting. Multisport recordings stay as they are, and so do their legs when
// the recording as a whole already has gear.
func (db *DB) BackfillActivityGear(ctx context.Context, userID, activityID string, gearIDs []string) (bool, error) {
	if len(gearIDs) == 0 {
		return false, nil
	}
	linked := false
	err := db.changeAndRefreshKnownUsage(ctx, userID, activityID, gearIDs, false, func(tx pgx.Tx) (bool, error) {
		var eligible bool
		err := tx.QueryRow(ctx, `
			SELECT sport_type IS DISTINCT FROM 'multisport'
			       AND NOT EXISTS (SELECT FROM activity_gear_assignments WHERE activity_id IN (a.id, a.parent_id))
			  FROM activities a WHERE a.id=$1 AND a.user_id=$2`, activityID, userID).Scan(&eligible)
		if err != nil {
			return false, fmt.Errorf("check activity for gear backfill: %w", err)
		}
		if !eligible {
			return false, nil
		}
		// The assignment trigger clears the unavailable gear source with the
		// primary write. A failed usage refresh rolls that back as well.
		linked, err = linkImportedGearTx(ctx, tx, userID, activityID, gearIDs)
		return linked, err
	})
	return linked && err == nil, err
}

func setAutomaticPrimaryGear(ctx context.Context, q Querier, activityID, userID, gearID, source string, onlyIfUnset bool) (changed bool, oldGearID string, err error) {
	if gearID == "" {
		return false, "", fmt.Errorf("SetPrimaryGearForActivityRespectingUserTx: gearID must not be empty")
	}
	if source == "" {
		source = "rule"
	}
	// The importer and rule engine hold the activity lock. Keep the target
	// row (including its usage overrides) if the item is already assigned.
	var primaryID, primaryType, existingSource string
	err = q.QueryRow(ctx, `
		SELECT a.id::text, a.gear_id::text, g.type, a.source
		FROM activity_gear_assignments a JOIN gear g ON g.id=a.gear_id AND g.user_id=a.user_id
		WHERE a.activity_id=$1 AND a.user_id=$2 AND a.role_key='primary'
		FOR UPDATE OF a`, activityID, userID).Scan(&primaryID, &oldGearID, &primaryType, &existingSource)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, "", fmt.Errorf("read primary gear assignment: %w", err)
	}
	if IsProtectedPrimaryGearSource(existingSource) || (onlyIfUnset && primaryID != "") {
		return false, oldGearID, nil
	}
	var targetID, targetSource string
	err = q.QueryRow(ctx, `
		SELECT id::text, source FROM activity_gear_assignments
		WHERE activity_id=$1 AND user_id=$2 AND gear_id=$3 AND role_key <> 'primary'
		ORDER BY (source=ANY($4::text[])) DESC, created_at, id LIMIT 1 FOR UPDATE`, activityID, userID, gearID, protectedPrimaryGearSources).Scan(&targetID, &targetSource)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, oldGearID, fmt.Errorf("read secondary assignment: %w", err)
	}
	if IsProtectedPrimaryGearSource(targetSource) {
		return false, oldGearID, nil
	}
	if strings.EqualFold(oldGearID, gearID) {
		if targetID == "" {
			return false, oldGearID, nil
		}
		return true, oldGearID, mergeGearAssignmentsTx(ctx, q, userID, activityID, gearID, primaryID)
	}
	if targetID != "" && primaryID != "" {
		demoted, err := tryAutomaticGearDemotion(ctx, q, userID, activityID, primaryID, oldGearID, primaryType)
		if err != nil || !demoted {
			return false, oldGearID, err
		}
	}
	if targetID != "" {
		return true, oldGearID, promoteGearAssignmentTx(ctx, q, userID, activityID, gearID, targetID, source)
	}
	ct, err := q.Exec(ctx, `
		INSERT INTO activity_gear_assignments
			(id, user_id, activity_id, gear_id, role_key, source, quantity)
		SELECT gen_random_uuid(), a.user_id, a.id, $3::uuid, 'primary', $4, 1
		FROM activities a
		WHERE a.id = $1::uuid AND a.user_id = $2::uuid
		  AND EXISTS (SELECT 1 FROM gear g WHERE g.id = $3::uuid AND g.user_id = a.user_id)
		ON CONFLICT (activity_id) WHERE role_key = 'primary'
		DO UPDATE SET
			id         = EXCLUDED.id,
			created_at = EXCLUDED.created_at,
			gear_id    = EXCLUDED.gear_id,
			source     = EXCLUDED.source,
			slot_key = NULL, quantity = 1, attributes = '{}', start_offset_s = NULL, end_offset_s = NULL,
			distance_m_override = NULL, moving_time_s_override = NULL,
			updated_at = now()
		WHERE NOT (activity_gear_assignments.source = ANY($5::text[]))`,
		activityID, userID, gearID, source, protectedPrimaryGearSources)
	if err != nil {
		return false, oldGearID, fmt.Errorf("set primary gear assignment: %w", err)
	}
	return ct.RowsAffected() > 0, oldGearID, nil
}

func tryAutomaticGearDemotion(ctx context.Context, q Querier, userID, activityID, primaryID, oldGearID, primaryType string) (bool, error) {
	// Demotion can retain one protected secondary role. Never choose
	// between multiple protected roles on the user's behalf.
	var multipleProtected bool
	err := q.QueryRow(ctx, `SELECT count(*) > 1 FROM activity_gear_assignments
			WHERE activity_id=$1 AND user_id=$2 AND gear_id=$3 AND role_key <> 'primary'
			AND source=ANY($4::text[])`, activityID, userID, oldGearID, protectedPrimaryGearSources).Scan(&multipleProtected)
	if err != nil {
		return false, fmt.Errorf("check protected secondary roles: %w", err)
	}
	if multipleProtected {
		return false, nil
	}
	err = demotePrimaryGearTx(ctx, q, userID, activityID, primaryID, oldGearID, primaryType, "")
	return err == nil, err
}

// ClearPrimaryGearForActivityRespectingUserTx removes a non-protected primary
// gear assignment of the user's activity. Protected rows (source in
// ProtectedPrimaryGearSources: 'user' or 'fusion') stay.
func ClearPrimaryGearForActivityRespectingUserTx(ctx context.Context, q Querier, activityID, userID string) (changed bool, oldGearID string, err error) {
	err = q.QueryRow(ctx, `
		DELETE FROM activity_gear_assignments
		WHERE activity_id = $1::uuid AND user_id = $2::uuid AND role_key = 'primary'
		  AND NOT (source = ANY($3::text[]))
		RETURNING gear_id::text`, activityID, userID, protectedPrimaryGearSources).Scan(&oldGearID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, "", nil
	}
	if err != nil {
		return false, "", fmt.Errorf("clear primary gear assignment: %w", err)
	}
	return true, oldGearID, nil
}

func (db *DB) AssignGearByRules(ctx context.Context, userID, activityID, sportType string) error {
	return db.AssignGearByRulesForActivity(ctx, userID, activityID, sportType, "", sport.ModifierValues{})
}

func (db *DB) AssignGearByRulesForActivity(ctx context.Context, userID, activityID, sportType, subType string, modifiers sport.ModifierValues) error {
	activityTuple, _, err := sport.NormalizeSportTuple(sportType, subType)
	if err != nil {
		return fmt.Errorf("normalize activity sport for gear: %w", err)
	}
	gearID, err := db.findDefaultGearForActivity(ctx, userID, activityTuple, modifiers)
	if err != nil {
		return err
	}
	if gearID == "" {
		return nil
	}

	return db.changeAndRefreshKnownUsage(ctx, userID, activityID, []string{gearID}, false, func(tx pgx.Tx) (bool, error) {
		return true, SetPrimaryGearForActivityIfUnsetTx(ctx, tx, activityID, gearID, "rule")
	})
}

// AssignManualActivityGear records an explicit choice and delivers usage
// notifications only after the assignment and totals have committed.
func (db *DB) AssignManualActivityGear(ctx context.Context, userID, activityID, gearID string) error {
	return db.changeAndRefreshKnownUsage(ctx, userID, activityID, []string{gearID}, true, func(tx pgx.Tx) (bool, error) {
		var owned bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM gear WHERE id=$1 AND user_id=$2)`, gearID, userID).Scan(&owned); err != nil {
			return false, err
		}
		if !owned {
			return false, ErrNotFound
		}
		return true, SetPrimaryGearForActivityTx(ctx, tx, activityID, gearID, "user")
	})
}

func (db *DB) findDefaultGearForActivity(ctx context.Context, userID string, activityTuple sport.Tuple, modifiers sport.ModifierValues) (string, error) {
	rows, err := db.Pool.Query(ctx,
		`SELECT id, applicable_sport_predicates
		 FROM gear
		 WHERE user_id = $1
		   AND status != 'retired'
		   AND jsonb_array_length(COALESCE(applicable_sport_predicates, '[]'::jsonb)) > 0
		 ORDER BY created_at`, userID,
	)
	if err != nil {
		return "", fmt.Errorf("find default gear: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var gearID string
		var predicateJSON []byte
		if err := rows.Scan(&gearID, &predicateJSON); err != nil {
			return "", fmt.Errorf("scan default gear: %w", err)
		}
		var predicates []gearpkg.GearDefaultPredicate
		if len(predicateJSON) > 0 {
			if err := json.Unmarshal(predicateJSON, &predicates); err != nil {
				return "", fmt.Errorf("scan default gear predicates: %w", err)
			}
		}
		for _, predicate := range predicates {
			if gearpkg.GearDefaultPredicateMatchesActivity(predicate, activityTuple.SportType, activityTuple.SubType, modifiers) {
				return gearID, nil
			}
		}
	}
	if err := rows.Err(); err != nil {
		return "", fmt.Errorf("find default gear: %w", err)
	}
	return "", nil
}

// ValidateRuleGearAssignment checks whether gearID may be assigned to
// activityID by an automation rule. It validates ownership and that the
// gear is not retired before the activity's started_at date. Returns
// (valid, reason, error); reason is non-empty when valid is false.
func (db *DB) ValidateRuleGearAssignment(ctx context.Context, activityID, userID, gearID string) (bool, string, error) {
	if gearID == "" {
		return false, "gear_id is empty", nil
	}

	var gearExists bool
	var valid bool
	err := db.Pool.QueryRow(ctx, `
		SELECT
			COUNT(g.id) > 0 AS gear_exists,
			COALESCE(BOOL_OR(
				g.user_id = a.user_id
				AND (
					NOT g.is_retired
					OR (g.retired_at IS NOT NULL AND a.started_at::date <= g.retired_at)
				)
			), false) AS valid
		FROM activities a
		LEFT JOIN gear g ON g.id = $3 AND g.user_id = a.user_id
		WHERE a.id = $1 AND a.user_id = $2`,
		activityID, userID, gearID,
	).Scan(&gearExists, &valid)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, "activity no longer exists", nil
	}
	if err != nil {
		return false, "", fmt.Errorf("validate rule gear assignment: %w", err)
	}
	if !gearExists {
		return false, "gear no longer exists or belongs to another user", nil
	}
	if !valid {
		return false, "gear is retired for this activity date", nil
	}
	return true, "", nil
}

// ApplyImportGearChange registers both gears for the importer's final refresh.
func (db *DB) ApplyImportGearChange(ctx context.Context, userID, activityID, gearID string) (bool, error) {
	return db.applyRuleGearChange(ctx, userID, activityID, gearID, true)
}

func (db *DB) applyRuleGearChange(ctx context.Context, userID, activityID, gearID string, importing bool) (bool, error) {
	var changed bool
	assign := func(tx pgx.Tx) error {
		var err error
		if gearID == "" {
			changed, _, err = ClearPrimaryGearForActivityRespectingUserTx(ctx, tx, activityID, userID)
		} else {
			changed, _, err = SetPrimaryGearForActivityRespectingUserTx(ctx, tx, activityID, userID, gearID, "rule")
		}
		return err
	}
	var err error
	if importing {
		err = db.WithUserTx(ctx, userID, func(tx pgx.Tx) error {
			if err := registerGear(ctx, tx, userID, activityID, []string{gearID}); err != nil {
				return err
			}
			if gearID == "" {
				return assign(tx)
			}
			var err error
			changed, err = setImportPrimaryGear(ctx, tx, userID, activityID, gearID, "rule")
			return err
		})
	} else {
		err = db.changeAndRefreshKnownUsage(ctx, userID, activityID, []string{gearID}, false, func(tx pgx.Tx) (bool, error) {
			err := assign(tx)
			return changed, err
		})
	}
	return changed && err == nil, err
}
