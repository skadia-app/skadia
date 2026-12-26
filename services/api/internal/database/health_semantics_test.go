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

// latestHealthRow reads the last row of one health table in a snapshot of
// its own, as the health overview reads each of them in its snapshot.
func latestHealthRow[T any](ctx context.Context, db *DB, userID string, h healthRows[T]) (*T, error) {
	return healthValue(ctx, db, userID, func(r *healthRead) (*T, error) { return latestHealth(ctx, r, h) })
}

// latestHRVEntry is latestHealthRow for the HRV value of the overview.
func latestHRVEntry(ctx context.Context, db *DB, userID string) (*model.HealthHRVEntry, error) {
	return healthValue(ctx, db, userID, func(r *healthRead) (*model.HealthHRVEntry, error) { return latestHealthHRV(ctx, r) })
}

// insertHealthTestActivity stores an activity of the account that starts at
// start, for the readers that take the day from the stored activity.
func insertHealthTestActivity(t *testing.T, db *DB, userID string, start time.Time) string {
	t.Helper()
	var id string
	if err := db.Pool.QueryRow(context.Background(),
		`INSERT INTO activities (user_id, sport_type, started_at) VALUES ($1, 'running', $2) RETURNING id::text`,
		userID, start).Scan(&id); err != nil {
		t.Fatalf("insert test activity: %v", err)
	}
	t.Cleanup(func() {
		if _, err := db.Pool.Exec(context.Background(), `DELETE FROM activities WHERE id = $1`, id); err != nil {
			t.Errorf("cleanup activity: %v", err)
		}
	})
	return id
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
	r, err := latestHealthRow(ctx, db, uid, readinessRecords)
	if err != nil || r == nil || *r.Score != 75 || *r.SleepScore != 90 {
		t.Errorf("readiness %+v %v", r, err)
	}
	l, err := latestHealthRow(ctx, db, uid, trainingLoadRecords)
	if err != nil || l == nil || *l.ATLAcute != 80 {
		t.Errorf("load %+v %v", l, err)
	}
	d, err := latestHealthRow(ctx, db, uid, dailySummaryRecords)
	if err != nil || d == nil || *d.RestingHeartRate != 48 || *d.RestingHeartRate7dAvg != 52 {
		t.Errorf("daily %+v %v", d, err)
	}
}

func TestHealthUpgrade(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	uid := insertHealthTestUser(t, db, "UTC")
	ctx := t.Context()
	for i, src := range []string{"garmin", "manual_override"} {
		day := []string{"2025-01-01", "2025-01-02"}[i]
		if _, err := db.Pool.Exec(ctx, `INSERT INTO health_daily_summary(user_id,calendar_date,source_type,resting_heart_rate) VALUES($1,$2,$3,54)`, uid, day, src); err != nil {
			t.Fatal(err)
		}
		if err := db.UpsertHealthDailySummary(ctx, &model.HealthDailySummary{UserID: uid, CalendarDate: day, SourceType: "garmin", RestingHeartRate7dAvg: new(54)}); err != nil {
			t.Fatal(err)
		}
		d, err := latestHealthRow(ctx, db, uid, dailySummaryRecords)
		if err != nil || d == nil || d.RestingHeartRate == nil || *d.RestingHeartRate != 54 || *d.RestingHeartRate7dAvg != 54 {
			t.Errorf("%s %+v %v", src, d, err)
		}
	}
	at := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	if _, err := db.Pool.Exec(ctx, `INSERT INTO health_weight_entries(user_id,measured_at_utc,source_type,weight_g) VALUES($1,$2,'garmin',70000),($1,$3,'manual',70000)`, uid, at, at.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertHealthWeightEntry(ctx, &model.HealthWeightEntry{UserID: uid, MeasuredAtUTC: at.Add(time.Hour), Origin: model.HealthOrigin{MeasurementKey: "day-1", LegacyAt: at}, WeightG: 70000, SourceType: "garmin"}); err != ErrHealthConflict {
		t.Fatalf("manual collision: %v", err)
	}
	for _, hour := range []int{12, 11, 11} {
		if err := db.UpsertHealthWeightEntry(ctx, &model.HealthWeightEntry{UserID: uid, MeasuredAtUTC: at.Add(time.Duration(hour) * time.Hour), Origin: model.HealthOrigin{MeasurementKey: "day-1", LegacyAt: at}, WeightG: 70000, SourceType: "garmin"}); err != nil {
			t.Fatal(err)
		}
	}
	w, err := db.GetHealthWeight(ctx, uid, "2025-01-01", "2025-01-02")
	if err != nil || len(w) != 2 || w[0].SourceType != "manual" || w[1].MeasuredAtUTC.UTC().Hour() != 11 {
		t.Errorf("weight %+v %v", w, err)
	}
	for i := range 2 {
		start := at.AddDate(0, 0, i).Add(22 * time.Hour)
		if _, err := db.Pool.Exec(ctx, `INSERT INTO health_sleep(user_id,calendar_date,source_type,sleep_start_utc,sleep_end_utc,score_deep) VALUES($1,$2,'garmin_fit',$3,$4,79)`, uid, start.Format(time.DateOnly), start, start.Add(8*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 2 {
		start := at.AddDate(0, 0, i).Add(22 * time.Hour)
		end := start.Add(8 * time.Hour)
		if err := db.UpsertHealthSleep(ctx, &model.HealthSleep{UserID: uid, CalendarDate: end.Format(time.DateOnly), SourceType: "garmin_fit", SleepStartUTC: &start, SleepEndUTC: &end}); err != nil {
			t.Fatal(err)
		}
	}
	nights, err := db.GetHealthSleep(ctx, uid, "2025-01-01", "2025-01-03")
	if err != nil || len(nights) != 2 || nights[0].CalendarDate != "2025-01-02" || nights[1].ScoreDeep == nil || *nights[1].ScoreDeep != 79 {
		t.Errorf("sleep %+v %v", nights, err)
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
	sleep, err := latestHealthRow(ctx, db, uid, sleepRecords)
	if err != nil || sleep == nil || *sleep.DeepSeconds != 3600 || !sleep.SleepEndUTC.Equal(at) {
		t.Fatalf("sleep %+v %v", sleep, err)
	}
	if err := db.UpsertHealthSleep(ctx, &model.HealthSleep{UserID: uid, CalendarDate: "2025-01-04", ScoreOverall: new(95), SourceType: "garmin_fit"}); err != ErrIncompleteSleep {
		t.Fatalf("partial sleep insert: %v", err)
	}
}

func TestHealthUpgradeMixedSources(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	uid := insertHealthTestUser(t, db, "UTC")
	ctx := t.Context()
	for i, sources := range [][]string{{"garmin", "garmin_fit"}, {"garmin_fit", "garmin"}} {
		day := []string{"2025-01-01", "2025-01-02"}[i]
		if _, err := db.Pool.Exec(ctx, `INSERT INTO health_daily_summary(user_id,calendar_date,source_type,resting_heart_rate,total_steps) VALUES($1,$2,'garmin_fit',54,9000)`, uid, day); err != nil {
			t.Fatal(err)
		}
		for _, src := range sources {
			s := &model.HealthDailySummary{UserID: uid, CalendarDate: day, SourceType: src, RestingHeartRate7dAvg: new(54)}
			if src == "garmin" {
				s.TotalSteps = new(10000)
			}
			if err := db.UpsertHealthDailySummary(ctx, s); err != nil {
				t.Fatal(err)
			}
		}
		d, err := latestHealthRow(ctx, db, uid, dailySummaryRecords)
		if err != nil || d == nil || d.RestingHeartRate == nil || *d.RestingHeartRate != 54 || *d.TotalSteps != 10000 || *d.RestingHeartRate7dAvg != 54 {
			t.Errorf("legacy mixed order %v: %+v %v", sources, d, err)
		}
	}
	start := time.Date(2025, 1, 1, 22, 0, 0, 0, time.UTC)
	end := start.Add(8 * time.Hour)
	if _, err := db.Pool.Exec(ctx, `INSERT INTO health_sleep(user_id,calendar_date,source_type,sleep_start_utc,sleep_end_utc,score_deep,score_rem) VALUES($1,'2025-01-01','garmin_fit',$2,$3,79,NULL),($1,'2025-01-02','garmin',$2,$3,NULL,84)`, uid, start, end); err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertHealthSleep(ctx, &model.HealthSleep{UserID: uid, CalendarDate: "2025-01-02", SleepStartUTC: &start, SleepEndUTC: &end, SourceType: "garmin_fit"}); err != nil {
		t.Fatal(err)
	}
	nights, err := db.GetHealthSleep(ctx, uid, "2025-01-01", "2025-01-02")
	if err != nil || len(nights) != 1 || nights[0].ScoreDeep == nil || *nights[0].ScoreDeep != 79 || nights[0].ScoreRem == nil || *nights[0].ScoreRem != 84 {
		t.Errorf("lost previous night scores: %+v %v", nights, err)
	}
	for i := range 2 {
		w := &model.HealthWeightEntry{UserID: uid, MeasuredAtUTC: start.Add(time.Duration(i) * time.Hour), SourceType: "garmin", Origin: model.HealthOrigin{MeasurementKey: "date:2025-01-01"}, WeightG: 70000}
		if i == 0 {
			w.BMI = new(22.0)
		}
		if err := db.UpsertHealthWeightEntry(ctx, w); err != nil {
			t.Fatal(err)
		}
	}
	weights, err := db.GetHealthWeight(ctx, uid, "2025-01-01", "2025-01-02")
	if err != nil || len(weights) != 1 || weights[0].BMI == nil || *weights[0].BMI != 22 {
		t.Errorf("lost previous BMI: %+v %v", weights, err)
	}
}

func TestHealthCalendarOppositeOffsets(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	ctx := t.Context()
	uid := insertHealthTestUser(t, db, "Pacific/Kiritimati")
	day := "2026-05-01"
	at := time.Date(2026, 5, 2, 13, 59, 59, 0, time.UTC)
	if err := db.UpsertHealthHRVSnapshot(ctx, &model.HealthHRVSnapshot{UserID: uid, MeasuredAtUTC: at, SourceType: "garmin_fit", Origin: model.HealthOrigin{FITOffsetSeconds: new(-14 * 3600)}, RmssdMS: new(51.0)}); err != nil {
		t.Fatal(err)
	}
	rows, err := db.GetHealthHRV(ctx, uid, day, day)
	if err != nil || len(rows) != 1 || rows[0].CalendarDate != day {
		t.Errorf("opposite offsets: %+v %v", rows, err)
	}
	for _, src := range []string{"mobile", "manual"} {
		noon := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
		if src == "mobile" {
			noon = noon.Add(-12 * time.Hour)
		}
		if _, err := db.Pool.Exec(ctx, `INSERT INTO health_weight_entries(user_id,measured_at_utc,source_type,weight_g)
 VALUES ($1,$2,$3,68000)`, uid, noon, src); err != nil {
			t.Fatal(err)
		}
	}
	weights, err := db.GetHealthWeight(ctx, uid, day, day)
	if err != nil || len(weights) != 2 {
		t.Errorf("legacy UTC dates: %+v %v", weights, err)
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
		row, err := latestHealthRow(ctx, db, uid, dailySummaryRecords)
		if err != nil || row == nil || row.RestingHeartRate == nil || *row.RestingHeartRate != 52 || *row.RestingHeartRateOrigin != "unknown" {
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
		row, err := latestHealthRow(ctx, db, uid, dailySummaryRecords)
		if err != nil || row == nil || row.RestingHeartRate == nil || *row.RestingHeartRate != 49 || row.RestingHeartRate7dAvg == nil || *row.RestingHeartRate7dAvg != 54 || *row.RestingHeartRateOrigin != "measured" {
			t.Errorf("%v lost daily or reference pulse: %+v %v", sources, row, err)
		}
	}
}
