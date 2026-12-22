package database

import (
	"slices"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// The weekly mean of a day comes from the platform or, without it, from the
// device. Its load is that of the local day before.
func TestGetHRVCorrelation(t *testing.T) {
	ctx := t.Context()
	db := &DB{Pool: testdb.Open(t)}
	uid := insertHealthTestUser(t, db, "UTC")
	for _, query := range []string{
		`INSERT INTO activities (user_id, started_at, timezone, sport_type, tss) VALUES
			($1, '2026-01-01 18:30Z', '+05:45', 'cycling', 30), ($1, '2026-01-03 00:15Z', '-00:30', 'cycling', 40),
			($1, '2026-01-02 08:00Z', NULL, 'cycling', 10)`,
		`INSERT INTO health_readiness_scores (user_id, calendar_date, hrv_weekly_avg_ms) VALUES ($1, '2026-01-03', 50)`,
		`INSERT INTO health_snapshots (user_id, measured_at_utc, rmssd_ms, source_type, extra_data) VALUES ($1, '2026-01-04 06:00Z', 47, 'garmin_fit', '{"weekly_avg_ms":49}')`,
	} {
		if _, err := db.Pool.Exec(ctx, query, uid); err != nil {
			t.Fatal(err)
		}
	}

	day := time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC)
	got, err := db.GetHRVCorrelation(ctx, uid, day, day.AddDate(0, 0, 1))
	if err != nil {
		t.Fatal(err)
	}
	want := []HRVCorrelationPoint{{Date: "2026-01-03", RMSSD: 50, DailyTSS: 80}, {Date: "2026-01-04", RMSSD: 49}}
	if !slices.Equal(got, want) {
		t.Errorf("HRV correlation = %v, want %v", got, want)
	}
}

// A weight counts for the local day of the measurement, and the last day of
// the range is complete.
func TestGetWeightAnalyticsUsesLocalDays(t *testing.T) {
	ctx := t.Context()
	db := &DB{Pool: testdb.Open(t)}
	uid := insertHealthTestUser(t, db, "Asia/Tokyo")
	if _, err := db.Pool.Exec(ctx, `INSERT INTO health_weight_entries (user_id, measured_at_utc, weight_g, source_type) VALUES
		($1, '2026-01-01 14:00Z', 70000, 'garmin'), ($1, '2026-01-01 22:00Z', 70500, 'garmin'),
		($1, '2026-01-03 14:00Z', 71000, 'garmin'), ($1, '2026-01-03 22:00Z', 72000, 'garmin')`, uid); err != nil {
		t.Fatal(err)
	}
	day := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	got, err := db.GetWeightAnalytics(ctx, uid, day, day.AddDate(0, 0, 1))
	if err != nil {
		t.Fatal(err)
	}
	want := []WeightPoint{{Date: "2026-01-02", WeightKg: 70.5}, {Date: "2026-01-03", WeightKg: 71}}
	if !slices.Equal(got, want) {
		t.Errorf("weights = %v, want %v", got, want)
	}
	last, err := db.GetLatestHealthWeight(ctx, uid)
	if err != nil || last == nil || last.CalendarDate != "2026-01-04" {
		t.Errorf("latest weight = %+v, %v; want 2026-01-04", last, err)
	}
}
