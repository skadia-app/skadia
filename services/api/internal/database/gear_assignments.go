package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	gearpkg "github.com/skadia-app/skadia/services/api/internal/gear"
	"github.com/skadia-app/skadia/services/api/internal/sport"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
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
// 'fusion', 'split'. Use 'user' for direct UI assignments, 'rule' for automation,
// 'fusion' for fusion-merge gear inheritance, 'import' for GDPR import.
//
// gearID must be a non-empty UUID string. Use ClearPrimaryGearForActivityTx
// to remove the primary assignment.
//
// assigned is false when the gear must not be assigned on its own, because its
// status at the start of the activity needs a review.
func SetPrimaryGearForActivityTx(ctx context.Context, q Querier, activityID, gearID, source string) (assigned bool, err error) {
	if gearID == "" {
		return false, fmt.Errorf("SetPrimaryGearForActivityTx: gearID must not be empty")
	}
	if source == "" {
		source = "user"
	}
	err = withAssignmentTx(ctx, q, func(tx pgx.Tx) error {
		userID, err := assignmentOwnerTx(ctx, tx, activityID)
		if err != nil {
			return err
		}
		if source == "user" {
			assigned = true
			_, err = SetUserPrimaryGearTx(ctx, tx, userID, gearID, []string{activityID})
			return err
		}
		if source == "legacy" {
			if err := CheckWorkshopAssignmentsTx(ctx, tx, userID, gearID, []string{activityID}, "primary"); err != nil {
				return err
			}
		} else {
			l, err := assignmentLifecycle(ctx, tx, userID)
			if err != nil {
				return err
			}
			if allowed, err := automaticAssignmentAllowed(ctx, tx, l, userID, activityID, gearID, source, false); err != nil || !allowed {
				return err
			}
		}
		assigned = true
		return upsertPrimaryGearTx(ctx, tx, activityID, gearID, source)
	})
	return assigned && err == nil, err
}

func assignmentOwnerTx(ctx context.Context, tx Querier, activityID string) (string, error) {
	var owner string
	err := tx.QueryRow(ctx, "SELECT user_id FROM activities WHERE id=$1", activityID).Scan(&owner)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	return owner, err
}

func upsertPrimaryGearTx(ctx context.Context, q pgx.Tx, activityID, gearID, source string) error {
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
	owner, err := assignmentOwnerTx(ctx, q, activityID)
	if err != nil {
		return err
	}
	_, _, err = setAutomaticPrimaryGear(ctx, q, activityID, owner, gearID, source, true)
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

// HasActivityGear reports whether any gear is linked to the activity itself.
func (db *DB) HasActivityGear(ctx context.Context, userID, activityID string) (assigned bool, err error) {
	err = db.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT FROM activity_gear_assignments WHERE user_id=$1 AND activity_id=$2)`,
		userID, activityID).Scan(&assigned)
	if err != nil {
		return false, fmt.Errorf("check activity gear: %w", err)
	}
	return assigned, nil
}

func setAutomaticPrimaryGear(ctx context.Context, q Querier, activityID, userID, gearID, source string, onlyIfUnset bool) (changed bool, oldGearID string, err error) {
	if gearID == "" {
		return false, "", fmt.Errorf("SetPrimaryGearForActivityRespectingUserTx: gearID must not be empty")
	}
	if source == "" {
		source = "rule"
	}
	err = withAssignmentTx(ctx, q, func(tx pgx.Tx) error {
		if err := lockWorkshop(ctx, tx, userID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "SELECT id FROM activities WHERE user_id=$1 AND id=$2 FOR UPDATE", userID, activityID); err != nil {
			return err
		}
		var err error
		changed, oldGearID, err = setLockedAutomaticPrimaryGear(ctx, tx, activityID, userID, gearID, source, onlyIfUnset)
		return err
	})
	return changed, oldGearID, err
}

func setLockedAutomaticPrimaryGear(ctx context.Context, q pgx.Tx, activityID, userID, gearID, source string, onlyIfUnset bool) (changed bool, oldGearID string, err error) {
	// Keep the target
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
	l, err := assignmentLifecycle(ctx, q, userID)
	if err != nil {
		return false, oldGearID, err
	}
	proposalSource := source
	if onlyIfUnset {
		proposalSource = "default"
	}
	if allowed, err := automaticAssignmentAllowed(ctx, q, l, userID, activityID, gearID, proposalSource, onlyIfUnset); err != nil || !allowed {
		return false, oldGearID, err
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
	// Keep returning the displaced identity when a rule is skipped.
	if allowed, err := automaticAssignmentAllowed(ctx, q, l, userID, activityID, gearID, source, false); err != nil || !allowed {
		return false, oldGearID, err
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

// AssignGearByRulesForActivity gives an activity without primary gear the
// default gear of its sport.
func (db *DB) AssignGearByRulesForActivity(ctx context.Context, userID, activityID, sportType, subType string, modifiers sport.ModifierValues) error {
	activityTuple, _, err := sport.NormalizeSportTuple(sportType, subType)
	if err != nil {
		return fmt.Errorf("normalize activity sport for gear: %w", err)
	}
	gearID, err := db.findDefaultGearForActivity(ctx, userID, activityID, activityTuple, modifiers)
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
		return SetPrimaryGearForActivityTx(ctx, tx, activityID, gearID, "user")
	})
}

func (db *DB) findDefaultGearForActivity(ctx context.Context, userID, activityID string, activityTuple sport.Tuple, modifiers sport.ModifierValues) (string, error) {
	var lifecycle *workshop.Lifecycle
	var started time.Time
	if activityID != "" {
		err := db.WithUserTx(ctx, userID, func(tx pgx.Tx) error {
			var err error
			lifecycle, err = assignmentLifecycle(ctx, tx, userID)
			if err != nil || lifecycle == nil {
				return err
			}
			return tx.QueryRow(ctx, "SELECT started_at FROM activities WHERE user_id=$1 AND id=$2", userID, activityID).Scan(&started)
		})
		if err != nil {
			return "", err
		}
	}
	rows, err := db.Pool.Query(ctx,
		`SELECT id, applicable_sport_predicates
		 FROM gear
		 WHERE user_id = $1 AND `+workshop.NotConvertedSQL+`
		   AND ($2 OR status != 'retired')
		   AND jsonb_array_length(COALESCE(applicable_sport_predicates, '[]'::jsonb)) > 0
		 ORDER BY created_at, id`, userID, lifecycle != nil,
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
		if lifecycle != nil {
			state := lifecycle.AssignmentState(gearID, started)
			if state != workshop.StatusActive && state != workshop.StatusUnknown {
				continue
			}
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

// PrepareRuleGearAssignment returns what keeps a rule from assigning the
// gear, and records an unresolved match as a proposal. A successful assignment
// revalidates under the write lock.
func (db *DB) PrepareRuleGearAssignment(ctx context.Context, activityID, userID, gearID string) (GearBlock, error) {
	if gearID == "" {
		return GearMissing, nil
	}
	var block GearBlock
	err := db.WithUserTx(ctx, userID, func(tx pgx.Tx) error {
		l, err := assignmentLifecycle(ctx, tx, userID)
		if err != nil {
			return err
		}
		candidate, err := readAutomaticCandidate(ctx, tx, userID, activityID, gearID, false)
		if errors.Is(err, pgx.ErrNoRows) {
			block = GearMissing
			return nil
		}
		if err != nil {
			return err
		}
		block, err = candidate.assess(ctx, tx, l, userID, "rule")
		return err
	})
	return block, err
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
