package database

import (
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func gearMergeCreateRule(t *testing.T, db *DB, userID string, create model.AutomationRuleCreate) *model.AutomationRule {
	t.Helper()
	r, err := db.CreateRule(t.Context(), userID, &create)
	if err != nil {
		t.Fatalf("create rule %q: %v", create.Name, err)
	}
	return r
}

func gearMergeLoadRule(t *testing.T, db *DB, id string) *model.AutomationRule {
	t.Helper()
	r, err := scanRule(db.Pool.QueryRow(t.Context(), `SELECT `+ruleSelectCols+` FROM automation_rules WHERE id = $1`, id))
	if err != nil || r == nil {
		t.Fatalf("load rule %s: %v", id, err)
	}
	return r
}

func gearMergeRuleText(r *model.AutomationRule) string {
	return string(r.Conditions) + string(r.ConditionGroups) + string(r.Actions) + string(r.Branches)
}

// gearMergeConfirmDelivery confirms delivery of a usage rule and remembers
// a delivered match of gearID under the signature of branch.
func gearMergeConfirmDelivery(t *testing.T, db *DB, userID string, r *model.AutomationRule, gearID string, branch int) {
	t.Helper()
	if err := db.SetGearDelivery(t.Context(), userID, r.ID, true, GearDefinitionDigest(*r)); err != nil {
		t.Fatalf("confirm delivery of %q: %v", r.Name, err)
	}
	if _, err := db.Pool.Exec(t.Context(), `
		INSERT INTO gear_rule_action_state (user_id, rule_id, gear_id, last_signature) VALUES ($1, $2, $3, $4)`,
		userID, r.ID, gearID, gearUsageSignature(*r, branch)); err != nil {
		t.Fatalf("remember match: %v", err)
	}
}
