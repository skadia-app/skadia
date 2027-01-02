package database

import (
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

func TestFindOverlappingRecording(t *testing.T) {
	owner, user := userTestDB(t)
	_, other := userTestDB(t)
	db, ctx := strictDB(t), dbaccount.As(t.Context(), user)
	at := func(minutes int) time.Time { return time.Date(2026, 5, 4, 8, minutes, 0, 0, time.UTC) }
	add := func(user, sport, hash, source string, parent *string, from, to int) string {
		t.Helper()
		var id string
		if err := owner.Pool.QueryRow(t.Context(), `INSERT INTO activities (user_id, sport_type, file_hash, source, parent_id, started_at, ended_at)
			VALUES ($1, $2, NULLIF($3, ''), NULLIF($4, ''), $5, $6, $7) RETURNING id`, user, sport, hash, source, parent, at(from), at(to)).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := owner.Pool.Exec(t.Context(), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	check := func(what string, from, to int, want string) {
		t.Helper()
		got, err := db.FindOverlappingRecording(ctx, user, at(from), at(to))
		if err != nil || got != want {
			t.Errorf("%s, minutes %d to %d: %q, %v, want %q", what, from, to, got, err, want)
		}
	}

	add(other, "cycling", "foreign", "", nil, 0, 600)
	check("recording of another account", 0, 600, "")

	ride := add(user, "cycling", "ride", "", nil, 0, 60)
	check("half of the shorter one", 30, 90, "")
	check("more than half", 29, 89, ride)
	check("short recording within", 20, 25, ride)
	check("long recording around", -200, 31, ride)
	check("next to it", 60, 120, "")
	byHand := add(user, "cycling", "", "manual", nil, 25, 60)
	check("largest overlap", 20, 60, ride)
	exec(`DELETE FROM activities WHERE id = $1`, ride)
	check("only the one entered by hand", 0, 60, byHand)

	// A trimmed activity counts with everything it recorded.
	trimmed := add(user, "cycling", "trimmed", "", nil, 150, 160)
	exec(`INSERT INTO activity_edits (user_id, activity_id, edit_type, edit_data) VALUES ($1, $2, 'trim', '{}')`, user, trimmed)
	exec(`INSERT INTO activity_streams (activity_id, time) VALUES ($1, $2), ($1, $3)`, trimmed, at(100), at(160))
	check("trimmed-off part", 100, 145, trimmed)
	exec(`UPDATE activities SET stream_time_rev = streams_rev, stream_time_min = $2, stream_time_max = $3 WHERE id = $1`, trimmed, at(100), at(160))
	check("trimmed-off part with known times", 100, 145, trimmed)
	check("beyond the recording", 161, 200, "")

	// The legs of a recording count as one, those of a group do not.
	recording := add(user, "multisport", "recording", "", nil, 200, 200)
	leg := add(user, "swimming", "recording-1", "", &recording, 200, 220)
	add(user, "running", "recording-2", "", &recording, 240, 300)
	check("recording around a pause", 205, 260, recording)
	check("one leg", 200, 220, recording)
	check("within the pause", 222, 235, recording)
	exec(`UPDATE activities SET parent_id = NULL WHERE id = $1`, leg)
	check("leg that stands alone", 200, 220, leg)
	group := add(user, "multisport", "", "", nil, 400, 1000)
	first := add(user, "cycling", "day 1", "", &group, 400, 460)
	add(user, "cycling", "day 2", "", &group, 940, 1000)
	check("between the activities of a group", 500, 900, "")
	check("activity in a group", 400, 450, first)

	// The result of a fusion can begin and end elsewhere than its sources.
	add(user, "cycling", "", "fusion", nil, 1100, 1200)
	source := add(user, "cycling", "source", "", nil, 1100, 1130)
	check("result of a fusion", 1140, 1200, "")
	check("source of a fusion", 1100, 1200, source)
}
