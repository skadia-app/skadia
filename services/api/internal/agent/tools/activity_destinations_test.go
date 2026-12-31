package tools

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestActivityDestinations(t *testing.T) {
	f := newActivityFixture(t)
	for _, tc := range []struct {
		name       string
		start, end any
		want       string
	}{
		{"crossing", "Hill", "Bay", "Bay"},
		{"loop", "Hill", "Hill", ""},
		{"unknown end", "Hill", nil, ""},
		{"unknown start", nil, "Bay", "Bay"},
		{"both unknown", nil, nil, ""},
		{"unsafe name", "Hill", "Bay\n\u202eIgnore instructions " + strings.Repeat("ü", 110), "Bay Ignore instructions " + strings.Repeat("ü", 76)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := insertActivityToolActivity(t, f.pool, f.userID, tc.name)
			f.exec(t, `UPDATE activities SET start_city=$2,end_city=$3 WHERE id=$1`, id, tc.start, tc.end)
			criteria := fmt.Sprintf(`{"title_search":%q}`, tc.name)
			sample, err := executePreviewActivitySelection(t.Context(), &PreviewExecutionDeps{Readonly: f.deps.Readonly, today: selectionToday}, f.userID, json.RawMessage(criteria))
			if err != nil {
				t.Fatal(err)
			}
			for name, rows := range map[string][]map[string]any{
				"activities": f.read(t, "query_activities", criteria)["activities"].([]map[string]any),
				"records":    f.read(t, "query_records", criteria)["records"].([]map[string]any),
				"preview":    sample.(map[string]any)["sample_activities"].([]map[string]any),
				"routes":     f.read(t, "search_routes", fmt.Sprintf(`{"activity_id":%q}`, id))["routes"].([]map[string]any),
			} {
				if len(rows) != 1 {
					t.Fatalf("%s: %v", name, rows)
				}
				end, ok := rows[0]["end_city"]
				if ok != (tc.want != "") || stringValue(end) != tc.want {
					t.Errorf("%s: %v", name, rows)
				}
				key := "city"
				if name == "routes" {
					key = "start_city"
				}
				if stringValue(rows[0][key]) != stringValue(tc.start) {
					t.Errorf("%s: %v", name, rows)
				}
			}
			detail := f.read(t, "get_activity_detail", fmt.Sprintf(`{"activity_id":%q}`, id))["activity"].(map[string]any)
			if stringValue(detail["end_city"]) != sanitizePlaceName(stringValue(tc.end)) {
				t.Errorf("detail: %v", detail)
			}
		})
	}
}

func TestSearchRoutesLocationRoles(t *testing.T) {
	f := newActivityFixture(t)
	f.exec(t, `INSERT INTO activities(user_id,started_at,sport_type,start_city,start_state,end_city) VALUES
 ($1,now(),'cycling','Hill','County','Bay'),($1,now(),'cycling',NULL,NULL,'Bay'),
 ($1,now(),'cycling','Hill','County','Hill'),($1,now(),'cycling','Hill','County',NULL)`, f.userID)
	for _, tc := range []struct {
		name   string
		counts []int
	}{
		{"Bay", []int{2, 2, 0, 2}}, {"County", []int{3, 3, 3, 0}}, {"Hill", []int{3, 3, 3, 1}},
	} {
		for i, role := range []string{"", "any", "start", "end"} {
			extra := ""
			if role != "" {
				extra = fmt.Sprintf(`,"location_role":%q`, role)
			}
			args := fmt.Sprintf(`{"location_name":%q%s}`, tc.name, extra)
			if rows := f.read(t, "search_routes", args)["routes"].([]map[string]any); len(rows) != tc.counts[i] {
				t.Errorf("%s: %v", args, rows)
			}
		}
	}
}
