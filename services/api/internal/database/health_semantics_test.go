package database

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func insertHealthTestUser(t *testing.T, db *DB, timezone string) string {
	t.Helper()
	uid := uuid.New().String()
	uname := "healthsem_" + uid[:8]
	if _, err := db.Pool.Exec(context.Background(),
		`INSERT INTO users (id, username, email, display_name, timezone) VALUES ($1, $2, $3, 'Health Sem', $4)`,
		uid, uname, uname+"@example.test", timezone); err != nil {
		t.Fatalf("insert test user: %v", err)
	}
	t.Cleanup(func() {
		for _, table := range []string{"health_monitoring_samples", "health_snapshots", "health_daily_summary", "health_sleep", "health_readiness_scores", "health_training_load", "health_blood_pressure", "health_weight_entries", "health_hrv_night_values"} {
			if _, err := db.Pool.Exec(context.Background(), "DELETE FROM "+table+" WHERE user_id = $1", uid); err != nil {
				t.Errorf("cleanup %s: %v", table, err)
			}
		}
		if _, err := db.Pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, uid); err != nil {
			t.Errorf("cleanup user: %v", err)
		}
	})
	return uid
}

func TestHealthUpsert_SourcePriorityProtectsValues(t *testing.T) {
	pool := testdb.Open(t)
	db := &DB{Pool: pool}
	ctx := context.Background()
	uid := insertHealthTestUser(t, db, "UTC")

	// 1. A device file writes resting_heart_rate=48 (leaves total_steps nil).
	fitRHR := 48
	if err := db.UpsertHealthDailySummary(ctx, &model.HealthDailySummary{
		UserID:           uid,
		CalendarDate:     "2026-06-15",
		RestingHeartRate: &fitRHR,
		SourceType:       "garmin_fit",
	}); err != nil {
		t.Fatalf("upsert garmin_fit: %v", err)
	}

	// 2. The platform export carries later corrections: its pulse replaces the
	//    device value, and it fills the missing steps.
	jsonRHR := 55
	steps := 9000
	if err := db.UpsertHealthDailySummary(ctx, &model.HealthDailySummary{
		UserID:           uid,
		CalendarDate:     "2026-06-15",
		RestingHeartRate: &jsonRHR,
		TotalSteps:       &steps,
		SourceType:       "garmin",
	}); err != nil {
		t.Fatalf("upsert garmin: %v", err)
	}

	rows, err := db.GetHealthDailySummaries(ctx, uid, "2026-06-15", "2026-06-15")
	if err != nil || len(rows) != 1 {
		t.Fatalf("GetHealthDailySummaries: %+v (err=%v)", rows, err)
	}
	if rows[0].SourceType != "garmin" {
		t.Errorf("SourceType = %q, want garmin", rows[0].SourceType)
	}
	if rows[0].RestingHeartRate == nil || *rows[0].RestingHeartRate != 55 {
		t.Errorf("RestingHeartRate = %v, want 55 from the export", rows[0].RestingHeartRate)
	}
	if rows[0].TotalSteps == nil || *rows[0].TotalSteps != 9000 {
		t.Errorf("TotalSteps = %v, want 9000", rows[0].TotalSteps)
	}

	// 3. A confirmed entry replaces every imported value.
	overrideRHR := 46
	if err := db.UpsertHealthDailySummary(ctx, &model.HealthDailySummary{
		UserID:           uid,
		CalendarDate:     "2026-06-15",
		RestingHeartRate: &overrideRHR,
		SourceType:       "manual_override",
	}); err != nil {
		t.Fatalf("upsert manual_override: %v", err)
	}

	rows, err = db.GetHealthDailySummaries(ctx, uid, "2026-06-15", "2026-06-15")
	if err != nil || len(rows) != 1 {
		t.Fatalf("GetHealthDailySummaries after override: %+v (err=%v)", rows, err)
	}
	if rows[0].SourceType != "manual_override" {
		t.Errorf("SourceType = %q, want manual_override", rows[0].SourceType)
	}
	if rows[0].RestingHeartRate == nil || *rows[0].RestingHeartRate != 46 {
		t.Errorf("RestingHeartRate = %v, want 46", rows[0].RestingHeartRate)
	}
	if rows[0].TotalSteps == nil || *rows[0].TotalSteps != 9000 {
		t.Errorf("TotalSteps = %v, want 9000 (preserved when higher-priority leaves field nil)", rows[0].TotalSteps)
	}
}

func TestHealthMetricOwnership(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	ctx := t.Context()
	uid := insertHealthTestUser(t, db, "UTC")
	for i, day := range []string{"2025-01-03", "2025-01-04"} {
		a := model.HealthDailySummary{UserID: uid, CalendarDate: day, TotalSteps: new(9000), SourceType: "garmin"}
		b := model.HealthDailySummary{UserID: uid, CalendarDate: day, RestingHeartRate: new(48), SourceType: "garmin_fit"}
		c := a
		c.TotalSteps = new(10000)
		c.RestingHeartRate = new(52)
		if i == 1 {
			a, b = b, a
		}
		for _, row := range []*model.HealthDailySummary{&a, &b, &c} {
			if err := db.UpsertHealthDailySummary(ctx, row); err != nil {
				t.Fatal(err)
			}
		}
		rows, err := db.GetHealthDailySummaries(ctx, uid, day, day)
		if err != nil || len(rows) != 1 || *rows[0].TotalSteps != 10000 || *rows[0].RestingHeartRate != 52 {
			t.Errorf("order %d: want both values of the export, got %+v %v", i, rows, err)
		}
	}
}

func TestHealthObservationOrder(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	uid := insertHealthTestUser(t, db, "UTC")
	ctx := t.Context()
	day := "2025-02-01"
	at := time.Date(2025, 2, 1, 18, 0, 0, 0, time.UTC)
	for i, src := range []string{"garmin", "garmin_fit"} {
		ts := at.Add(-time.Duration(i) * time.Hour)
		var factor *int
		if i == 1 {
			factor = new(90)
		}
		if err := db.UpsertHealthReadinessScore(ctx, &model.HealthReadinessScore{UserID: uid, CalendarDate: day, Origin: model.HealthOrigin{ObservedAt: ts}, Score: new(75 - i), SleepScore: factor, SourceType: src}); err != nil {
			t.Fatal(err)
		}
		if err := db.UpsertHealthTrainingLoad(ctx, &model.HealthTrainingLoad{UserID: uid, CalendarDate: day, Origin: model.HealthOrigin{ObservedAt: ts}, ATLAcute: new(float64(80 - i)), SourceType: "garmin"}); err != nil {
			t.Fatal(err)
		}
		if err := db.UpsertHealthDailySummary(ctx, &model.HealthDailySummary{UserID: uid, CalendarDate: day, Origin: model.HealthOrigin{ObservedAt: ts}, RestingHeartRate: new(48 + i), RestingHeartRate7dAvg: new(52 - i), SourceType: "garmin_fit"}); err != nil {
			t.Fatal(err)
		}
	}
	r, err := db.GetLatestHealthReadiness(ctx, uid)
	if err != nil || r == nil || *r.Score != 75 || *r.SleepScore != 90 {
		t.Errorf("readiness %+v %v", r, err)
	}
	l, err := db.GetLatestHealthTrainingLoad(ctx, uid)
	if err != nil || l == nil || *l.ATLAcute != 80 {
		t.Errorf("load %+v %v", l, err)
	}
	d, err := db.GetLatestHealthDailySummary(ctx, uid)
	if err != nil || d == nil || *d.RestingHeartRate != 48 || *d.RestingHeartRate7dAvg != 52 {
		t.Errorf("daily %+v %v", d, err)
	}
}

func TestHealthTransactionalConflicts(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	ctx := t.Context()
	uid := insertHealthTestUser(t, db, "UTC")
	day := "2025-01-03"
	at := time.Date(2025, 1, 3, 7, 0, 0, 0, time.UTC)
	if err := db.UpsertHealthSleep(ctx, &model.HealthSleep{UserID: uid, CalendarDate: day, SleepStartUTC: new(at.Add(-8 * time.Hour)), SleepEndUTC: &at, DeepSeconds: new(7200), SourceType: "garmin_fit"}); err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertHealthHRVSnapshot(ctx, &model.HealthHRVSnapshot{UserID: uid, MeasuredAtUTC: at, SourceType: "garmin_fit", RmssdMS: new(51.0)}); err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertHealthWeightEntry(ctx, &model.HealthWeightEntry{UserID: uid, MeasuredAtUTC: at, WeightG: 70000, SourceType: "garmin_fit"}); err != nil {
		t.Fatal(err)
	}
	for _, src := range []string{"manual", "manual_override"} {
		for _, kind := range []string{"sleep", "weight", "hrv"} {
			tx, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "sleep":
				err = db.UpsertHealthSleepTx(ctx, tx, &model.HealthSleep{UserID: uid, CalendarDate: day, DeepSeconds: new(3600), SourceType: src})
			case "weight":
				err = db.UpsertHealthWeightEntryTx(ctx, tx, &model.HealthWeightEntry{UserID: uid, MeasuredAtUTC: at, WeightG: 68000, SourceType: src})
			case "hrv":
				err = db.UpsertHealthHRVSnapshotTx(ctx, tx, &model.HealthHRVSnapshot{UserID: uid, MeasuredAtUTC: at, RmssdMS: new(45.0), SourceType: src})
			}
			if src == "manual" {
				if e := tx.Rollback(ctx); e != nil {
					t.Fatal(e)
				}
				if err != ErrHealthConflict {
					t.Errorf("%s conflict: %v", kind, err)
				}
			} else if err != nil {
				tx.Rollback(ctx)
				t.Fatal(err)
			} else if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
		}
	}
	sleep, err := db.GetLatestHealthSleep(ctx, uid)
	if err != nil || sleep == nil || *sleep.DeepSeconds != 3600 || !sleep.SleepEndUTC.Equal(at) {
		t.Fatalf("sleep %+v %v", sleep, err)
	}
	if err := db.UpsertHealthSleep(ctx, &model.HealthSleep{UserID: uid, CalendarDate: "2025-01-04", ScoreOverall: new(95), SourceType: "garmin_fit"}); err != ErrIncompleteSleep {
		t.Fatalf("partial sleep insert: %v", err)
	}
}

func TestHealthUpgradePreservesUnconfirmedDailyPulse(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	uid := insertHealthTestUser(t, db, "UTC")
	ctx := t.Context()
	if _, err := db.Pool.Exec(ctx, `INSERT INTO health_daily_summary(user_id,calendar_date,source_type,resting_heart_rate)
 VALUES ($1,'2025-01-03','garmin_fit',52)`, uid); err != nil {
		t.Fatal(err)
	}
	for _, src := range []string{"garmin", "garmin_fit"} {
		avg := 52
		if src == "garmin_fit" {
			avg = 55
		}
		if err := db.UpsertHealthDailySummary(ctx, &model.HealthDailySummary{UserID: uid, CalendarDate: "2025-01-03", SourceType: src, RestingHeartRate7dAvg: &avg}); err != nil {
			t.Fatal(err)
		}
		row, err := db.GetLatestHealthDailySummary(ctx, uid)
		if err != nil || row == nil || row.RestingHeartRate == nil || *row.RestingHeartRate != 52 {
			t.Fatalf("%s changed an unconfirmed daily value: %+v %v", src, row, err)
		}
	}
}

func TestHealthLegacyMeanWithDailyReading(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	uid := insertHealthTestUser(t, db, "UTC")
	ctx := t.Context()
	for i, sources := range [][]string{{"garmin", "garmin_fit"}, {"garmin_fit", "garmin"}} {
		day := []string{"2025-01-01", "2025-01-02"}[i]
		if _, err := db.Pool.Exec(ctx, `INSERT INTO health_daily_summary(user_id,calendar_date,source_type,resting_heart_rate)
 VALUES ($1,$2,'garmin_fit',54)`, uid, day); err != nil {
			t.Fatal(err)
		}
		for _, src := range sources {
			s := &model.HealthDailySummary{UserID: uid, CalendarDate: day, SourceType: src, RestingHeartRate7dAvg: new(54)}
			if src == "garmin" {
				s.RestingHeartRate = new(49)
			}
			if err := db.UpsertHealthDailySummary(ctx, s); err != nil {
				t.Fatal(err)
			}
		}
		row, err := db.GetLatestHealthDailySummary(ctx, uid)
		if err != nil || row == nil || row.RestingHeartRate == nil || *row.RestingHeartRate != 49 || row.RestingHeartRate7dAvg == nil || *row.RestingHeartRate7dAvg != 54 {
			t.Errorf("%v lost daily or reference pulse: %+v %v", sources, row, err)
		}
	}
}
