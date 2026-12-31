package tools

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/calendar"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestAssistantTitlePolicy(t *testing.T) {
	f := newAssignment(t)
	ctx := t.Context()
	deps := &Deps{DB: f.Deps.DB, Readonly: testdb.OpenReadonly(t)}
	f.exec(t, `UPDATE activities SET title=NULL,title_auto='Seenrunde' WHERE id=$1`, f.a)
	for _, tc := range []struct {
		tool, key, field, args string
	}{
		{"query_activities", "activities", "title", `{"title_search":"seen"}`},
		{"query_records", "records", "title", `{"title_search":"seen"}`},
		{"aggregate_stats", "data", "activity_count", `{"title_search":"seen"}`},
		{"query_activity_terrain_summary", "activities", "title", `{"title_query":"seen"}`},
		{"resolve_entity", "matches", "name", `{"entity_type":"activity","query":"seen"}`},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			reg := NewRegistry()
			RegisterAll(reg)
			tool, _ := reg.Get(tc.tool)
			got, err := tool.ExecuteRead(ctx, deps, f.user, json.RawMessage(tc.args))
			if err != nil {
				t.Fatal(err)
			}
			rows := got.(map[string]any)[tc.key].([]map[string]any)
			var want any = "Seenrunde"
			if tc.field == "activity_count" {
				want = int64(1)
			}
			if len(rows) != 1 || rows[0][tc.field] != want || rows[0]["matched_title"] != nil {
				t.Errorf("%v", rows)
			}
		})
	}
	for _, tc := range []struct {
		policy, entered, query, want, match string
		enabled, manual                     bool
	}{
		{"auto_first", "", "Seen", "", "Seenrunde", false, false},
		{"auto_first", "Morgenfahrt", "Morgen", "Seenrunde", "Morgenfahrt", true, false},
		{"source_first", "Morgenfahrt", "Seen", "Morgenfahrt", "Seenrunde", true, false},
		{"auto_first", "Morgenfahrt", "Seen", "Morgenfahrt", "Seenrunde", false, false},
		{"auto_first", "Morgenfahrt", "Seen", "Morgenfahrt", "Seenrunde", true, true},
		{"auto_first", "", "Seen", "Seenrunde", "", true, true},
	} {
		f.exec(t, `INSERT INTO user_enrichment_settings(user_id,enable_auto_naming,auto_title_display_policy) VALUES($1,$2,$3)
 ON CONFLICT(user_id) DO UPDATE SET enable_auto_naming=$2, auto_title_display_policy=$3`, f.user, tc.enabled, tc.policy)
		f.exec(t, `UPDATE activities SET title=$2,title_is_manual=$3 WHERE id=$1`, f.a, tc.entered, tc.manual)
		got, err := executeQueryActivities(ctx, deps, f.user, fmt.Appendf(nil, `{"title_search":%q}`, tc.query))
		if err != nil {
			t.Fatal(err)
		}
		rows := got.(map[string]any)["activities"].([]map[string]any)
		if len(rows) != 1 || rows[0]["title"] != tc.want || stringValue(rows[0]["matched_title"]) != tc.match {
			t.Errorf("%+v: %v", tc, rows)
		}
	}
	f.exec(t, `UPDATE user_enrichment_settings SET enable_auto_naming=false WHERE user_id=$1`, f.user)
	got, err := executeResolveEntity(ctx, deps, f.user, json.RawMessage(`{"entity_type":"activity","query":"seen"}`))
	if err != nil {
		t.Fatal(err)
	}
	terrain, err := executeQueryActivityTerrainSummary(ctx, deps, f.user, json.RawMessage(`{"title_query":"seen"}`))
	if err != nil {
		t.Fatal(err)
	}
	rows := terrain.(map[string]any)["activities"].([]map[string]any)
	if len(rows) != 1 || rows[0]["title"] != "" || rows[0]["matched_title"] != "Seenrunde" {
		t.Errorf("terrain fallback: %v", rows)
	}
	matches := got.(map[string]any)["matches"].([]map[string]any)
	if len(matches) != 1 || matches[0]["name"] != "running" || matches[0]["matched_title"] != "Seenrunde" {
		t.Errorf("sport fallback: %v", matches)
	}
}

func TestAssistantTitleScopes(t *testing.T) {
	f := newAssignment(t)
	ctx := t.Context()
	f.Deps.Readonly = testdb.OpenReadonly(t)
	f.exec(t, `UPDATE activities SET title='Testlauf Uhr',is_group_secondary=true WHERE id=$1`, f.b)
	f.exec(t, `WITH grp AS (INSERT INTO recording_groups(user_id,primary_activity_id,primary_choice) VALUES($1,$2,'user') RETURNING id)
 INSERT INTO recording_group_members(group_id,activity_id) SELECT grp.id,m.id FROM grp,unnest(ARRAY[$2,$3]::uuid[]) m(id)`, f.user, f.a, f.b)
	parent := insertActivityToolActivity(t, f.Deps.DB.Pool, f.user, "Weekend")
	leg := insertActivityToolActivity(t, f.Deps.DB.Pool, f.user, "Climb")
	f.exec(t, `UPDATE activities SET sport_type='multisport' WHERE id=$1`, parent)
	f.exec(t, `UPDATE activities SET parent_id=$1,title_auto='Schlussanstieg' WHERE id=$2`, parent, leg)
	for query, id := range map[string]string{"Testlauf Uhr": f.a, "Schlussanstieg": parent} {
		raw := fmt.Appendf(nil, `{"title_search":%q}`, query)
		result, err := executeQueryActivities(ctx, f.Deps, f.user, raw)
		if err != nil {
			t.Fatal(err)
		}
		rows := result.(map[string]any)["activities"].([]map[string]any)
		if !slices.ContainsFunc(rows, func(row map[string]any) bool { return row["id"] == id && row["matched_title"] == query }) {
			t.Errorf("%s: %v", query, rows)
		}
		stats, err := executeAggregateStats(ctx, f.Deps, f.user, raw)
		if err != nil || stats.(map[string]any)["data"].([]map[string]any)[0]["activity_count"] != int64(1) {
			t.Errorf("count %s: %v %v", query, stats, err)
		}
		records, err := executeQueryRecords(ctx, f.Deps, f.user, raw)
		if err != nil {
			t.Fatal(err)
		}
		ranked := records.(map[string]any)["records"].([]map[string]any)
		if len(ranked) == 0 || ranked[0]["matched_title"] != query {
			t.Errorf("%s: %v", query, ranked)
		}
		sql, params := buildComparePeriodSQL(f.user, calendar.Range{}, activitySelectionCriteria{TitleSearch: query}, database.OutingCalendar{})
		compared, err := queryRowsForUser(ctx, f.Deps, f.user, sql, params...)
		if err != nil || len(compared) != 1 || compared[0]["count"] != int64(1) {
			t.Errorf("period count %s: %v %v", query, compared, err)
		}
		preview := previewSelection(t, f.Deps, f.user, uuid.NewString(), string(raw))
		p, err := prepareBulkTagActivities(ctx, f.Deps, f.user, fmt.Appendf(nil, `{"tag_name":"Sample","mode":"add","selection":%s}`, raw))
		if id == f.a {
			if _, ok := errors.AsType[agent.ToolInputError](err); !ok || preview["count"] != 0.0 || preview["selection_ref"] != nil {
				t.Errorf("group: %v %v", preview, err)
			}
		} else {
			var bound bulkTagActivitiesArgs
			sample := preview["sample_activities"].([]any)
			if err != nil || json.Unmarshal(p.Args, &bound) != nil || !slices.Equal(bound.PreparedActivityIDs, []string{leg}) || len(sample) != 1 ||
				sample[0].(map[string]any)["id"] != leg || sample[0].(map[string]any)["matched_title"] != query {
				t.Errorf("leg: %v %v", preview, err)
			}
		}
	}
	for _, tc := range []struct{ tool, args string }{
		{"resolve_entity", `{"entity_type":"activity","query":"Testlauf Uhr"}`},
		{"query_activity_terrain_summary", `{"title_query":"Testlauf Uhr"}`},
	} {
		reg := NewRegistry()
		RegisterAll(reg)
		tool, _ := reg.Get(tc.tool)
		got, err := tool.ExecuteRead(ctx, f.Deps, f.user, json.RawMessage(tc.args))
		if err != nil || got.(map[string]any)["count"] != 0 {
			t.Errorf("%s matched a secondary: %v %v", tc.tool, got, err)
		}
	}
	f.exec(t, `UPDATE activities SET title='B Peak',title_auto='A Peak' WHERE id=$1`, f.b)
	for _, tc := range []struct{ own, want string }{
		{"Z Peak\n\u202e" + strings.Repeat("ü", 150), "Z Peak " + strings.Repeat("ü", 92) + "…"},
		{"", "A Peak"},
	} {
		f.exec(t, `UPDATE activities SET title_auto=$2 WHERE id=$1`, f.a, tc.own)
		got, err := executeQueryActivities(ctx, f.Deps, f.user, json.RawMessage(`{"title_search":"Peak"}`))
		if err != nil {
			t.Fatal(err)
		}
		rows := got.(map[string]any)["activities"].([]map[string]any)
		if len(rows) != 1 || rows[0]["matched_title"] != tc.want {
			t.Errorf("match order: %v", rows)
		}
	}
}

func TestAssistantTitleConfirmation(t *testing.T) {
	f := newAssignment(t)
	long := "Peak " + strings.Repeat("ü", 150)
	for _, title := range []string{"Peak\n\u202e" + strings.Repeat("ü", 150), ""} {
		f.exec(t, `UPDATE activities SET title=NULL,title_auto=$2,started_at='2026-02-28 23:30:00Z',timezone='Europe/Berlin' WHERE id=$1`, f.a, title)
		p := f.prepare(t, f.request("add", f.a))
		rename, err := summarizeRenameActivity(t.Context(), f.Deps, f.user, fmt.Appendf(nil, `{"activity_id":%q,"title":"New"}`, f.a))
		if err != nil {
			t.Fatal(err)
		}
		for _, params := range []map[string]any{p.SummaryParams, rename.Params} {
			if title != "" {
				if params["activity"] != long {
					t.Errorf("%v", params)
				}
			} else if params["activity_sport"] != "running" || params["activity_date"] != "2026-03-01" || params["activity"] != "running 2026-03-01" {
				t.Errorf("%v", params)
			}
		}
	}
}
