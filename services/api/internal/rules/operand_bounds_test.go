package rules

import (
	"encoding/json"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestBoundedActivityOperands(t *testing.T) {
	for _, tc := range []struct {
		field, op string
		value     any
		valid     bool
	}{
		{"local_start_hour", "eq", 0, true}, {"local_start_hour", "lt", 24, false},
		{"local_start_hour", "between", "1.5,23", false}, {"local_start_hour", "between", "0,23", true},
		{"moving_ratio", "between", "0,100.1", false}, {"moving_ratio", "gte", 12.5, true},
	} {
		c := Condition{Field: tc.field, Op: tc.op, Value: tc.value}
		if valid := normalizeOperand(fieldIndex[tc.field], &c, false) == ""; valid != tc.valid {
			t.Errorf("%+v valid=%v", tc, valid)
		}
	}
}

// Reading stops at an old time of day. A fault behind it, wherever it is, must
// not pass for an otherwise valid rule.
func TestOnlyLegacyTimes(t *testing.T) {
	const old = `{"field":"time_of_day","op":"eq","value":"morgen"}`
	const good = `{"field":"sport_type","op":"eq","value":"running"}`
	const act = `[{"action":"add_tag","params":{"tag_id":"00000000-0000-4000-8000-000000000001"}}]`
	branch := func(kind, conditions, actions string) string {
		return `{"type":"` + kind + `","condition_groups":[{"logic":"and","conditions":[` + conditions + `]}],"actions":` + actions + `}`
	}
	for name, tc := range map[string]struct {
		conditions, actions, branches string
		want                          bool
	}{
		"valid rule":         {conditions: good, actions: act},
		"old time":           {conditions: old, actions: act, want: true},
		"several old times":  {conditions: `{"field":"time_of_day","op":"in","value":["abend","morgen"]},` + good, actions: act, want: true},
		"later value":        {conditions: `{"field":"time_of_day","op":"in","value":["morgen","unknown"]}`, actions: act},
		"earlier value":      {conditions: `{"field":"time_of_day","op":"in","value":["unknown","morgen"]}`, actions: act},
		"later condition":    {conditions: old + `,{"field":"unknown","op":"eq","value":1}`, actions: act},
		"action":             {conditions: old, actions: `[{"action":"unknown"}]`},
		"no action":          {conditions: old, actions: `[]`},
		"old time in branch": {branches: `[` + branch("if", old, act) + `,` + branch("else_if", old, act) + `]`, want: true},
		"later branch":       {branches: `[` + branch("if", old, act) + `,` + branch("if", good, act) + `]`},
		"action in branch":   {branches: `[` + branch("if", old, act) + `,` + branch("else_if", good, `[{"action":"add_tag","params":{}}]`) + `]`},
	} {
		r := model.AutomationRule{TriggerEvent: "on_enrichment_complete", Conditions: json.RawMessage(`[` + tc.conditions + `]`), Actions: json.RawMessage(tc.actions), Branches: json.RawMessage(tc.branches)}
		if tc.actions == "" {
			r.Actions = json.RawMessage(`[]`)
		}
		if tc.branches == "" {
			r.Branches = nil
		}
		if got := OnlyLegacyTimes(r); got != tc.want {
			t.Errorf("%s: %v, want %v (%v)", name, got, tc.want, ValidateRule(r))
		}
	}
}
