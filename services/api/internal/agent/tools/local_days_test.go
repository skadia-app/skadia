package tools

import (
	"fmt"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// The searches for tracks, places, terrain and names date a recording like the
// list of activities, and a period selects it by this day.
func TestSearchesHaveTheDayOfTheActivityList(t *testing.T) {
	pool := testdb.Open(t)
	user := testdb.SeedOutings(t, pool).UserID
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(t.Context(), sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	read := readAs(t, nil)
	rows := func(tool, key, args string) []map[string]any {
		t.Helper()
		return read(user, tool, args)[key].([]map[string]any)
	}
	for i, tc := range []struct{ name, start, zone, before, day string }{
		{"New Year at home, the old year in UTC", "2025-12-31 23:20Z", "Europe/Berlin", "2025-12-31", "2026-01-01"},
		{"New Year's Eve in the west, the new year in UTC", "2025-01-01 03:30Z", "America/Denver", "2024-12-30", "2024-12-31"},
		{"offset instead of a name", "2026-02-16 20:00Z", "+05:30", "2026-02-16", "2026-02-17"},
		{"unknown zone", "2026-03-24 23:30Z", "Nowhere/Sample", "2026-03-23", "2026-03-24"},
	} {
		activity, city := uuid.NewString(), fmt.Sprintf("Sampletown %d", i)
		exec(`INSERT INTO activities (id, user_id, title, sport_type, started_at, timezone, start_city, distance_m, elapsed_time_s)
			VALUES ($1, $2, $3, 'cycling', $4, $5, $3, 9000, 3000)`, activity, user, city, tc.start, tc.zone)
		exec(`INSERT INTO activity_geo_tags (activity_id, category, name, osm_type, osm_id, ele_m) VALUES ($1, 'summit', $2, 'N', $3, 900)`, activity, city, 9000000100+i)
		on := func(day string) string { return fmt.Sprintf(`"date_from":%q,"date_to":%q`, day, day) }
		check := func(what string, found []map[string]any, id, column string) {
			t.Helper()
			if len(found) != 1 || found[0][id] != activity || found[0][column] != tc.day {
				t.Errorf("%s, %s: %v, want %s", tc.name, what, found, tc.day)
			}
		}
		check("list", rows("query_activities", "activities", `{`+on(tc.day)+`}`), "id", "date")
		check("tracks", rows("search_routes", "routes", `{"days":36500,"location_name":"`+city+`"}`), "id", "date")
		check("names", rows("resolve_entity", "matches", `{"entity_type":"activity","query":"`+city+`"}`), "id", "local_date")
		check("terrain", rows("query_activity_terrain_summary", "activities", `{`+on(tc.day)+`}`), "activity_id", "local_date")
		for _, tool := range []string{"query_geo_features", "query_activity_geo_context"} {
			for _, named := range []string{"", `,"activity_ids":["` + activity + `"]`} {
				args := `{"feature_type":"summit","group_by":"year",` + on(tc.day) + named + `}`
				check(tool, rows(tool, "features", args), "activity_id", "activity_date")
				check(tool+" per year", rows(tool, "grouped", args), "activity_id", "activity_date")
				if groups := rows(tool, "grouped", args); len(groups) == 1 && groups[0]["group"] != tc.day[:4] {
					t.Errorf("%s, %s: year %v", tc.name, tool, groups[0]["group"])
				}
			}
			if found := rows(tool, "features", `{"feature_type":"summit",`+on(tc.before)+`}`); len(found) != 0 {
				t.Errorf("%s, %s on %s: %v", tc.name, tool, tc.before, found)
			}
		}
		if found := rows("query_activity_terrain_summary", "activities", `{`+on(tc.before)+`}`); len(found) != 0 {
			t.Errorf("%s, terrain on %s: %v", tc.name, tc.before, found)
		}
	}

	// A place of a leg after midnight belongs to the day the outing began. On its own
	// the leg has its own day, in the zone of the whole.
	whole, leg := uuid.NewString(), uuid.NewString()
	exec(`INSERT INTO activities (id, user_id, parent_id, sport_type, started_at, timezone, start_city) VALUES
		($1, $3, NULL, 'multisport', '2026-07-01 20:00Z', 'Europe/Berlin', 'Nightville'), ($2, $3, $1, 'cycling', '2026-07-01 22:30Z', '', 'Nightville')`, whole, leg, user)
	exec(`INSERT INTO activity_geo_tags (activity_id, category, name, osm_type, osm_id, ele_m) VALUES ($1, 'summit', 'Night Peak', 'N', 9000000200, 900)`, leg)
	for args, want := range map[string]string{
		`"date_from":"2026-07-01","date_to":"2026-07-01"`:                                whole + " 2026-07-01",
		`"date_from":"2026-07-02","date_to":"2026-07-02","activity_ids":["` + leg + `"]`: leg + " 2026-07-02",
		`"date_from":"2026-07-02","date_to":"2026-07-02"`:                                "",
	} {
		got := ""
		for _, row := range rows("query_geo_features", "features", `{`+args+`}`) {
			got += fmt.Sprint(row["activity_id"], " ", row["activity_date"])
		}
		if got != want {
			t.Errorf("%s: %q, want %q", args, got, want)
		}
	}
	tracks := rows("search_routes", "routes", `{"days":36500,"location_name":"Nightville"}`)
	if len(tracks) != 2 || tracks[0]["date"] != "2026-07-02" || tracks[1]["date"] != "2026-07-01" {
		t.Errorf("tracks of a night: %v", tracks)
	}
}

// The last days of a search are those of the activity list: today in the account and
// the days before. At any time one of the two zones has another day than UTC.
func TestSearchDaysStartLikeTheActivityList(t *testing.T) {
	pool := testdb.Open(t)
	user := testdb.SeedOutings(t, pool).UserID
	if _, err := pool.Exec(t.Context(), `DELETE FROM activities WHERE user_id = $1`, user); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `WITH ridden AS (
			INSERT INTO activities (user_id, sport_type, started_at) SELECT $1, 'cycling', now() - h * interval '1 hour' FROM generate_series(0, 95) h RETURNING id, started_at
		) INSERT INTO activity_geo_tags (activity_id, category, name, ele_m) SELECT id, 'summit', 'Peak ' || started_at, 900 FROM ridden`, user); err != nil {
		t.Fatal(err)
	}
	read := readAs(t, nil)
	for _, zone := range []string{"Pacific/Kiritimati", "Pacific/Pago_Pago"} {
		var want []string
		if err := pool.QueryRow(t.Context(), `WITH account AS (UPDATE users SET timezone = $2 WHERE id = $1),
				zoned AS (UPDATE activities SET timezone = $2 WHERE user_id = $1 RETURNING id, started_at)
			SELECT array_agg(id::text ORDER BY id) FROM zoned WHERE (started_at AT TIME ZONE $2)::date >= (now() AT TIME ZONE $2)::date - 1`, user, zone).Scan(&want); err != nil {
			t.Fatal(err)
		}
		for tool, column := range map[string][2]string{
			"query_activities": {"activities", "id"}, "search_routes": {"routes", "id"},
			"query_activity_terrain_summary": {"activities", "activity_id"}, "query_geo_features": {"features", "activity_id"},
		} {
			var got []string
			for _, row := range read(user, tool, `{"days":2,"limit":50}`)[column[0]].([]map[string]any) {
				got = append(got, row[column[1]].(string))
			}
			slices.Sort(got)
			if !slices.Equal(got, want) {
				t.Errorf("%s in %s: %d rows in two days, want %d", tool, zone, len(got), len(want))
			}
		}
	}
}
