package database

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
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
			($1, '2026-01-02 08:00Z', NULL, 'cycling', 10),
			($1, '2026-01-04 06:00Z', '-12:00', 'cycling', 20)`,
		`INSERT INTO health_readiness_scores (user_id, calendar_date, hrv_weekly_avg_ms) VALUES ($1, '2026-01-03', 50)`,
		`INSERT INTO health_snapshots (user_id, measured_at_utc, rmssd_ms, source_type, extra_data) VALUES ($1, '2026-01-04 06:00Z', 47, 'garmin_fit', '{"weekly_avg_ms":49}')`,
	} {
		if _, err := db.Pool.Exec(ctx, query, uid); err != nil {
			t.Fatal(err)
		}
	}

	day := time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC)
	got, err := db.GetHRVCorrelation(ctx, uid, day, new(day.AddDate(0, 0, 1)))
	if err != nil {
		t.Fatal(err)
	}
	want := []HRVCorrelationPoint{{Date: "2026-01-03", RMSSD: 50, DailyTSS: 80}, {Date: "2026-01-04", RMSSD: 49, DailyTSS: 20}}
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
	got, err := db.GetWeightAnalytics(ctx, uid, day, new(day.AddDate(0, 0, 1)))
	if err != nil {
		t.Fatal(err)
	}
	want := []WeightPoint{{Date: "2026-01-02", WeightKg: 70.5}, {Date: "2026-01-03", WeightKg: 71}}
	if !slices.Equal(got, want) {
		t.Errorf("weights = %v, want %v", got, want)
	}
	last, err := latestHealthRow(ctx, db, uid, weightRecords)
	if err != nil || last == nil || last.CalendarDate != "2026-01-04" {
		t.Errorf("latest weight = %+v, %v; want 2026-01-04", last, err)
	}
}

// Stress and oxygen readings carry the local day of the measurement: that of
// the device file, else that of the account.
func TestHealthReadingsCarryTheirLocalDay(t *testing.T) {
	ctx := t.Context()
	db := &DB{Pool: testdb.Open(t)}
	uid := insertHealthTestUser(t, db, "Asia/Tokyo")
	for _, table := range []string{"health_stress_snapshots", "health_spo2_snapshots"} {
		t.Cleanup(func() {
			if _, err := db.Pool.Exec(context.Background(), "DELETE FROM "+table+" WHERE user_id = $1", uid); err != nil {
				t.Error(err)
			}
		})
	}
	at := time.Date(2026, 1, 1, 16, 0, 0, 0, time.UTC)
	for i, offset := range []*int{nil, new(0)} {
		measured, origin := at.Add(time.Duration(i)*time.Minute), model.HealthOrigin{FITOffsetSeconds: offset}
		if err := db.UpsertHealthStressSnapshot(ctx, &model.HealthStressSnapshot{UserID: uid, MeasuredAtUTC: measured, StressLevel: new(30.0), SourceType: "garmin_fit", Origin: origin}); err != nil {
			t.Fatal(err)
		}
		if err := db.UpsertHealthSpO2Snapshot(ctx, &model.HealthSpO2Snapshot{UserID: uid, MeasuredAtUTC: measured, SpO2Pct: new(96.0), SourceType: "garmin_fit", Origin: origin}); err != nil {
			t.Fatal(err)
		}
	}
	for day, want := range map[string]time.Time{"2026-01-01": at.Add(time.Minute), "2026-01-02": at} {
		stress, err := db.GetHealthStress(ctx, uid, day, day)
		if err != nil || len(stress) != 1 || stress[0].CalendarDate != day || !stress[0].MeasuredAtUTC.Equal(want) {
			t.Errorf("stress %s: %+v %v", day, stress, err)
		}
		oxygen, err := db.GetHealthSpO2(ctx, uid, day, day)
		if err != nil || len(oxygen) != 1 || oxygen[0].CalendarDate != day || !oxygen[0].MeasuredAtUTC.Equal(want) {
			t.Errorf("oxygen %s: %+v %v", day, oxygen, err)
		}
	}
}

// An activity counts for its local day, and the last day of the range is
// complete. Without a recorded zone the account zone applies.
func TestGetActivityGlucoseUsesLocalDays(t *testing.T) {
	ctx := t.Context()
	db := &DB{Pool: testdb.Open(t)}
	uid := insertHealthTestUser(t, db, "Asia/Tokyo")
	t.Cleanup(func() {
		for _, query := range []string{`DELETE FROM activity_streams WHERE activity_id IN (SELECT id FROM activities WHERE user_id = $1)`,
			`DELETE FROM activities WHERE user_id = $1`} {
			if _, err := db.Pool.Exec(context.Background(), query, uid); err != nil {
				t.Error(err)
			}
		}
	})
	for _, a := range []struct {
		start   string
		zone    *string
		glucose float64
	}{
		{"2026-01-01 14:30Z", nil, 91},
		{"2026-01-01 15:30Z", nil, 92},
		{"2026-01-03 23:30Z", new("UTC"), 93},
		{"2026-01-03 15:30Z", nil, 94},
		{"2026-01-02 10:00Z", new("Mars/Base"), 95},
	} {
		if _, err := db.Pool.Exec(ctx, `
			WITH a AS (INSERT INTO activities (user_id, started_at, timezone, sport_type) VALUES ($1, $2::text::timestamptz, $3, 'running') RETURNING id, started_at)
			INSERT INTO activity_streams (activity_id, time, glucose_mg_dl) SELECT id, started_at + interval '20 minutes', $4 FROM a`,
			uid, a.start, a.zone, a.glucose); err != nil {
			t.Fatal(err)
		}
	}
	day := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	points, err := db.GetActivityGlucose(ctx, uid, day, day.AddDate(0, 0, 1))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, p := range points {
		got = append(got, fmt.Sprintf("%s %.0f", p.CalendarDate, p.AvgGlucose))
	}
	if want := []string{"2026-01-02 92", "2026-01-02 95", "2026-01-03 93"}; !slices.Equal(got, want) {
		t.Errorf("glucose = %v, want %v", got, want)
	}
}
