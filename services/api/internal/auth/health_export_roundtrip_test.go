package auth

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/dataimport"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// An account export restores the health values together with their sources, so
// that later imports decide in the new account as they would in the old one.
func TestHealthExportRoundtrip(t *testing.T) {
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	source, target := createTestUserRT(t, pool), createTestUserRT(t, pool)
	tables := []string{"health_daily_summary", "health_sleep", "health_snapshots", "health_weight_entries", "health_blood_pressure", "health_hrv_night_values"}
	t.Cleanup(func() {
		for _, table := range tables {
			if _, err := pool.Exec(context.Background(), "DELETE FROM "+table+" WHERE user_id IN ($1,$2)", source, target); err != nil {
				t.Errorf("clean up %s: %v", table, err)
			}
		}
	})

	const day = "2026-05-02"
	at := time.Date(2026, 5, 2, 5, 0, 0, 0, time.UTC)
	export := model.HealthOrigin{ExportState: day}
	for name, err := range map[string]error{
		"provisional export": db.UpsertHealthDailySummary(t.Context(), &model.HealthDailySummary{UserID: source, CalendarDate: day, RestingHeartRate: new(52), RestingHeartRate7dAvg: new(54), HydrationML: new(1500.0), SourceType: "garmin", Origin: export}),
		"device":             db.UpsertHealthDailySummary(t.Context(), &model.HealthDailySummary{UserID: source, CalendarDate: day, RestingHeartRate: new(48), SourceType: "garmin_fit", Origin: model.HealthOrigin{ObservedAt: at}}),
		"sleep":              db.UpsertHealthSleep(t.Context(), &model.HealthSleep{UserID: source, CalendarDate: day, SleepStartUTC: new(at.Add(-8 * time.Hour)), SleepEndUTC: &at, DeepSeconds: new(4000), SourceType: "garmin", Origin: export}),
		"night mean":         db.UpsertHealthHRVSnapshot(t.Context(), &model.HealthHRVSnapshot{UserID: source, MeasuredAtUTC: at, RmssdMS: new(48.0), SourceType: "garmin_fit", Origin: model.HealthOrigin{FITOffsetSeconds: new(7200)}}),
		"night values":       db.UpsertHealthHRVNightValuesBatch(t.Context(), source, []model.HealthHRVNightValue{{UserID: source, TS: at.Add(-time.Hour), RmssdMS: 47, SourceType: "garmin_fit", CalendarDate: day}}),
		"confirmed weight":   db.UpsertHealthWeightEntry(t.Context(), &model.HealthWeightEntry{UserID: source, MeasuredAtUTC: at, WeightG: 70000, SourceType: "manual_override"}),
		"blood pressure":     db.UpsertHealthBloodPressure(t.Context(), &model.HealthBloodPressure{UserID: source, MeasuredAtUTC: at, Systolic: new(120), Diastolic: new(80), SourceType: "garmin", Origin: export}),
	} {
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}

	zipPath := runExportForUser(t, pool, source)
	t.Cleanup(func() { os.Remove(zipPath) })
	src, err := dataimport.NewZipSource(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { src.Close() })
	engine := &dataimport.Engine{DB: pool, ShadowFS: newRoundtripShadowFS(), Config: dataimport.EngineConfig{}}
	if result, err := engine.RunImport(t.Context(), dataimport.ImportInput{Source: src, TargetUserID: target}); err != nil || len(result.Errors) > 0 {
		t.Fatalf("import: %+v, %v", result, err)
	}

	for _, table := range tables {
		rows := func(user string) (out string) {
			t.Helper()
			if err := pool.QueryRow(t.Context(), `SELECT COALESCE(jsonb_agg(to_jsonb(x) - ARRAY['id','user_id','created_at'] ORDER BY to_jsonb(x)->>'calendar_date')::text, '')
			    FROM `+table+` x WHERE user_id=$1`, user).Scan(&out); err != nil {
				t.Fatalf("%s: %v", table, err)
			}
			return out
		}
		if want, got := rows(source), rows(target); want == "" || got != want {
			t.Errorf("%s:\n got %s\nwant %s", table, got, want)
		}
	}
}
