package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestHealthToolsRegisterAsUserOwnedReadTools(t *testing.T) {
	reg := NewRegistry()
	RegisterHealthTools(reg)

	for _, name := range []string{
		"get_health_status",
		"get_training_load",
		"get_analytics",
	} {
		tool := reg.tools[name]
		if tool == nil {
			t.Fatalf("missing tool %s", name)
		}
		if tool.Permission != PermissionRead {
			t.Fatalf("%s permission = %s, want read", name, tool.Permission)
		}
		if !tool.IsUserOwned {
			t.Fatalf("%s must be user-owned", name)
		}
		if tool.ExecuteRead == nil {
			t.Fatalf("%s has no read executor", name)
		}
	}
	writeTool := reg.tools["record_health_metric"]
	if writeTool == nil || writeTool.Permission != PermissionWriteSafe || !writeTool.RequiresConfirmation || !writeTool.IsUserOwned {
		t.Fatalf("record_health_metric metadata = %#v", writeTool)
	}
	if err := reg.ValidateSchemas(); err != nil {
		t.Fatalf("ValidateSchemas: %v", err)
	}
}

func TestRecordHealthMetricWeightWriteTool(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	userID := "00000000-0000-0000-0000-0000000aa201"
	insertToolTestUser(t, pool, userID, "agent-health-write")
	if _, err := pool.Exec(ctx, "UPDATE users SET timezone='UTC' WHERE id=$1", userID); err != nil {
		t.Fatal(err)
	}
	envelope := healthWriteEnvelope(t)
	sessionID := uuid.NewString()
	args := json.RawMessage(`{"metric_kind":"weight_kg","date_iso":"2026-05-12","kg":82.4,"body_fat_pct":18.5}`)

	if _, err := envelope.PrepareConfirmation(ctx, ToolExecutionRequest{
		Access: agent.Assistant(),
		UserID: userID, SessionID: sessionID, ToolCallID: "call-weight", ToolName: "record_health_metric", Args: args,
	}); err != nil {
		t.Fatalf("PrepareConfirmation: %v", err)
	}
	confirmEnvelopeTool(t, envelope, sessionID, "call-weight")
	if _, err := envelope.ExecuteConfirmed(ctx, ToolExecutionRequest{
		Access: agent.Assistant(),
		UserID: userID, SessionID: sessionID, ToolCallID: "call-weight", ToolName: "record_health_metric", Args: args,
	}); err != nil {
		t.Fatalf("ExecuteConfirmed: %v", err)
	}
	var weightG int
	if err := pool.QueryRow(ctx,
		`SELECT weight_g FROM health_weight_entries WHERE user_id = $1 AND measured_at_utc = '2026-05-12T12:00:00Z'`,
		userID,
	).Scan(&weightG); err != nil {
		t.Fatalf("select weight: %v", err)
	}
	if weightG != 82400 {
		t.Fatalf("weight_g = %d, want 82400", weightG)
	}
}

func TestRecordHealthMetricRejectsInvalidHRV(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	userID := "00000000-0000-0000-0000-0000000aa202"
	insertToolTestUser(t, pool, userID, "agent-health-invalid")
	envelope := healthWriteEnvelope(t)

	_, err := envelope.PrepareConfirmation(ctx, ToolExecutionRequest{
		Access: agent.Assistant(),
		UserID: userID, SessionID: "00000000-0000-0000-0000-0000000bb202", ToolCallID: "call-invalid",
		ToolName: "record_health_metric", Args: json.RawMessage(`{"metric_kind":"hrv_rmssd","recorded_at_iso":"2026-05-12T08:00:00Z","value_ms":0}`),
	})
	if err == nil {
		t.Fatal("PrepareConfirmation accepted invalid HRV value")
	}
}

func TestGetAnalyticsFiltersByUser(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	ownerID := "00000000-0000-0000-0000-0000000aa101"
	otherID := "00000000-0000-0000-0000-0000000aa102"
	insertToolTestUser(t, pool, ownerID, "agent-health-owner")
	insertToolTestUser(t, pool, otherID, "agent-health-other")
	cleanupAnalytics := func(userID string) {
		t.Helper()
		if _, err := pool.Exec(ctx, `DELETE FROM analytics_cache WHERE user_id = $1::uuid`, userID); err != nil {
			t.Fatalf("cleanup analytics_cache for %s: %v", userID, err)
		}
	}
	cleanupAnalytics(ownerID)
	cleanupAnalytics(otherID)
	t.Cleanup(func() {
		cleanupAnalytics(ownerID)
		cleanupAnalytics(otherID)
	})

	if _, err := pool.Exec(ctx, `
		INSERT INTO analytics_cache (user_id, cache_key, computed_at, data)
		VALUES
			($1::uuid, 'readiness', $3, '{"score": 81, "label": "owner"}'::jsonb),
			($2::uuid, 'readiness', $3, '{"score": 12, "label": "other"}'::jsonb)
	`, ownerID, otherID, time.Now().UTC()); err != nil {
		t.Fatalf("insert analytics_cache: %v", err)
	}

	got, err := getAnalytics(ctx, pool, ownerID, getAnalyticsArgs{Analysis: "readiness"})
	if err != nil {
		t.Fatalf("getAnalytics: %v", err)
	}
	data := got["data"].(map[string]any)
	if data["label"] != "owner" {
		t.Fatalf("data label = %#v, want owner", data["label"])
	}
}

func TestGetHealthStatusReadsRequestedAspectOnly(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	userID := "00000000-0000-0000-0000-0000000aa103"
	insertToolTestUser(t, pool, userID, "agent-health-status")
	if _, err := pool.Exec(ctx, `DELETE FROM health_snapshots WHERE user_id = $1::uuid`, userID); err != nil {
		t.Fatalf("cleanup health_snapshots: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM health_snapshots WHERE user_id = $1::uuid`, userID)
	})
	if _, err := pool.Exec(ctx, `
		INSERT INTO health_snapshots (user_id, measured_at_utc, rmssd_ms, sdrr_ms, extra_data)
		VALUES ($1::uuid, $2, 50, 70, '{"weekly_avg_ms": 48, "hrv_status": "balanced"}'::jsonb)
	`, userID, time.Now().UTC()); err != nil {
		t.Fatalf("insert health_snapshots: %v", err)
	}

	got, err := getHealthStatus(ctx, pool, userID, "UTC", getHealthStatusArgs{Aspect: "hrv", Days: 30})
	if err != nil {
		t.Fatalf("getHealthStatus: %v", err)
	}
	if _, ok := got["sleep"]; ok {
		t.Fatalf("aspect hrv returned sleep: %#v", got)
	}
	hrv := got["hrv"].(map[string]any)
	if hrv["avg_rmssd"] != 50.0 {
		t.Fatalf("avg_rmssd = %#v, want 50", hrv["avg_rmssd"])
	}
	latest := hrv["latest"].(map[string]any)
	if latest["hrv_status"] != "balanced" {
		t.Fatalf("latest status = %#v, want balanced", latest["hrv_status"])
	}
	if weekly := hrv["platform_weekly_avgs"].([]map[string]any); len(weekly) != 1 || weekly[0]["weekly_avg_ms"] != 48.0 {
		t.Fatalf("weekly means = %#v", weekly)
	}
}

func TestLegacyHealthAliasesRemoved(t *testing.T) {
	reg := NewRegistry()
	RegisterHealthTools(reg)
	for _, legacy := range []string{"get_hrv_trend", "get_readiness"} {
		if _, exists := reg.tools[legacy]; exists {
			t.Fatalf("legacy alias %s should no longer be registered", legacy)
		}
	}
}

func healthWriteEnvelope(t *testing.T) *ExecutionEnvelope {
	t.Helper()
	db := singleToolDB(t)
	reg := NewRegistry()
	reg.Register(RecordHealthMetricTool())
	return NewExecutionEnvelope(reg, &Deps{
		DB:       db,
		Readonly: db.ReadonlyPool,
		Audit:    agent.NewAuditWriter(db),
		Confirm:  agent.NewConfirmationManager(5 * time.Minute),
		Access:   grantedAccess("record_health_metric"),
	})
}

func TestRecordHealthMetricExplicitOverride(t *testing.T) {
	pool := testdb.Open(t)
	ctx := t.Context()
	uid := uuid.NewString()
	insertToolTestUser(t, pool, uid, "health-"+uid[:8])
	t.Cleanup(func() {
		if _, err := pool.Exec(context.Background(), "DELETE FROM users WHERE id=$1", uid); err != nil {
			t.Error(err)
		}
	})
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(ctx, "UPDATE users SET timezone='Etc/GMT+5' WHERE id=$1", uid); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO health_weight_entries(user_id,measured_at_utc,weight_g,body_fat_pct,source_type) VALUES($1,'2025-01-03T12:00:00Z',70000,15,'garmin_fit')`, uid); err != nil {
		t.Fatal(err)
	}
	raw := json.RawMessage(`{"metric_kind":"weight_kg","kg":68,"date_iso":"2025-01-03","override":true}`)
	summary, err := summarizeRecordHealthMetric(ctx, nil, uid, raw)
	if err != nil || summary.Params["metric"] != "weight_kg_override" {
		t.Fatalf("override visibility: %+v %v", summary, err)
	}
	out, err := executeRecordHealthMetric(ctx, &WriteExecutionDeps{Deps: &Deps{DB: &database.DB{Pool: pool}}, Tx: tx}, uid, raw)
	if err != nil {
		t.Fatal(err)
	}
	saved := out.(map[string]any)
	if saved["weight_g"] != 68000 || saved["body_fat_pct"] != nil {
		t.Fatalf("persisted result: %+v", saved)
	}

	if _, err := tx.Exec(ctx, `INSERT INTO health_sleep(user_id,calendar_date,sleep_start_utc,sleep_end_utc,deep_seconds,rem_seconds,source_type)
        VALUES($1,'2025-01-03','2025-01-03 04:00Z','2025-01-03 12:00Z',3600,3600,'garmin_fit')`, uid); err != nil {
		t.Fatal(err)
	}
	out, err = executeRecordHealthMetric(ctx, &WriteExecutionDeps{Deps: &Deps{DB: &database.DB{Pool: pool}}, Tx: tx}, uid, json.RawMessage(`{"metric_kind":"sleep_hours","date_iso":"2025-01-03","total_minutes":420,"override":true}`))
	if err != nil {
		t.Fatal(err)
	}
	saved = out.(map[string]any)
	if saved["light_seconds"] != nil || saved["deep_seconds"] != nil || saved["rem_seconds"] != nil {
		t.Fatalf("incorrect total: %+v", saved)
	}
}

// clearToolTestRows empties a table for the user now and after the test.
func clearToolTestRows(t *testing.T, pool *pgxpool.Pool, table, userID string) {
	t.Helper()
	remove := func() {
		if _, err := pool.Exec(context.Background(), "DELETE FROM "+table+" WHERE user_id = $1", userID); err != nil {
			t.Errorf("clear %s: %v", table, err)
		}
	}
	remove()
	t.Cleanup(remove)
}

func TestGetHealthStatusRestingHeartRate(t *testing.T) {
	pool := testdb.Open(t)
	userID := "00000000-0000-0000-0000-0000000aa205"
	insertToolTestUser(t, pool, userID, "agent-health-rhr")
	clearToolTestRows(t, pool, "health_daily_summary", userID)
	now := time.Now().UTC()
	today := now.Format(time.DateOnly)
	yesterday := now.AddDate(0, 0, -1).Format(time.DateOnly)
	before := now.AddDate(0, 0, -2).Format(time.DateOnly)
	if _, err := pool.Exec(t.Context(), `INSERT INTO health_daily_summary
		(user_id, calendar_date, source_type, resting_heart_rate, resting_heart_rate_7d_avg, metric_meta) VALUES
		($1, $2, 'garmin', 54, NULL, NULL),
		($1, $3, 'garmin', 48, 53, '{"resting_heart_rate":{"source":"garmin"}}'),
		($1, $4, 'garmin', NULL, 52, '{"resting_heart_rate_7d_avg":{"source":"garmin"}}')`,
		userID, before, yesterday, today); err != nil {
		t.Fatal(err)
	}
	status, err := getHealthStatus(t.Context(), pool, userID, "UTC", getHealthStatusArgs{Aspect: "resting_hr"})
	if err != nil {
		t.Fatal(err)
	}
	got, err := json.Marshal(status["resting_hr"])
	if err != nil {
		t.Fatal(err)
	}
	want := `[{"date":"` + before + `","platform_7d_avg_bpm":null,"resting_hr_bpm":54,"resting_hr_origin":"unknown"},` +
		`{"date":"` + yesterday + `","platform_7d_avg_bpm":53,"resting_hr_bpm":48,"resting_hr_origin":"measured"},` +
		`{"date":"` + today + `","platform_7d_avg_bpm":52,"resting_hr_bpm":null,"resting_hr_origin":null}]`
	if string(got) != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

// A single entry does not replace the mean of the night, a confirmed one does.
func TestRecordHealthMetricReportsHRVDayValue(t *testing.T) {
	pool := testdb.Open(t)
	userID := "00000000-0000-0000-0000-0000000aa206"
	insertToolTestUser(t, pool, userID, "agent-health-hrv-day")
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM health_snapshots WHERE user_id = $1`, userID)
	})
	if _, err := pool.Exec(t.Context(), `INSERT INTO health_snapshots (user_id, measured_at_utc, rmssd_ms, source_type)
		VALUES ($1, '2026-05-12T05:00:00Z', 48, 'garmin_fit')`, userID); err != nil {
		t.Fatal(err)
	}
	e := healthWriteEnvelope(t)
	for _, tc := range []struct {
		args string
		want bool
	}{
		{`{"metric_kind":"hrv_rmssd","recorded_at_iso":"2026-05-12T07:00:00Z","value_ms":61}`, false},
		{`{"metric_kind":"hrv_rmssd","recorded_at_iso":"2026-05-12T07:00:00Z","value_ms":61,"override":true}`, true},
	} {
		req := healthRequest(userID, tc.args)
		a, err := e.PrepareAction(t.Context(), req)
		if err != nil {
			t.Fatal(err)
		}
		if a.Impact.RequireManualConfirm != tc.want {
			t.Fatalf("override confirmation: %+v", a.Impact)
		}
		confirmEnvelopeTool(t, e, req.SessionID, req.ToolCallID)
		got, err := e.ExecuteConfirmedAction(t.Context(), a.ActionID, userID)
		if err != nil {
			t.Fatal(err)
		}
		result := got.(map[string]any)
		if _, noted := result["note"]; result["is_day_value"] != tc.want || noted == tc.want {
			t.Errorf("%s: %v", tc.args, result)
		}
	}
}

func TestGetTrainingLoadCoversAllSports(t *testing.T) {
	pool := testdb.Open(t)
	userID := "00000000-0000-0000-0000-0000000aa207"
	insertToolTestUser(t, pool, userID, "agent-training-load")
	clearToolTestRows(t, pool, "pmc_daily", userID)
	if _, err := pool.Exec(t.Context(), `
		INSERT INTO pmc_daily (user_id, date, ctl, atl, sport_group) VALUES
		($1, (now() AT TIME ZONE 'UTC')::date, 50, 60, '__combined__'), ($1, (now() AT TIME ZONE 'UTC')::date, 20, 60, 'running')`, userID); err != nil {
		t.Fatal(err)
	}
	load := trainingLoadOf(t, pool, userID)
	if rows := load["pmc_data"].([]map[string]any); len(rows) != 1 || rows[0]["ctl"] != 50.0 {
		t.Errorf("pmc_data = %v, want only the combined row", rows)
	}
}

// The curve goes on without training for 90 days. The current load is that of
// the account's day, which can be the next or the previous day in UTC.
func TestGetTrainingLoadEndsOnAccountDay(t *testing.T) {
	pool := testdb.Open(t)
	userID := "00000000-0000-0000-0000-0000000aa208"
	insertToolTestUser(t, pool, userID, "agent-training-load-day")
	clearToolTestRows(t, pool, "pmc_daily", userID)
	for _, zone := range []string{"Pacific/Kiritimati", "Pacific/Pago_Pago"} {
		if _, err := pool.Exec(t.Context(), `UPDATE users SET timezone = $2 WHERE id = $1`, userID, zone); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(t.Context(), `DELETE FROM pmc_daily WHERE user_id = $1`, userID); err != nil {
			t.Fatal(err)
		}
		var today string
		if err := pool.QueryRow(t.Context(), `
			WITH day AS (SELECT (now() AT TIME ZONE $2)::date AS today), days AS (
				INSERT INTO pmc_daily (user_id, date, ctl, atl, acwr_ra, sport_group)
				SELECT $1::uuid, today + d, 50 - d, 60, 1.1, '__combined__' FROM day, generate_series(-40, 90) d)
			SELECT today::text FROM day`, userID, zone).Scan(&today); err != nil {
			t.Fatal(err)
		}
		load := trainingLoadOf(t, pool, userID)
		current := load["current"].(map[string]any)
		if current["date"] != today || current["ctl"] != 50.0 {
			t.Errorf("%s: current = %v, want the values of %s", zone, current, today)
		}
		if rows := load["pmc_data"].([]map[string]any); len(rows) != 31 || rows[30]["date"] != today {
			t.Errorf("%s: %d days, want 30 days and %s", zone, len(rows), today)
		}
	}
}

// The ratio is the stored one of 7 against 28 days, not fatigue by fitness. The
// table holds 0 for days with too little training before them.
func TestGetTrainingLoadReportsStoredRatio(t *testing.T) {
	pool := testdb.Open(t)
	userID := "00000000-0000-0000-0000-0000000aa209"
	insertToolTestUser(t, pool, userID, "agent-training-load-ratio")
	clearToolTestRows(t, pool, "pmc_daily", userID)
	for _, tc := range []struct{ stored, want any }{{1.35, 1.35}, {0, nil}, {nil, nil}} {
		if _, err := pool.Exec(t.Context(), `
			INSERT INTO pmc_daily (user_id, date, ctl, atl, acwr_ra, sport_group)
			VALUES ($1, (now() AT TIME ZONE 'UTC')::date, 50, 60, $2::float8, '__combined__')
			ON CONFLICT (user_id, date, sport_group) DO UPDATE SET acwr_ra = EXCLUDED.acwr_ra`, userID, tc.stored); err != nil {
			t.Fatal(err)
		}
		if got, ok := trainingLoadOf(t, pool, userID)["current"].(map[string]any)["acwr"]; !ok || got != tc.want {
			t.Errorf("stored %v: acwr = %v, want %v", tc.stored, got, tc.want)
		}
	}
}

func trainingLoadOf(t *testing.T, pool *pgxpool.Pool, userID string) map[string]any {
	t.Helper()
	load, err := executeGetTrainingLoad(t.Context(), &Deps{DB: &database.DB{Pool: pool}, Readonly: pool}, userID, json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	return load.(map[string]any)
}

func TestGetHealthSleepAverages(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	userID := "00000000-0000-0000-0000-0000000aa104"
	insertToolTestUser(t, pool, userID, "agent-health-sleep")
	cleanup := func() {
		if _, err := pool.Exec(ctx, `DELETE FROM health_sleep WHERE user_id = $1::uuid`, userID); err != nil {
			t.Errorf("cleanup health_sleep: %v", err)
		}
	}
	cleanup()
	t.Cleanup(cleanup)
	since := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	empty, err := getHealthSleep(ctx, pool, userID, since)
	if err != nil {
		t.Fatal(err)
	}
	if empty["avg_total_h"] != nil || empty["avg_score"] != nil {
		t.Errorf("averages without data = %v h, %v", empty["avg_total_h"], empty["avg_score"])
	}
	// Stages, no stages and no score, only a score.
	if _, err := pool.Exec(ctx, `INSERT INTO health_sleep
		(user_id, calendar_date, sleep_start_utc, sleep_end_utc, light_seconds, awake_seconds, score_overall) VALUES
		($1, '2026-06-02', '2026-06-01T22:00:00Z', '2026-06-02T06:00:00Z', 21600, 7200, 70),
		($1, '2026-06-03', '2026-06-02T22:00:00Z', '2026-06-03T06:00:00Z', NULL, NULL, NULL),
		($1, '2026-06-04', '2026-06-04T00:00:00Z', '2026-06-04T00:00:00Z', NULL, NULL, 90)`, userID); err != nil {
		t.Fatal(err)
	}
	got, err := getHealthSleep(ctx, pool, userID, since)
	if err != nil {
		t.Fatal(err)
	}
	if got["avg_total_h"] != 7.0 || got["avg_score"] != 80.0 {
		t.Errorf("averages = %v h, %v, want 7 h, 80", got["avg_total_h"], got["avg_score"])
	}
	if last := got["data"].([]map[string]any)[2]; last["total_sleep_s"] != nil {
		t.Errorf("sleep of a night with only a score = %v, want none", last["total_sleep_s"])
	}
}

func TestRecordHealthMetricRefusesImpossibleTimes(t *testing.T) {
	// Refused before the first access to the database.
	for args, want := range map[string]string{
		`{"metric_kind":"hrv_rmssd","recorded_at_iso":"2999-01-02T07:00:00Z","value_ms":50}`: "recorded_at_iso",
		`{"metric_kind":"hrv_rmssd","recorded_at_iso":"0026-01-02T07:00:00Z","value_ms":50}`: "recorded_at_iso",
		`{"metric_kind":"weight_kg","date_iso":"2999-01-02","kg":70}`:                        "date_iso",
		`{"metric_kind":"sleep_hours","date_iso":"0026-01-02","total_minutes":420}`:          "date_iso",
	} {
		if _, err := executeRecordHealthMetric(t.Context(), &WriteExecutionDeps{}, "user", json.RawMessage(args)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: error %v, want %s", args, err, want)
		}
	}
}

func TestRecordHealthMetricInput(t *testing.T) {
	for raw, field := range map[string]string{
		`{"metric_kind":"weight_kg","date_iso":"2026-03-04"}`:                                                                                                       "kg",
		`{"metric_kind":"weight_kg","date_iso":"0026-03-04","kg":70}`:                                                                                               "date_iso",
		`{"metric_kind":"weight_kg","date_iso":"2026-03-04","kg":0.0001}`:                                                                                           "kg",
		`{"metric_kind":"weight_kg","date_iso":"2026-03-04","kg":2147483.6475}`:                                                                                     "kg",
		`{"metric_kind":"weight_kg","date_iso":"2026-03-04","kg":1e400}`:                                                                                            "kg",
		`{"metric_kind":"weight_kg","date_iso":"2026-03-04","kg":70,"body_fat_pct":101}`:                                                                            "body_fat_pct",
		`{"metric_kind":"weight_kg","date_iso":"2026-03-04","kg":70,"deep_minutes":0}`:                                                                              "deep_minutes",
		`{"metric_kind":"sleep_hours","date_iso":"2026-03-04","total_minutes":35791395,"deep_minutes":1}`:                                                           "total_minutes",
		`{"metric_kind":"sleep_hours","date_iso":"2026-03-04","total_minutes":420,"deep_minutes":421}`:                                                              "total_minutes",
		`{"metric_kind":"sleep_hours","date_iso":"2026-03-04","total_minutes":420,"rem_minutes":-1}`:                                                                "rem_minutes",
		`{"metric_kind":"sleep_hours","date_iso":"2026-03-04","total_minutes":420,"rem_minutes":1.5}`:                                                               "rem_minutes",
		`{"metric_kind":"sleep_hours","date_iso":"2026-03-04","total_minutes":420,"sleep_start_iso":"","sleep_end_iso":""}`:                                         "sleep_",
		`{"metric_kind":"sleep_hours","date_iso":"2026-03-04","total_minutes":420,"sleep_start_iso":"2026-03-03T23:00:00","sleep_end_iso":"2026-03-04T07:00:00Z"}`:  "sleep_start_iso",
		`{"metric_kind":"sleep_hours","date_iso":"2026-03-04","total_minutes":420,"sleep_start_iso":"2026-03-03T23:00:00Z","sleep_end_iso":"2999-03-04T07:00:00Z"}`: "sleep_end_iso",
		`{"metric_kind":"hrv_rmssd","recorded_at_iso":"2026-03-04T11:00:00","value_ms":30}`:                                                                         "recorded_at_iso",
		`{"metric_kind":"hrv_rmssd","recorded_at_iso":"2026-03-04T11:00:00+24:00","value_ms":30}`:                                                                   "recorded_at_iso",
		`{"metric_kind":"hrv_rmssd","recorded_at_iso":"2026-03-04T11:00:00Z","value_ms":1e400}`:                                                                     "value_ms",
		`{"metric_kind":"hrv_rmssd","recorded_at_iso":"2026-03-04T11:00:00Z","value_ms":0}`:                                                                         "value_ms",
		`{"metric_kind":"hrv_rmssd","unexpected_9347":55}`:                                                                                                          "arguments",
	} {
		err := ValidateToolArgs(RecordHealthMetricTool(), json.RawMessage(raw))
		if input, ok := errors.AsType[agent.ToolInputError](err); !ok || !strings.Contains(input.Error(), field) || strings.Contains(input.Error(), "9347") {
			t.Errorf("%s: want fixed %s input error, got %v", raw, field, err)
		}
	}
}

func TestRecordHealthMetricFieldRules(t *testing.T) {
	for raw, reason := range map[string]agent.ToolInputError{
		`{"metric_kind":"weight_kg","date_iso":"2026-03-04"}`:                                                                                                       "kg is required for weight_kg",
		`{"metric_kind":"weight_kg","kg":68}`:                                                                                                                       "date_iso is required for weight_kg",
		`{"metric_kind":"sleep_hours","date_iso":"2026-03-04"}`:                                                                                                     "total_minutes is required for sleep_hours",
		`{"metric_kind":"sleep_hours","total_minutes":420}`:                                                                                                         "date_iso is required for sleep_hours",
		`{"metric_kind":"hrv_rmssd","value_ms":30}`:                                                                                                                 "recorded_at_iso is required for hrv_rmssd",
		`{"metric_kind":"hrv_rmssd","recorded_at_iso":"2026-03-04T11:00:00Z"}`:                                                                                      "value_ms is required for hrv_rmssd",
		`{"metric_kind":"weight_kg","date_iso":"2026-03-04","kg":68,"deep_minutes":0}`:                                                                              "deep_minutes is not allowed for this metric",
		`{"metric_kind":"sleep_hours","date_iso":"2026-03-04","total_minutes":420,"recorded_at_iso":""}`:                                                            "recorded_at_iso is not allowed for this metric",
		`{"metric_kind":"hrv_rmssd","recorded_at_iso":"2026-03-04T11:00:00Z","value_ms":30,"body_fat_pct":0}`:                                                       "body_fat_pct is not allowed for this metric",
		`{"metric_kind":"weight_kg","date_iso":"2026-03-04","kg":68,"sleep_end_iso":"2026-03-04T07:00:00Z"}`:                                                        "sleep_end_iso is not allowed for this metric",
		`{"metric_kind":"sleep_hours","date_iso":"2026-03-04","total_minutes":420,"sleep_end_iso":"2026-03-04T07:00:00Z"}`:                                          "sleep_start_iso and sleep_end_iso belong together",
		`{"metric_kind":"sleep_hours","date_iso":"2026-03-04","total_minutes":420,"sleep_start_iso":"2026-03-04T07:00:00Z","sleep_end_iso":"2026-03-04T07:00:00Z"}`: "sleep_end_iso must be after sleep_start_iso and within 24 hours of it",
		`{"metric_kind":"sleep_hours","date_iso":"2026-03-04","total_minutes":420,"sleep_start_iso":"2026-03-02T23:00:00Z","sleep_end_iso":"2026-03-04T07:00:00Z"}`: "sleep_end_iso must be after sleep_start_iso and within 24 hours of it",
		`{"metric_kind":"sleep_hours","date_iso":"2026-03-04","total_minutes":481,"sleep_start_iso":"2026-03-03T23:00:00Z","sleep_end_iso":"2026-03-04T07:00:00Z"}`: "total_minutes must fit between sleep_start_iso and sleep_end_iso",
		`{"metric_kind":"sleep_hours","date_iso":"2026-03-04","total_minutes":420.0}`:                                                                               "total_minutes must be written as a whole number",
		`{"metric_kind":"sleep_hours","date_iso":"2026-03-04","total_minutes":4.2e2}`:                                                                               "total_minutes must be written as a whole number",
		`{"metric_kind":"sleep_hours","date_iso":"2026-03-04","total_minutes":420,"rem_minutes":0.0}`:                                                               "rem_minutes must be written as a whole number",
	} {
		if err := ValidateToolArgs(RecordHealthMetricTool(), json.RawMessage(raw)); err != reason {
			t.Errorf("%s: got %v, want %v", raw, err, reason)
		}
	}
}

func TestRecordHealthMetricDatabaseLog(t *testing.T) {
	db, _ := executionEnvelopeTestDB(t)
	_, err := db.Pool.Exec(t.Context(), `SELECT 'measurement-43.78269'::integer`)
	if err == nil || !strings.Contains(err.Error(), "43.78269") {
		t.Fatalf("expected database error with marker: %v", err)
	}
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	got := healthMetricError("hrv_rmssd", fmt.Errorf("read health: %w", err))
	if got == nil || !strings.Contains(logs.String(), "22P02") || !strings.Contains(logs.String(), "hrv_rmssd") || strings.Contains(logs.String()+got.Error(), "43.78269") {
		t.Fatalf("diagnostic: %s %v", logs.String(), got)
	}
}

func TestRecordHealthMetricFieldConflicts(t *testing.T) {
	for _, tc := range []struct{ kind, raw, insert string }{
		{"hrv_rmssd", `{"metric_kind":"hrv_rmssd","recorded_at_iso":"2026-03-04T07:15:00Z","value_ms":59.42}`,
			`INSERT INTO health_snapshots(user_id,measured_at_utc,rmssd_ms,source_type) VALUES($1,'2026-03-04 07:15Z',42.98765,'garmin_fit')`},
		{"weight_kg", `{"metric_kind":"weight_kg","date_iso":"2026-03-04","kg":68,"body_fat_pct":21}`,
			`INSERT INTO health_weight_entries(user_id,measured_at_utc,weight_g,body_fat_pct,source_type) VALUES($1,'2026-03-04 12:00Z',68000,17.4321,'garmin_fit')`},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			ctx := t.Context()
			db, uid := executionEnvelopeTestDB(t)
			e := healthWriteEnvelope(t)
			req := healthRequest(uid, tc.raw)
			a, err := e.PrepareAction(ctx, req)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.Pool.Exec(ctx, tc.insert, uid); err != nil {
				t.Fatal(err)
			}
			_, pending := e.PrepareAction(ctx, req)
			_, fresh := e.PrepareAction(ctx, healthRequest(uid, tc.raw))
			confirmEnvelopeTool(t, e, req.SessionID, req.ToolCallID)
			_, write := e.ExecuteConfirmedAction(ctx, a.ActionID, uid)
			want := agent.ToolInputError(tc.kind + " requires an explicit request to replace a higher priority measurement")
			if pending != want || fresh != want || write != want {
				t.Fatalf("pending: %v, fresh: %v, write: %v", pending, fresh, write)
			}
		})
	}
}

func TestRecordHealthMetricNeedsReader(t *testing.T) {
	_, uid := executionEnvelopeTestDB(t)
	e := healthWriteEnvelope(t)
	e.Deps.Readonly = nil
	e.Deps.DB.ReadonlyPool = nil
	_, err := e.PrepareAction(t.Context(), healthRequest(uid, `{"metric_kind":"weight_kg","date_iso":"2026-03-04","kg":70}`))
	if !errors.Is(err, agent.ReaderUnavailableError{}) {
		t.Fatalf("no reader: %v", err)
	}
}

func healthRequest(uid, raw string) ConfirmableActionRequest {
	return ConfirmableActionRequest{Caller: CallerContext{Access: agent.Assistant()}, UserID: uid, SessionID: uuid.NewString(), ToolCallID: uuid.NewString(), ToolName: "record_health_metric", Args: json.RawMessage(raw)}
}

func TestRecordHealthMetricChecksNight(t *testing.T) {
	db, uid := executionEnvelopeTestDB(t)
	ctx := t.Context()
	e := healthWriteEnvelope(t)
	req := healthRequest(uid, `{"metric_kind":"sleep_hours","date_iso":"2026-03-04","total_minutes":420}`)
	_, err := e.PrepareAction(ctx, req)
	if _, ok := errors.AsType[agent.ToolInputError](err); !ok {
		t.Fatalf("missing night: %v", err)
	}
	_, other := executionEnvelopeTestDB(t)
	insert := func(user string, deep int) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, `INSERT INTO health_sleep(user_id,calendar_date,sleep_start_utc,sleep_end_utc,deep_seconds,source_type)
			VALUES($1,'2026-03-04','2026-03-04 00:00Z','2026-03-04 00:00Z',$2,'mobile')`, user, deep); err != nil {
			t.Fatal(err)
		}
	}
	insert(other, 3601)
	if _, got := e.PrepareAction(ctx, req); got != err {
		t.Fatalf("foreign night: %v, want %v", got, err)
	}
	insert(uid, -1)
	if _, got := e.PrepareAction(ctx, req); got != invalidSleepTotal {
		t.Fatalf("negative retained stage: %v", got)
	}
	if _, err := db.Pool.Exec(ctx, `UPDATE health_sleep SET deep_seconds=25201 WHERE user_id=$1`, uid); err != nil {
		t.Fatal(err)
	}
	if _, got := e.PrepareAction(ctx, req); got != invalidSleepTotal {
		t.Fatalf("impossible stages: %v", got)
	}
	var count int
	if err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM agent_audit_log WHERE user_id=$1`, uid).Scan(&count); err != nil || count != 0 {
		t.Fatalf("premature confirmation: %d %v", count, err)
	}
	req.Args = json.RawMessage(`{"metric_kind":"sleep_hours","date_iso":"2026-03-04","total_minutes":420,"deep_minutes":0}`)
	if _, err := e.PrepareAction(ctx, req); err != nil {
		t.Fatal(err)
	}
}

func TestRecordHealthMetricBindsGrams(t *testing.T) {
	db, uid := executionEnvelopeTestDB(t)
	ctx := t.Context()
	e := healthWriteEnvelope(t)
	req := healthRequest(uid, `{"metric_kind":"weight_kg","date_iso":"2026-03-04","kg":0.5005}`)
	a, err := e.PrepareAction(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	preview, _ := json.Marshal(a.Preview)
	if !strings.Contains(string(preview), `"kg":0.501`) {
		t.Errorf("not rounded: %s", preview)
	}
	req.Args = json.RawMessage(`{"metric_kind":"weight_kg","date_iso":"2026-03-04","kg":0.5014}`)
	retry, err := e.PrepareAction(ctx, req)
	if err != nil || retry.ActionID != a.ActionID {
		t.Fatalf("same grams: %v %v", retry, err)
	}
	req.Args = json.RawMessage(`{"metric_kind":"weight_kg","date_iso":"2026-03-04","kg":0.50049999999999999}`)
	if _, err := e.PrepareAction(ctx, req); err == nil {
		t.Fatal("accepted different grams")
	}
	confirmEnvelopeTool(t, e, req.SessionID, req.ToolCallID)
	if _, err := e.ExecuteConfirmedAction(ctx, a.ActionID, uid); err != nil {
		t.Fatal(err)
	}
	var grams int
	if err := db.Pool.QueryRow(ctx, `SELECT weight_g FROM health_weight_entries WHERE user_id=$1 AND measured_at_utc='2026-03-04 12:00Z'`, uid).Scan(&grams); err != nil || grams != 501 {
		t.Fatalf("grams %d: %v", grams, err)
	}
}

func TestRecordHealthMetricSourcePriority(t *testing.T) {
	for _, tc := range []struct {
		name, source, meta string
		grams              int
		conflict, override bool
	}{
		{"protected", "garmin_fit", "{}", 63123, true, false},
		{"same", "garmin_fit", "{}", 68000, false, false},
		{"mobile", "mobile", "{}", 63123, false, false},
		{"newer manual", "manual", `{"weight_g":{"source":"manual","at":4102444800000000}}`, 63123, true, false},
		{"override", "garmin_fit", "{}", 63123, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, uid := executionEnvelopeTestDB(t)
			ctx := t.Context()
			e := healthWriteEnvelope(t)
			req := healthRequest(uid, fmt.Sprintf(`{"metric_kind":"weight_kg","kg":68,"date_iso":"2026-03-04","override":%t}`, tc.override))
			a, err := e.PrepareAction(ctx, req)
			if err != nil {
				t.Fatal(err)
			}
			if a.Impact.RequireManualConfirm != tc.override {
				t.Fatalf("free key: %+v", a.Impact)
			}
			if _, err := db.Pool.Exec(ctx, `INSERT INTO health_weight_entries(user_id,measured_at_utc,weight_g,source_type,metric_meta,body_fat_pct)
				VALUES($1,'2026-03-04 12:00Z',$2,$3,$4,17.4321)`, uid, tc.grams, tc.source, tc.meta); err != nil {
				t.Fatal(err)
			}
			firstCall := req.ToolCallID
			req.ToolCallID = uuid.NewString()
			_, before := e.PrepareAction(ctx, req)
			confirmEnvelopeTool(t, e, req.SessionID, firstCall)
			result, after := e.ExecuteConfirmedAction(ctx, a.ActionID, uid)
			if tc.conflict {
				if input, ok := errors.AsType[agent.ToolInputError](before); !ok || input != after || !strings.HasPrefix(input.Error(), "weight_kg requires") {
					t.Fatalf("conflict: %v / %v", before, after)
				}
			} else if before != nil || after != nil {
				t.Fatalf("unexpected conflict: %v / %v", before, after)
			}
			var grams int
			var fat float64
			var source string
			if err := db.Pool.QueryRow(ctx, `SELECT weight_g,body_fat_pct,health_field_origin(metric_meta,'weight_g',source_type)->>'source' FROM health_weight_entries WHERE user_id=$1`, uid).Scan(&grams, &fat, &source); err != nil {
				t.Fatal(err)
			}
			if fat != 17.4321 || tc.conflict && grams != tc.grams || !tc.conflict && grams != 68000 || tc.override && source != "manual_override" {
				t.Fatalf("stored: %d %v %s", grams, fat, source)
			}
			checkHealthOutput(t, e, a, uid, result, "17.4321", "63123", "body_fat_pct")
		})
	}
}

func checkHealthOutput(t *testing.T, e *ExecutionEnvelope, a *PreparedAction, uid string, result any, forbidden ...string) {
	t.Helper()
	status, err := e.GetActionStatus(t.Context(), a.ActionID, uid)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal([]any{a.Summary, a.SummaryParams, a.Preview, result, status.Detail})
	if err != nil {
		t.Fatal(err)
	}
	for _, marker := range forbidden {
		if strings.Contains(string(raw), marker) {
			t.Fatalf("unexpected %q in %s", marker, raw)
		}
	}
}

func TestRecordHealthMetricAddsNight(t *testing.T) {
	db, uid := executionEnvelopeTestDB(t)
	ctx := t.Context()
	e := healthWriteEnvelope(t)
	if _, err := db.Pool.Exec(ctx, `UPDATE users SET timezone='Pacific/Auckland' WHERE id=$1`, uid); err != nil {
		t.Fatal(err)
	}
	// The night ends on 4 March in Auckland, where it is still 3 March in UTC.
	night := func(day, extra string) ConfirmableActionRequest {
		return healthRequest(uid, `{"metric_kind":"sleep_hours","date_iso":"`+day+`","sleep_start_iso":"2026-03-03T10:00:00Z","sleep_end_iso":"2026-03-04T07:00:00+13:00"`+extra+`}`)
	}
	if _, err := e.PrepareAction(ctx, night("2026-03-03", `,"total_minutes":420`)); err == nil || !strings.HasPrefix(err.Error(), "date_iso must be the day") {
		t.Fatalf("day before waking: %v", err)
	}
	save := func(req ConfirmableActionRequest) {
		t.Helper()
		a, err := e.PrepareAction(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		confirmEnvelopeTool(t, e, req.SessionID, req.ToolCallID)
		if _, err := e.ExecuteConfirmedAction(ctx, a.ActionID, uid); err != nil {
			t.Fatal(err)
		}
	}
	stored := func(want string) {
		t.Helper()
		var ok bool
		if err := db.Pool.QueryRow(ctx, `SELECT count(*)=1 AND bool_and(calendar_date='2026-03-04' AND sleep_start_utc='2026-03-03 10:00Z'
			AND sleep_end_utc='2026-03-03 18:00Z' AND awake_seconds IS NULL AND `+want+`) FROM health_sleep WHERE user_id=$1`, uid).Scan(&ok); err != nil || !ok {
			t.Fatalf("stored night, want %s: %t %v", want, ok, err)
		}
	}
	save(night("2026-03-04", `,"total_minutes":420,"deep_minutes":60,"override":true`))
	stored(`deep_seconds=3600 AND light_seconds=21600 AND rem_seconds IS NULL`)
	// The night exists now, so its duration alone is enough.
	save(healthRequest(uid, `{"metric_kind":"sleep_hours","date_iso":"2026-03-04","total_minutes":400,"rem_minutes":20,"override":true}`))
	stored(`deep_seconds=3600 AND light_seconds=19200 AND rem_seconds=1200`)
	// Other times replace confirmed ones only on request.
	other := healthRequest(uid, `{"metric_kind":"sleep_hours","date_iso":"2026-03-04","total_minutes":400,"sleep_start_iso":"2026-03-03T11:00:00Z","sleep_end_iso":"2026-03-03T18:00:00Z"}`)
	if _, err := e.PrepareAction(ctx, other); err == nil || !strings.HasPrefix(err.Error(), "sleep_hours requires") {
		t.Fatalf("protected times: %v", err)
	}
	// A nap is another sleep, and the same night is not stored twice after the
	// account moved to another zone. Not even a request to replace changes that.
	if _, err := db.Pool.Exec(ctx, `UPDATE users SET timezone='UTC' WHERE id=$1`, uid); err != nil {
		t.Fatal(err)
	}
	for name, args := range map[string]string{
		"nap":              `"date_iso":"2026-03-04","total_minutes":30,"sleep_start_iso":"2026-03-04T13:00:00Z","sleep_end_iso":"2026-03-04T14:00:00Z"`,
		"neighbouring day": `"date_iso":"2026-03-03","total_minutes":400,"sleep_start_iso":"2026-03-03T10:00:00Z","sleep_end_iso":"2026-03-03T18:00:00Z"`,
	} {
		if _, err := e.PrepareAction(ctx, healthRequest(uid, `{"metric_kind":"sleep_hours","override":true,`+args+`}`)); err == nil || !strings.HasPrefix(err.Error(), "another sleep is stored") {
			t.Errorf("%s: %v", name, err)
		}
	}
	stored(`deep_seconds=3600 AND light_seconds=19200 AND rem_seconds=1200`)
}

func TestRecordHealthMetricRetainsSleepSeconds(t *testing.T) {
	db, uid := executionEnvelopeTestDB(t)
	ctx := t.Context()
	e := healthWriteEnvelope(t)
	if _, err := db.Pool.Exec(ctx, `INSERT INTO health_sleep(user_id,calendar_date,sleep_start_utc,sleep_end_utc,deep_seconds,awake_seconds,source_type)
			VALUES($1,'2026-03-04','2026-03-04 00:00Z','2026-03-04 00:00Z',3000,789,'garmin_fit')`, uid); err != nil {
		t.Fatal(err)
	}
	req := healthRequest(uid, `{"metric_kind":"sleep_hours","date_iso":"2026-03-04","total_minutes":420,"override":true}`)
	a, err := e.PrepareAction(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `UPDATE health_sleep SET deep_seconds=3601 WHERE user_id=$1`, uid); err != nil {
		t.Fatal(err)
	}
	confirmEnvelopeTool(t, e, req.SessionID, req.ToolCallID)
	result, err := e.ExecuteConfirmedAction(ctx, a.ActionID, uid)
	if err != nil {
		t.Fatal(err)
	}
	checkHealthOutput(t, e, a, uid, result, "3601", "21599", "deep_seconds", "light_seconds", "rem_seconds")
	var ok bool
	if err := db.Pool.QueryRow(ctx, `SELECT deep_seconds=3601 AND light_seconds=21599 AND rem_seconds IS NULL AND awake_seconds=789
		AND metric_meta->'deep_seconds'->>'source'='garmin_fit' AND metric_meta->'light_seconds'->>'source'='manual_override'
		FROM health_sleep WHERE user_id=$1`, uid).Scan(&ok); err != nil || !ok {
		t.Fatalf("stored sleep: %t %v", ok, err)
	}
	req = healthRequest(uid, `{"metric_kind":"sleep_hours","date_iso":"2026-03-04","total_minutes":421}`)
	if _, err := e.PrepareAction(ctx, req); err == nil || !strings.HasPrefix(err.Error(), "sleep_hours requires") {
		t.Fatalf("protected light sleep: %v", err)
	}
}

func TestRecordHealthMetricHRVTime(t *testing.T) {
	db, uid := executionEnvelopeTestDB(t)
	ctx := t.Context()
	e := healthWriteEnvelope(t)
	if _, err := db.Pool.Exec(ctx, `UPDATE users SET timezone='Etc/GMT+5' WHERE id=$1`, uid); err != nil {
		t.Fatal(err)
	}
	write := func(at, key, day string) {
		t.Helper()
		req := healthRequest(uid, fmt.Sprintf(`{"metric_kind":"hrv_rmssd","recorded_at_iso":%q,"value_ms":59.42}`, at))
		a, err := e.PrepareAction(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		confirmEnvelopeTool(t, e, req.SessionID, req.ToolCallID)
		res, err := e.ExecuteConfirmedAction(ctx, a.ActionID, uid)
		if err != nil {
			t.Fatal(err)
		}
		if res.(map[string]any)["affected_id"] != key || res.(map[string]any)["is_day_value"] != true {
			t.Errorf("wrong result: %v", res)
		}
		var got string
		if err := db.Pool.QueryRow(ctx, `SELECT health_local_day(measured_at_utc,metric_meta,source_type,'Etc/GMT+5')::text
			FROM health_snapshots WHERE user_id=$1 AND measured_at_utc=$2`, uid, key).Scan(&got); err != nil || got != day {
			t.Errorf("%s: day=%s err=%v", at, got, err)
		}
	}
	write("2026-03-04T00:15:00.1234567+02:00", "2026-03-03T22:15:00.123456Z", "2026-03-03")
	write("2026-03-03T19:15:00.123456-03:00", "2026-03-03T22:15:00.123456Z", "2026-03-03")
	write("2026-03-05T23:15:00.001200-03:00", "2026-03-06T02:15:00.001200Z", "2026-03-05")
	if _, err := db.Pool.Exec(ctx, `INSERT INTO health_snapshots(user_id,measured_at_utc,rmssd_ms,source_type,metric_meta)
		VALUES($1,'2026-03-08 00:00Z',42,'mobile','{"date_only":true}')`, uid); err != nil {
		t.Fatal(err)
	}
	write("2026-03-08T00:00:00Z", "2026-03-08T00:00:00.000000Z", "2026-03-08")
	var count int
	if err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM health_snapshots WHERE user_id=$1`, uid).Scan(&count); err != nil || count != 3 {
		t.Fatalf("duplicate HRV rows: %d %v", count, err)
	}
}

func TestRecordHealthMetricPersonalOverride(t *testing.T) {
	env := newWriteTrustRuntimeEnv(t, nil)
	env.store.SetMaxAutoConfirmSetting("auto_all")
	env.setLevel(t, agent.TrustAutoAll)
	e := healthWriteEnvelope(t)
	env.runtime = NewAgentToolRuntime(NewGateway(e.Registry, e.Deps))
	req := env.request("override", false)
	req.ToolName = "record_health_metric"
	req.Args = json.RawMessage(`{"metric_kind":"weight_kg","kg":68,"date_iso":"2026-03-04","override":true}`)
	evt := runAskingWrite(t, env, req, &agent.ConfirmResponse{Confirmed: true, Source: agent.ConfirmSourceUser})
	if evt.AutoConfirmReason != agent.AutoConfirmSensitiveAction || evt.SessionAutoConfirmOffer {
		t.Fatalf("automatic override: %+v", evt)
	}
	status, source := auditRowSource(t, env.db, env.userID, env.sessionID, req.ToolCallID)
	if status != "executed" || source == nil || *source != agent.ConfirmSourceUser {
		t.Fatalf("personal confirmation: %s %v", status, source)
	}
}

func TestRecordHealthMetricConfirmedValues(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want []string
	}{
		{`{"metric_kind":"weight_kg","kg":70.5005,"body_fat_pct":0,"date_iso":"2026-03-04","override":true}`, []string{"70.501 kg", "body fat 0%", "2026-03-04", "takes priority", "replace"}},
		{`{"metric_kind":"sleep_hours","total_minutes":420,"deep_minutes":0,"rem_minutes":47,"date_iso":"2026-03-04"}`, []string{"sleep duration", "420 min", "deep sleep 0 min", "REM sleep 47 min", "2026-03-04"}},
		{`{"metric_kind":"sleep_hours","total_minutes":420,"sleep_start_iso":"2026-03-03T23:30:00+01:00","sleep_end_iso":"2026-03-04T07:15:00+01:00","date_iso":"2026-03-04"}`, []string{"420 min", "from 2026-03-03T23:30:00+01:00 to 2026-03-04T07:15:00+01:00", "2026-03-04."}},
		{`{"metric_kind":"hrv_rmssd","value_ms":59.42,"recorded_at_iso":"2026-03-04T00:15:00.123456+02:00"}`, []string{"HRV", "59.42 ms", "2026-03-04T00:15:00.123456+02:00"}},
	} {
		summary, err := summarizeRecordHealthMetric(t.Context(), nil, "", json.RawMessage(tc.raw))
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range tc.want {
			if !strings.Contains(summary.Text, want) {
				t.Errorf("missing %s: %s", want, summary.Text)
			}
		}
	}
}

func TestRecordHealthMetricSleepReplay(t *testing.T) {
	ctx := t.Context()
	db, uid := executionEnvelopeTestDB(t)
	e := healthWriteEnvelope(t)
	start := time.Date(2026, 3, 4, 0, 0, 0, 0, time.UTC)
	if err := db.UpsertHealthSleep(ctx, &model.HealthSleep{UserID: uid, CalendarDate: "2026-03-04", SleepStartUTC: &start, SleepEndUTC: new(start.Add(8 * time.Hour)), SourceType: "mobile"}); err != nil {
		t.Fatal(err)
	}
	req := healthRequest(uid, `{"metric_kind":"sleep_hours","date_iso":"2026-03-04","total_minutes":420}`)
	a, err := e.PrepareAction(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	confirmEnvelopeTool(t, e, req.SessionID, req.ToolCallID)
	if _, err := e.ExecuteConfirmedAction(ctx, a.ActionID, uid); err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertHealthSleep(ctx, &model.HealthSleep{UserID: uid, CalendarDate: "2026-03-04", LightSeconds: new(12345), SourceType: "garmin_fit"}); err != nil {
		t.Fatal(err)
	}
	replay, err := e.PrepareAction(ctx, req)
	if err != nil || replay.Status != ActionStatusExecuted || replay.ActionID != a.ActionID {
		t.Fatalf("replay: %+v %v", replay, err)
	}
	result, err := e.ExecuteConfirmedAction(ctx, replay.ActionID, uid)
	if err != nil || fmt.Sprint(result.(map[string]any)["total_minutes"]) != "420" {
		t.Fatalf("saved result: %v %v", result, err)
	}
	req.Args = json.RawMessage(`{"metric_kind":"sleep_hours","date_iso":"2026-03-04","total_minutes":421}`)
	if _, err := e.PrepareAction(ctx, req); err == nil || !strings.Contains(err.Error(), "different arguments") {
		t.Fatalf("mismatch: %v", err)
	}
	req.ToolCallID = uuid.NewString()
	if _, err := e.PrepareAction(ctx, req); err == nil || !strings.HasPrefix(err.Error(), "sleep_hours requires") {
		t.Fatalf("new call: %v", err)
	}
}

func TestRecordHealthMetricReplay(t *testing.T) {
	ctx := t.Context()
	env := newWriteTrustRuntimeEnv(t, nil)
	env.store.SetMaxAutoConfirmSetting("auto_all")
	env.setLevel(t, agent.TrustAutoAll)
	e := healthWriteEnvelope(t)
	env.runtime = NewAgentToolRuntime(NewGateway(e.Registry, e.Deps))
	if _, err := env.db.Pool.Exec(ctx, `INSERT INTO health_snapshots(user_id,measured_at_utc,rmssd_ms,source_type)
	    VALUES ($1,'2026-03-04 05:00Z',42.98765,'garmin_fit')`, env.userID); err != nil {
		t.Fatal(err)
	}
	req := env.request("hrv", false)
	req.ToolName = "record_health_metric"
	req.Args = json.RawMessage(`{"metric_kind":"hrv_rmssd","value_ms":59.42,"recorded_at_iso":"2026-03-04T07:15:00.123456Z"}`)
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	sink := &toolsCaptureSink{}
	for _, prior := range []bool{false, true} {
		if prior {
			at := time.Date(2026, 3, 4, 7, 15, 0, 123456000, time.UTC)
			if err := env.db.UpsertHealthHRVSnapshot(ctx, &model.HealthHRVSnapshot{UserID: env.userID, MeasuredAtUTC: at, RmssdMS: new(42.98765), SourceType: "garmin_fit"}); err != nil {
				t.Fatal(err)
			}
		}
		got, err := env.runtime.Execute(ctx, req, sink)
		if err != nil || got.Outcome != agent.OutcomeSucceeded || (got.Source == agent.SourcePriorAction) != prior || !strings.Contains(got.Summary, `"is_day_value":false`) || strings.Contains(got.Summary, "42.98765") {
			t.Fatalf("prior=%v: %v %v", prior, got, err)
		}
	}
	if len(sink.events) != 1 || sink.events[0].Type != agent.EventToolAutoConfirmed || !strings.Contains(sink.events[0].Summary, "59.42 ms") {
		t.Fatalf("confirmation: %+v", sink.events)
	}
	var audit string
	if err := env.db.Pool.QueryRow(ctx, `SELECT jsonb_build_array(args,result_detail)::text FROM agent_audit_log WHERE user_id=$1 AND tool_call_id=$2`, env.userID, req.ToolCallID).Scan(&audit); err != nil {
		t.Fatal(err)
	}
	events, err := json.Marshal(sink.events)
	if err != nil || strings.Contains(audit+string(events)+logs.String(), "42.98765") {
		t.Fatalf("night value in audit, event or log: %v", err)
	}
}

type healthLogSink chan string

func (sink healthLogSink) Write(data []byte) (int, error) {
	select {
	case sink <- string(data):
	default:
	}
	return len(data), nil
}

func TestRecordHealthMetricAfterCommit(t *testing.T) {
	for _, tc := range []struct {
		name, raw, query string
		fail             bool
	}{
		{"sleep", `{"metric_kind":"sleep_hours","date_iso":"2026-03-04","total_minutes":420,"deep_minutes":0,"rem_minutes":47}`, `SELECT deep_seconds=0 AND rem_seconds=2820 AND light_seconds=22380 FROM health_sleep WHERE user_id=$1`, false},
		{"hrv", `{"metric_kind":"hrv_rmssd","value_ms":59.42,"recorded_at_iso":"2026-03-04T07:15:00Z"}`, `SELECT rmssd_ms=59.42 FROM health_snapshots WHERE user_id=$1`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, uid := executionEnvelopeTestDB(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			e := healthWriteEnvelope(t)
			if tc.name == "sleep" {
				if _, err := db.Pool.Exec(ctx, `INSERT INTO health_sleep(user_id,calendar_date,sleep_start_utc,sleep_end_utc,deep_seconds,source_type)
     VALUES($1,'2026-03-04','2026-03-04 00:00Z','2026-03-04 00:00Z',3601,'mobile')`, uid); err != nil {
					t.Fatal(err)
				}
			}
			req := healthRequest(uid, tc.raw)
			logs := make(healthLogSink, 10)
			prev := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(logs, nil)))
			t.Cleanup(func() { slog.SetDefault(prev) })
			calls := make(chan bool, 4)
			e.Deps.DB.PublishHealthAnalytics = func(user string) error {
				var visible bool
				err := db.Pool.QueryRow(t.Context(), tc.query, user).Scan(&visible)
				calls <- user == uid && err == nil && visible
				if tc.fail {
					return fmt.Errorf("analytics invalidate: publish: %w", errors.New("publisher closed"))
				}
				return nil
			}
			a, err := e.PrepareAction(ctx, req)
			if err != nil {
				t.Fatal(err)
			}
			if len(calls) != 0 {
				t.Fatal("published before confirmation")
			}
			confirmEnvelopeTool(t, e, req.SessionID, req.ToolCallID)
			result, err := e.ExecuteConfirmedAction(ctx, a.ActionID, uid)
			cancel()
			if err != nil || result.(map[string]any)["status"] != "ok" {
				t.Fatalf("save: %v %v", result, err)
			}
			select {
			case visible := <-calls:
				if !visible {
					t.Fatal("published before commit or for another account")
				}
			case <-time.After(3 * time.Second):
				t.Fatal("no publication")
			}
			if tc.fail {
				select {
				case line := <-logs:
					if !strings.Contains(line, "analytics invalidate failed") || !strings.Contains(line, "publisher closed") {
						t.Fatalf("publisher failure log: %s", line)
					}
				case <-time.After(3 * time.Second):
					t.Fatal("publication error not logged")
				}
			}
			replay, err := e.ExecuteConfirmedAction(t.Context(), a.ActionID, uid)
			if err != nil || replay.(map[string]any)["status"] != "ok" {
				t.Fatalf("replay: %v %v", replay, err)
			}
			select {
			case <-calls:
				t.Fatal("duplicate publication")
			case <-time.After(100 * time.Millisecond):
			}
		})
	}
}

func TestRecordHealthMetricNoPublication(t *testing.T) {
	db, uid := executionEnvelopeTestDB(t)
	ctx := t.Context()
	e := healthWriteEnvelope(t)
	calls := make(chan string, 4)
	e.Deps.DB.PublishHealthAnalytics = func(user string) error { calls <- user; return nil }
	for _, reason := range []string{"declined", "cancelled"} {
		req := healthRequest(uid, `{"metric_kind":"hrv_rmssd","value_ms":59.42,"recorded_at_iso":"2026-03-04T07:15:00Z"}`)
		a, err := e.PrepareAction(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		if err := e.RecordDeclinedAction(ctx, a.ActionID, uid, reason); err != nil {
			t.Fatal(err)
		}
	}
	var count int
	if err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM health_snapshots WHERE user_id=$1`, uid).Scan(&count); err != nil || count != 0 {
		t.Fatalf("declined: %d %v", count, err)
	}
	req := healthRequest(uid, `{"metric_kind":"weight_kg","kg":68,"date_iso":"2026-03-04"}`)
	a, err := e.PrepareAction(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	confirmEnvelopeTool(t, e, req.SessionID, req.ToolCallID)
	if _, err := e.ExecuteConfirmedAction(ctx, a.ActionID, uid); err != nil {
		t.Fatal(err)
	}
	select {
	case <-calls:
		t.Fatal("published for weight or an unconfirmed change")
	case <-time.After(100 * time.Millisecond):
	}
}
