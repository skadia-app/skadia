package database

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestMultiTagMergeDeduplicatesAndRetainsDeleteDependency(t *testing.T) {
	db, user := newTagLifecycleTestEnv(t)
	ctx := t.Context()
	add := func(name string) string {
		tag, err := db.CreateTag(ctx, user, name, "#2563EB", "#FFFFFF", false, nil, nil, "", nil, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		return tag.ID
	}
	source, target := add("Source"), add("Target")
	rule, err := db.CreateRule(ctx, user, &model.AutomationRuleCreate{Name: "Both", Conditions: json.RawMessage(`[{"field":"tags","op":"contains_all","value":["` + target + `","` + source + `"]}]`), Actions: json.RawMessage(`[{"action":"set_visibility","params":{"visibility":"private"}}]`)})
	if err != nil {
		t.Fatal(err)
	}
	impact, err := db.GetTagDeleteImpact(ctx, user, source)
	if err != nil || impact.AutomationRuleRefs != 1 {
		t.Fatalf("second tag ignored: %+v %v", impact, err)
	}
	if _, err := db.MergeTag(ctx, target, source, user); err != nil {
		t.Fatal(err)
	}
	saved, err := db.GetRule(ctx, rule.ID, user)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(saved.Conditions), source) || strings.Count(string(saved.Conditions), target) != 1 || saved.Version != rule.Version+1 {
		t.Fatalf("version=%d, conditions=%s", saved.Version, saved.Conditions)
	}
}
