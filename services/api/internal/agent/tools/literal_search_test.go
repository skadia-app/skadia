package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestLiteralActivitySearch(t *testing.T) {
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	deps := &Deps{Readonly: testdb.OpenReadonly(t)}
	user := insertActivityToolUser(t, pool)
	if _, err := pool.Exec(t.Context(), `INSERT INTO activities(user_id, sport_type, title, started_at)
 VALUES ($1,'running','100% a_b c\d', now()), ($1,'running','1000 axb cd',now())`, user); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{"100%", "a_b", `c\d`} {
		list, err := db.ListActivities(t.Context(), user, "", 20, "started_at", "desc", model.ActivityFilters{Search: query})
		if err != nil || len(list.Activities) != 1 || list.Activities[0].Title == nil || *list.Activities[0].Title != `100% a_b c\d` {
			t.Errorf("list %q: expected exactly the literal match, err=%v", query, err)
		}
		raw, _ := json.Marshal(resolveEntityArgs{EntityType: "activity", Query: query})
		result, err := executeResolveEntity(t.Context(), deps, user, raw)
		if err != nil {
			t.Fatal(err)
		}
		rows := result.(map[string]any)["matches"].([]map[string]any)
		if len(rows) != 1 || rows[0]["name"] != `100% a_b c\d` {
			t.Errorf("resolve %q: %v", query, rows)
		}
	}
}

func TestLiteralToolSearch(t *testing.T) {
	fx := newGearToolFixture(t)
	ctx := reading(t.Context(), agent.ScopeDocumentsText)
	deps := &Deps{Readonly: testdb.OpenReadonly(t)}
	// Segment search includes public rows even when another account owns them.
	t.Cleanup(func() {
		for _, sql := range []string{"DELETE FROM segments WHERE created_by=$1", "DELETE FROM planned_routes WHERE user_id=$1"} {
			if _, err := fx.pool.Exec(context.Background(), sql, fx.userID); err != nil {
				t.Error(err)
			}
		}
	})
	literal := `100% a_b c\d` + fx.userID[:8]
	for i, name := range []string{literal, "1000 axb cd" + fx.userID[:8]} {
		gear := fx
		gear.gearID = fx.insertGear(t, name, name+".road", "bike", false)
		gear.insertComponent(t, "Wheel", "wheel")
		insertSearchDocument(t, gear, fmt.Sprintf("sample%d.pdf", i), name, "")
		insertRouteLocationTag(t, fx.pool, fx.userID, name, "standort", 1, 2)
		for _, sql := range []string{
			`INSERT INTO activities(user_id, sport_type, title, start_city, started_at, distance_m) VALUES ($1,'running',$2,$2,now(),1234)`,
			`INSERT INTO segments(created_by,name,visibility,sport_group,allowed_predicates,distance_m) VALUES ($1,$2,'private','cycling','[{"sport":"cycling"}]',1234)`,
			`INSERT INTO planned_routes(user_id,name,geometry,waypoints,segments) VALUES ($1,$2,ST_GeomFromText('LINESTRING(1 1,2 2)',4326),'[]','[]')`,
		} {
			if _, err := fx.pool.Exec(ctx, sql, fx.userID, name); err != nil {
				t.Fatal(err)
			}
		}
	}
	reg := NewRegistry()
	RegisterAll(reg)
	// The second row would match if the percent or underscore were wildcards
	// and the backslash escaped the following letter.
	for _, tc := range []struct {
		tool, args, key, field string
		want                   any
	}{
		{"resolve_entity", `{"entity_type":"tag","query":%q}`, "matches", "name", literal},
		{"resolve_entity", `{"entity_type":"route","query":%q}`, "matches", "name", literal},
		{"resolve_entity", `{"entity_type":"gear","query":%q}`, "matches", "name", literal},
		{"resolve_entity", `{"entity_type":"segment","query":%q}`, "matches", "name", literal},
		{"find_gear", `{"query":%q}`, "gear", "name", literal},
		{"find_gear", `{"query":"100","type":%q}`, "gear", "name", literal},
		{"gear_list", `{"type":%q}`, "gear", "name", literal},
		{"query_gear_maintenance", `{"gear_query":%q}`, "components", "gear_name", literal},
		{"resolve_user_location", `{"query":%q}`, "candidates", "name", literal},
		{"query_segments", `{"query":%q,"include_efforts":false}`, "segments", "name", literal},
		{"search_routes", `{"location_name":%q}`, "routes", "start_city", literal},
		{"search_documents", `{"query":%q}`, "documents", "original_filename", "sample0.pdf"},
		{"query_activities", `{"title_search":%q}`, "activities", "title", literal},
		{"aggregate_stats", `{"title_search":%q}`, "data", "activity_count", int64(1)},
		{"query_records", `{"title_search":%q}`, "records", "title", literal},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			tool, ok := reg.Get(tc.tool)
			if !ok {
				t.Fatal("missing tool")
			}
			result, err := tool.ExecuteRead(ctx, deps, fx.userID, fmt.Appendf(nil, tc.args, literal))
			if err != nil {
				t.Fatal(err)
			}
			rows := result.(map[string]any)[tc.key].([]map[string]any)
			if len(rows) != 1 || rows[0][tc.field] != tc.want {
				t.Errorf("want only literal match, got %v", rows)
			}
		})
	}
}
