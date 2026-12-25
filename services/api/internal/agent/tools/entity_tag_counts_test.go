package tools

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// The assistant finds a tag with the number of activities the app shows, with
// the rights of its restricted database login. The recordings are those of
// testdb.SeedRecordingGroups.
func TestResolveTagCountsOutings(t *testing.T) {
	pool := testdb.Open(t)
	seed := testdb.SeedRecordingGroups(t, pool)
	deps := &Deps{Readonly: testdb.OpenReadonly(t)}
	find := func(user, query string, limit int) []string {
		t.Helper()
		result, err := executeResolveEntity(t.Context(), deps, user, json.RawMessage(fmt.Sprintf(`{"entity_type":"tag","query":%q,"limit":%d}`, query, limit)))
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, match := range result.(map[string]any)["matches"].([]map[string]any) {
			got = append(got, fmt.Sprintf("%v %v %v", match["entity_type"], match["name"], match["activity_count"]))
		}
		return got
	}
	for _, tt := range []struct {
		user, query string
		limit       int
		want        []string
	}{
		{seed.UserID, "", 20, []string{"tag both 2", "tag brick 1", "tag dropped 0", "tag lone 1", "tag second 2"}},
		{seed.UserID, "", 2, []string{"tag both 2", "tag brick 1"}},
		{seed.UserID, "SEC", 20, []string{"tag second 2"}},
		{seed.UserID, "missing", 20, nil},
		{seed.OtherID, "", 20, []string{"tag both 1"}},
	} {
		if got := find(tt.user, tt.query, tt.limit); !slices.Equal(got, tt.want) {
			t.Errorf("%q: %v, want %v", tt.query, got, tt.want)
		}
	}
}

// The list and the statistics find an activity by the tag of its second device.
// The preview of a change shows the rows with the tag, which are those the write
// tools change.
func TestTagCriterionReadsAllRecordings(t *testing.T) {
	pool := testdb.Open(t)
	seed := testdb.SeedRecordingGroups(t, pool)
	readonly := testdb.OpenReadonly(t)
	names := map[string]string{}
	for name, id := range seed.Activities {
		names[id] = name
	}
	found := func(rows []map[string]any) []string {
		t.Helper()
		var got []string
		for _, row := range rows {
			got = append(got, names[fmt.Sprint(row["id"])])
		}
		slices.Sort(got)
		return got
	}
	for _, tt := range []struct {
		tag           string
		listed, owned []string
		count         int64
	}{
		{"SECOND", []string{"excluded", "pair", "triathlon"}, nil, 2},
		{"both", []string{"pair", "repeat"}, []string{"pair", "repeat"}, 2},
		{"brick", []string{"triathlon", "triathlon run"}, []string{"triathlon run"}, 1},
		{"dropped", nil, nil, 0},
	} {
		args := json.RawMessage(fmt.Sprintf(`{"tag_name":%q,"date_from":"2026-01-01","date_to":"2026-12-31"}`, tt.tag))
		result, err := executeQueryActivities(t.Context(), &Deps{Readonly: readonly}, seed.UserID, args)
		if err != nil {
			t.Fatal(err)
		}
		rows := result.(map[string]any)["activities"].([]map[string]any)
		if got := found(rows); !slices.Equal(got, tt.listed) {
			t.Errorf("list with %s: %v, want %v", tt.tag, got, tt.listed)
		}
		for _, row := range rows {
			name := names[fmt.Sprint(row["id"])]
			if _, other := row["tag_only_at_other_recording"]; other == slices.Contains(tt.owned, name) {
				t.Errorf("list with %s: tag of %s only at another recording = %v", tt.tag, name, other)
			}
		}
		result, err = executePreviewActivitySelection(t.Context(), &PreviewExecutionDeps{Readonly: readonly}, seed.UserID, args)
		if err != nil {
			t.Fatal(err)
		}
		if got := found(result.(map[string]any)["sample_activities"].([]map[string]any)); !slices.Equal(got, tt.owned) {
			t.Errorf("preview with %s: %v, want %v", tt.tag, got, tt.owned)
		}
		result, err = executeAggregateStats(t.Context(), &Deps{Readonly: readonly}, seed.UserID,
			json.RawMessage(fmt.Sprintf(`{"tag_name":%q,"all_history":true,"metric":"count"}`, tt.tag)))
		if err != nil {
			t.Fatal(err)
		}
		if rows := result.(map[string]any)["data"].([]map[string]any); len(rows) != 1 || rows[0]["activity_count"] != tt.count {
			t.Errorf("statistics with %s: %v, want %d activities", tt.tag, rows, tt.count)
		}
	}
}
