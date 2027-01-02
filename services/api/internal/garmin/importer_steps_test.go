package garmin

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
)

func TestStepsImporter_UDSHydrationAndWellnessFilter(t *testing.T) {
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	ctx := context.Background()

	userID := uuid.New().String()
	username := "uds_hyd_" + userID[:8]
	if _, err := pool.Exec(ctx,
		`INSERT INTO users (id, username, email, display_name, timezone) VALUES ($1, $2, $3, 'UDS Hyd', 'UTC')`,
		userID, username, username+"@example.test"); err != nil {
		t.Fatalf("insert test user: %v", err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(context.Background(), `DELETE FROM health_daily_summary WHERE user_id=$1`, userID); err != nil {
			t.Errorf("clean up health_daily_summary: %v", err)
		}
		if _, err := pool.Exec(context.Background(), `DELETE FROM users WHERE id=$1`, userID); err != nil {
			t.Errorf("clean up users: %v", err)
		}
	})

	dir := t.TempDir()
	aggDir := filepath.Join(dir, "DI_CONNECT", "DI-Connect-Aggregator")
	if err := os.MkdirAll(aggDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	uds := `[
		{
			"calendarDate": "2026-06-15",
			"includesWellnessData": true,
			"totalSteps": 9100,
			"hydration": {"valueInML": 1850, "goalInML": 2400}
		},
		{
			"calendarDate": "2026-06-16",
			"includesWellnessData": false,
			"totalSteps": null,
			"dailyStepGoal": 8000,
			"bmrKilocalories": 1700,
			"hydration": {"goalInML": 2400}
		},
		{
			"calendarDate": "2026-06-17",
			"includesWellnessData": false,
			"hydration": {"valueInML": 1500}
		}
	]`
	if err := os.WriteFile(filepath.Join(aggDir, "UDSFile_2026-06-01_2026-06-30.json"), []byte(uds), 0o644); err != nil {
		t.Fatalf("write UDS: %v", err)
	}

	imp := &StepsImporter{}
	res := &ImportResult{}
	imported := imp.importUDS(ctx, ImportParams{DB: db, Source: NewDirSource(dir), UserID: userID}, "2099-01-01", res)
	if imported != 2 {
		t.Fatalf("imported = %d, want 2 (a day without any reading must be skipped)", imported)
	}

	rows, err := db.GetHealthDailySummaries(ctx, userID, "2026-06-15", "2026-06-17")
	if err != nil {
		t.Fatalf("GetHealthDailySummaries: %v", err)
	}
	if len(rows) != 2 || rows[0].CalendarDate != "2026-06-15" || rows[1].CalendarDate != "2026-06-17" {
		t.Fatalf("rows = %+v, want 2026-06-15 and 2026-06-17", rows)
	}
	if rows[0].HydrationML == nil || *rows[0].HydrationML != 1850 {
		t.Errorf("HydrationML = %v, want 1850", rows[0].HydrationML)
	}
	if rows[0].HydrationGoalML == nil || *rows[0].HydrationGoalML != 2400 {
		t.Errorf("HydrationGoalML = %v, want 2400", rows[0].HydrationGoalML)
	}
}

func TestStepsImporter_SleepSubScores(t *testing.T) {
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	ctx := context.Background()

	userID := uuid.New().String()
	username := "sleep_sub_" + userID[:8]
	if _, err := pool.Exec(ctx,
		`INSERT INTO users (id, username, email, display_name, timezone) VALUES ($1, $2, $3, 'Sleep Sub', 'UTC')`,
		userID, username, username+"@example.test"); err != nil {
		t.Fatalf("insert test user: %v", err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(context.Background(), `DELETE FROM health_sleep WHERE user_id=$1`, userID); err != nil {
			t.Errorf("clean up health_sleep: %v", err)
		}
		if _, err := pool.Exec(context.Background(), `DELETE FROM users WHERE id=$1`, userID); err != nil {
			t.Errorf("clean up users: %v", err)
		}
	})

	dir := t.TempDir()
	wellDir := filepath.Join(dir, "DI_CONNECT", "DI-Connect-Wellness")
	if err := os.MkdirAll(wellDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	payload := `[{
		"calendarDate": "2026-06-15",
		"sleepStartTimestampGMT": "2026-06-14T22:00:00.0",
		"sleepEndTimestampGMT": "2026-06-15T06:00:00.0",
		"sleepScores": {
			"overallScore": 84,
			"qualityScore": 80,
			"durationScore": 88,
			"deepScore": 76,
			"remScore": 82,
			"lightScore": 79,
			"awakeTimeScore": 91,
			"awakeningsCountScore": 85,
			"combinedAwakeScore": 88,
			"restfulnessScore": 77,
			"interruptionsScore": 90,
			"recoveryScore": 83
		}
	}]`
	if err := os.WriteFile(filepath.Join(wellDir, "2026-06-01_sleepData.json"), []byte(payload), 0o644); err != nil {
		t.Fatalf("write sleepData: %v", err)
	}

	imp := &StepsImporter{}
	res := &ImportResult{}
	if got := imp.importSleep(ctx, ImportParams{DB: db, Source: NewDirSource(dir), UserID: userID}, "2099-01-01", res); got != 1 {
		t.Fatalf("imported = %d, want 1 (errors=%v)", got, res.Errors)
	}

	rows, err := db.GetHealthSleep(ctx, userID, "2026-06-15", "2026-06-15")
	if err != nil {
		t.Fatalf("GetHealthSleep: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("got %d rows, want 1", len(rows))
	}
	s := rows[0]
	check16 := func(name string, got *int16, want int16) {
		if got == nil || *got != want {
			t.Errorf("%s = %v, want %d", name, got, want)
		}
	}
	check16("ScoreLight", s.ScoreLight, 79)
	check16("ScoreAwakeTime", s.ScoreAwakeTime, 91)
	check16("ScoreAwakenings", s.ScoreAwakenings, 85)
	check16("ScoreCombinedAwake", s.ScoreCombinedAwake, 88)
	check16("ScoreRestlessness", s.ScoreRestlessness, 77)
	check16("ScoreInterruptions", s.ScoreInterruptions, 90)
	check16("ScoreRecovery", s.ScoreRecovery, 83)
}

func TestStepsImporter_WeightAndBloodPressureDates(t *testing.T) {
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	ctx := context.Background()

	userID := uuid.New().String()
	username := "bp_wt_" + userID[:8]
	// America/New_York is UTC-04:00 in June (west of UTC).
	if _, err := pool.Exec(ctx,
		`INSERT INTO users (id, username, email, display_name, timezone) VALUES ($1, $2, $3, 'BP WT', 'America/New_York')`,
		userID, username, username+"@example.test"); err != nil {
		t.Fatalf("insert test user: %v", err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(context.Background(), `DELETE FROM health_weight_entries WHERE user_id=$1`, userID); err != nil {
			t.Errorf("clean up health_weight_entries: %v", err)
		}
		if _, err := pool.Exec(context.Background(), `DELETE FROM health_blood_pressure WHERE user_id=$1`, userID); err != nil {
			t.Errorf("clean up health_blood_pressure: %v", err)
		}
		if _, err := pool.Exec(context.Background(), `DELETE FROM users WHERE id=$1`, userID); err != nil {
			t.Errorf("clean up users: %v", err)
		}
	})

	dir := t.TempDir()
	wellDir := filepath.Join(dir, "DI_CONNECT", "DI-Connect-Wellness")
	if err := os.MkdirAll(wellDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	// Weight: one USER_SETTING entry (must skip), one date-only midnight entry, one exact scale reading.
	bioPayload := `[
		{"weight": {"weight": 72000, "timestampGMT": "2026-06-14T00:00:00.0", "sourceType": "USER_SETTING"}},
		{"weight": {"weight": 71500, "timestampGMT": "2026-06-15T00:00:00.0", "sourceType": "MANUAL"}},
		{"weight": {"weight": 71200, "timestampGMT": "2026-06-16T11:30:00.0", "sourceType": "INDEX_SCALE"}}
	]`
	if err := os.WriteFile(filepath.Join(wellDir, "100_userBioMetrics.json"), []byte(bioPayload), 0o644); err != nil {
		t.Fatalf("write bioMetrics: %v", err)
	}

	// Blood pressure: calendarDate [2026, 6, 15, 8, 30, 0] in America/New_York (EDT = UTC-4) -> 2026-06-15T12:30:00Z.
	bpPayload := `[{
		"bloodPressure": {"systolic": 118, "diastolic": 76},
		"metaData": {"calendarDate": [2026, 6, 15, 8, 30, 0]}
	}]`
	if err := os.WriteFile(filepath.Join(wellDir, "BloodPressureFile_2026.json"), []byte(bpPayload), 0o644); err != nil {
		t.Fatalf("write bp: %v", err)
	}

	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	imp := &StepsImporter{}
	res := &ImportResult{}
	if got := imp.importWeight(ctx, ImportParams{DB: db, Source: NewDirSource(dir), UserID: userID}, "2099-01-01", ny, res); got != 2 {
		t.Fatalf("importWeight = %d, want 2 (USER_SETTING skipped)", got)
	}
	if got := imp.importBloodPressure(ctx, ImportParams{DB: db, Source: NewDirSource(dir), UserID: userID}, "2099-01-01", ny, res); got != 1 {
		t.Fatalf("importBloodPressure = %d, want 1", got)
	}

	weights, err := db.GetHealthWeight(ctx, userID, "2026-06-13T00:00:00Z", "2026-06-17T00:00:00Z")
	if err != nil {
		t.Fatalf("GetHealthWeight: %v", err)
	}
	if len(weights) != 2 {
		t.Fatalf("got %d weight rows, want 2", len(weights))
	}
	// Date-only 2026-06-15 must stay on 2026-06-15 in America/New_York (not slip to 2026-06-14).
	if gotDate := weights[0].MeasuredAtUTC.In(ny).Format("2006-01-02"); gotDate != "2026-06-15" {
		t.Errorf("date-only weight local date = %s (utc=%s), want 2026-06-15", gotDate, weights[0].MeasuredAtUTC)
	}
	if !weights[1].MeasuredAtUTC.Equal(time.Date(2026, 6, 16, 11, 30, 0, 0, time.UTC)) {
		t.Errorf("scale weight ts = %s, want 2026-06-16T11:30:00Z", weights[1].MeasuredAtUTC)
	}

	bps, err := db.GetHealthBloodPressure(ctx, userID, "2026-06-15T00:00:00Z", "2026-06-16T00:00:00Z")
	if err != nil {
		t.Fatalf("GetHealthBloodPressure: %v", err)
	}
	if len(bps) != 1 {
		t.Fatalf("got %d bp rows, want 1", len(bps))
	}
	wantBP := time.Date(2026, 6, 15, 12, 30, 0, 0, time.UTC)
	if !bps[0].MeasuredAtUTC.Equal(wantBP) {
		t.Errorf("BP MeasuredAtUTC = %s, want %s (08:30 EDT)", bps[0].MeasuredAtUTC, wantBP)
	}
}

func TestStepsImporter_LatestTimestampWinsForLoadAndReadiness(t *testing.T) {
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	ctx := context.Background()

	userID := uuid.New().String()
	username := "lww_" + userID[:8]
	if _, err := pool.Exec(ctx,
		`INSERT INTO users (id, username, email, display_name, timezone) VALUES ($1, $2, $3, 'LWW Test', 'UTC')`,
		userID, username, username+"@example.test"); err != nil {
		t.Fatalf("insert test user: %v", err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(context.Background(), `DELETE FROM health_readiness_scores WHERE user_id=$1`, userID); err != nil {
			t.Errorf("clean up health_readiness_scores: %v", err)
		}
		if _, err := pool.Exec(context.Background(), `DELETE FROM health_training_load WHERE user_id=$1`, userID); err != nil {
			t.Errorf("clean up health_training_load: %v", err)
		}
		if _, err := pool.Exec(context.Background(), `DELETE FROM users WHERE id=$1`, userID); err != nil {
			t.Errorf("clean up users: %v", err)
		}
	})

	dir := t.TempDir()
	metricsDir := filepath.Join(dir, "DI_CONNECT", "DI-Connect-Metrics")
	if err := os.MkdirAll(metricsDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	// Later reading appears BEFORE earlier reading in the JSON array.
	readinessPayload := `[
		{"calendarDate": "2026-06-15", "timestamp": "2026-06-15T18:00:00.0", "score": 82},
		{"calendarDate": "2026-06-15", "timestamp": "2026-06-15T06:00:00.0", "score": 61}
	]`
	if err := os.WriteFile(filepath.Join(metricsDir, "TrainingReadinessDTO_2026.json"), []byte(readinessPayload), 0o644); err != nil {
		t.Fatalf("write readiness: %v", err)
	}

	dayMs := time.Date(2026, 6, 15, 0, 0, 0, 0, time.UTC).UnixMilli()
	lateMs := time.Date(2026, 6, 15, 19, 0, 0, 0, time.UTC).UnixMilli()
	earlyMs := time.Date(2026, 6, 15, 7, 0, 0, 0, time.UTC).UnixMilli()
	loadPayload := fmt.Sprintf(`[
		{"calendarDate": %d, "timestamp": %d, "dailyTrainingLoadAcute": 420, "dailyTrainingLoadChronic": 380},
		{"calendarDate": %d, "timestamp": %d, "dailyTrainingLoadAcute": 310, "dailyTrainingLoadChronic": 380}
	]`, dayMs, lateMs, dayMs, earlyMs)
	if err := os.WriteFile(filepath.Join(metricsDir, "MetricsAcuteTrainingLoad_2026.json"), []byte(loadPayload), 0o644); err != nil {
		t.Fatalf("write load: %v", err)
	}

	imp := &StepsImporter{}
	res := &ImportResult{}
	imp.importTrainingReadiness(ctx, ImportParams{DB: db, Source: NewDirSource(dir), UserID: userID}, "2099-01-01", time.UTC, res)
	imp.importTrainingLoad(ctx, ImportParams{DB: db, Source: NewDirSource(dir), UserID: userID}, "2099-01-01", res)

	readiness, err := db.GetHealthReadiness(ctx, userID, "2026-06-15", "2026-06-15")
	if err != nil || len(readiness) != 1 || readiness[0].Score == nil || *readiness[0].Score != 82 {
		t.Fatalf("readiness = %+v (err=%v), want score 82 from latest timestamp", readiness, err)
	}

	loads, err := db.GetHealthTrainingLoad(ctx, userID, "2026-06-15", "2026-06-15")
	if err != nil || len(loads) != 1 || loads[0].ATLAcute == nil || *loads[0].ATLAcute != 420 {
		t.Fatalf("loads = %+v (err=%v), want ATLAcute 420 from latest timestamp", loads, err)
	}
}

func healthJSONUser(t *testing.T) ImportParams {
	t.Helper()
	pool := testdb.Open(t)
	id := uuid.NewString()
	if _, err := pool.Exec(t.Context(), `INSERT INTO users (id,username,email,display_name,timezone) VALUES ($1,$2,$3,'Health','America/New_York')`, id, "json_"+id[:8], id+"@example.test"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, table := range []string{"health_readiness_scores", "health_training_load", "health_daily_summary", "health_weight_entries", "health_blood_pressure", "health_sleep", "health_snapshots"} {
			if _, err := pool.Exec(context.Background(), "DELETE FROM "+table+" WHERE user_id=$1", id); err != nil {
				t.Errorf("cleanup %s: %v", table, err)
			}
		}
		if _, err := pool.Exec(context.Background(), `DELETE FROM users WHERE id=$1`, id); err != nil {
			t.Error(err)
		}
	})
	return ImportParams{DB: &database.DB{Pool: pool}, UserID: id}
}

func runJSONArchive(t *testing.T, p ImportParams, files map[string]string) []string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	p.Source = NewDirSource(dir)
	registry := NewRegistry()
	registry.Register(&StepsImporter{})
	detected := registry.Detect(p.Source)
	if len(detected) != 1 || !detected[0].Available {
		t.Fatalf("health archive not detected: %+v", detected)
	}
	report, err := registry.RunModules(dbaccount.As(t.Context(), p.UserID), nil, p)
	if err != nil {
		t.Fatal(err)
	}
	return report.Errors
}

func TestStepsImporter_ObservationOrderAndPartialExports(t *testing.T) {
	const day = "2026-06-15"
	dayMS := time.Date(2026, 6, 15, 0, 0, 0, 0, time.UTC).UnixMilli()
	recent := map[string]string{
		"DI_CONNECT/DI-Connect-Metrics/TrainingReadinessDTO_A.json": `[
    {"calendarDate":"2026-06-15","timestampLocal":"2026-06-15T14:00:00","score":83},
    {"calendarDate":"2026-06-15","timestamp":"2026-06-15T17:00:00Z","score":70},
    {"calendarDate":"2026-06-15","timestamp":"2026-06-15T20:00:00Z","sleepScore":85},
    {"calendarDate":"2026-06-16","timestamp":"2026-06-16T01:00:00Z"}
   ]`,
		"DI_CONNECT/DI-Connect-Metrics/MetricsAcuteTrainingLoad_A.json": fmt.Sprintf(`[
    {"calendarDate":%d,"timestamp":"2026-06-15T18:00:00+00:00","dailyTrainingLoadAcute":412},
    {"calendarDate":%d,"timestamp":%d,"dailyTrainingLoadChronic":398}
   ]`, dayMS, dayMS, dayMS+19*3600000),
	}
	older := map[string]string{
		"DI-Connect-Metrics/TrainingReadinessDTO_B.json": fmt.Sprintf(`[
    {"calendarDate":"2026-06-15","timestamp":%d,"score":63,"sleepScore":61,"recoveryTime":35}
   ]`, dayMS+9*3600000),
		"DI-Connect-Metrics/MetricsAcuteTrainingLoad_B.json": `[
    {"calendarDate":"2026-06-15","timestamp":"2026-06-15T09:00:00","dailyTrainingLoadAcute":291,"acwrPercent":99}
   ]`,
	}
	for _, archives := range [][]map[string]string{{recent, older}, {older, recent}} {
		p := healthJSONUser(t)
		for _, archive := range archives {
			if errs := runJSONArchive(t, p, archive); len(errs) > 0 {
				t.Fatal(errs)
			}
		}
		rows, err := p.DB.GetHealthReadiness(t.Context(), p.UserID, day, "2026-06-16")
		if err != nil || len(rows) != 1 {
			t.Fatalf("readiness: %+v %v", rows, err)
		}
		row := rows[0]
		if row.Score == nil || *row.Score != 83 || row.SleepScore == nil || *row.SleepScore != 85 || row.RecoveryTimeMin == nil || *row.RecoveryTimeMin != 35 {
			t.Fatalf("lost or stale readiness: %+v", row)
		}
		loads, err := p.DB.GetHealthTrainingLoad(t.Context(), p.UserID, day, day)
		if err != nil || len(loads) != 1 {
			t.Fatalf("loads: %+v %v", loads, err)
		}
		load := loads[0]
		if load.ATLAcute == nil || *load.ATLAcute != 412 || load.CTLChronic == nil || *load.CTLChronic != 398 || load.AcwrPct == nil || *load.AcwrPct != 99 {
			t.Fatalf("lost or stale load: %+v", load)
		}
	}
}

func TestStepsImporter_LegacyMeasurementsAndZoneChange(t *testing.T) {
	p := healthJSONUser(t)
	ctx := t.Context()
	if _, err := p.DB.Pool.Exec(ctx, `INSERT INTO health_weight_entries(user_id,measured_at_utc,weight_g,source_type) VALUES
 ($1,'2026-06-15 00:00:00Z',73100,'garmin'),($1,'2026-06-15 01:00:00Z',73100,'manual')`, p.UserID); err != nil {
		t.Fatal(err)
	}
	if _, err := p.DB.Pool.Exec(ctx, `INSERT INTO health_blood_pressure(user_id,measured_at_utc,systolic,diastolic,source_type) VALUES
 ($1,'2026-06-15 08:30:00Z',117,76,'garmin'),($1,'2026-06-15 09:00:00Z',117,76,'manual')`, p.UserID); err != nil {
		t.Fatal(err)
	}
	for i, zone := range []string{"America/New_York", "Europe/Berlin"} {
		if _, err := p.DB.Pool.Exec(ctx, `UPDATE users SET timezone=$2 WHERE id=$1`, p.UserID, zone); err != nil {
			t.Fatal(err)
		}
		errs := runJSONArchive(t, p, map[string]string{"DI-Connect-Wellness/100_userBioMetrics.json": `[
   {"weight":{"weight":73100,"timestampGMT":"2026-06-15T00:00:00.0","sourceType":"MANUAL"}},
   {"weight":{"weight":72800,"timestampGMT":"2026-06-16T00:00:00.0","date":[2026,6,16],"sourceType":"INDEX_SCALE"}},
   {"weight":{"weight":"invalid"}},
   {"weight":{"weight":72900,"date":[2026,6,17]}}
  ]`})
		if len(errs) != 1 {
			t.Fatalf("want one isolated invalid weight, got %v", errs)
		}
		errs = runJSONArchive(t, p, map[string]string{"DI_CONNECT/DI-Connect-Wellness/BloodPressureFile_A.json": `[
    {"bloodPressure":{"systolic":117,"diastolic":76},"metaData":{"calendarDate":[2026,6,15,8,30,0]}}
  ]`})
		if len(errs) != 0 {
			t.Fatal(errs)
		}
		loc, err := time.LoadLocation(zone)
		if err != nil {
			t.Fatal(err)
		}
		weights, err := p.DB.GetHealthWeight(ctx, p.UserID, "2026-06-14T00:00:00Z", "2026-06-18T00:00:00Z")
		if err != nil || len(weights) != 4 || weights[0].SourceType != "manual" || !weights[1].MeasuredAtUTC.Equal(time.Date(2026, 6, 15, 12, 0, 0, 0, loc)) || !weights[2].MeasuredAtUTC.Equal(time.Date(2026, 6, 16, 12, 0, 0, 0, loc)) || !weights[3].MeasuredAtUTC.Equal(time.Date(2026, 6, 17, 12, 0, 0, 0, loc)) {
			t.Fatalf("weights %s: %+v %v", zone, weights, err)
		}
		pressures, err := p.DB.GetHealthBloodPressure(ctx, p.UserID, "2026-06-14T00:00:00Z", "2026-06-18T00:00:00Z")
		if err != nil || len(pressures) != 2 || pressures[i].SourceType != "manual" || !pressures[1-i].MeasuredAtUTC.Equal(time.Date(2026, 6, 15, 8, 30, 0, 0, loc)) {
			t.Fatalf("blood pressure %s: %+v %v", zone, pressures, err)
		}
	}
}

// A value that the account confirmed stays at the time where it stands, and no
// import reports that as a failure.
func TestStepsImporter_ConfirmedMeasurementStays(t *testing.T) {
	p := healthJSONUser(t)
	seed := p.DB.Pool
	pool, accounts := strict.Open(t)
	p.DB = &database.DB{Pool: pool, Accounts: accounts}
	ctx := t.Context()
	archive := map[string]string{
		weightFile: `[{"weight":{"weight":72800,"date":[2026,6,16]}}]`,
		"DI_CONNECT/DI-Connect-Wellness/BloodPressureFile_A.json": `[{"bloodPressure":{"systolic":117,"diastolic":76},"metaData":{"calendarDate":[2026,6,15,8,30,0]}}]`,
	}
	for _, zone := range []string{"America/New_York", "Europe/Berlin"} {
		if _, err := seed.Exec(ctx, `UPDATE users SET timezone=$2 WHERE id=$1`, p.UserID, zone); err != nil {
			t.Fatal(err)
		}
		if errs := runJSONArchive(t, p, archive); len(errs) > 0 {
			t.Fatalf("%s: %v", zone, errs)
		}
		for _, table := range []string{"health_weight_entries", "health_blood_pressure"} {
			var at []string
			if err := seed.QueryRow(ctx, `SELECT array_agg(to_char(measured_at_utc AT TIME ZONE 'America/New_York', 'HH24:MI')) FROM `+table+` WHERE user_id=$1`, p.UserID).Scan(&at); err != nil {
				t.Fatal(err)
			}
			if want := map[string]string{"health_weight_entries": "12:00", "health_blood_pressure": "08:30"}[table]; len(at) != 1 || at[0] != want {
				t.Errorf("%s: %s at %v, want %s", zone, table, at, want)
			}
			if _, err := seed.Exec(ctx, `UPDATE `+table+` SET source_type='manual_override' WHERE user_id=$1`, p.UserID); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestStepsImporter_PressureCalendarValidation(t *testing.T) {
	p := healthJSONUser(t)
	errs := runJSONArchive(t, p, map[string]string{"DI_CONNECT/DI-Connect-Wellness/BloodPressureFile_A.json": `[
 {"bloodPressure":{"systolic":110,"diastolic":76},"metaData":{"calendarDate":[2026,2,30,8,0,0]}},
 {"bloodPressure":{"systolic":110,"diastolic":76},"metaData":{"calendarDate":[2026,3,8,2,30,0]}},
 {"bloodPressure":{"systolic":110,"diastolic":76},"metaData":{"calendarDate":[2026,11,1,1,30,0]}},
 {"bloodPressure":{"systolic":111,"diastolic":76},"metaData":{"measurementTimestampGMT":"2026-11-01T01:30:00-04:00","calendarDate":[2026,11,1,1,30,0]}},
 {"bloodPressure":{"systolic":112,"diastolic":76},"metaData":{"measurementTimestampGMT":"2026-11-01T06:30:00Z"}}
 ]`})
	if len(errs) != 1 || !strings.Contains(errs[0], "invalid timestamp format") {
		t.Fatalf("want an invalid date, got %v", errs)
	}
	// The fold resolves to the same instant as the explicit -04:00 reading. The
	// higher value counts.
	rows, err := p.DB.GetHealthBloodPressure(t.Context(), p.UserID, "2026-01-01T00:00:00Z", "2026-12-31T23:59:59Z")
	if err != nil || len(rows) != 3 || !rows[0].MeasuredAtUTC.Equal(time.Date(2026, 3, 8, 7, 30, 0, 0, time.UTC)) || !rows[1].MeasuredAtUTC.Equal(time.Date(2026, 11, 1, 5, 30, 0, 0, time.UTC)) || *rows[1].Systolic != 111 || !rows[2].MeasuredAtUTC.Equal(time.Date(2026, 11, 1, 6, 30, 0, 0, time.UTC)) {
		t.Fatalf("pressure: %+v %v", rows, err)
	}
}

// Every daily value of an export counts for the day as written.
func TestStepsImporter_CalendarDatesWithOffset(t *testing.T) {
	p := healthJSONUser(t)
	if errs := runJSONArchive(t, p, map[string]string{
		"DI_CONNECT/DI-Connect-Metrics/TrainingReadinessDTO_A.json": `[{"calendarDate":"2026-06-15T00:00:00+02:00","timestamp":"2026-06-15T05:00:00Z","score":70}]`,
		loadFile + "A.json": `[{"calendarDate":"2026-06-15T00:00:00+02:00","timestamp":"2026-06-15T05:00:00Z","dailyTrainingLoadAcute":300}]`,
	}); len(errs) > 0 {
		t.Fatal(errs)
	}
	readiness, err := p.DB.GetHealthReadiness(t.Context(), p.UserID, "2026-06-01", "2026-06-30")
	if err != nil || len(readiness) != 1 || readiness[0].CalendarDate != "2026-06-15" {
		t.Errorf("readiness: %+v %v", readiness, err)
	}
	load, err := p.DB.GetHealthTrainingLoad(t.Context(), p.UserID, "2026-06-01", "2026-06-30")
	if err != nil || len(load) != 1 || load[0].CalendarDate != "2026-06-15" {
		t.Errorf("load: %+v %v", load, err)
	}
}

// A calendar date with an offset names the day it is written with.
func TestExportCalendarDay(t *testing.T) {
	midnight := time.Date(2026, 6, 15, 0, 0, 0, 0, time.UTC).UnixMilli()
	for raw, want := range map[string]string{
		`"2026-06-15"`:                    "2026-06-15",
		`[2026,6,15]`:                     "2026-06-15",
		`"2026-06-15T00:00:00.0"`:         "2026-06-15",
		`"2026-06-15T00:00:00+02:00"`:     "2026-06-15",
		`"2026-06-15T23:30:00.000-05:00"`: "2026-06-15",
		strconv.FormatInt(midnight, 10):   "2026-06-15",
		`"unknown"`:                       "",
	} {
		if got := exportCalendarDay(json.RawMessage(raw)); got != want {
			t.Errorf("%s: %q, want %q", raw, got, want)
		}
	}
}

const (
	udsFile      = "DI_CONNECT/DI-Connect-Aggregator/UDSFile_A.json"
	weightFile   = "DI_CONNECT/DI-Connect-Wellness/1_userBioMetrics.json"
	loadFile     = "DI_CONNECT/DI-Connect-Metrics/MetricsAcuteTrainingLoad_"
	hydrationLog = "DI_CONNECT/DI-Connect-Aggregator/HydrationLogFile_A.json"
)

// The daily total of the export is the only source. Log files hold sweat loss.
func TestStepsImporter_HydrationFromDailyTotal(t *testing.T) {
	p := healthJSONUser(t)
	newer := map[string]string{
		udsFile:      `[{"calendarDate":"2026-06-15","hydration":{"valueInML":2000,"baseGoalInML":2500}},{"calendarDate":"2026-06-20"}]`,
		hydrationLog: `[{"calendarDate":"2026-06-15","valueInML":900},{"calendarDate":"2026-06-16","valueInML":200}]`,
	}
	older := map[string]string{udsFile: `[{"calendarDate":"2026-06-15","hydration":{"valueInML":1500,"goalInML":0}},{"calendarDate":"2026-06-16"}]`}
	for _, archive := range []map[string]string{newer, older, newer} {
		if errs := runJSONArchive(t, p, archive); len(errs) > 0 {
			t.Fatal(errs)
		}
		rows, err := p.DB.GetHealthDailySummaries(t.Context(), p.UserID, "2026-06-15", "2026-06-16")
		if err != nil || len(rows) == 0 || rows[0].HydrationML == nil || *rows[0].HydrationML != 2000 || *rows[0].HydrationGoalML != 2500 {
			t.Fatalf("hydration: %+v %v", rows, err)
		}
		if len(rows) > 1 && rows[1].HydrationML != nil {
			t.Fatalf("log file counted: %v", *rows[1].HydrationML)
		}
	}
}

// A complete older export must not undo a newer partial one.
func TestStepsImporter_NewerExportWins(t *testing.T) {
	newer := map[string]string{weightFile: `[
 {"weight":{"weight":70100,"timestampGMT":"2026-05-01T06:00:00.0"}},
 {"weight":{"weight":70300,"timestampGMT":"2026-06-01T06:00:00.0"}}]`}
	older := map[string]string{
		weightFile: `[{"weight":{"weight":70500,"timestampGMT":"2026-05-01T06:00:00.0"}}]`,
		udsFile:    `[{"calendarDate":"2026-05-03","totalSteps":5000},{"calendarDate":"2999-01-01"}]`,
	}
	for _, order := range [][]map[string]string{{older, newer, older}, {newer, older, newer}} {
		p := healthJSONUser(t)
		for _, archive := range order {
			if errs := runJSONArchive(t, p, archive); len(errs) > 0 {
				t.Fatal(errs)
			}
		}
		weights, err := p.DB.GetHealthWeight(t.Context(), p.UserID, "2026-05-01T06:00:00Z", "2026-05-01T06:00:00Z")
		if err != nil || len(weights) != 1 || weights[0].WeightG != 70100 {
			t.Errorf("weights: %+v %v", weights, err)
		}
	}
}

// Several records of one day: the latest counts, without times the last one by
// file name and position, however the export is cut up.
func TestStepsImporter_LastTrainingLoadOfDay(t *testing.T) {
	for name, tc := range map[string]struct {
		a, b string
		want float64
	}{
		"with times": {
			`{"calendarDate":"2026-06-15","timestamp":1781541000000,"dailyTrainingLoadAcute":310}`,
			`{"calendarDate":"2026-06-15","timestamp":1781530000000,"dailyTrainingLoadAcute":350}`, 310,
		},
		"without times": {
			`{"calendarDate":"2026-06-15","dailyTrainingLoadAcute":350}`,
			`{"calendarDate":"2026-06-15","dailyTrainingLoadAcute":310}`, 310,
		},
	} {
		t.Run(name, func(t *testing.T) {
			first := map[string]string{loadFile + "A.json": "[" + tc.a + "]"}
			second := map[string]string{loadFile + "B.json": "[" + tc.b + "]"}
			whole := map[string]string{loadFile + "A.json": "[" + tc.a + "]", loadFile + "B.json": "[" + tc.b + "]"}
			for _, order := range [][]map[string]string{{first, second}, {second, first}, {whole}, {second, whole, first}} {
				p := healthJSONUser(t)
				for _, archive := range order {
					if errs := runJSONArchive(t, p, archive); len(errs) > 0 {
						t.Fatal(errs)
					}
				}
				overview, err := p.DB.GetHealthOverview(t.Context(), p.UserID)
				if err != nil {
					t.Fatalf("load: %v", err)
				}
				if load := overview.LatestTrainingLoad; load == nil || *load.ATLAcute != tc.want {
					t.Errorf("load: %+v", load)
				}
			}
		})
	}
}

// The export of a running day holds an interim value. The device file of the
// evening replaces it, the next export settles it.
func TestRestingHR_ProvisionalOnExportDay(t *testing.T) {
	noon := map[string]string{udsFile: `[{"calendarDate":"2026-06-15","currentDayRestingHeartRate":52,"restingHeartRate":53}]`}
	later := map[string]string{udsFile: `[{"calendarDate":"2026-06-15","currentDayRestingHeartRate":47,"restingHeartRate":51},{"calendarDate":"2026-06-22"}]`}
	evening := mesgdef.NewMonitoringHrData(nil)
	evening.Timestamp = time.Date(2026, 6, 15, 20, 0, 0, 0, time.UTC)
	evening.CurrentDayRestingHeartRate = 48
	raw, err := encodeSyntheticFIT([]proto.Message{syntheticFileID(typedef.FileMonitoringB, evening.Timestamp), evening.ToMesg(nil)})
	if err != nil {
		t.Fatal(err)
	}
	p := healthJSONUser(t)
	device := func() {
		t.Helper()
		if _, err := processMonitoringBFIT(t.Context(), p.DB, &archiveOnly{}, raw, p.UserID); err != nil {
			t.Fatal(err)
		}
	}
	export := func(archive map[string]string) func() {
		return func() {
			t.Helper()
			if errs := runJSONArchive(t, p, archive); len(errs) > 0 {
				t.Fatal(errs)
			}
		}
	}
	for i, step := range []struct {
		write func()
		want  int
	}{{export(noon), 52}, {device, 48}, {export(noon), 48}, {export(later), 47}, {device, 47}, {export(noon), 47}} {
		step.write()
		day, err := p.DB.GetHealthDailySummaries(t.Context(), p.UserID, "2026-06-15", "2026-06-15")
		if err != nil || len(day) != 1 || day[0].RestingHeartRate == nil || *day[0].RestingHeartRate != step.want {
			t.Fatalf("step %d: want %d, got %+v %v", i, step.want, day, err)
		}
	}
}

func TestExportState(t *testing.T) {
	now := time.Date(2026, 6, 20, 1, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct{ file, body, want string }{
		"summary":            {udsFile, `[{"calendarDate":"2026-06-01"},{"calendarDate":"2026-06-03"},{"calendarDate":"2026-06-02"}]`, "2026-06-03"},
		"after the import":   {udsFile, `[{"calendarDate":"2026-06-01"},{"calendarDate":"2026-06-21"}]`, "2026-06-01"},
		"epoch":              {loadFile + "A.json", `[{"calendarDate":1000000000000}]`, "2001-09-09"},
		"weight":             {weightFile, `[{"weight":{"timestampGMT":"2026-06-04T05:00:00.0"}},{"weight":{"date":[2026,6,5]}},{"x":1}]`, "2026-06-05"},
		"snapshot":           {"DI-Connect-Wellness/A_wellnessActivities.json", `[{"startTimestampGMT":"2026-06-06T05:00:00.0"}]`, "2026-06-06"},
		"pressure":           {"DI-Connect-Wellness/BloodPressureFile_A.json", `[{"metaData":{"calendarDate":[2026,6,7,8,0,0]}}]`, "2026-06-07"},
		"fitness age":        {"DI-Connect-Wellness/A_fitnessAgeData.json", `[{"asOfDateGmt":"2026-06-08T00:00:00.0"}]`, "2026-06-08"},
		"unreadable records": {udsFile, `[{"calendarDate":7},{"calendarDate":"2026-06-01"},3]`, "2026-06-01"},
		"nothing":            {udsFile, `[]`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, tc.file)
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(tc.body), 0o600); err != nil {
				t.Fatal(err)
			}
			if got := exportState(t.Context(), NewDirSource(dir), now); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

// West of UTC the evening of a day already has the next date in GMT.
func TestExportStateFollowsTheAccountDay(t *testing.T) {
	losAngeles, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for file, body := range map[string]string{
		udsFile:    `[{"calendarDate":"2026-06-15"}]`,
		weightFile: `[{"weight":{"timestampGMT":"2026-06-16T01:00:00.0"}}]`,
		"DI-Connect-Wellness/A_wellnessActivities.json": `[{"startTimestampGMT":"2026-06-16T02:00:00.0"}]`,
		"DI-Connect-Wellness/A_fitnessAgeData.json":     `[{"asOfDateGmt":"2026-06-16T00:00:00.0"}]`,
	} {
		path := filepath.Join(dir, file)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2026, 6, 20, 1, 0, 0, 0, losAngeles)
	if got := exportState(t.Context(), NewDirSource(dir), now); got != "2026-06-15" {
		t.Errorf("state %q, want 2026-06-15", got)
	}
	// A manual weight names only its day, although it is written as midnight.
	manual := `[{"weight":{"date":"2026-06-17T00:00:00.0","sourceType":"MANUAL"}}]`
	if err := os.WriteFile(filepath.Join(dir, weightFile), []byte(manual), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := exportState(t.Context(), NewDirSource(dir), now); got != "2026-06-17" {
		t.Errorf("state %q, want 2026-06-17", got)
	}
}

func TestStepsImporter_DetectEachPartialArchive(t *testing.T) {
	registry := NewRegistry()
	registry.Register(&StepsImporter{})
	for _, path := range []string{
		"DI-Connect-Aggregator/UDSFile_A.json",
		"DI-Connect-Wellness/A_sleepData.json",
		"DI-Connect-Wellness/A_wellnessActivities.json",
		"DI-Connect-Wellness/A_userBioMetrics.json",
		"DI-Connect-Wellness/BloodPressureFile_A.json",
		"DI-Connect-Wellness/A_fitnessAgeData.json",
		"DI-Connect-Metrics/TrainingReadinessDTO_A.json",
		"DI-Connect-Metrics/MetricsAcuteTrainingLoad_A.json",
	} {
		for _, prefix := range []string{"", "DI_CONNECT/"} {
			dir := t.TempDir()
			name := filepath.Join(dir, prefix+path)
			if err := os.MkdirAll(filepath.Dir(name), 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(name, []byte(`[{}]`), 0600); err != nil {
				t.Fatal(err)
			}
			detected := registry.Detect(NewDirSource(dir))
			if len(detected) != 1 || !detected[0].Available || detected[0].ItemCount != 1 {
				t.Errorf("%s: %+v", prefix+path, detected)
			}
		}
	}
}

func TestExportLocalClockTransitions(t *testing.T) {
	for _, tc := range []struct{ zone, local, wantUTC string }{
		{"America/New_York", "2026-11-01T01:30:00", "2026-11-01T05:30:00Z"},
		{"America/New_York", "2026-11-01T01:30:00-05:00", "2026-11-01T06:30:00Z"},
		{"America/New_York", "2026-03-08T02:30:00.125", "2026-03-08T07:30:00.125Z"},
		{"Europe/Berlin", "2026-10-25T02:30:00", "2026-10-25T00:30:00Z"},
		{"Europe/Berlin", "2026-03-29T02:30:00", "2026-03-29T01:30:00Z"},
		{"Europe/Berlin", "2026-03-29T03:00:00", "2026-03-29T01:00:00Z"},
		{"Australia/Lord_Howe", "2026-10-04T02:15:00", "2026-10-03T15:45:00Z"},
	} {
		loc, err := time.LoadLocation(tc.zone)
		if err != nil {
			t.Fatal(err)
		}
		got, err := parseExportInstant(tc.local, loc)
		if err != nil || got.Format(time.RFC3339Nano) != tc.wantUTC {
			t.Errorf("%s in %s: %v, %v, want %s", tc.local, tc.zone, got, err, tc.wantUTC)
		}
	}
}
