package tools

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestTagCatalog(t *testing.T) {
	pool := testdb.Open(t)
	seed := testdb.SeedRecordingGroups(t, pool)
	access := &changingAccess{settings: agent.DefaultAccessSettings()}
	g := NewGateway(catalogTestRegistry(), &Deps{Readonly: testdb.OpenReadonly(t), Access: access.load})
	read := func(args string) map[string]any { return readCatalog(t, g, seed.UserID, "list_tags", args) }
	for _, args := range []string{`{"query":"private-marker"}`, `{"limit":null}`, `{"offset":-1}`, `{"limit":21}`, `[]`} {
		err := g.Authorize(t.Context(), ToolExecutionRequest{Access: agent.Assistant(), ToolName: "list_tags", Args: json.RawMessage(args)})
		if _, ok := errors.AsType[agent.ToolInputError](err); !ok || strings.Contains(err.Error(), "private-marker") {
			t.Errorf("%s: %v", args, err)
		}
	}
	if _, err := pool.Exec(t.Context(), `UPDATE activities SET tags=ARRAY['orphan'] WHERE id=$1`, seed.Activities["repeat"]); err != nil {
		t.Fatal(err)
	}
	page := read("{}")
	if page["counts_available"] != true || page["total"] != 5 || page["count"] != 5 || page["next_offset"] != nil {
		t.Fatal(page)
	}
	for i, row := range page["entries"].([]map[string]any) {
		if row["id"] != seed.Tags[[]string{"both", "second", "brick", "lone", "dropped"}[i]] || row["activity_count"] != []int{2, 2, 1, 1, 0}[i] || row["system_code"] != nil {
			t.Fatal(row)
		}
	}
	if row := read(`{"limit":1,"offset":1}`)["entries"].([]map[string]any)[0]; row["name"] != "second" {
		t.Fatal(row)
	}
	if _, err := pool.Exec(t.Context(), `INSERT INTO tags(user_id,name,color,is_system,category,system_code) VALUES
		($1,'rain','#112233',true,'other','weather_rain'),
		($1,'new','#112233',true,'weather','unknown-code'),
		($1,'long','#112233',false,$2,NULL)`, seed.UserID, strings.Repeat("ü", 22)); err != nil {
		t.Fatal(err)
	}
	access.revoke(agent.ScopeActivities)
	page = read("{}")
	if page["counts_available"] != false || page["order"] != "name,id" || page["total"] != 8 || page["next_offset"] != 5 {
		t.Fatal(page)
	}
	for i, row := range page["entries"].([]map[string]any) {
		if row["name"] != []string{"both", "brick", "dropped", "lone", "long"}[i] || row["activity_count"] != nil {
			t.Fatal(row)
		}
		if i == 4 && (row["category_limited"] != true || row["category"] != strings.Repeat("ü", 20)) {
			t.Fatal(row)
		}
	}
	rows := read(`{"offset":5}`)["entries"].([]map[string]any)
	for i, code := range []string{"unknown", "weather_rain"} {
		if rows[i]["system_code"] != code || rows[i]["import_condition_allowed"] != false || rows[i]["activity_count"] != nil {
			t.Fatal(rows)
		}
	}
	if page := read(`{"offset":50}`); page["total"] != 8 || page["count"] != 0 || page["next_offset"] != nil {
		t.Fatal(page)
	}
	access.revoke(agent.ScopeTags)
	if err := g.Authorize(t.Context(), ToolExecutionRequest{Access: agent.Assistant(), ToolName: "list_tags", UserID: seed.UserID, Args: json.RawMessage("{}")}); err == nil {
		t.Fatal("tag access revoked")
	}
}
