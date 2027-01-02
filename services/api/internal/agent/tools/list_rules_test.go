package tools

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func readCatalog(t *testing.T, gateway *Gateway, user, tool, args string) map[string]any {
	t.Helper()
	out, err := gateway.Read(t.Context(), ReadRequest{Access: agent.Assistant(), UserID: user, ToolName: tool, Args: json.RawMessage(args)})
	if err != nil {
		t.Fatal(err)
	}
	return out.Result.Result.(map[string]any)
}

func TestRuleCatalogInput(t *testing.T) {
	gateway := NewGateway(catalogTestRegistry(), &Deps{Access: grantedAccess()})
	for _, args := range []string{`{"query":null}`, `{"query":"  "}`, `{"rule_id":""}`, `{"rule_id":"private-marker"}`, `{"rule_id":null}`, `{"query":"x","rule_id":"00000000-0000-4000-8000-000000000001"}`, `{"offset":-1}`, `{"offset":1.5}`, `{"limit":0}`, `{"limit":21}`, `{"limit":null}`, `{"private-marker":true}`, `null`} {
		err := gateway.Authorize(t.Context(), ToolExecutionRequest{Access: agent.Assistant(), ToolName: "list_automation_rules", Args: json.RawMessage(args)})
		if _, ok := errors.AsType[agent.ToolInputError](err); !ok || strings.Contains(err.Error(), "private-marker") {
			t.Errorf("%s: %v", args, err)
		}
	}
}

func TestRuleCatalog(t *testing.T) {
	pool := testdb.Open(t)
	ctx := t.Context()
	user, other := insertActivityToolUser(t, pool), insertActivityToolUser(t, pool)
	access := &changingAccess{settings: agent.DefaultAccessSettings()}
	g := NewGateway(catalogTestRegistry(), &Deps{Readonly: testdb.OpenReadonly(t), Access: access.load})
	read := func(args string) map[string]any { return readCatalog(t, g, user, "list_automation_rules", args) }
	byID := func(id string) map[string]any { return read(fmt.Sprintf(`{"rule_id":" %s "}`, id)) }
	entry := func(id string) map[string]any { return byID(id)["entries"].([]map[string]any)[0] }
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	add := func(owner, name, trigger, conditions string) string {
		t.Helper()
		var id string
		if err := pool.QueryRow(ctx, `INSERT INTO automation_rules(user_id,name,priority,trigger_event,conditions,actions)
			VALUES ($1,$2,3,$3,$4,'[{"action":"notify","params":{"template":"private-marker"}}]') RETURNING id::text`, owner, name, trigger, conditions).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	const condition = `[{"field":"distance_m","op":"gt","value":100}]`
	const name = `Test%_\`
	a := add(user, name, "on_import", condition)
	b := add(user, name, "on_manual_apply", condition)
	foreign := add(other, name, "on_import", condition)
	add(user, "TestABC", "on_import", condition)
	for _, id := range []string{foreign, uuid.NewString()} {
		if page := byID(id); page["total"] != 0 || page["count"] != 0 || page["next_offset"] != nil {
			t.Fatal(page)
		}
	}
	if page := read(`{"query":"no match","offset":4}`); page["total"] != 0 || page["details_limited"] != nil {
		t.Error(page)
	}
	for i := range 3 {
		page := read(fmt.Sprintf(`{"query":" test%%_\\ ","offset":%d,"limit":1}`, i))
		if page["total"] != 2 {
			t.Fatal(page)
		}
		if i < 2 {
			want := []string{min(a, b), max(a, b)}[i]
			if page["entries"].([]map[string]any)[0]["id"] != want || (i == 0 && page["next_offset"] != 1) {
				t.Fatal(page)
			}
		} else if page["count"] != 0 || page["next_offset"] != nil {
			t.Fatal(page)
		}
	}
	if page := read("{}"); page["total"] != 3 || page["count"] != 2 || page["next_offset"] != 2 {
		t.Fatal(page)
	}
	for _, key := range []string{"definition", "definition_needs", "check_needs"} {
		if row := entry(b); row[key] != nil {
			t.Errorf("the assistant's list grew by %s", key)
		}
	}
	if row := entry(b); row["diagnostic"] != (model.RuleDiagnostic{Code: "external_suppressed", Path: "actions[0].action"}) || row["delivery_enabled"] != nil {
		t.Fatal(row)
	}
	missing := `{"field":"has_tag","op":"eq","value":"` + uuid.NewString() + `"}`
	exec(`UPDATE automation_rules SET conditions=$2,last_warning_code='invalid_reference',last_warning_message='private-marker',last_warning_at=now() WHERE id=$1`, a, "["+missing+"]")
	row := entry(a)
	if row["last_warning_code"] != "invalid_reference" || row["last_warning_at"] == nil || row["check"] != "checked" || row["diagnostic"] != (model.RuleDiagnostic{Code: "invalid_reference", Path: "conditions[0].value"}) || strings.Contains(fmt.Sprint(row), "private-marker") {
		t.Fatal(row)
	}
	mixed := add(user, "Mixed", "on_enrichment_complete", "["+missing+`,{"field":"has_segment_effort","op":"eq","value":"`+uuid.NewString()+`"}]`)
	if row := entry(mixed); row["check"] != "not_checked" || row["reason"] != "source_unavailable" || row["diagnostic"] != nil {
		t.Fatal(row)
	}
	// Structural errors can precede a segment condition or follow it.
	exec(`UPDATE automation_rules SET actions='[]' WHERE id=$1`, mixed)
	if row := entry(mixed); row["check"] != "not_checked" || row["diagnostic"] != nil {
		t.Error(row)
	}
	exec(`UPDATE automation_rules SET conditions='[]',branches=$2 WHERE id=$1`, mixed,
		`[{"type":"else","condition_groups":[{"conditions":[{"field":"has_segment_effort","op":"eq","value":"`+uuid.NewString()+`"}]}]}]`)
	if row := entry(mixed); row["check"] != "not_checked" || row["diagnostic"] != nil {
		t.Error(row)
	}
	exec(`UPDATE automation_rules SET branches='[]',conditions=$2 WHERE id=$1`, mixed, condition)
	if row := entry(mixed); row["check"] != "checked" || row["diagnostic"] != (model.RuleDiagnostic{Code: "missing_actions", Path: "actions"}) {
		t.Error(row)
	}
	gear := add(user, "Gear", "on_gear_usage_update", `[{"field":"gear_total_activities","op":"gte","value":0}]`)
	db := &database.DB{Pool: pool}
	r, err := db.GetRule(ctx, gear, user)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetGearDelivery(ctx, user, gear, true, database.GearDefinitionDigest(*r)); err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE automation_rules SET is_active=false WHERE id=$1`, gear)
	if row := entry(gear); row["delivery_enabled"] != true || row["is_active"] != false {
		t.Fatal(row)
	}
	exec(`UPDATE automation_rules SET name='Changed', is_active=true WHERE id=$1`, gear)
	if row := entry(gear); row["delivery_enabled"] != false || row["is_active"] != true {
		t.Fatal(row)
	}
	// Restore the old approval after the edit trigger cleared it.
	exec(`UPDATE automation_rules SET gear_delivery_digest=decode($2,'hex') WHERE id=$1`, gear, database.GearDefinitionDigest(*r))
	var stored bool
	if err := pool.QueryRow(ctx, `SELECT gear_delivery_digest IS NOT NULL FROM automation_rules WHERE id=$1`, gear).Scan(&stored); err != nil || !stored {
		t.Fatalf("missing stale approval: %v", err)
	}
	if row := entry(gear); row["delivery_enabled"] != false {
		t.Fatal(row)
	}
	for _, scope := range []agent.ReadScope{agent.ScopeActivities, agent.ScopeGear} {
		access.settings = agent.DefaultAccessSettings()
		access.revoke(scope)
		if row := entry(a); row["check"] != "not_checked" || row["diagnostic"] != nil || row["last_warning_code"] != "invalid_reference" {
			t.Fatal(row)
		}
	}
}

func TestRuleCatalogSafeFields(t *testing.T) {
	for _, kind := range []string{"electric_sync", "indoor_sync", "virtual_sync", "round_trip", "private-marker"} {
		code := "private-marker"
		row := ruleListEntry(model.AutomationRule{IsSystem: true, SystemType: &kind, LastWarningCode: &code, Name: "a\n\u202e" + strings.Repeat("ü", 50), TriggerEvent: code})
		if row["readonly_sync"] != strings.HasSuffix(kind, "_sync") || row["last_warning_at"] != nil || row["last_warning_code"] != "unknown" || row["name_limited"] != true || row["name"] != "a "+strings.Repeat("ü", 38) || strings.Contains(fmt.Sprint(row), code) {
			t.Fatal(row)
		}
	}
	if d := safeRuleDiagnostic(model.RuleDiagnostic{Code: "unexpected", Path: "actions[0].private"}); d.Code != "unknown" || d.Path != "rule" {
		t.Fatal(d)
	}
}
