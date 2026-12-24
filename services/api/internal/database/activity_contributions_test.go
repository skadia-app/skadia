package database

import (
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// The view has to call the same outings counted as the statistics do, also for
// groups and merges the application no longer creates.
func TestContributionsMatchCountedOutings(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	outings, groups := testdb.SeedOutings(t, db.Pool), testdb.SeedRecordingGroups(t, db.Pool)
	tx, err := db.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context()) //nolint:errcheck
	// The triggers would tidy up the old groups below.
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(t.Context(), sql, args...); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
	}
	exec(`SET LOCAL session_replication_role = replica`)
	compare := func(name, user string, want int) {
		t.Helper()
		for _, area := range []CountingArea{CountingTotals, CountingPlaces} {
			read := func(sql string) []string {
				t.Helper()
				rows, err := tx.Query(t.Context(), sql, user)
				if err != nil {
					t.Fatal(err)
				}
				ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
				if err != nil {
					t.Fatal(err)
				}
				return ids
			}
			counted := read(`WITH ` + CountedOutingsSQL(area, OutingFilter{}) + ` SELECT id::text FROM outings ORDER BY 1`)
			got := read(`WITH ` + contributionsSQL(area, "$1") + ` SELECT DISTINCT outing_id::text FROM contributions ORDER BY 1`)
			if !slices.Equal(got, counted) || len(got) != want {
				t.Errorf("%s, %s: %d outings %v, want %d as in the statistics: %v", name, countingAreaColumns[area], len(got), got, want, counted)
			}
		}
	}
	compare("outings", outings.UserID, 7)
	compare("outings of the other account", outings.OtherID, 2)
	compare("groups", groups.UserID, 6)
	compare("groups of the other account", groups.OtherID, 1)

	// Each case adds an outing to the account, or not.
	total := 6
	for i, tt := range []struct {
		name    string
		counts  int
		prepare func(insert func(parent any) string, group func(primary string, others ...string), merge func(merged, source string))
	}{
		{"result of the primary left the group", 1, func(insert func(any) string, group func(string, ...string), merge func(string, string)) {
			primary, second, merged := insert(nil), insert(nil), insert(nil)
			group(primary, second)
			merge(merged, primary)
		}},
		{"all legs excluded, second device counts", 0, func(insert func(any) string, group func(string, ...string), merge func(string, string)) {
			whole, second := insert(nil), insert(nil)
			for range 2 {
				exec(`UPDATE activities SET exclude_from_stats = true WHERE id = $1`, insert(whole))
			}
			group(whole, second)
		}},
		{"leg is the primary", 1, func(insert func(any) string, group func(string, ...string), merge func(string, string)) {
			whole, second := insert(nil), insert(nil)
			leg := insert(whole)
			insert(whole)
			group(leg, second)
		}},
		{"leg is a secondary", 2, func(insert func(any) string, group func(string, ...string), merge func(string, string)) {
			whole, primary := insert(nil), insert(nil)
			leg := insert(whole)
			insert(whole)
			group(primary, leg)
		}},
		{"all legs are secondaries", 1, func(insert func(any) string, group func(string, ...string), merge func(string, string)) {
			whole, primary := insert(nil), insert(nil)
			group(primary, insert(whole), insert(whole))
		}},
		{"sources hidden under a result through parent_id", 1, func(insert func(any) string, group func(string, ...string), merge func(string, string)) {
			merged := insert(nil)
			merge(merged, insert(merged))
			merge(merged, insert(merged))
		}},
		{"multisport activity with legs is a source", 1, func(insert func(any) string, group func(string, ...string), merge func(string, string)) {
			whole, merged := insert(nil), insert(nil)
			insert(whole)
			merge(merged, whole)
		}},
		{"two sources and their result in a group", 1, func(insert func(any) string, group func(string, ...string), merge func(string, string)) {
			first, second, merged := insert(nil), insert(nil), insert(nil)
			merge(merged, first)
			merge(merged, second)
			group(first, second, merged)
		}},
	} {
		start := time.Date(2026, 7, i+1, 8, 0, 0, 0, time.UTC)
		tt.prepare(func(parent any) string {
			var id string
			if err := tx.QueryRow(t.Context(), `INSERT INTO activities (user_id, parent_id, sport_type, started_at) VALUES ($1, $2, 'cycling', $3) RETURNING id::text`,
				groups.UserID, parent, start).Scan(&id); err != nil {
				t.Fatal(err)
			}
			return id
		}, func(primary string, others ...string) {
			exec(`WITH grp AS (INSERT INTO recording_groups (user_id, primary_activity_id, primary_choice) VALUES ($1, $2, 'user') RETURNING id)
				INSERT INTO recording_group_members (group_id, activity_id) SELECT grp.id, m.id FROM grp, unnest($3::uuid[]) m(id)`,
				groups.UserID, primary, append(others, primary))
			exec(`UPDATE activities SET is_group_secondary = true WHERE id = ANY($1::uuid[])`, others)
		}, func(merged, source string) {
			exec(`INSERT INTO activity_fusion_memberships (merged_id, source_id, field_key, user_id) VALUES ($1, $2, 'gps', $3)`, merged, source, groups.UserID)
		})
		total += tt.counts
		compare(tt.name, groups.UserID, total)
	}
}
