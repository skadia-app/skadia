package automation

import (
	"encoding/json"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestPreviewAndApplyTextGuards(t *testing.T) {
	db, ctx := openAutomationTestDB(t)
	owner := insertAutomationTestUser(t, db, ctx)
	id := insertTagConditionActivity(t, db, ctx, owner, "cycling")
	if _, err := db.Pool.Exec(ctx, `UPDATE users SET locale='en',units='imperial' WHERE id=$1`, owner); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `UPDATE activities SET title='Ride',title_is_manual=true,description='Notes',distance_m=1609.344 WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	_, err := db.CreateRule(ctx, owner, &model.AutomationRuleCreate{Name: "Title", TriggerEvent: "on_manual_apply", Conditions: json.RawMessage(`[{"field":"sport_type","op":"eq","value":"cycling"}]`), Actions: json.RawMessage(`[
 {"action":"set_description","params":{"template":"Notes","only_if_empty":false}},
 {"action":"prepend_title","params":{"template":"Before"}},
 {"action":"append_title","params":{"template":"{distance}","overwrite_manual":true}},
 {"action":"set_description","params":{"template":"Skip"}},
 {"action":"set_description","params":{"template":"{title}\n{distance}","only_if_empty":false}}
 ]`)})
	if err != nil {
		t.Fatal(err)
	}
	list, err := db.ListRules(ctx, owner)
	if err != nil {
		t.Fatal(err)
	}
	preview, err := SimulateSavedRules(ctx, db, owner, "", false, 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	hits := preview["matches"].([]map[string]any)[0]["rules"].([]map[string]any)
	if len(hits) != 5 {
		t.Fatalf("preview %v", hits)
	}
	for i, reason := range []string{"unchanged", "manual_title", "", "description_not_empty", ""} {
		got, _ := hits[i]["reason"].(string)
		if got != reason || hits[i]["suppressed"] != (reason != "") {
			t.Errorf("effect %d: %v, want reason %q", i, hits[i], reason)
		}
	}
	changed, err := ApplyRulesToActivity(ctx, db, id, owner, list, Manual)
	if err != nil || !changed {
		t.Fatalf("changed=%t err=%v", changed, err)
	}
	input, err := db.GetOwnedRuleInput(ctx, owner, id)
	if err != nil || input["title"] != "Ride 1.0 mi" || input["description"] != "Ride\n1.0 mi" {
		t.Fatalf("title=%q description=%q err=%v", input["title"], input["description"], err)
	}
}
