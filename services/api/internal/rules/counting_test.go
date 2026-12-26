package rules

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
)

func TestCountingActionValidationAndExpansion(t *testing.T) {
	r := decisionRule(`[{"field":"distance_m","op":"gt","value":0}]`)
	r.Actions = json.RawMessage(`[{"action":"set_counting","params":{"areas":["gear","load"],"counts":false}}]`)
	r.Branches = json.RawMessage(`[{"type":"if","condition_groups":[{"logic":"and","conditions":[{"field":"distance_m","op":"gt","value":0}]}],"actions":[{"action":"set_counting","params":{"areas":["gear","load"],"counts":true}}]}]`)
	if err := NormalizeRule(&r, nil); err != nil {
		t.Fatal(err)
	}
	sensitive := CollectSensitiveActions(r)
	if len(sensitive) != 2 || sensitive[0].Action != "set_counting" || sensitive[1].Path != "branches[0].actions[0]" {
		t.Fatalf("sensitive actions: %+v", sensitive)
	}
	for _, counts := range []bool{true, false} {
		if !counts {
			r.Branches = nil
		}
		d := Decide(r, map[string]any{"distance_m": 1.0}, false)
		want := []ActivityChange{{Field: "exclude_from_load", Value: !counts}, {Field: "exclude_from_gear", Value: !counts}}
		if got := Apply(d.Actions); !slices.Equal(got, want) {
			t.Fatalf("counts=%t: decision=%+v changes=%+v", counts, d, got)
		}
		if writes := ActionWrites(d.Actions); len(writes) != 1 || !slices.Equal(writes[0].Fields(), want) {
			t.Fatalf("expected one atomic write, got %+v", writes)
		}
	}
}

func TestCountingActionRejectsInvalidAreaSets(t *testing.T) {
	for _, raw := range []string{
		`{"areas":["gear"]}`, `{"areas":["gear"],"counts":null}`, `{"areas":["gear"],"counts":"false"}`,
		`{"counts":false}`, `{"areas":[],"counts":true}`, `{"areas":"gear","counts":true}`,
		`{"areas":["load","unknown"],"counts":true}`, `{"areas":["load","load"],"counts":true}`,
		`{"areas":["load",null],"counts":true}`, `{"areas":["load",4],"counts":true}`,
	} {
		r := decisionRule(`[{"field":"distance_m","op":"gt","value":0}]`)
		r.Actions = json.RawMessage(`[{"action":"set_counting","params":` + raw + `}]`)
		if err := NormalizeRule(&r, nil); !errors.Is(err, ErrInvalidActionParams) {
			t.Errorf("%s: expected invalid params, got %v", raw, err)
		}
		if got := Apply([]Action{{Action: "set_counting", Params: json.RawMessage(raw)}}); len(got) != 0 {
			t.Errorf("%s: partial change %+v", raw, got)
		}
	}
}

func TestCountingLegacyActionScope(t *testing.T) {
	actions := []Action{
		{Action: "set_field", Params: json.RawMessage(`{"field":"exclude_from_stats","value":true}`)},
		{Action: "set_field", Params: json.RawMessage(`{"field":"exclude_from_heatmap","value":false}`)},
	}
	want := []ActivityChange{
		{Field: "exclude_from_totals", Value: true}, {Field: "exclude_from_load", Value: true},
		{Field: "exclude_from_records", Value: true}, {Field: "exclude_from_segments", Value: true},
		{Field: "exclude_from_places", Value: true}, {Field: "exclude_from_heatmap", Value: false},
	}
	if got := Apply(actions); !slices.Equal(got, want) {
		t.Fatalf("legacy fields = %+v", got)
	}
	if writes := ActionWrites(actions); len(writes) != 2 || len(writes[0].Fields()) != 5 {
		t.Fatalf("legacy writes = %+v", writes)
	}
}
