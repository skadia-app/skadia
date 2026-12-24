package database

import (
	"context"
	"maps"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// Samples count for the calendar day of the account, also at a change of the
// clocks and however old they are.
func TestMonitoringDaysFollowTheAccountZone(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	ctx := t.Context()
	for _, tc := range []struct {
		name, zone  string
		samples     map[string]int16 // heart rate by instant
		first, last string
		want        map[string]int16 // average by day
	}{
		{"east of UTC", "Europe/Berlin", map[string]int16{
			"2019-01-09T22:59:59Z": 200, "2019-01-09T23:00:00Z": 50, "2019-01-10T22:59:59Z": 60, "2019-01-10T23:00:00Z": 90, "2019-01-11T23:00:00Z": 200,
		}, "2019-01-10", "2019-01-11", map[string]int16{"2019-01-10": 55, "2019-01-11": 90}},
		{"west of UTC", "America/Los_Angeles", map[string]int16{
			"2019-01-10T07:59:59Z": 200, "2019-01-10T08:00:00Z": 50, "2019-01-11T07:59:59Z": 60, "2019-01-11T08:00:00Z": 200,
		}, "2019-01-10", "2019-01-10", map[string]int16{"2019-01-10": 55}},
		{"day of 23 hours", "Europe/Berlin", map[string]int16{
			"2019-03-30T22:59:59Z": 200, "2019-03-30T23:00:00Z": 50, "2019-03-31T21:59:59Z": 60, "2019-03-31T22:00:00Z": 200,
		}, "2019-03-31", "2019-03-31", map[string]int16{"2019-03-31": 55}},
		{"day without midnight", "America/Sao_Paulo", map[string]int16{
			"2018-11-04T02:59:59Z": 200, "2018-11-04T03:00:00Z": 50, "2018-11-05T01:59:59Z": 60, "2018-11-05T02:00:00Z": 200,
		}, "2018-11-04", "2018-11-04", map[string]int16{"2018-11-04": 55}},
		{"day with two midnights", "Atlantic/Azores", map[string]int16{
			"2020-10-24T23:59:59Z": 200, "2020-10-25T00:00:00Z": 50, "2020-10-25T01:00:00Z": 60, "2020-10-26T00:59:59Z": 70, "2020-10-26T01:00:00Z": 200,
		}, "2020-10-25", "2020-10-25", map[string]int16{"2020-10-25": 60}},
		{"day before two midnights", "Atlantic/Azores", map[string]int16{
			"2020-10-24T23:59:59Z": 80, "2020-10-25T00:30:00Z": 200,
		}, "2020-10-24", "2020-10-24", map[string]int16{"2020-10-24": 80}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			user, other := newMonitoringDaysUser(t, db, tc.zone), newMonitoringDaysUser(t, db, tc.zone)
			for at, rate := range tc.samples {
				if _, err := db.Pool.Exec(ctx, `INSERT INTO health_monitoring_samples (user_id, ts, heart_rate)
					VALUES ($1, $3::text::timestamptz, $4), ($2, $3::text::timestamptz, 180)`, user, other, at, rate); err != nil {
					t.Fatal(err)
				}
			}
			day := func(s string) time.Time {
				at, err := time.Parse(time.DateOnly, s)
				if err != nil {
					t.Fatal(err)
				}
				return at
			}
			daily, err := db.GetMonitoringDaily(ctx, user, day(tc.first), day(tc.last))
			if err != nil {
				t.Fatal(err)
			}
			// The same days among all samples of the user.
			bucketed, err := db.GetMonitoringSamplesBucketed(ctx, user, day(tc.first).AddDate(0, 0, -3), day(tc.last).AddDate(0, 0, 3), "1d")
			if err != nil {
				t.Fatal(err)
			}
			if len(daily) != len(tc.want) {
				t.Errorf("%d days, want %d: %+v", len(daily), len(tc.want), daily)
			}
			for name, rows := range map[string]map[string]int16{"daily": ratesByDay(t, daily), "bucketed": ratesByDay(t, bucketed)} {
				for d, rate := range tc.want {
					if rows[d] != rate {
						t.Errorf("%s: %s has %d, want %d", name, d, rows[d], rate)
					}
				}
			}
		})
	}
}

// Instants as bounds cut the first and the last day, and a day without a value
// of the answer has no row.
func TestMonitoringDaysBetweenInstants(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	ctx := t.Context()
	user := newMonitoringDaysUser(t, db, "Europe/Berlin")
	if _, err := db.Pool.Exec(ctx, `INSERT INTO health_monitoring_samples (user_id, ts, heart_rate, activity_type) VALUES
		($1, '2019-01-10T08:00:00Z', 200, NULL), ($1, '2019-01-10T12:00:00Z', 50, NULL),
		($1, '2019-01-11T12:00:00Z', NULL, 1),
		($1, '2019-01-12T12:00:00Z', 60, NULL), ($1, '2019-01-12T12:00:01Z', 200, NULL)`, user); err != nil {
		t.Fatal(err)
	}
	noon := time.Date(2019, 1, 10, 12, 0, 0, 0, time.UTC)
	rows, err := db.GetMonitoringSamplesBucketed(ctx, user, noon, noon.AddDate(0, 0, 2), "1d")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := ratesByDay(t, rows), map[string]int16{"2019-01-10": 50, "2019-01-12": 60}; !maps.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	// The samples of the neighbouring day do not change the empty result.
	eve := time.Date(2019, 1, 9, 0, 0, 0, 0, time.UTC)
	if days, err := db.GetMonitoringDaily(ctx, user, eve, eve); err != nil || days != nil {
		t.Errorf("day without samples: %+v, %v", days, err)
	}
}

func newMonitoringDaysUser(t *testing.T, db *DB, zone string) string {
	t.Helper()
	id := uuid.NewString()
	if _, err := db.Pool.Exec(t.Context(), `INSERT INTO users (id, username, email, email_verified, registration_source, timezone)
		VALUES ($1, $2, $3, true, 'test', $4)`, id, "mondays_"+id[:8], "mondays_"+id[:8]+"@example.com", zone); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := db.Pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, id); err != nil {
			t.Error(err)
		}
	})
	return id
}

func ratesByDay(t *testing.T, samples []model.MonitoringSample) map[string]int16 {
	t.Helper()
	rates := map[string]int16{}
	for _, s := range samples {
		if at := s.TS.UTC(); !at.Equal(at.Truncate(24*time.Hour)) || s.HeartRate == nil {
			t.Errorf("unexpected row %+v", s)
			continue
		}
		rates[s.TS.UTC().Format(time.DateOnly)] = *s.HeartRate
	}
	return rates
}
