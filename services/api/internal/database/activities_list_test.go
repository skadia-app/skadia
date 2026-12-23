package database

import (
	"context"
	"encoding/base64"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// One row per page puts page boundaries inside ties, across the last
// non-null value and between nulls. The total must ignore the cursor.
func TestListActivitiesCursorOrder(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	db := &DB{Pool: pool}
	userID := uuid.NewString()
	if _, err := pool.Exec(ctx, `INSERT INTO users (id, username, email, registration_source)
		VALUES ($1, $2, $3, 'test')`, userID, "pages-"+userID[:8], userID+"@example.test"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(ctx, "DELETE FROM users WHERE id = $1", userID) })

	ids := []string{uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()}
	slices.Sort(ids)
	start := time.Date(2032, 1, 2, 3, 4, 5, 123000000, time.UTC)
	// Give each key a different ordering and different ties. The sorted
	// IDs make the secondary order inside each tie deterministic.
	for i, row := range []struct {
		minute         int
		distance, gain *float64
		elapsed        *int
	}{
		{2, new(20.25), nil, new(90)},
		{0, nil, new(101.5), new(60)},
		{2, new(10.5), new(101.5), nil},
		{1, new(20.25), nil, new(60)},
		{1, nil, new(51.5), nil},
	} {
		if _, err := pool.Exec(ctx, `INSERT INTO activities
			(id, user_id, sport_type, started_at, distance_m, elevation_gain_m, elapsed_time_s)
			VALUES ($1, $2, 'running', $3, $4, $5, $6)`,
			ids[i], userID, start.Add(time.Duration(row.minute)*time.Minute), row.distance, row.gain, row.elapsed); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, `INSERT INTO activities (user_id, sport_type, started_at)
		VALUES ($1, 'cycling', $2)`, userID, start); err != nil {
		t.Fatal(err)
	}

	filters := model.ActivityFilters{SportTypes: []string{"running"}}
	for _, tc := range []struct {
		col       string
		asc, desc []int
	}{
		{"started_at", []int{1, 3, 4, 0, 2}, []int{2, 0, 4, 3, 1}},
		{"distance_m", []int{2, 0, 3, 1, 4}, []int{3, 0, 2, 4, 1}},
		{"elevation_gain_m", []int{4, 1, 2, 0, 3}, []int{2, 1, 4, 3, 0}},
		{"elapsed_time_s", []int{1, 3, 0, 2, 4}, []int{0, 3, 1, 4, 2}},
	} {
		for _, direction := range []string{"asc", "desc"} {
			t.Run(tc.col+"/"+direction, func(t *testing.T) {
				want := tc.asc
				if direction == "desc" {
					want = tc.desc
				}
				cursor := ""
				for i, index := range want {
					id := ids[index]
					page, err := db.ListActivities(ctx, userID, cursor, 1, tc.col, direction, filters)
					if err != nil {
						t.Fatalf("page %d: %v", i, err)
					}
					if page.Total != len(want) || len(page.Activities) != 1 || page.Activities[0].ID != id {
						t.Fatalf("page %d: expected %s of %d, got %+v", i, id, len(want), page)
					}
					cursor = page.NextCursor
					if (cursor == "") != (i == len(want)-1) {
						t.Fatalf("page %d: unexpected cursor %q", i, cursor)
					}
				}
			})
		}
		t.Run(tc.col+"/invalid", func(t *testing.T) {
			encode := func(value, id string) string {
				return base64.URLEncoding.EncodeToString([]byte(value + "|" + id))
			}
			value := "1"
			if tc.col == "started_at" {
				value = start.Format(time.RFC3339Nano)
			}
			badID := "z" + ids[0][1:]
			cursors := []string{"%%%", encode("invalid", ids[0]), encode(value, ""), encode(value, badID)}
			if tc.col != "started_at" {
				cursors = append(cursors, encode("", badID))
			}
			if tc.col == "elapsed_time_s" {
				cursors = append(cursors, encode("2147483648", ids[0]), encode("90.5", ids[4]))
			}
			for _, cursor := range cursors {
				page, err := db.ListActivities(ctx, userID, cursor, 1, tc.col, "asc", filters)
				if err != nil || len(page.Activities) != 1 || page.Activities[0].ID != ids[tc.asc[0]] {
					t.Errorf("malformed cursor %q should return first page, got %+v, %v", cursor, page, err)
				}
			}
		})
	}
}

// The calendar loads a whole year in one page.
func TestListActivitiesReturnsLongPages(t *testing.T) {
	ctx := t.Context()
	pool := testdb.Open(t)
	db := &DB{Pool: pool}
	userID := uuid.NewString()
	if _, err := pool.Exec(ctx, `INSERT INTO users (id, username, email, registration_source)
		VALUES ($1, $2, $3, 'test')`, userID, "long-"+userID[:8], userID+"@example.test"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), "DELETE FROM users WHERE id = $1", userID) })
	if _, err := pool.Exec(ctx, `INSERT INTO activities (user_id, sport_type, started_at)
		SELECT $1, 'running', timestamptz '2032-01-01 08:00Z' + n * interval '1 day' FROM generate_series(1, 150) n`, userID); err != nil {
		t.Fatal(err)
	}
	for limit, want := range map[int]int{0: 20, 120: 120, 1000: 150, MaxActivityListLimit + 1: 150} {
		list, err := db.ListActivities(ctx, userID, "", limit, "started_at", "desc", model.ActivityFilters{})
		if err != nil || len(list.Activities) != want || (list.NextCursor == "") != (want == 150) {
			t.Errorf("limit %d: %d activities, next page %q, err = %v; want %d", limit, len(list.Activities), list.NextCursor, err, want)
		}
	}
}
