package automation

import (
	"encoding/json"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestCascadePreviewAndLiveAreIdempotent(t *testing.T) {
	db, ctx := openAutomationTestDB(t)
	owner := insertAutomationTestUser(t, db, ctx)
	id := insertTagConditionActivity(t, db, ctx, owner, "cycling")
	tag, err := db.CreateTag(ctx, owner, "Road", "#22C55E", "#FFFFFF", false, nil, nil, "", nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	var gear string
	if err := db.Pool.QueryRow(ctx, `INSERT INTO gear(user_id,name,type,scope) VALUES($1,'Tour','bike','bike') RETURNING id`, owner).Scan(&gear); err != nil {
		t.Fatal(err)
	}
	add := func(priority int, name, condition, actions string, stop bool) {
		t.Helper()
		_, err := db.CreateRule(ctx, owner, &model.AutomationRuleCreate{Name: name, Priority: priority, TriggerEvent: "on_manual_apply", Conditions: json.RawMessage("[" + condition + "]"), Actions: json.RawMessage("[" + actions + "]"), StopOnMatch: stop})
		if err != nil {
			t.Fatal(err)
		}
	}
	add(1, "Tag", `{"field":"sport_type","op":"eq","value":"cycling"}`, `{"action":"add_tag","params":{"tag_id":"`+tag.ID+`"}}`, false)
	add(2, "Gear", `{"field":"tags","op":"contains","value":"`+tag.ID+`"}`, `{"action":"set_gear","params":{"gear_id":"`+gear+`"}}`, false)
	add(3, "Title", `{"field":"gear_id","op":"eq","value":"`+gear+`"}`, `{"action":"set_name","params":{"template":"Ride {gear_name}"}}`, true)
	add(4, "Stopped", `{"field":"sport_type","op":"eq","value":"cycling"}`, `{"action":"set_name","params":{"template":"Incorrect"}}`, false)
	list, err := db.ListRules(ctx, owner)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		for _, compare := range []bool{false, true} {
			preview, err := SimulateSavedRules(ctx, db, owner, "", compare, 0, 10)
			if err != nil {
				t.Fatal(err)
			}
			matches := preview["matches"].([]map[string]any)
			if len(matches) != 1 {
				t.Fatalf("preview %v", matches)
			}
			hits := matches[0]["rules"].([]map[string]any)
			if len(hits) != 3 || hits[1]["rule_name"] != "Gear" || hits[2]["rule_name"] != "Title" {
				t.Fatalf("pass %d compare=%v: %v", i, compare, hits)
			}
		}
		changed, err := ApplyRulesToActivity(ctx, db, id, owner, list, Manual)
		if err != nil || changed != (i == 0) {
			t.Fatalf("pass %d: changed=%v err=%v", i, changed, err)
		}
		input, err := db.GetOwnedRuleInput(ctx, owner, id)
		if err != nil || input["title"] != "Ride Tour" || input["gear_name"] != "Tour" {
			t.Fatalf("pass %d title=%v gear=%v err=%v", i, input["title"], input["gear_name"], err)
		}
	}
}
