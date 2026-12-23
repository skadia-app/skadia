package database

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/rules"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// Check every stored rule surface, including disabled rules, otherwise
// inactive branches can resurrect a reference after a later edit.
func workshopRuleGearIDs(r rules.SportTaxonomyRuleJSON) ([]string, error) {
	ids := map[string]bool{}
	for _, raw := range []json.RawMessage{r.Conditions, r.ConditionGroups, r.Actions, r.Branches} {
		value, err := decodeRuleJSON(raw)
		if err != nil {
			return nil, err
		}
		visitGearRefs(value, func(holder map[string]any, key, _ string) {
			for _, ref := range gearIDsOf(holder[key]) {
				if id, err := uuid.Parse(ref); err == nil {
					ids[id.String()] = true
				}
			}
		})
	}
	return slices.Sorted(maps.Keys(ids)), nil
}

// Rule saves can already own other domain locks. Do not wait while holding
// those locks if a workshop writer is currently changing the target set.
func validateWorkshopRuleGearTx(ctx context.Context, tx pgx.Tx, owner string, r rules.SportTaxonomyRuleJSON) error {
	ids, err := workshopRuleGearIDs(r)
	if err != nil || len(ids) == 0 {
		return err
	}
	locked, err := tryShareWorkshop(ctx, tx, owner)
	if err != nil {
		return err
	}
	if !locked {
		return fmt.Errorf("%w: %w", ErrInvalidRuleReference, ErrWorkshopStale)
	}
	// Usage refreshes can already hold gear locks while waiting for a
	// rule. Treat a skipped row as contention, never as a missing ID
	// that restore could retain for repair.
	var matched, converted int
	var busy bool
	err = tx.QueryRow(ctx, `SELECT
 count(*) FILTER (WHERE `+workshop.ConfirmedSQL+`),
 count(*) FILTER (WHERE review_status='converted'),
 count(*) <> (SELECT count(*) FROM gear WHERE user_id=$1 AND id=ANY($2::uuid[])) FROM (
 SELECT review_status FROM gear WHERE user_id=$1 AND id=ANY($2::uuid[])
 ORDER BY id FOR SHARE SKIP LOCKED) AS owned`, owner, ids).Scan(&matched, &converted, &busy)
	if err != nil {
		return err
	}
	if busy {
		return fmt.Errorf("%w: %w", ErrInvalidRuleReference, ErrWorkshopStale)
	}
	if converted > 0 {
		return fmt.Errorf("%w: %w", ErrInvalidRuleReference, ErrWorkshopTarget)
	}
	if matched != len(ids) {
		return fmt.Errorf("%w: gear", ErrInvalidRuleReference)
	}
	return nil
}

func conversionBlocker(id, code, ref string, params map[string]any) WorkshopIssue {
	return WorkshopIssue{Key: "conversion:" + id + ":" + code + ":" + ref, Target: workshop.Target{Kind: workshop.GearTarget, ID: id}, Code: code, Severity: WorkshopBlocking, Parameters: params}
}

func workshopConversionDependencies(ctx context.Context, q Querier, owner, source string) ([]WorkshopIssue, error) {
	rows, err := q.Query(ctx, `SELECT id,name,coalesce(is_active,false),conditions,condition_groups,actions,branches
 FROM automation_rules WHERE user_id=$1 ORDER BY id`, owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var issues []WorkshopIssue
	for rows.Next() {
		var id, name string
		var active bool
		var r rules.SportTaxonomyRuleJSON
		if err := rows.Scan(&id, &name, &active, &r.Conditions, &r.ConditionGroups, &r.Actions, &r.Branches); err != nil {
			return nil, err
		}
		ids, err := workshopRuleGearIDs(r)
		if err != nil {
			return nil, err
		}
		if slices.Contains(ids, source) {
			issues = append(issues, conversionBlocker(source, "conversionRule", id, map[string]any{"ruleId": id, "name": name, "active": active}))
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	pending, err := q.Query(ctx, `
 SELECT 'conversionProcessing' AS code, a.id::text AS ref FROM activities a WHERE a.user_id=$1 AND
 ($2=ANY(a.rule_pending_gear_ids) OR
 ((a.rule_gear_handoff_until > statement_timestamp() OR 'processing'=ANY(a.rule_unavailable_sources) OR a.import_pending_hash IS NOT NULL)
 AND EXISTS (SELECT FROM activity_gear_assignments aga WHERE aga.user_id=$1 AND aga.gear_id=$2 AND aga.activity_id=a.id)))
 UNION ALL SELECT 'conversionPendingAssignment', r.activity_id::text
 FROM workshop_assignment_reviews r JOIN activities a ON a.user_id=r.user_id AND a.id=r.activity_id
 WHERE r.user_id=$1 AND r.gear_id=$2 AND `+openProposalSQL+`
 UNION ALL SELECT 'conversionRunningJob', id::text FROM background_jobs
 WHERE user_id=$1::uuid::text AND status='running' AND `+ruleApplyJobSQL+`
 UNION ALL SELECT 'conversionSetup', s.id::text FROM bike_setups s JOIN gear g ON g.id=s.gear_id WHERE g.user_id=$1 AND g.id=$2
 UNION ALL SELECT 'conversionDocumentProcessing', id::text FROM gear_documents WHERE user_id=$1 AND gear_id=$2 AND processing_status='pending'
 ORDER BY code,ref`, owner, source)
	if err != nil {
		return nil, err
	}
	defer pending.Close()
	for pending.Next() {
		var code, ref string
		if err := pending.Scan(&code, &ref); err != nil {
			return nil, err
		}
		issues = append(issues, conversionBlocker(source, code, ref, map[string]any{"id": ref}))
	}
	return issues, pending.Err()
}

// openImportedRotations names the rotations recorded for gear before the
// takeover that the workshop could not take over and nobody has set up since.
// The journal keeps every other one, whatever the older record still says.
func openImportedRotations(p workshop.Projection, source workshop.Target) []WorkshopIssue {
	if p.Legacy == nil {
		return nil
	}
	if slices.ContainsFunc(p.Operations, func(op workshop.Operation) bool { return op.Target == source && p.SetsRotation(op) }) {
		return nil
	}
	var issues []WorkshopIssue
	for _, g := range p.Legacy.Evidence.Rotations {
		if g.GearID != source.ID || p.Legacy.Rotations != nil &&
			slices.ContainsFunc(p.Legacy.Rotations.Groups, func(taken workshop.RotationGroup) bool { return taken.ID == g.ID }) ||
			p.RotationPointDismissed(workshop.LegacyReference{Kind: "chain_rotation_groups", ID: g.ID}, "") {
			continue
		}
		issues = append(issues, conversionBlocker(source.ID, "conversionRotation", g.ID, map[string]any{"id": g.ID}))
	}
	return issues
}

// conversionBinding names what refers to gear as equipment and has no meaning
// for the part it becomes: its rotations and the parts suggested for it.
func (s *workshopSnapshot) conversionBinding(p workshop.Projection, source workshop.Target) []WorkshopIssue {
	issues := openImportedRotations(p, source)
	for _, g := range p.Rotations {
		if g.GearID == source.ID {
			issues = append(issues, conversionBlocker(source.ID, "conversionRotation", g.ID, map[string]any{"id": g.ID}))
		}
	}
	for _, item := range s.items {
		if item.proposedGear == source.ID {
			issues = append(issues, conversionBlocker(source.ID, "conversionProposal", item.Target.ID, map[string]any{"id": item.Target.ID, "name": item.Name}))
		}
	}
	return issues
}
