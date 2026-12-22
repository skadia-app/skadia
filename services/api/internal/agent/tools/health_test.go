package tools

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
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
	envelope := healthWriteEnvelope(t, pool, userID)
	sessionID := uuid.NewString()
	args := json.RawMessage(`{"metric_kind":"weight_kg","date_iso":"2026-05-12","kg":82.4,"body_fat_pct":18.5}`)

	if _, err := envelope.PrepareConfirmation(ctx, ToolExecutionRequest{
		UserID: userID, SessionID: sessionID, ToolCallID: "call-weight", ToolName: "record_health_metric", Args: args,
	}); err != nil {
		t.Fatalf("PrepareConfirmation: %v", err)
	}
	confirmEnvelopeTool(t, envelope, sessionID, "call-weight")
	if _, err := envelope.ExecuteConfirmed(ctx, ToolExecutionRequest{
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
	envelope := healthWriteEnvelope(t, pool, userID)

	_, err := envelope.PrepareConfirmation(ctx, ToolExecutionRequest{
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

func healthWriteEnvelope(t *testing.T, pool *pgxpool.Pool, userID string) *ExecutionEnvelope {
	t.Helper()
	db := &database.DB{Pool: pool}
	if _, err := db.UpsertChatPrefs(context.Background(), userID, database.ChatUserPreferences{
		ChatWriteToolsEnabled: true,
		ChatAllowedWriteTools: []string{"record_health_metric"},
	}); err != nil {
		t.Fatalf("upsert chat prefs: %v", err)
	}
	reg := NewRegistry()
	reg.Register(RecordHealthMetricTool())
	return NewExecutionEnvelope(reg, &Deps{
		DB:      db,
		Audit:   agent.NewAuditWriter(db),
		Confirm: agent.NewConfirmationManager(5 * time.Minute),
		Preferences: &agent.PreferenceLoader{LoadFunc: func(ctx context.Context, userID string) (*agent.ChatPreferences, error) {
			prefs, err := db.GetChatPrefs(ctx, userID)
			if err != nil {
				return nil, err
			}
			return &agent.ChatPreferences{
				ChatWriteToolsEnabled: prefs.ChatWriteToolsEnabled,
				ChatAllowedWriteTools: prefs.ChatAllowedWriteTools,
			}, nil
		}},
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
	if saved["weight_g"] != 68000 || saved["body_fat_pct"] == nil || *saved["body_fat_pct"].(*float64) != 15 {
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
	if *saved["light_seconds"].(*int) != 18000 || *saved["deep_seconds"].(*int) != 3600 || *saved["rem_seconds"].(*int) != 3600 {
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
	for _, tc := range []struct {
		args string
		want bool
	}{
		{`{"metric_kind":"hrv_rmssd","recorded_at_iso":"2026-05-12T07:00:00Z","value_ms":61}`, false},
		{`{"metric_kind":"hrv_rmssd","recorded_at_iso":"2026-05-12T07:00:00Z","value_ms":61,"override":true}`, true},
	} {
		err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
			got, err := executeRecordHealthMetric(t.Context(), &WriteExecutionDeps{Deps: &Deps{DB: &database.DB{Pool: pool}}, Tx: tx}, userID, json.RawMessage(tc.args))
			if err != nil {
				return err
			}
			result := got.(map[string]any)
			if _, noted := result["note"]; result["is_day_value"] != tc.want || noted == tc.want {
				t.Errorf("%s: %v", tc.args, result)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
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
		($1, CURRENT_DATE, 50, 60, '__combined__'), ($1, CURRENT_DATE, 20, 60, 'running')`, userID); err != nil {
		t.Fatal(err)
	}
	load, err := getTrainingLoad(t.Context(), pool, userID, getTrainingLoadArgs{})
	if err != nil {
		t.Fatal(err)
	}
	if rows := load["pmc_data"].([]map[string]any); len(rows) != 1 || rows[0]["ctl"] != 50.0 {
		t.Errorf("pmc_data = %v, want only the combined row", rows)
	}
	if acwr := load["current"].(map[string]any)["acwr"]; acwr != 1.2 {
		t.Errorf("acwr = %v, want 1.2", acwr)
	}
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
		`{"metric_kind":"hrv_rmssd","recorded_at_iso":"2999-01-02T07:00:00Z","value_ms":50}`: "INVALID_RECORDED_AT",
		`{"metric_kind":"hrv_rmssd","recorded_at_iso":"0026-01-02T07:00:00Z","value_ms":50}`: "INVALID_RECORDED_AT",
		`{"metric_kind":"weight_kg","date_iso":"2999-01-02","kg":70}`:                        "INVALID_DATE",
		`{"metric_kind":"sleep_hours","date_iso":"0026-01-02","total_minutes":420}`:          "INVALID_DATE",
	} {
		if _, err := executeRecordHealthMetric(t.Context(), &WriteExecutionDeps{}, "user", json.RawMessage(args)); err == nil || err.Error() != want {
			t.Errorf("%s: error %v, want %s", args, err, want)
		}
	}
}
