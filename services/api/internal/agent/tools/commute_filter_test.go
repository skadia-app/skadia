package tools

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// Every tool that filters activities by is_commute finds the outings the
// statistics count, by the flag or the tag at any of their recordings.
func TestCommuteFilterIsTheSameInEveryTool(t *testing.T) {
	pool := testdb.Open(t)
	seed := testdb.SeedOutings(t, pool) // the ride has the tag without the flag
	id := seed.Activities
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(t.Context(), sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	// The flag is at one leg of the triathlon, the tag of the walk at its second device.
	exec(`UPDATE activities SET is_commute = true WHERE id = $1`, id["triathlon run"])
	id["walk"], id["walk device"] = uuid.NewString(), uuid.NewString()
	exec(`INSERT INTO activities (id, user_id, sport_type, started_at, timezone, distance_m, elapsed_time_s)
		SELECT unnest($1::uuid[]), $2, 'walking', '2026-05-10 08:00Z', 'Europe/Berlin', 3000, 2400`, []string{id["walk"], id["walk device"]}, seed.UserID)
	exec(`WITH grp AS (INSERT INTO recording_groups (user_id, primary_activity_id, primary_choice) VALUES ($1, $2, 'user') RETURNING id),
		role AS (UPDATE activities SET is_group_secondary = true WHERE id = $3)
		INSERT INTO recording_group_members (group_id, activity_id) SELECT grp.id, m.id FROM grp, unnest(ARRAY[$2, $3]::uuid[]) m(id)`,
		seed.UserID, id["walk"], id["walk device"])
	exec(`INSERT INTO activity_tags (activity_id, tag_id, assigned_by) SELECT $1, id, 'manual' FROM tags WHERE user_id = $2 AND system_code = 'is_commute'`,
		id["walk device"], seed.UserID)

	places := []string{id["ride"], id["triathlon bike"], id["walk"], id["skiing"]}
	exec(`INSERT INTO activity_geo_tags (activity_id, category, name, osm_type, osm_id, ele_m) SELECT unnest($1::uuid[]), 'summit', 'Sample Peak', 'N', 9000000011, 900`, places)
	segment, version := uuid.NewString(), uuid.NewString()
	exec(`INSERT INTO segments (id, created_by, name, sport_group, distance_m) VALUES ($1, $2, 'Commute Sample', 'generic', 1000)`, segment, seed.UserID)
	t.Cleanup(func() {
		exec := func(sql string) { _, _ = pool.Exec(context.Background(), sql, segment) }
		exec(`DELETE FROM segment_efforts WHERE segment_id = $1`)
		exec(`DELETE FROM segments WHERE id = $1`)
	})
	exec(`INSERT INTO segment_versions (id, segment_id, version_number, track, start_point, end_point, valid_from, created_by)
		VALUES ($1, $2, 1, ST_GeomFromText('LINESTRING(7 47, 7.01 47.01)', 4326), ST_SetSRID(ST_MakePoint(7, 47), 4326), ST_SetSRID(ST_MakePoint(7.01, 47.01), 4326), '2026-01-01', $3)`,
		version, segment, seed.UserID)
	exec(`INSERT INTO segment_efforts (segment_id, segment_version_id, activity_id, user_id, started_at, elapsed_time_s, sport_type, in_leaderboard)
		SELECT $1, $2, a.id, a.user_id, a.started_at, 300, a.sport_type, true FROM activities a WHERE a.id = ANY($3::uuid[])`, segment, version, places)

	read := readAs(t, nil)
	// named returns the activities whose ids are in the answer.
	named := func(result map[string]any) []string {
		t.Helper()
		raw, err := json.Marshal(result)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, name := range slices.Sorted(maps.Keys(id)) {
			if strings.Contains(string(raw), id[name]) {
				names = append(names, name)
			}
		}
		return names
	}
	legs := func(name string) []string {
		return []string{name, name + " bike", name + " change 1", name + " change 2", name + " run", name + " swim"}
	}
	listed := map[string][]string{
		"true": slices.Concat([]string{"ride"}, legs("triathlon"), []string{"walk"}),
		"false": slices.Concat([]string{"duathlon", "duathlon bike", "duathlon change 1", "duathlon change 2", "duathlon run 1", "duathlon run 2", "merged", "multisport"},
			legs("partial"), []string{"skiing"}),
	}
	for want, counted := range map[string]struct {
		outings, efforts int64
		places           []string
	}{
		"true":  {3, 3, []string{"ride", "triathlon", "triathlon bike", "walk"}},
		"false": {5, 1, []string{"skiing"}},
	} {
		filter := `"is_commute":` + want
		stats := read(seed.UserID, "aggregate_stats", `{"all_history":true,`+filter+`}`)
		if got := stats["data"].([]map[string]any)[0]["activity_count"]; got != counted.outings {
			t.Errorf("aggregate_stats %s: %v outings, want %d", filter, got, counted.outings)
		}
		for tool, args := range map[string]string{
			"query_activities":                `"days":36500,"limit":50`,
			"search_routes":                   `"days":36500,"limit":50`,
			"query_activity_terrain_summary":  `"all_history":true,"limit":50`,
			"preview_activity_selection":      `"all_history":true,"sample_size":50`,
			"query_activities of one sport":   `"days":36500,"limit":50,"sport_type":"cycling"`,
			"query_geo_features":              `"days":36500,"limit":50`,
			"query_activity_geo_context":      `"days":36500,"limit":50`,
			"query_geo_features of one place": `"days":36500,"activity_ids":["` + id["walk"] + `"]`,
		} {
			name, kind, _ := strings.Cut(tool, " ")
			expected := listed[want]
			switch {
			case kind == "of one sport":
				expected = map[string][]string{"true": {"ride", "triathlon bike"}, "false": {"duathlon bike", "merged", "partial bike"}}[want]
			case kind == "of one place":
				expected = map[string][]string{"true": {"walk"}}[want]
			case strings.Contains(name, "geo"):
				expected = counted.places
			}
			if got := named(read(seed.UserID, name, `{`+args+`,`+filter+`}`)); !slices.Equal(got, expected) {
				t.Errorf("%s %s: %v, want %v", tool, filter, got, expected)
			}
		}
		segments := read(seed.UserID, "query_segments", `{"query":"Commute Sample","days":36500,"include_efforts":false,`+filter+`}`)["segments"].([]map[string]any)
		if len(segments) != 1 || segments[0]["effort_count"] != counted.efforts {
			t.Errorf("query_segments %s: %v, want %d efforts", filter, segments, counted.efforts)
		}
	}
	// The rows say what the filter found, also for a tag without the flag.
	for tool, key := range map[string]string{"query_activities": "activities", "search_routes": "routes", "query_records": "records"} {
		for _, row := range read(seed.UserID, tool, `{"days":36500,"limit":20,"is_commute":true}`)[key].([]map[string]any) {
			if sport, _ := row["sport"].(string); row["is_commute"] != true && !strings.Contains(sport, "commute") {
				t.Errorf("%s: %v is no commute", tool, row)
			}
		}
	}
	// So do rows without the filter.
	for _, row := range read(seed.UserID, "query_activities", `{"days":36500,"limit":50}`)["activities"].([]map[string]any) {
		want := slices.ContainsFunc(listed["true"], func(name string) bool { return id[name] == row["id"] })
		if sport, _ := row["sport"].(string); strings.Contains(sport, "commute") != want {
			t.Errorf("list without the filter: %v, want commute %v", row, want)
		}
	}
	for name, want := range map[string]bool{"ride": true, "walk": true, "triathlon bike": true, "skiing": false, "duathlon run 1": false} {
		if got := read(seed.UserID, "get_activity_detail", `{"activity_id":"`+id[name]+`"}`)["activity"].(map[string]any)["is_commute"]; got != want {
			t.Errorf("details of %s: commute %v, want %v", name, got, want)
		}
	}
	// The source of a fusion is found by its id only and goes by its own flag.
	exec(`UPDATE activities SET is_commute = true WHERE id = $1`, id["source"])
	const excluded = agent.ToolInputError("activity_ids contains an activity excluded by the selection filters")
	for want, refusal := range map[string]error{"true": nil, "false": excluded} {
		preview, err := executePreviewActivitySelection(dbaccount.As(t.Context(), seed.UserID), &PreviewExecutionDeps{Readonly: testdb.OpenReadonly(t), today: selectionToday},
			seed.UserID, json.RawMessage(`{"activity_ids":["`+id["source"]+`"],"is_commute":`+want+`}`))
		if err != refusal || err == nil && preview.(map[string]any)["count"] != 1 {
			t.Errorf("fusion source, is_commute %s: %v, %v", want, preview, err)
		}
	}
	// The other account has neither.
	if got := named(read(seed.OtherID, "query_activities", `{"days":36500,"is_commute":true}`)); got != nil {
		t.Errorf("other account: %v", got)
	}
}
