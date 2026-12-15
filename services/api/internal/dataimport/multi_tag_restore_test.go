package dataimport

import (
	"fmt"
	"slices"
	"testing"
)

func TestRemapTagListsInRuleBranches(t *testing.T) {
	row := map[string]any{"branches": `[{"condition_groups":[{"conditions":[{"field":"tags","op":"contains_all","value":["first","second"]}]}]}]`}
	var mapped []string
	if err := mapRuleConditionIDs(row, func(kind, id string) string {
		if kind != "tag" {
			t.Fatal(kind)
		}
		mapped = append(mapped, id)
		return "new-" + id
	}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(mapped, []string{"first", "second"}) {
		t.Fatal(mapped)
	}
	mapped = nil
	if err := mapRuleConditionIDs(row, func(kind, id string) string { mapped = append(mapped, fmt.Sprintf("%s:%s", kind, id)); return id }); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(mapped, []string{"tag:new-first", "tag:new-second"}) {
		t.Fatal(mapped)
	}
}
