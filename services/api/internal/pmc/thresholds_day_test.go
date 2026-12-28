package pmc

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestThresholdsUseRestingHROfActivityDay(t *testing.T) {
	ctx := t.Context()
	pool := testdb.Open(t)
	db := strictDB(t)
	name := "pmc-day-" + uuid.NewString()
	var user string
	if err := pool.QueryRow(ctx, `
		INSERT INTO users (username, email, registration_source, timezone) VALUES ($1, $2, 'test', 'Europe/Berlin') RETURNING id::text`,
		name, name+"@example.test").Scan(&user); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, user) })
	ctx = dbaccount.As(ctx, user)
	if _, err := pool.Exec(ctx, `
		INSERT INTO health_daily_summary (user_id, calendar_date, resting_heart_rate)
		VALUES ($1, '2026-03-28', 61), ($1, '2026-03-29', 47), ($1, '2026-03-30', 0)`, user); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, start string
		zone        *string
		want        int
	}{
		{"account zone", "2026-03-28T23:30:00Z", nil, 47},
		{"recorded offset", "2026-03-28T23:30:00Z", new("-03:00"), 61},
		{"after the switch to summer time", "2026-03-29T21:30:00Z", nil, 47},
		// 23:30 in Berlin is 21:30 UTC in summer; the next day has no value.
		{"zero is no value", "2026-03-29T22:30:00Z", nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start, err := time.Parse(time.RFC3339, tc.start)
			if err != nil {
				t.Fatal(err)
			}
			var id string
			if err := pool.QueryRow(ctx, `INSERT INTO activities (user_id, sport_type, started_at, timezone)
				VALUES ($1, 'cycling', $2, $3) RETURNING id::text`, user, start, tc.zone).Scan(&id); err != nil {
				t.Fatal(err)
			}
			th, err := activityThresholds(ctx, db, user, id, 2, 0, start)
			if err != nil {
				t.Fatal(err)
			}
			fromDay := th.Sources["resting_hr"] != "user_profile"
			if tc.want == 0 {
				if fromDay || th.RestingHR == 0 {
					t.Fatalf("resting HR %d from %s, want the profile", th.RestingHR, th.Sources["resting_hr"])
				}
			} else if th.RestingHR != tc.want || !fromDay {
				t.Fatalf("resting HR %d from %s, want %d of the day", th.RestingHR, th.Sources["resting_hr"], tc.want)
			}
		})
	}
}
