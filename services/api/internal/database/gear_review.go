package database

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	gearpkg "github.com/skadia-app/skadia/services/api/internal/gear"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// UpdateGearReviewStatus updates the review_status of a gear item.
func (db *DB) UpdateGearReviewStatus(ctx context.Context, gearID, userID, status string) (*model.Gear, error) {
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

// ListPendingReviewGear returns gear items pending user review.
func (db *DB) ListPendingReviewGear(ctx context.Context, userID string) ([]model.Gear, error) {
	rows, err := db.Pool.Query(ctx,
		`SELECT id, name, type, review_status, source_document_id, created_at,
		        applicable_sport_predicates, modifiers
		 FROM gear WHERE user_id = $1 AND review_status = 'pending_review'
		 ORDER BY created_at DESC`,
		userID,
	)
	if err != nil {
		return nil, fmt.Errorf("list pending review gear: %w", err)
	}
	defer rows.Close()
	var items []model.Gear
	for rows.Next() {
		var g model.Gear
		var preds []gearpkg.GearDefaultPredicate
		var modifiers map[string]any
		if err := rows.Scan(&g.ID, &g.Name, &g.Type, &g.ReviewStatus, &g.SourceDocumentID, &g.CreatedAt,
			&preds, &modifiers); err != nil {
			return nil, fmt.Errorf("scan pending review gear: %w", err)
		}
		// Only a few columns are selected here; the derived sports are still
		// filled so effective_sport_predicates is never null.
		g.EffectiveSportPredicates = gearpkg.EffectiveSportPredicates(preds, g.Type, modifiers)
		items = append(items, g)
	}
	if items == nil {
		items = []model.Gear{}
	}
	return items, rows.Err()
}

// ErrGearMergeActivitiesChanged means the affected activity set changed while
// the merge acquired its locks. The merge rolls back without changes.
var ErrGearMergeActivitiesChanged = errors.New("gear merge activity selection changed")

// MergeGear merges secondaryID into primaryID.
// Fields of the secondary fill gaps of the primary (via COALESCE), activities,
// activity_gear_assignments, and components are reassigned, and the secondary
// record is deleted — all within a single transaction. It returns ErrNotFound
// unless both are different items of the user, or ErrGearMergeActivitiesChanged
// when the source activity set changes while acquiring locks.
//
// aga.gear_id has ON DELETE CASCADE on gear, so the final
// `DELETE FROM gear WHERE id = secondaryID` would destroy any aga row still
// pointing at the secondary. We reassign aga rows to primaryID before the DELETE.
func (db *DB) MergeGear(ctx context.Context, userID, primaryID, secondaryID string) error {
	// The activity recheck after locking gear must see a fresh snapshot,
	// even when the database defaults to a stronger isolation level.
	tx, err := db.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	// Only source assignments and removal markers are changed. A target assignment compared for
	// deduplication belongs to the same activity as a source assignment, and
	// the usage refresh reads target-only activities without locking them.
	// Lock the source activities first, then gear in ID order, including gear
	// pending on those activities that the assignment trigger may lock.
	activityIDs, err := gearMergeActivityIDs(ctx, tx, userID, secondaryID)
	if err != nil {
		return fmt.Errorf("load activities for gear merge: %w", err)
	}
	_, pending, err := lockActivitiesForGearChange(ctx, tx, userID, activityIDs)
	if err != nil {
		return err
	}
	owned, err := lockGear(ctx, tx, userID, []string{primaryID, secondaryID}, pending...)
	if err != nil {
		return fmt.Errorf("lock gear for merge: %w", err)
	}
	if len(owned) != 2 {
		return ErrNotFound
	}
	// Recheck after locking the gear so we never extend the activity lock set
	// here, out of the usual activity-before-gear lock order.
	if err := validateGearMergeActivities(ctx, tx, userID, secondaryID, activityIDs); err != nil {
		return err
	}

	// 1. Fill empty fields of primary from secondary (COALESCE keeps primary value when non-NULL).
	_, err = tx.Exec(ctx, `
		UPDATE gear g1 SET
			brand        = COALESCE(g1.brand,        g2.brand),
			model        = COALESCE(g1.model,        g2.model),
			sub_type     = COALESCE(g1.sub_type,     g2.sub_type),
			notes        = COALESCE(g1.notes,        g2.notes),
			purchased_at = COALESCE(g1.purchased_at, g2.purchased_at),
			weight_g     = COALESCE(g1.weight_g,     g2.weight_g)
		FROM gear g2
		WHERE g1.id = $1 AND g2.id = $2 AND g1.user_id = $3`,
		primaryID, secondaryID, userID,
	)
	if err != nil {
		return fmt.Errorf("merge gear fields: %w", err)
	}

	// 2. Reassign aga rows from secondary to primary, before the secondary
	// gear is deleted (ON DELETE CASCADE on aga.gear_id would otherwise
	// drop user-source rows). Conflict resolution on the partial-unique
	// idx_activity_gear_assignments_one_primary: if the same activity already
	// has a primary aga row pointing at primaryID (rare; happens when both
	// gears were assigned to the activity at different roles), keep the
	// older row by created_at and delete the secondary one before the UPDATE.
	if _, err = tx.Exec(ctx, `
		DELETE FROM activity_gear_assignments aga_sec
		 USING activity_gear_assignments aga_prim
		 WHERE aga_sec.gear_id  = $2
		   AND aga_prim.gear_id = $1
		   AND aga_sec.activity_id = aga_prim.activity_id
		   AND aga_sec.role_key    = aga_prim.role_key
		   AND aga_sec.user_id     = $3
		   AND aga_prim.user_id    = $3
		   AND aga_sec.created_at >= aga_prim.created_at
	`, primaryID, secondaryID, userID); err != nil {
		return fmt.Errorf("merge gear: dedupe aga conflicts: %w", err)
	}

	if _, err = tx.Exec(ctx, `
		UPDATE activity_gear_assignments
		   SET gear_id    = $1,
		       updated_at = now()
		 WHERE gear_id = $2
		   AND user_id = $3
	`, primaryID, secondaryID, userID); err != nil {
		return fmt.Errorf("reassign aga rows: %w", err)
	}

	if err = moveGearRemovalsTx(ctx, tx, userID, secondaryID, primaryID, activityIDs); err != nil {
		return err
	}

	// 3. Reassign components from secondary to primary
	_, err = tx.Exec(ctx,
		`UPDATE gear_components SET gear_id = $1 WHERE gear_id = $2`,
		primaryID, secondaryID,
	)
	if err != nil {
		return fmt.Errorf("reassign components: %w", err)
	}

	// 4. Recompute analytics totals on primary so distance/time/elevation
	// reflect the merged set of activities and the same lift-subtracted net
	// semantics as normal gear refreshes.
	if err = db.refreshGearAndDependentUsageStatsOwnerVerifiedOn(ctx, tx, primaryID); err != nil {
		return fmt.Errorf("recompute primary totals: %w", err)
	}

	// 5. Delete secondary gear item. After the aga reassignment above, the
	// CASCADE on aga.gear_id is a no-op (no aga rows still point at
	// secondaryID); only chain_rotation_groups, gear_documents etc. that
	// genuinely belong to the secondary cascade away.
	_, err = tx.Exec(ctx,
		`DELETE FROM gear WHERE id = $1 AND user_id = $2`, secondaryID, userID,
	)
	if err != nil {
		return fmt.Errorf("delete secondary gear: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return err
	}
	return nil
}

// An activity can reference the source in several roles. Compare sorted
// activity sets, not assignment counts or query row order.
func gearMergeActivityIDs(ctx context.Context, tx pgx.Tx, userID, secondaryID string) ([]string, error) {
	rows, err := tx.Query(ctx, `
		SELECT activity_id::text FROM (
			SELECT activity_id FROM activity_gear_assignments
			 WHERE user_id = $1 AND gear_id = $2
			UNION
			SELECT r.activity_id FROM activity_gear_removals r
			 JOIN activities a ON a.id = r.activity_id AND a.user_id = $1
			 WHERE r.gear_id = $2
		) affected ORDER BY activity_id`, userID, secondaryID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// Call after locking both gear items and before making any changes.
func validateGearMergeActivities(ctx context.Context, tx pgx.Tx, userID, secondaryID string, lockedActivityIDs []string) error {
	currentIDs, err := gearMergeActivityIDs(ctx, tx, userID, secondaryID)
	if err != nil {
		return fmt.Errorf("recheck activities for gear merge: %w", err)
	}
	if !slices.Equal(lockedActivityIDs, currentIDs) {
		return ErrGearMergeActivitiesChanged
	}
	return nil
}

// FindGearDuplicates returns pairs of gear items that are potential duplicates.
// Criteria: same type and Levenshtein distance <= 3 between names (requires fuzzystrmatch extension).
// Returns nil (no error) when fuzzystrmatch is not available.
func (db *DB) FindGearDuplicates(ctx context.Context, userID string) ([][2]string, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT a.id, b.id
		FROM gear a
		JOIN gear b ON a.user_id = b.user_id
			AND a.id < b.id
			AND a.type = b.type
			AND levenshtein(lower(a.name), lower(b.name)) <= 3
		WHERE a.user_id = $1`,
		userID,
	)
	if err != nil {
		// fuzzystrmatch extension not available — graceful fallback
		return nil, nil
	}
	defer rows.Close()
	var pairs [][2]string
	for rows.Next() {
		var a, b string
		if err := rows.Scan(&a, &b); err != nil {
			return nil, err
		}
		pairs = append(pairs, [2]string{a, b})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return pairs, nil
}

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
