package tools

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/calendar"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// A time on a segment has the local day its activity began, as in the list of
// activities, and a period selects it by this day.
func TestSegmentEffortsHaveTheDayOfTheirActivity(t *testing.T) {
	pool := testdb.Open(t)
	user := testdb.SeedOutings(t, pool).UserID
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(t.Context(), sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	segment, version := uuid.NewString(), uuid.NewString()
	exec(`INSERT INTO segments (id, created_by, name, sport_group, distance_m) VALUES ($1, $2, 'Midnight Sample', 'generic', 1000)`, segment, user)
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM segment_efforts WHERE segment_id = $1`, segment)
		_, _ = pool.Exec(context.Background(), `DELETE FROM segments WHERE id = $1`, segment)
	})
	exec(`INSERT INTO segment_versions (id, segment_id, version_number, track, start_point, end_point, valid_from, created_by)
		VALUES ($1, $2, 1, ST_GeomFromText('LINESTRING(7 47, 7.01 47.01)', 4326), ST_SetSRID(ST_MakePoint(7, 47), 4326), ST_SetSRID(ST_MakePoint(7.01, 47.01), 4326), '2025-01-01', $3)`,
		version, segment, user)
	read := readAs(t, nil)
	for i, tc := range []struct{ name, start, passage, zone, day string }{
		{"early at home, the evening before in UTC", "2026-06-03 22:20Z", "2026-06-03 22:30Z", "Europe/Berlin", "2026-06-04"},
		{"evening in the west, the next day in UTC", "2026-06-11 03:30Z", "2026-06-11 03:40Z", "America/Denver", "2026-06-10"},
		{"offset instead of a name", "2026-06-16 20:00Z", "2026-06-16 20:10Z", "+05:30", "2026-06-17"},
		{"over midnight", "2026-06-20 21:50Z", "2026-06-20 22:10Z", "Europe/Berlin", "2026-06-20"},
		{"unknown zone", "2026-06-24 23:30Z", "2026-06-24 23:40Z", "Nowhere/Sample", "2026-06-24"},
	} {
		activity := uuid.NewString()
		exec(`INSERT INTO activities (id, user_id, sport_type, started_at, timezone, distance_m, elapsed_time_s) VALUES ($1, $2, 'cycling', $3, $4, 9000, 3000)`,
			activity, user, tc.start, tc.zone)
		// Each ride is the fastest and the latest so far.
		exec(`INSERT INTO segment_efforts (segment_id, segment_version_id, activity_id, user_id, started_at, elapsed_time_s, sport_type, in_leaderboard)
			VALUES ($1, $2, $3, $4, $5, $6, 'cycling', true)`, segment, version, activity, user, tc.passage, 300-i)
		period := fmt.Sprintf(`"date_from":%q,"date_to":%q`, tc.day, tc.day)
		for _, filter := range []string{`"days":36500`, period} {
			segments := read(user, "query_segments", `{"query":"Midnight Sample",`+filter+`}`)["segments"].([]map[string]any)
			if len(segments) != 1 {
				t.Errorf("%s, %s: %v", tc.name, filter, segments)
				continue
			}
			got := segments[0]
			recent := got["recent_efforts"].([]map[string]any)
			if len(recent) == 0 {
				t.Errorf("%s, %s: no recent efforts", tc.name, filter)
				continue
			}
			if got["pr_date"] != tc.day || got["last_attempt"] != tc.day || recent[0]["date"] != tc.day {
				t.Errorf("%s, %s: record %v, last %v, recent %v, want %s", tc.name, filter, got["pr_date"], got["last_attempt"], recent[0]["date"], tc.day)
			}
			if filter == period && got["effort_count"] != int64(1) {
				t.Errorf("%s, %s: %v efforts, want 1", tc.name, filter, got["effort_count"])
			}
		}
		listed := read(user, "query_activities", `{`+period+`}`)["activities"].([]map[string]any)
		if len(listed) != 1 || listed[0]["id"] != activity || listed[0]["date"] != tc.day {
			t.Errorf("%s: listed %v, want %s", tc.name, listed, tc.day)
		}
	}

	// The record and the last attempt are different rides. The newest one is a leg
	// without a zone, which has that of its multisport activity.
	whole, leg := uuid.NewString(), uuid.NewString()
	exec(`INSERT INTO activities (id, user_id, parent_id, sport_type, started_at, timezone) VALUES
		($1, $3, NULL, 'multisport', '2026-07-01 20:00Z', 'Europe/Berlin'), ($2, $3, $1, 'cycling', '2026-07-01 22:30Z', '')`, whole, leg, user)
	exec(`INSERT INTO segment_efforts (segment_id, segment_version_id, activity_id, user_id, started_at, elapsed_time_s, sport_type, in_leaderboard)
		VALUES ($1, $2, $3, $4, '2026-07-01 22:40Z', 900, 'cycling', true)`, segment, version, leg, user)
	got := read(user, "query_segments", `{"query":"Midnight Sample","days":36500}`)["segments"].([]map[string]any)[0]
	if got["pr_date"] != "2026-06-24" || got["last_attempt"] != "2026-07-02" {
		t.Errorf("record %v, last attempt %v", got["pr_date"], got["last_attempt"])
	}
}

// The last days include today in the account, like those of the activity list.
func TestSegmentPeriods(t *testing.T) {
	today := func() (time.Time, error) { return time.Date(2026, 3, 10, 0, 0, 0, 0, time.UTC), nil }
	for _, tc := range []struct {
		args querySegmentsArgs
		want calendar.Range
	}{
		{querySegmentsArgs{Days: 1}, calendar.Range{From: "2026-03-10", To: "2026-03-10"}},
		{querySegmentsArgs{}, calendar.Range{From: "2025-03-11", To: "2026-03-10"}},
		{querySegmentsArgs{Days: 10, DateTo: "2026-03-05"}, calendar.Range{From: "2026-03-01", To: "2026-03-05"}},
		{querySegmentsArgs{Days: 10, DateFrom: "2026-01-01"}, calendar.Range{From: "2026-01-01"}},
	} {
		got, err := tc.args.effortFilters(today)
		if err != nil || got.Dates != tc.want {
			t.Errorf("%+v: %v, %v, want %v", tc.args, got.Dates, err, tc.want)
		}
	}
}
