package database

import (
	"slices"
	"testing"
)

func TestActivityRuleFilter(t *testing.T) {
	for _, args := range [][3]string{{"2024-02-30", "", ""}, {"", "2024-04-31", ""}, {"2024-02-02", "2024-02-01", ""}, {"", "", "unknown-sport"}} {
		if _, err := ParseActivityRuleFilter(args[0], args[1], args[2]); err == nil {
			t.Errorf("accepted %v", args)
		}
	}
	db, owner := chatPrefsTestDB(t)
	_, other := chatPrefsTestDB(t)
	ctx := t.Context()
	var want []string
	for _, row := range [][3]string{{owner, "cycling", "2024-03-31T23:59:59.999999Z"}, {owner, "cycling", "2024-03-31T00:00:00Z"}, {owner, "cycling", "2024-04-01T00:00:00Z"}, {owner, "running", "2024-03-31T15:00:00Z"}, {other, "cycling", "2024-03-31T16:00:00Z"}} {
		var id string
		if err := db.Pool.QueryRow(ctx, `INSERT INTO activities(user_id,sport_type,started_at) VALUES($1,$2,$3) RETURNING id::text`, row[0], row[1], row[2]).Scan(&id); err != nil {
			t.Fatal(err)
		}
		if len(want) < 2 {
			want = append(want, id)
		}
	}
	for _, args := range [][2]string{{"2024-03-31", "2024-03-31"}, {"2024-03-31T01:00:00+01:00", "2024-03-31T23:59:59.999999Z"}} {
		f, err := ParseActivityRuleFilter(args[0], args[1], "cycling")
		if err != nil {
			t.Fatal(err)
		}
		for _, limit := range []int{0, 1} {
			ids, total, err := ListActivityIDsForUserFiltered(ctx, db.Pool, owner, f, limit)
			if err != nil || total != 2 || !slices.Equal(ids, want[:2-limit]) {
				t.Fatalf("%v limit %d: %v total %d %v", args, limit, ids, total, err)
			}
		}
	}
}
