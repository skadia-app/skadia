package database

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/rules"
)

// GearMergeRuleRef names an automation rule affected by a gear merge.
type GearMergeRuleRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// gearRuleRewrite is a rule pointed at the kept item, ready to be written.
type gearRuleRewrite struct {
	before, after model.AutomationRule
	columns       [4]any // conditions, condition_groups, actions, branches; nil = unchanged
}

// mergeGearRuleReferencesTx points the owner's references to the duplicate
// that are not foreign keys at the kept item: pending gear registrations of
// importing activities and automation rules that name the duplicate in a
// gear condition or a set_gear action. The caller holds the owner's tag and
// automation lifecycle lock, the affected activities and both gear rows.
//
// A rule whose meaning would change is not rewritten: the merge fails with
// a GearMergeConflictRules conflict that lists every such rule. It returns
// the number of rewritten rules and those whose confirmed delivery of
// notifications and webhooks the rewrite revoked.
func mergeGearRuleReferencesTx(ctx context.Context, tx pgx.Tx, userID, primaryID, secondaryID string) (int, []GearMergeRuleRef, error) {
	if _, err := tx.Exec(ctx, `
		UPDATE activities
		   SET rule_pending_gear_ids = ARRAY(
		           SELECT DISTINCT g FROM unnest(array_replace(rule_pending_gear_ids, $3::uuid, $2::uuid)) AS u(g)
		            ORDER BY g)
		 WHERE user_id = $1 AND $3::uuid = ANY (rule_pending_gear_ids)`,
		userID, primaryID, secondaryID); err != nil {
		return 0, nil, fmt.Errorf("merge gear: move pending registrations: %w", err)
	}

	from, to := strings.ToLower(secondaryID), strings.ToLower(primaryID)
	rows, err := tx.Query(ctx, `SELECT `+ruleSelectCols+` FROM automation_rules
		WHERE user_id = $1
		  AND lower(concat_ws(' ', conditions::text, condition_groups::text, actions::text, branches::text))
		      LIKE '%' || $2 || '%'
		ORDER BY id FOR UPDATE`, userID, from)
	if err != nil {
		return 0, nil, fmt.Errorf("merge gear: load rules: %w", err)
	}
	candidates, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (*model.AutomationRule, error) { return scanRule(row) })
	if err != nil {
		return 0, nil, fmt.Errorf("merge gear: scan rules: %w", err)
	}

	var rewrites []gearRuleRewrite
	var conflicts []GearMergeRuleRef
	for _, r := range candidates {
		rw, ok, err := planGearRuleRewrite(ctx, tx, userID, *r, from, to)
		if err != nil {
			return 0, nil, fmt.Errorf("merge gear: rule %s: %w", r.ID, err)
		}
		if !ok {
			conflicts = append(conflicts, GearMergeRuleRef{ID: r.ID, Name: r.Name})
			continue
		}
		if rw != nil {
			rewrites = append(rewrites, *rw)
		}
	}
	if len(conflicts) > 0 {
		return 0, nil, &GearMergeConflict{Reason: GearMergeConflictRules, Reasons: []string{GearMergeConflictRules}, Rules: conflicts}
	}

	var revoked []GearMergeRuleRef
	for _, rw := range rewrites {
		if err := writeGearRuleRewriteTx(ctx, tx, userID, rw); err != nil {
			return 0, nil, fmt.Errorf("merge gear: rule %s: %w", rw.before.ID, err)
		}
		if rw.before.DeliveryEnabled {
			revoked = append(revoked, GearMergeRuleRef{ID: rw.before.ID, Name: rw.before.Name})
		}
	}
	return len(rewrites), revoked, nil
}

// planGearRuleRewrite returns the rule pointed at the kept item, nil when
// the rule names the duplicate only in text such as a message template,
// and ok=false when the rewrite would change what the rule does: the rule
// names both items, tests the duplicate with an operator other than eq or
// in, is a system rule whose actions would change, or the rewritten rule
// does not pass the write validation.
func planGearRuleRewrite(ctx context.Context, tx pgx.Tx, userID string, r model.AutomationRule, from, to string) (*gearRuleRewrite, bool, error) {
	rw := gearRuleRewrite{before: r, after: r}
	cols := []*json.RawMessage{&rw.after.Conditions, &rw.after.ConditionGroups, &rw.after.Actions, &rw.after.Branches}
	var scan gearRefScan
	changed := false
	for i, col := range cols {
		v, err := decodeRuleJSON(*col)
		if err != nil {
			return nil, false, err
		}
		if v == nil {
			continue
		}
		scanGearRefs(v, from, &scan)
		if !rewriteGearRefs(v, from, to) {
			continue
		}
		out, err := json.Marshal(v)
		if err != nil {
			return nil, false, err
		}
		*col = out
		rw.columns[i] = string(out)
		changed = true
	}
	if !changed {
		return nil, true, nil
	}
	if scan.names(to) || scan.negated {
		return nil, false, nil
	}
	if r.IsSystem && (rw.columns[2] != nil || rw.columns[3] != nil) {
		return nil, false, nil
	}
	if err := rules.ValidateRule(rw.after); err != nil {
		return nil, false, nil
	}
	if err := validateSportTaxonomyRuleJSON(rules.SportTaxonomyRuleJSON{
		Conditions:      rw.after.Conditions,
		ConditionGroups: rw.after.ConditionGroups,
		Actions:         rw.after.Actions,
		Branches:        rw.after.Branches,
	}); err != nil {
		return nil, false, nil
	}
	normalized := rw.after
	if err := normalizeForWrite(ctx, tx, userID, &normalized, &rw.before); err != nil {
		return nil, false, nil
	}
	return &rw, true, nil
}

func writeGearRuleRewriteTx(ctx context.Context, tx pgx.Tx, userID string, rw gearRuleRewrite) error {
	r, next := rw.before, rw.after
	// Like any other edit, the rewrite revokes a confirmed delivery of
	// notifications and webhooks (trigger revoke_changed_gear_delivery);
	// the owner confirms the rewritten rule again.
	if _, err := tx.Exec(ctx, `
		UPDATE automation_rules SET
			conditions       = COALESCE($3::jsonb, conditions),
			condition_groups = COALESCE($4::jsonb, condition_groups),
			actions          = COALESCE($5::jsonb, actions),
			branches         = COALESCE($6::jsonb, branches),
			version = version + 1, updated_at = now()
		WHERE id = $1 AND user_id = $2`,
		r.ID, userID, rw.columns[0], rw.columns[1], rw.columns[2], rw.columns[3]); err != nil {
		return err
	}
	if r.TriggerEvent != "on_gear_usage_update" {
		return nil
	}
	// Delivered matches are remembered per branch signature; carry them over
	// so a confirmed rewritten rule does not deliver the same match again.
	branches := 0
	if r.HasBranches() {
		var list []json.RawMessage
		if err := json.Unmarshal(r.Branches, &list); err == nil {
			branches = len(list)
		}
	}
	for b := -1; b < branches; b++ {
		before, after := gearUsageSignature(r, b), gearUsageSignature(next, b)
		if before == after {
			continue
		}
		if _, err := tx.Exec(ctx, `
			UPDATE gear_rule_action_state SET last_signature = $4
			 WHERE rule_id = $1 AND user_id = $2 AND last_signature = $3`,
			r.ID, userID, before, after); err != nil {
			return err
		}
	}
	return nil
}

// gearRefScan records how a rule refers to gear items.
type gearRefScan struct {
	ids     []string // every gear id named in a gear condition or set_gear action
	negated bool     // a gear condition tests the duplicate with an operator other than eq or in
}

func (s *gearRefScan) names(id string) bool { return slices.Contains(s.ids, id) }

// visitGearRefs calls visit for every gear reference anywhere in a decoded
// rule list: holder[key] is the value of a gear condition ("field":
// "gear_id") with its operator, or the gear of a set_gear action, which
// counts as "eq".
func visitGearRefs(v any, visit func(holder map[string]any, key, op string)) {
	switch node := v.(type) {
	case map[string]any:
		if node["field"] == "gear_id" {
			op, _ := node["op"].(string)
			visit(node, "value", op)
		}
		if params, ok := node["params"].(map[string]any); ok && node["action"] == "set_gear" {
			visit(params, "gear_id", "eq")
		}
		for _, child := range node {
			visitGearRefs(child, visit)
		}
	case []any:
		for _, child := range node {
			visitGearRefs(child, visit)
		}
	}
}

func scanGearRefs(v any, from string, scan *gearRefScan) {
	visitGearRefs(v, func(holder map[string]any, key, op string) {
		ids := gearIDsOf(holder[key])
		scan.ids = append(scan.ids, ids...)
		if op != "eq" && op != "in" && slices.Contains(ids, from) {
			scan.negated = true
		}
	})
}

// gearIDsOf returns the lower-cased ids of a single id or a list of ids.
func gearIDsOf(value any) []string {
	switch v := value.(type) {
	case string:
		return []string{strings.ToLower(strings.TrimSpace(v))}
	case []any:
		var out []string
		for _, item := range v {
			if s, ok := item.(string); ok {
				out = append(out, strings.ToLower(strings.TrimSpace(s)))
			}
		}
		return out
	}
	return nil
}

// decodeRuleJSON decodes a stored rule list keeping numbers as written;
// empty and null lists decode to nil.
func decodeRuleJSON(raw json.RawMessage) (any, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	return v, nil
}

// rewriteGearRefs replaces the gear id from with to in a decoded rule list.
func rewriteGearRefs(v any, from, to string) bool {
	changed := false
	visitGearRefs(v, func(holder map[string]any, key, _ string) {
		if value, ok := replaceGearID(holder[key], from, to); ok {
			holder[key] = value
			changed = true
		}
	})
	return changed
}

// replaceGearID rewrites a single id or a list of ids; a list keeps one
// entry for the kept item.
func replaceGearID(value any, from, to string) (any, bool) {
	matches := func(s string) bool { return strings.EqualFold(strings.TrimSpace(s), from) }
	switch v := value.(type) {
	case string:
		if matches(v) {
			return to, true
		}
	case []any:
		found := false
		for _, item := range v {
			if s, ok := item.(string); ok && matches(s) {
				found = true
			}
		}
		if !found {
			return value, false
		}
		out := make([]any, 0, len(v))
		seen := false
		for _, item := range v {
			s, ok := item.(string)
			if ok && (matches(s) || strings.EqualFold(strings.TrimSpace(s), to)) {
				if seen {
					continue
				}
				seen = true
				out = append(out, to)
				continue
			}
			out = append(out, item)
		}
		return out, true
	}
	return value, false
}
