package database

import (
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

func TestRecentTraining(t *testing.T) {
	e := newVTEnv(t)
	db := strictDB(t)
	e.exec(`UPDATE users SET timezone = 'Europe/Berlin' WHERE id = $1`, e.user)
	stranger := vcUser(t, e.ctx, e.pool)
	insert := func(user, zone, startedAt string, columns string) {
		t.Helper()
		e.exec(`INSERT INTO activities (user_id, sport_type, timezone, started_at, ended_at, file_hash, moving_time_s,
				distance_m, elevation_gain_m, elevation_loss_m, lift_count, lift_distance_m, lift_ascent_m, lift_descent_m,
				exclude_lift_subtraction, exclude_from_stats)
			SELECT $1, 'hiking', $2, $3::timestamptz, $3::timestamptz + interval '1 hour', gen_random_uuid()::text, v.*
			FROM (VALUES (`+columns+`)) v`, user, zone, startedAt)
	}
	const plain = "3600, 10000::float8, 500::float8, 400::float8, 0, 0::float8, 0::float8, 0::float8, false, false"

	// Today is the 10th in the zone of the account, the 9th in UTC.
	now := time.Date(2026, 3, 9, 23, 30, 0, 0, time.UTC)
	insert(e.user, "Europe/Berlin", "2026-03-09 23:10Z", plain)
	// Late on the 7th where it took place, already the 8th in the account zone.
	insert(e.user, "America/New_York", "2026-03-08 03:50Z", plain)
	insert(e.user, "Europe/Berlin", "2026-03-04 08:00Z", "3600, 8000::float8, 900::float8, 900::float8, 1, 2000::float8, 600::float8, 0::float8, false, false")
	insert(e.user, "Europe/Berlin", "2026-03-04 12:00Z", "NULL::int, 1000::float8, NULL::float8, NULL::float8, 1, 500::float8, 50::float8, 0::float8, true, false")
	// Too old, left out of the statistics, tomorrow, of another account.
	insert(e.user, "Europe/Berlin", "2026-03-03 12:00Z", plain)
	insert(e.user, "Europe/Berlin", "2026-03-05 12:00Z", "3600, 10000::float8, 500::float8, 400::float8, 0, 0::float8, 0::float8, 0::float8, false, true")
	insert(e.user, "Europe/Berlin", "2026-03-11 12:00Z", plain)
	insert(stranger, "Europe/Berlin", "2026-03-06 12:00Z", plain)

	got, err := db.recentTraining(dbaccount.As(t.Context(), e.user), e.user, now)
	if err != nil {
		t.Fatal(err)
	}
	day := func(date string, s TrainingSums) TrainingDay { return TrainingDay{Date: date, TrainingSums: s} }
	one := TrainingSums{Activities: 1, MovingTimeS: 3600, DistanceM: 10000, ElevationGainM: 500, ElevationLossM: 400}
	want := []TrainingDay{
		day("2026-03-04", TrainingSums{Activities: 2, MovingTimeS: 3600, DistanceM: 7000, ElevationGainM: 300, ElevationLossM: 900, LiftsDeducted: LiftsDeducted{Distance: true, Ascent: true}}),
		day("2026-03-05", TrainingSums{}),
		day("2026-03-06", TrainingSums{}),
		day("2026-03-07", one),
		day("2026-03-08", TrainingSums{}),
		day("2026-03-09", TrainingSums{}),
		day("2026-03-10", one),
	}
	if len(got.Days) != len(want) {
		t.Fatalf("%d days, want %d", len(got.Days), len(want))
	}
	for i := range want {
		if got.Days[i] != want[i] {
			t.Errorf("day %d = %+v, want %+v", i, got.Days[i], want[i])
		}
	}
	if want := (TrainingSums{Activities: 4, MovingTimeS: 10800, DistanceM: 27000, ElevationGainM: 1300, ElevationLossM: 1700, LiftsDeducted: LiftsDeducted{Distance: true, Ascent: true}}); got.Total != want {
		t.Errorf("total = %+v, want %+v", got.Total, want)
	}
}
