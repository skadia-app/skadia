package database

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	gearpkg "github.com/skadia-app/skadia/services/api/internal/gear"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// UpdateGearReviewStatus updates the review_status of a gear item.
// Once the account has switched, confirming records the proposal in the
// workshop journal.
func (db *DB) UpdateGearReviewStatus(ctx context.Context, gearID, userID, status string) (*model.Gear, error) {
	return translateWorkshop(ctx, db, userID, func() (*model.Gear, error) {
		return db.updateLegacyGearReviewStatus(ctx, gearID, userID, status)
	}, func() (*model.Gear, error) {
		if status != "confirmed" {
			// Rejecting deletes the proposal, which needs no journal entry.
			return nil, workshopConflict(WorkshopConflictHistory)
		}
		return db.approveGearDerived(ctx, userID, gearID)
	})
}

func (db *DB) updateLegacyGearReviewStatus(ctx context.Context, gearID, userID, status string) (*model.Gear, error) {
	var g model.Gear
	var preds []gearpkg.GearDefaultPredicate
	var modifiers map[string]any
	err := db.Pool.QueryRow(ctx,
		`UPDATE gear SET review_status = $1 WHERE id = $2 AND user_id = $3
		   AND `+workshop.NotConvertedSQL+` AND $1 IN ('confirmed','rejected')
		 RETURNING id, name, type, review_status, created_at, applicable_sport_predicates, modifiers`,
		status, gearID, userID,
	).Scan(&g.ID, &g.Name, &g.Type, &g.ReviewStatus, &g.CreatedAt, &preds, &modifiers)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrGearNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("update gear review status: %w", err)
	}
	g.EffectiveSportPredicates = gearpkg.EffectiveSportPredicates(preds, g.Type, modifiers)
	return &g, nil
}

// ListPendingReviewGear returns gear items pending user review with what their
// document stated, including the price in Currency.
func (db *DB) ListPendingReviewGear(ctx context.Context, userID string) ([]model.Gear, error) {
	rows, err := db.Pool.Query(ctx,
		`SELECT `+gearSelectCols+`, review_status, source_document_id, purchase_price
		 FROM gear WHERE user_id = $1 AND review_status = 'pending_review'
		 ORDER BY created_at DESC`,
		userID,
	)
	if err != nil {
		return nil, fmt.Errorf("list pending review gear: %w", err)
	}
	return scanList(rows, func(g *model.Gear, row pgx.Row) error {
		return scanGearColumns(g, row, &g.ReviewStatus, &g.SourceDocumentID, &g.PurchasePrice)
	}, "pending review gear", "pending review gear")
}

// ErrGearMergeConflict reports that two items cannot be merged without a
// decision the merge does not make on its own. The returned error is a
// *GearMergeConflict that names the reason.
var ErrGearMergeConflict = errors.New("gear merge conflict")

// Reasons reported by GearMergeConflict.
const (
	GearMergeConflictType            = "type"             // different gear types
	GearMergeConflictScope           = "scope"            // different scopes
	GearMergeConflictPurchase        = "purchase"         // both items have a different purchase
	GearMergeConflictExternalID      = "external_id"      // both items are linked to a provider item
	GearMergeConflictAttributes      = "attributes"       // an attribute has different values
	GearMergeConflictModifiers       = "modifiers"        // a modifier has different values
	GearMergeConflictSportPredicates = "sport_predicates" // different applicable sports
	GearMergeConflictActivities      = "activities"       // an activity records contradicting details for both items
	GearMergeConflictComponentSlot   = "component_slot"   // both items have an active component in one slot
	GearMergeConflictChainRotation   = "chain_rotation"   // both items have a chain rotation
	GearMergeConflictBusy            = "busy"             // concurrent changes kept the merge from finishing
	GearMergeConflictRules           = "rules"            // a rule cannot be pointed at the kept item as is
	GearMergeConflictChanged         = "changed"          // the items changed after the confirmed preview
)

// GearMergeConflict is returned (wrapped) when a merge is rejected.
// Reasons lists every reason known at that point, starting with Reason.
// For GearMergeConflictRules, Rules lists the rules to edit first.
type GearMergeConflict struct {
	Reason  string
	Reasons []string
	Rules   []GearMergeRuleRef
}

func (e *GearMergeConflict) Error() string { return "gear merge conflict: " + e.Reason }

func (e *GearMergeConflict) Is(target error) bool { return target == ErrGearMergeConflict }

// gearMergeMove carries the rows of one table that reference the merged
// duplicate over to the surviving gear item. Every statement receives
// $1 = owner, $2 = surviving item, $3 = duplicate and restricts itself to the
// owner's rows, either by the row's user_id or through the duplicate's
// ownership (verified and locked before the moves run).
type gearMergeMove struct {
	table, column string
	sql           string // empty when another entry or a later step covers the column
}

// gearMergeMoves covers every foreign key to gear(id). Deleting the
// duplicate cascades (or nulls) whatever still points at it, so each
// reference is moved first. TestMergeGearHandlesEveryGearReference fails
// when a new reference is added without an entry here.
var gearMergeMoves = []gearMergeMove{
	// Proposals that wait for a decision, see moveGearProposalsTx.
	{"workshop_assignment_reviews", "gear_id", ""},
	// An activity that uses both items keeps one row, see
	// moveGearReferencesTx.
	{"activity_gear_assignments", "gear_id", `
		UPDATE activity_gear_assignments SET gear_id = $2, updated_at = now()
		 WHERE gear_id = $3 AND user_id = $1`},
	// Gear the user took off an activity, see moveGearRemovalsTx.
	{"activity_gear_removals", "gear_id", ""},
	{"gear_components", "gear_id", `
		UPDATE gear_components SET gear_id = $2
		 WHERE gear_id = $3 AND user_id = $1`},
	{"component_assignments", "gear_id", `
		UPDATE component_assignments SET gear_id = $2
		 WHERE gear_id = $3 AND EXISTS (SELECT FROM gear_components c WHERE c.id=component_assignments.component_id AND c.user_id=$1)`},
	{"gear_component_swap_events", "gear_id", `
		UPDATE gear_component_swap_events SET gear_id = $2 WHERE gear_id = $3 AND user_id = $1`},
	// Rotation members reference the group and components, so they follow.
	{"chain_rotation_groups", "gear_id", `
		UPDATE chain_rotation_groups SET gear_id = $2 WHERE gear_id = $3 AND user_id = $1`},
	// An item has at most one active setup: the surviving item keeps its own
	// and receives the duplicate's setups as inactive ones.
	{"bike_setups", "gear_id", `
		UPDATE bike_setups s
		   SET gear_id = $2,
		       is_active = COALESCE(s.is_active, false)
		                   AND NOT EXISTS (SELECT FROM bike_setups p WHERE p.gear_id = $2 AND p.is_active)
		 WHERE s.gear_id = $3 AND EXISTS (SELECT FROM gear WHERE id = $3 AND user_id = $1)`},
	{"gear_documents", "gear_id", `
		UPDATE gear_documents SET gear_id = $2 WHERE gear_id = $3 AND user_id = $1`},
	// Rule delivery state is keyed by (rule, gear). Where both items have
	// state for the same rule the surviving item's state wins.
	{"gear_rule_action_state", "gear_id", `
		DELETE FROM gear_rule_action_state s
		 WHERE s.gear_id = $3 AND s.user_id = $1
		   AND EXISTS (SELECT FROM gear_rule_action_state p
		                WHERE p.rule_id = s.rule_id AND p.gear_id = $2 AND p.user_id = $1)`},
	{"gear_rule_action_state", "gear_id", `
		UPDATE gear_rule_action_state SET gear_id = $2 WHERE gear_id = $3 AND user_id = $1`},
	{"segment_efforts", "gear_id", `
		UPDATE segment_efforts SET gear_id = $2 WHERE gear_id = $3 AND user_id = $1`},
	// What the user keeps apart from the duplicate stays apart from the
	// surviving item. One statement covers both columns.
	{"gear_distinct_pairs", "gear_a", `
		WITH moved AS (
			DELETE FROM gear_distinct_pairs WHERE user_id = $1 AND (gear_a = $3 OR gear_b = $3) RETURNING *)
		INSERT INTO gear_distinct_pairs (user_id, gear_a, gear_b, created_at)
		SELECT user_id, $2::uuid, CASE WHEN gear_a = $3 THEN gear_b ELSE gear_a END, created_at
		  FROM moved WHERE gear_a <> $2 AND gear_b <> $2
		ON CONFLICT DO NOTHING`},
	{"gear_distinct_pairs", "gear_b", ""},
}

// gearMergeConflictSQL returns the reasons why the duplicate ($3) cannot be
// merged into the surviving item ($2) of owner $1, plus the duplicate's
// provider id. Activities of both items are checked by loadSharedGearUse.
const gearMergeConflictSQL = `
	SELECT array_remove(ARRAY[
		CASE WHEN a.type <> b.type THEN 'type' END,
		CASE WHEN a.scope <> b.scope THEN 'scope' END,
		CASE WHEN a.purchase_price IS NOT NULL AND b.purchase_price IS NOT NULL
		     AND (a.purchase_date IS NULL OR (a.purchase_price, a.currency, a.purchase_date)
		         IS DISTINCT FROM (b.purchase_price, b.currency, b.purchase_date)) THEN 'purchase' END,
		CASE WHEN a.garmin_gear_id IS NOT NULL AND b.garmin_gear_id IS NOT NULL THEN 'external_id' END,
		CASE WHEN a.attributes || b.attributes <> b.attributes || a.attributes THEN 'attributes' END,
		CASE WHEN a.modifiers || b.modifiers <> b.modifiers || a.modifiers THEN 'modifiers' END,
		CASE WHEN a.applicable_sport_predicates <> '[]'::jsonb AND b.applicable_sport_predicates <> '[]'::jsonb
		     AND NOT (a.applicable_sport_predicates @> b.applicable_sport_predicates
		              AND b.applicable_sport_predicates @> a.applicable_sport_predicates) THEN 'sport_predicates' END,
		CASE WHEN EXISTS (SELECT FROM gear_components x
		               JOIN gear_components y ON y.slot_key = x.slot_key
		              WHERE x.gear_id = a.id AND y.gear_id = b.id
		                AND x.status = 'active' AND y.status = 'active')
		     THEN 'component_slot' END,
		CASE WHEN EXISTS (SELECT FROM chain_rotation_groups WHERE gear_id = a.id AND user_id = $1)
		     AND EXISTS (SELECT FROM chain_rotation_groups WHERE gear_id = b.id AND user_id = $1)
		     THEN 'chain_rotation' END
	], NULL), b.garmin_gear_id
	FROM gear a, gear b
	WHERE a.id = $2 AND b.id = $3 AND a.user_id = $1 AND b.user_id = $1`

// gearMergeActivitiesSQL lists the owner's activities the merge rewrites
// (assignments of the duplicate $2, its removals, its proposals or its
// pending registration), in lock order.
const gearMergeActivitiesSQL = `
	SELECT a.id::text FROM activities a
	 WHERE a.user_id = $1
	   AND (EXISTS (SELECT FROM activity_gear_assignments g
	                 WHERE g.activity_id = a.id AND g.user_id = $1 AND g.gear_id = $2::uuid)
	        OR EXISTS (SELECT FROM activity_gear_removals r WHERE r.activity_id = a.id AND r.gear_id = $2::uuid)
	        OR EXISTS (SELECT FROM workshop_assignment_reviews p
	                    WHERE p.activity_id = a.id AND p.user_id = $1 AND p.gear_id = $2::uuid)
	        OR $2::uuid = ANY (a.rule_pending_gear_ids))
	 ORDER BY a.id`

// errGearMergeActivitiesChanged asks for a retry: an assignment of
// the duplicate appeared between locking its activities and its gear row.
var errGearMergeActivitiesChanged = errors.New("gear merge: activities changed")

const gearMergeAttempts = 3

// gearMergeLockTimeout bounds every lock wait of a merge; a merge that
// cannot get its locks in time reports GearMergeConflictBusy.
var gearMergeLockTimeout = "5s"

// gearMergeRetryable reports a merge attempt that lost a race and may be
// repeated: changed assignments or a deadlock with another writer.
func gearMergeRetryable(err error) bool {
	if errors.Is(err, errGearMergeActivitiesChanged) {
		return true
	}
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	return ok && pgErr.Code == "40P01"
}

// gearMergeOnRetry lets tests observe that a merge attempt is repeated.
var gearMergeOnRetry func()

func gearMergeLockTimedOut(err error) bool {
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	return ok && pgErr.Code == "55P03"
}

// PreviewGearMerge computes what merging secondaryID into primaryID does by
// running the merge and rolling it back, so the result is the one the
// confirmed merge reaches. Merges that would need a decision come back with
// their conflicts and without a digest. A switched account previews the merge
// its workshop journal records.
func (db *DB) PreviewGearMerge(ctx context.Context, userID, primaryID, secondaryID string) (GearMergePreview, error) {
	return translateWorkshop(ctx, db, userID, func() (GearMergePreview, error) {
		return db.previewLegacyGearMerge(ctx, userID, primaryID, secondaryID)
	}, func() (GearMergePreview, error) {
		return db.previewGearMergeDerived(ctx, userID, primaryID, secondaryID)
	})
}

func (db *DB) previewLegacyGearMerge(ctx context.Context, userID, primaryID, secondaryID string) (GearMergePreview, error) {
	preview, err := db.runGearMerge(ctx, userID, primaryID, secondaryID, func(GearMergePreview) error { return errGearMergePreviewed })
	if errors.Is(err, errGearMergePreviewed) {
		return preview, nil
	}
	if conflict, ok := errors.AsType[*GearMergeConflict](err); ok && conflict.Reason != GearMergeConflictBusy {
		preview.Conflicts, preview.ConflictingRules, preview.Digest, preview.Result = conflict.Reasons, conflict.Rules, "", nil
		return preview, nil
	}
	return preview, err
}

// MergeGear merges secondaryID into primaryID within one transaction: the
// duplicate's fields fill gaps of the surviving item, every row referencing
// the duplicate is moved (gearMergeMoves, plus rule and pending import
// references), usage totals are recomputed and the duplicate is deleted.
//
// digest is the one of the preview the user confirmed; a merge that would
// have other consequences by now is rejected as GearMergeConflictChanged.
// Both items must belong to userID, otherwise ErrGearNotFound is returned.
// Merges that would need a decision (see GearMergeConflict) are rejected;
// nothing changes in any of these cases. In a switched account the workshop
// journal records the merge: the duplicate stays as a retired alias and the
// surviving item keeps its own details.
func (db *DB) MergeGear(ctx context.Context, userID, primaryID, secondaryID, digest string) (GearMergePreview, error) {
	return translateWorkshop(ctx, db, userID, func() (GearMergePreview, error) {
		return db.runGearMerge(ctx, userID, primaryID, secondaryID, func(p GearMergePreview) error {
			if p.Digest != digest {
				return &GearMergeConflict{Reason: GearMergeConflictChanged}
			}
			return nil
		})
	}, func() (GearMergePreview, error) {
		return db.mergeGearDerived(ctx, userID, primaryID, secondaryID, digest)
	})
}

// runGearMerge commits the merge when confirm accepts its consequences.
func (db *DB) runGearMerge(ctx context.Context, userID, primaryID, secondaryID string, confirm func(GearMergePreview) error) (GearMergePreview, error) {
	if primaryID == secondaryID {
		return GearMergePreview{}, ErrGearMergeSelf
	}
	for range gearMergeAttempts {
		preview := GearMergePreview{Conflicts: []string{}, RevokedDeliveryRules: []GearMergeRuleRef{}}
		// The recheck after locking the gear must see a fresh snapshot, even
		// when the database defaults to a stronger isolation level.
		err := withUserTx(ctx, db.Pool, userID, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
			if err := db.mergeGearTx(ctx, tx, userID, primaryID, secondaryID, &preview); err != nil {
				return err
			}
			return confirm(preview)
		})
		if gearMergeLockTimedOut(err) {
			break
		}
		if !gearMergeRetryable(err) {
			return preview, err
		}
		if gearMergeOnRetry != nil {
			gearMergeOnRetry()
		}
	}
	return GearMergePreview{}, &GearMergeConflict{Reason: GearMergeConflictBusy}
}

func (db *DB) mergeGearTx(ctx context.Context, tx pgx.Tx, userID, primaryID, secondaryID string, preview *GearMergePreview) error {
	if _, err := tx.Exec(ctx, `SELECT set_config('lock_timeout', $1, true)`, gearMergeLockTimeout); err != nil {
		return fmt.Errorf("merge gear: lock timeout: %w", err)
	}
	if err := lockWorkshop(ctx, tx, userID); err != nil {
		return err
	}
	// Rule writers take the owner's lifecycle lock before any activity or
	// rule row; assignment writers and the import trigger lock the activity
	// before the gear rows. Follow that order: lifecycle lock, affected
	// activities, both items together with the gear pending on those
	// activities, then rules.
	if err := LockUserTagAutomationLifecycleTx(ctx, tx, userID); err != nil {
		return fmt.Errorf("merge gear: %w", err)
	}
	locked, err := queryGearMergeActivities(ctx, tx, gearMergeActivitiesSQL, userID, secondaryID)
	if err != nil {
		return fmt.Errorf("merge gear: load activities: %w", err)
	}
	_, pending, err := lockActivitiesForGearChange(ctx, tx, userID, locked)
	if err != nil {
		return fmt.Errorf("merge gear: %w", err)
	}
	ids, err := lockGear(ctx, tx, userID, []string{primaryID, secondaryID}, pending...)
	if err != nil {
		return fmt.Errorf("merge gear: lock items: %w", err)
	}
	if len(ids) != 2 {
		return ErrGearNotFound
	}
	if err := RequireLegacyWorkshopTx(ctx, tx, userID); err != nil {
		return err
	}
	// Assignments cannot change any more while the gear rows are locked
	// (their foreign key check waits for the lock); any assignment that
	// committed after the activity lock needs a retry in the right order.
	current, err := queryGearMergeActivities(ctx, tx, gearMergeActivitiesSQL, userID, secondaryID)
	if err != nil {
		return fmt.Errorf("merge gear: recheck activities: %w", err)
	}
	for _, id := range current {
		if !slices.Contains(locked, id) {
			return errGearMergeActivitiesChanged
		}
	}

	shared, err := loadSharedGearUse(ctx, tx, userID, primaryID, secondaryID)
	if err != nil {
		return err
	}
	state, err := preview.describe(ctx, tx, userID, primaryID, secondaryID, shared)
	if err != nil {
		return err
	}
	var reasons []string
	var externalID *string
	if err := tx.QueryRow(ctx, gearMergeConflictSQL, userID, primaryID, secondaryID).Scan(&reasons, &externalID); err != nil {
		return fmt.Errorf("merge gear: check conflicts: %w", err)
	}
	if len(shared.conflicting) > 0 && !slices.Contains(reasons, GearMergeConflictActivities) {
		reasons = append(reasons, GearMergeConflictActivities)
	}
	if len(reasons) > 0 {
		return &GearMergeConflict{Reason: reasons[0], Reasons: reasons}
	}
	if externalID != nil {
		// Release the per-owner unique provider id before the primary takes it.
		if _, err := tx.Exec(ctx, `UPDATE gear SET garmin_gear_id = NULL WHERE id = $1 AND user_id = $2`,
			secondaryID, userID); err != nil {
			return fmt.Errorf("merge gear: release provider id: %w", err)
		}
	}

	// Fill gaps of the surviving item. Conflicting values were rejected
	// above; brand, model, notes and weight keep the surviving item's value.
	if _, err := tx.Exec(ctx, `
		UPDATE gear g1 SET
			brand              = COALESCE(g1.brand,              g2.brand),
			model              = COALESCE(g1.model,              g2.model),
			sub_type           = COALESCE(g1.sub_type,           g2.sub_type),
			notes              = COALESCE(g1.notes,              g2.notes),
			purchased_at       = COALESCE(g1.purchased_at,       g2.purchased_at),
			weight_g           = COALESCE(g1.weight_g,           g2.weight_g),
			-- A purchase moves as a whole: price, currency and its date.
			purchase_date      = CASE WHEN g1.purchase_price IS NULL AND g2.purchase_price IS NOT NULL
			                          THEN COALESCE(g2.purchase_date, g1.purchase_date)
			                          WHEN g1.purchase_price IS NOT NULL THEN g1.purchase_date
			                          ELSE COALESCE(g1.purchase_date, g2.purchase_date) END,
			purchase_price     = COALESCE(g1.purchase_price,     g2.purchase_price),
			currency           = CASE WHEN g1.purchase_price IS NULL AND g2.purchase_price IS NOT NULL
			                          THEN g2.currency ELSE g1.currency END,
			source_document_id = COALESCE(g1.source_document_id, g2.source_document_id),
			garmin_gear_id     = COALESCE(g1.garmin_gear_id,     $4),
			attributes         = g2.attributes || g1.attributes,
			modifiers          = g2.modifiers || g1.modifiers,
			applicable_sport_predicates = CASE WHEN g1.applicable_sport_predicates = '[]'::jsonb
			                                   THEN g2.applicable_sport_predicates
			                                   ELSE g1.applicable_sport_predicates END
		FROM gear g2
		WHERE g1.id = $1 AND g2.id = $2 AND g1.user_id = $3 AND g2.user_id = $3`,
		primaryID, secondaryID, userID, externalID,
	); err != nil {
		return fmt.Errorf("merge gear fields: %w", err)
	}

	if err := moveGearReferencesTx(ctx, tx, userID, primaryID, secondaryID, false); err != nil {
		return err
	}
	rewritten, revoked, err := mergeGearRuleReferencesTx(ctx, tx, userID, primaryID, secondaryID)
	if err != nil {
		return err
	}
	preview.Moved["rules"] = rewritten
	preview.RevokedDeliveryRules = append(preview.RevokedDeliveryRules, revoked...)
	// Never let the delete cascade: a row the moves did not cover (another
	// account's row pointing at the duplicate, or a reference added without
	// a move) aborts the merge.
	for _, m := range gearMergeMoves {
		var left bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT FROM `+m.table+` WHERE `+m.column+` = $1)`,
			secondaryID).Scan(&left); err != nil {
			return fmt.Errorf("merge gear: check %s: %w", m.table, err)
		}
		if left {
			return fmt.Errorf("merge gear: %s.%s still references the duplicate", m.table, m.column)
		}
	}

	// Recompute analytics totals on primary so distance/time/elevation
	// reflect the merged set of activities and the same lift-subtracted net
	// semantics as normal gear refreshes.
	if err := db.refreshGearAndDependentUsageStatsOwnerVerifiedOn(ctx, tx, primaryID); err != nil {
		return fmt.Errorf("recompute primary totals: %w", err)
	}

	tag, err := tx.Exec(ctx, `DELETE FROM gear WHERE id = $1 AND user_id = $2`, secondaryID, userID)
	if err != nil {
		return fmt.Errorf("delete secondary gear: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return ErrGearNotFound
	}
	return preview.conclude(ctx, tx, userID, primaryID, state)
}

func queryGearMergeActivities(ctx context.Context, tx pgx.Tx, query string, args ...any) ([]string, error) {
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// Journal merges preserve the source as an alias. Only activity, document
// and segment evidence, gear taken off activities, proposed assignments, the
// parts still suggested for it and the pairs kept apart follow the primary; the journal places
// confirmed parts. Legacy merges remove the source and must move all its
// dependents.
func moveGearReferencesTx(ctx context.Context, tx pgx.Tx, userID, primaryID, secondaryID string, evidenceOnly bool) error {
	shared, err := queryGearMergeActivities(ctx, tx, `
		SELECT DISTINCT a.activity_id::text FROM activity_gear_assignments a
		  JOIN activity_gear_assignments b ON b.activity_id = a.activity_id AND b.user_id = a.user_id
		 WHERE a.user_id = $1 AND a.gear_id = $2 AND b.gear_id = $3::uuid`, userID, secondaryID, primaryID)
	if err != nil {
		return fmt.Errorf("merge gear: shared activities: %w", err)
	}
	affected, err := queryGearMergeActivities(ctx, tx, gearMergeActivitiesSQL, userID, secondaryID)
	if err != nil {
		return fmt.Errorf("merge gear: affected activities: %w", err)
	}
	for _, m := range gearMergeMoves {
		if evidenceOnly {
			switch m.table {
			case "activity_gear_assignments", "gear_documents", "segment_efforts", "gear_distinct_pairs":
			case "gear_components":
				m.sql += ` AND review_status='pending_review'`
			default:
				continue
			}
		}
		if m.sql == "" {
			continue // covered by another statement
		}
		if _, err := tx.Exec(ctx, m.sql, userID, primaryID, secondaryID); err != nil {
			return fmt.Errorf("merge gear: move %s: %w", m.table, err)
		}
	}
	// One activity is one use of the merged item.
	if _, err := mergeDuplicateTargetsTx(ctx, tx, userID, primaryID, shared); err != nil {
		return fmt.Errorf("merge gear: unite activities: %w", err)
	}
	if err := moveGearRemovalsTx(ctx, tx, userID, secondaryID, primaryID, affected); err != nil {
		return fmt.Errorf("merge gear: %w", err)
	}
	if err := moveGearProposalsTx(ctx, tx, userID, secondaryID, primaryID, affected); err != nil {
		return fmt.Errorf("merge gear: %w", err)
	}
	// Stored files of moved documents name their gear as parent.
	if _, err := tx.Exec(ctx, `
		UPDATE user_files SET parent_id = $2
		 WHERE user_id = $1 AND parent_type = 'gear' AND parent_id = $3`,
		userID, primaryID, secondaryID); err != nil {
		return fmt.Errorf("merge gear: move file parents: %w", err)
	}
	return nil
}
