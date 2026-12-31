package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestActivityContextToolsMetadata(t *testing.T) {
	reg := NewRegistry()
	RegisterActivityContextTools(reg)

	for _, name := range []string{"query_activity_terrain_summary", "query_weather_at_point_time"} {
		tool := reg.tools[name]
		if tool == nil {
			t.Fatalf("tool %q was not registered", name)
		}
		if tool.Permission != PermissionRead {
			t.Fatalf("%s permission = %q, want read", name, tool.Permission)
		}
		if !tool.IsUserOwned {
			t.Fatalf("%s IsUserOwned = false, want true", name)
		}
		if tool.ExecuteRead == nil {
			t.Fatalf("%s ExecuteRead is nil", name)
		}
		if err := validateSchema(name, tool.InputSchema); err != nil {
			t.Fatalf("%s schema invalid: %v", name, err)
		}
	}
}

func TestBuildActivityTerrainSummarySQLScopesActivityAndEnrichments(t *testing.T) {
	args := queryActivityTerrainSummaryArgs{
		ActivityID: "00000000-0000-0000-0000-0000000000a1",
		Limit:      new(500),
	}
	sql, params, criteria, err := buildActivityTerrainSummarySQL("00000000-0000-0000-0000-000000000001", args, fixedAgentToolNow())
	if err != nil {
		t.Fatalf("buildActivityTerrainSummarySQL returned error: %v", err)
	}

	for _, want := range []string{
		"FROM activities a",
		"a.user_id = $1",
		"a.id::text = ANY($2)",
		"FROM activity_enrichments e WHERE e.activity_id = s.id AND e.category = 'surface'",
		"FROM activity_enrichments e WHERE e.activity_id = s.id AND e.category = 'highway'",
		"'ranges', e.ranges",
		"FROM activity_enrichment_meta m WHERE m.activity_id = s.id",
		"enrichment_categories",
		"geo_context",
		"e.category = 'forest_pct'",
		"e.category = 'protected_pct'",
		"activity_geo_tags gt WHERE gt.activity_id = s.id AND gt.category IN ('still_water','flowing_water')",
		"'noise', false",
		"'traffic', false",
		"LIMIT 50",
	} {
		if !strings.Contains(sql, want) {
			t.Fatalf("terrain SQL missing %q:\n%s", want, sql)
		}
	}
	if len(params) != 2 {
		t.Fatalf("params len = %d, want user and activity ids", len(params))
	}
	if got := criteria["activity_ids"]; got == nil {
		t.Fatalf("criteria missing activity_ids: %#v", criteria)
	}
}

func TestBuildActivityTerrainSummarySQLUsesSelectionFilters(t *testing.T) {
	args := queryActivityTerrainSummaryArgs{
		TitleQuery: "training loop",
		SportQuery: "Gravel",
		DateFrom:   "2026-05-01",
		DateTo:     "2026-05-12",
	}
	sql, params, criteria, err := buildActivityTerrainSummarySQL("user-1", args, time.Date(2026, 5, 13, 12, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("buildActivityTerrainSummarySQL returned error: %v", err)
	}
	for _, want := range []string{
		"a.started_at >= $2",
		"a.started_at < $3",
		"a.sport_type = $4",
		"a.sub_type = $5",
		"a.title ILIKE $6",
	} {
		if !strings.Contains(sql, want) {
			t.Fatalf("terrain SQL missing selection filter %q:\n%s", want, sql)
		}
	}
	if len(params) != 6 {
		t.Fatalf("params len = %d, want 6", len(params))
	}
	if criteria["title_search"] != "training loop" {
		t.Fatalf("criteria title_search = %#v, want training loop", criteria["title_search"])
	}
}

func TestBuildWeatherAtPointTimeSQLScopesThroughActivitiesAndRanksTargetTime(t *testing.T) {
	args := queryWeatherAtPointTimeArgs{
		ActivityID: "00000000-0000-0000-0000-0000000000a1",
		AtTime:     "2026-05-12T08:30:00Z",
		Limit:      new(100),
	}
	sql, params, err := buildWeatherAtPointTimeSQL("00000000-0000-0000-0000-000000000001", args)
	if err != nil {
		t.Fatalf("buildWeatherAtPointTimeSQL returned error: %v", err)
	}
	for _, want := range []string{
		"FROM activity_weather aw",
		"JOIN activities a ON a.id = aw.activity_id",
		"FROM activity_streams s",
		"WHERE a.user_id = $1 AND a.id::text = $2",
		"ABS(EXTRACT(EPOCH FROM (aw.recorded_at - $3::timestamptz)))",
		"distance_from_target_m ASC NULLS LAST",
		"seconds_from_target ASC NULLS LAST",
		"LIMIT 20",
	} {
		if !strings.Contains(sql, want) {
			t.Fatalf("weather SQL missing %q:\n%s", want, sql)
		}
	}
	if len(params) != 5 {
		t.Fatalf("params len = %d, want user, activity id, target time, target lng, target lat", len(params))
	}
}

func TestBuildWeatherAtPointTimeSQLSupportsActivityOffset(t *testing.T) {
	args := queryWeatherAtPointTimeArgs{
		ActivityID: "00000000-0000-0000-0000-0000000000a1",
		OffsetS:    new(float64(600)),
	}
	sql, params, err := buildWeatherAtPointTimeSQL("user-1", args)
	if err != nil {
		t.Fatalf("buildWeatherAtPointTimeSQL returned error: %v", err)
	}
	if !strings.Contains(sql, "a.started_at + ($3::double precision * interval '1 second')") {
		t.Fatalf("weather SQL missing offset target expression:\n%s", sql)
	}
	if len(params) != 5 {
		t.Fatalf("params len = %d, want user, activity id, offset, target lng, target lat", len(params))
	}
}

func TestBuildWeatherAtPointTimeSQLUsesExplicitPointForDistance(t *testing.T) {
	lat, lng := 47.1, 11.2
	args := queryWeatherAtPointTimeArgs{
		ActivityID: "00000000-0000-0000-0000-0000000000a1",
		Lat:        &lat,
		Lng:        &lng,
	}
	sql, params, err := buildWeatherAtPointTimeSQL("user-1", args)
	if err != nil {
		t.Fatalf("buildWeatherAtPointTimeSQL returned error: %v", err)
	}
	if !strings.Contains(sql, "ST_SetSRID(ST_Point($3::double precision, $4::double precision), 4326)::geography") {
		t.Fatalf("weather SQL missing explicit target point expression:\n%s", sql)
	}
	if params[2] != lng || params[3] != lat {
		t.Fatalf("target coordinate params = %#v, want lng then lat", params[2:4])
	}
}

func TestWeatherAtPointTimeExplicitCoordinatesDefaultToStoredThenFetch(t *testing.T) {
	t.Setenv("SKADIA_AGENT_LIVE_WEATHER_POLICY", "")
	tool := QueryWeatherAtPointTimeTool()
	args := json.RawMessage(`{"lat":47.1,"lng":11.2,"time":"2026-05-12T08:30:00Z"}`)
	got, err := tool.ExecuteRead(context.Background(), nil, "user-1", args)
	if err != nil {
		t.Fatalf("ExecuteRead returned error: %v", err)
	}
	m, ok := got.(map[string]any)
	if !ok {
		t.Fatalf("result type = %T, want map", got)
	}
	if m["status"] != "unavailable" || m["detail_status"] != "live_weather_disabled" {
		t.Fatalf("status/detail = %#v/%#v, want unavailable/live_weather_disabled", m["status"], m["detail_status"])
	}
	if m["query_kind"] != "dated_place" {
		t.Fatalf("query_kind = %#v, want dated_place", m["query_kind"])
	}
}

func TestQueryWeatherAtPointTimeStoredOnlyReturnsStoredWeatherAndDoesNotConsumeQuota(t *testing.T) {
	pool := testdb.Open(t)
	deps := readerDeps(t, &database.DB{Pool: pool})
	userID := uuid.NewString()
	activityID := insertWeatherToolActivity(t, pool, userID, true)
	insertWeatherToolReading(t, pool, activityID, time.Date(2026, 5, 12, 8, 30, 0, 0, time.UTC))

	got, err := QueryWeatherAtPointTimeTool().ExecuteRead(context.Background(), deps, userID, json.RawMessage(`{"activity_id":"`+activityID+`","at_time":"2026-05-12T08:30:00Z"}`))
	if err != nil {
		t.Fatalf("ExecuteRead returned error: %v", err)
	}
	m := requireWeatherToolMap(t, got)
	if m["status"] != "ok" {
		t.Fatalf("status = %#v, want ok", m["status"])
	}
	if m["source"] != "stored_activity_weather" {
		t.Fatalf("source = %#v, want stored_activity_weather", m["source"])
	}
	if m["count"] != 1 {
		t.Fatalf("count = %#v, want 1", m["count"])
	}
	rl := requireWeatherToolNestedMap(t, m, "rate_limit")
	if rl["status"] != "not_consumed" || rl["consumed"] != false {
		t.Fatalf("rate_limit = %#v, want not_consumed with consumed=false", rl)
	}
}

func TestQueryWeatherAtPointTimeFetchOnlyDisabledForExplicitPoint(t *testing.T) {
	t.Setenv("SKADIA_AGENT_LIVE_WEATHER_POLICY", "")
	t.Setenv("SKADIA_AGENT_LIVE_WEATHER_PROVIDER_ENABLED", "")

	got, err := QueryWeatherAtPointTimeTool().ExecuteRead(context.Background(), nil, "user-1", json.RawMessage(`{"mode":"fetch_only","lat":47.1,"lng":11.2,"time":"2026-05-12T08:30:00Z"}`))
	if err != nil {
		t.Fatalf("ExecuteRead returned error: %v", err)
	}
	m := requireWeatherToolMap(t, got)
	if m["status"] != "unavailable" || m["detail_status"] != "live_weather_disabled" {
		t.Fatalf("status/detail = %#v/%#v, want unavailable/live_weather_disabled", m["status"], m["detail_status"])
	}
	rl := requireWeatherToolNestedMap(t, m, "rate_limit")
	if rl["status"] != "not_consumed" {
		t.Fatalf("rate_limit.status = %#v, want not_consumed", rl["status"])
	}
}

func TestQueryWeatherAtPointTimeFetchOnlyUnconfiguredForExplicitPoint(t *testing.T) {
	t.Setenv("SKADIA_AGENT_LIVE_WEATHER_POLICY", "allowed")
	t.Setenv("SKADIA_AGENT_LIVE_WEATHER_PROVIDER_ENABLED", "")

	got, err := QueryWeatherAtPointTimeTool().ExecuteRead(context.Background(), nil, "user-1", json.RawMessage(`{"mode":"fetch_only","lat":47.1,"lng":11.2,"time":"2026-05-12T08:30:00Z"}`))
	if err != nil {
		t.Fatalf("ExecuteRead returned error: %v", err)
	}
	m := requireWeatherToolMap(t, got)
	if m["status"] != "unavailable" || m["detail_status"] != "live_weather_unconfigured" {
		t.Fatalf("status/detail = %#v/%#v, want unavailable/live_weather_unconfigured", m["status"], m["detail_status"])
	}
}

func TestQueryWeatherAtPointTimeStoredOnlyDoesNotExposeOtherUsersActivity(t *testing.T) {
	pool := testdb.Open(t)
	deps := readerDeps(t, &database.DB{Pool: pool})
	ownerID := uuid.NewString()
	otherUserID := uuid.NewString()
	activityID := insertWeatherToolActivity(t, pool, ownerID, true)
	insertWeatherToolReading(t, pool, activityID, time.Date(2026, 5, 12, 8, 30, 0, 0, time.UTC))

	got, err := QueryWeatherAtPointTimeTool().ExecuteRead(context.Background(), deps, otherUserID, json.RawMessage(`{"activity_id":"`+activityID+`","at_time":"2026-05-12T08:30:00Z"}`))
	if err != nil {
		t.Fatalf("ExecuteRead returned error: %v", err)
	}
	m := requireWeatherToolMap(t, got)
	if m["status"] != "unavailable" || m["detail_status"] != "no_stored_weather" {
		t.Fatalf("status/detail = %#v/%#v, want unavailable/no_stored_weather", m["status"], m["detail_status"])
	}
	if m["count"] != 0 {
		t.Fatalf("count = %#v, want 0", m["count"])
	}
}

func TestQueryWeatherAtPointTimeFetchOnlyActivityReturnsNoPointForTime(t *testing.T) {
	t.Setenv("SKADIA_AGENT_LIVE_WEATHER_POLICY", "allowed")
	t.Setenv("SKADIA_AGENT_LIVE_WEATHER_PROVIDER_ENABLED", "true")
	pool := testdb.Open(t)
	deps := &Deps{DB: &database.DB{Pool: pool}}
	userID := uuid.NewString()
	activityID := insertWeatherToolActivity(t, pool, userID, false)

	got, err := QueryWeatherAtPointTimeTool().ExecuteRead(context.Background(), deps, userID, json.RawMessage(`{"mode":"fetch_only","activity_id":"`+activityID+`","at_time":"2026-05-12T08:30:00Z"}`))
	if err != nil {
		t.Fatalf("ExecuteRead returned error: %v", err)
	}
	m := requireWeatherToolMap(t, got)
	if m["status"] != "unavailable" || m["detail_status"] != "no_point_for_time" {
		t.Fatalf("status/detail = %#v/%#v, want unavailable/no_point_for_time", m["status"], m["detail_status"])
	}
}

func TestQueryWeatherAtPointTimePolicyAndQuotaStatuses(t *testing.T) {
	rateLimit := liveWeatherQuotaNotConsumed()
	for _, tc := range []struct {
		name   string
		cfg    liveWeatherConfig
		detail string
	}{
		{
			name:   "manual confirmation without provider enabled",
			cfg:    liveWeatherConfig{Policy: "manual_confirm", ProviderEnabled: false},
			detail: "live_weather_unconfigured",
		},
		{
			name:   "privacy blocked",
			cfg:    liveWeatherConfig{Policy: "blocked"},
			detail: "skipped_by_privacy_policy",
		},
		{
			name:   "unconfigured provider",
			cfg:    liveWeatherConfig{Policy: "allowed"},
			detail: "live_weather_unconfigured",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := liveWeatherPolicyBlockedResponse(tc.cfg, "fetch_only", "dated_place", rateLimit)
			if got["status"] != "unavailable" || got["detail_status"] != tc.detail {
				t.Fatalf("status/detail = %#v/%#v, want unavailable/%s", got["status"], got["detail_status"], tc.detail)
			}
			if got["query_kind"] != "dated_place" {
				t.Fatalf("query_kind = %#v, want dated_place", got["query_kind"])
			}
		})
	}
	// manual_confirm with provider enabled passes policy gate so the interactive
	// or structured confirmation path can run after resolving the point.
	if got := liveWeatherPolicyBlockedResponse(liveWeatherConfig{Policy: "manual_confirm", ProviderEnabled: true}, "fetch_only", "dated_place", rateLimit); got != nil {
		t.Fatalf("expected nil policy block for manual_confirm + provider enabled, got %#v", got)
	}

	cfg := liveWeatherConfig{Policy: "allowed", ProviderEnabled: true, LimitPerHour: 1}
	// The process-wide limiter refuses hours before the latest hour it has
	// seen, so use the current time rather than a fixed past date.
	now := time.Now().UTC()
	userID := uuid.NewString()
	first := consumeLiveWeatherQuota(context.Background(), nil, userID, cfg, now)
	if first["status"] != "available" || first["consumed"] != true || first["remaining"] != 0 {
		t.Fatalf("first quota = %#v, want consumed available with remaining 0", first)
	}
	second := consumeLiveWeatherQuota(context.Background(), nil, userID, cfg, now)
	if second["status"] != "rate_limited" || second["consumed"] != false || second["blocking_reason"] != "rate_limited" {
		t.Fatalf("second quota = %#v, want rate_limited without consumption", second)
	}
}

func TestQueryWeatherAtPointTimeExplicitPointAcceptsAtTime(t *testing.T) {
	lat, lng := 47.1, 11.2
	point, err := explicitLiveWeatherPoint(queryWeatherAtPointTimeArgs{
		Lat:    &lat,
		Lng:    &lng,
		AtTime: "2026-05-12T08:30:00Z",
	})
	if err != nil {
		t.Fatalf("explicitLiveWeatherPoint returned error: %v", err)
	}
	if point == nil {
		t.Fatal("point is nil, want explicit point")
	}
	if !point.At.Equal(time.Date(2026, 5, 12, 8, 30, 0, 0, time.UTC)) {
		t.Fatalf("point.At = %s, want requested at_time", point.At)
	}
}

func insertWeatherToolActivity(t *testing.T, pool *pgxpool.Pool, userID string, withStream bool) string {
	t.Helper()
	ctx := context.Background()
	insertWeatherToolUser(t, pool, userID)
	activityID := uuid.NewString()
	startedAt := time.Date(2026, 5, 12, 8, 0, 0, 0, time.UTC)
	_, err := pool.Exec(ctx, `
		INSERT INTO activities (id, user_id, title, sport_type, started_at, ended_at, file_hash, has_gps)
		VALUES ($1, $2, 'weather tool test', 'cycling', $3, $4, $5, $6)
	`, activityID, userID, startedAt, startedAt.Add(time.Hour), uuid.NewString(), withStream)
	if err != nil {
		t.Fatalf("insert activity: %v", err)
	}
	if withStream {
		_, err = pool.Exec(ctx, `
			INSERT INTO activity_streams (activity_id, time, lat, lng, altitude_m)
			VALUES ($1, $2, 47.1, 11.2, 650)
		`, activityID, startedAt.Add(30*time.Minute))
		if err != nil {
			t.Fatalf("insert stream point: %v", err)
		}
	}
	return activityID
}

func insertWeatherToolUser(t *testing.T, pool *pgxpool.Pool, userID string) {
	t.Helper()
	_, err := pool.Exec(context.Background(), `
		INSERT INTO users (id, username, email, email_verified, registration_source)
		VALUES ($1, $2, $3, true, 'test')
		ON CONFLICT (id) DO NOTHING
	`, userID, "weather-tool-"+userID[:8], "weather-tool-"+userID[:8]+"@example.test")
	if err != nil {
		t.Fatalf("insert user: %v", err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID); err != nil {
			t.Errorf("delete user: %v", err)
		}
	})
}

func insertWeatherToolReading(t *testing.T, pool *pgxpool.Pool, activityID string, recordedAt time.Time) {
	t.Helper()
	_, err := pool.Exec(context.Background(), `
		INSERT INTO activity_weather (
			activity_id, reading_type, recorded_at, lat, lng, elevation_m,
			temp_c, apparent_temp_c, precipitation_mm, wind_speed_ms, wind_gusts_ms,
			humidity, uv_index, freezing_level_m, condition, tags, model
		) VALUES ($1, 'single', $2, 47.1, 11.2, 650, 12.3, 11.7, 0.2, 3.4, 5.6, 72, 2.1, 1800, 'klar', ARRAY['sonnig'], 'test')
	`, activityID, recordedAt)
	if err != nil {
		t.Fatalf("insert weather reading: %v", err)
	}
}

func requireWeatherToolMap(t *testing.T, got any) map[string]any {
	t.Helper()
	m, ok := got.(map[string]any)
	if !ok {
		t.Fatalf("result type = %T, want map", got)
	}
	return m
}

func requireWeatherToolNestedMap(t *testing.T, parent map[string]any, key string) map[string]any {
	t.Helper()
	m, ok := parent[key].(map[string]any)
	if !ok {
		t.Fatalf("%s type = %T, want map", key, parent[key])
	}
	return m
}

// The terrain summary reports the effective grade statistics for an
// activity with a derived grade and the stored ones otherwise.
func TestQueryActivityTerrainSummaryOverlaysEffectiveGradeStats(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}
	userID := insertActivityToolUser(t, pool)
	derivedID := insertActivityToolActivity(t, pool, userID, "Hoehenmodell")
	fileID := insertActivityToolActivity(t, pool, userID, "Dateiwerte")

	start := time.Now().UTC().Add(-26 * time.Hour).Truncate(time.Second)
	const seconds = 600
	for _, id := range []string{derivedID, fileID} {
		if _, err := pool.Exec(ctx, `UPDATE activities SET started_at = $2, ended_at = $3,
			avg_grade_pct = 77, avg_pos_grade_pct = 77, avg_neg_grade_pct = -77,
			max_pos_grade_pct = 77, max_neg_grade_pct = -77 WHERE id = $1`,
			id, start, start.Add(seconds*time.Second)); err != nil {
			t.Fatalf("update activity: %v", err)
		}
		pts := make([]model.StreamPoint, 0, seconds+1)
		for s := 0; s <= seconds; s++ {
			pts = append(pts, model.StreamPoint{
				Time:      start.Add(time.Duration(s) * time.Second),
				Lat:       new(47.0 + float64(s)*1e-5),
				Lng:       new(8.0),
				AltitudeM: new(500 + 20*math.Sin(float64(s)/60)),
				DistanceM: new(float64(s) * 1.5),
				GradePct:  new(99.0),
			})
		}
		if err := db.InsertStreams(ctx, id, pts); err != nil {
			t.Fatalf("insert streams: %v", err)
		}
	}
	if _, err := pool.Exec(ctx, `UPDATE activities SET elevation_source = 'dem' WHERE id = $1`, derivedID); err != nil {
		t.Fatalf("set elevation source: %v", err)
	}
	// Derived grade but no stream points: no value, the stored one stays.
	emptyID := insertActivityToolActivity(t, pool, userID, "Ohne Punkte")
	if _, err := pool.Exec(ctx, `UPDATE activities SET started_at = $2, ended_at = $3, elevation_source = 'dem',
		avg_grade_pct = 77, avg_pos_grade_pct = 77, max_neg_grade_pct = -77 WHERE id = $1`,
		emptyID, start, start.Add(seconds*time.Second)); err != nil {
		t.Fatalf("update empty activity: %v", err)
	}
	srcs, err := database.LoadEffectiveStreamSources(ctx, pool, []string{derivedID})
	if err != nil || !srcs[derivedID].DerivesGrade() {
		t.Fatalf("sources %+v, %v: want a derived grade", srcs[derivedID], err)
	}
	want, err := db.EffectiveSessionGradeStats(ctx, srcs[derivedID])
	if err != nil || want == nil || want.AvgPosGradePct == nil {
		t.Fatalf("effective stats %+v, %v", want, err)
	}

	result, err := executeQueryActivityTerrainSummary(ctx, &Deps{DB: db, Readonly: pool}, userID, json.RawMessage(`{"days":30,"limit":10}`))
	if err != nil {
		t.Fatal(err)
	}
	rows := result.(map[string]any)["activities"].([]map[string]any)
	byID := map[string]map[string]any{}
	for _, row := range rows {
		byID[row["activity_id"].(string)] = row
	}
	if len(byID) != 3 {
		t.Fatalf("rows %d, want 3", len(byID))
	}
	for col, want := range map[string]string{"avg_grade_pct": "77", "avg_pos_grade_pct": "77", "max_neg_grade_pct": "-77"} {
		if fmt.Sprint(byID[emptyID][col]) != want {
			t.Errorf("activity without points %s = %v, want stored %s", col, byID[emptyID][col], want)
		}
	}
	if got := byID[derivedID]["avg_pos_grade_pct"]; got != *want.AvgPosGradePct {
		t.Errorf("derived avg_pos_grade_pct = %v, want %v", got, *want.AvgPosGradePct)
	}
	if got := byID[derivedID]["max_pos_grade_pct"]; got != *want.MaxPosGradePct {
		t.Errorf("derived max_pos_grade_pct = %v, want %v", got, *want.MaxPosGradePct)
	}
	for _, col := range []string{"avg_grade_pct", "avg_pos_grade_pct", "max_pos_grade_pct"} {
		if fmt.Sprint(byID[fileID][col]) != "77" {
			t.Errorf("file activity %s = %v, want stored 77", col, byID[fileID][col])
		}
	}
}

// The terrain summary reports each share as the track analysis stored it. An
// entry of the SQL fallback, which has no ranges, counts as available with
// its number, also when it is zero; a missing entry is null and not
// available, each share on its own.
func TestQueryActivityTerrainSummaryReportsSharesAsStored(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	for name, tc := range map[string]struct {
		shares                string // further rows of activity_enrichments
		forest, protected     string // the JSON value expected
		hasForest, hasProtect bool
	}{
		"no share stored":      {"", "null", "null", false, false},
		"both measured":        {", ($1, 'forest_pct', '', 50, NULL), ($1, 'protected_pct', '', 25, NULL)", "50", "25", true, true},
		"measured as zero":     {", ($1, 'forest_pct', '', 0, NULL), ($1, 'protected_pct', '', 0, NULL)", "0", "0", true, true},
		"protected share only": {", ($1, 'protected_pct', '', 25, NULL)", "null", "25", false, true},
		"share below 1 %":      {", ($1, 'forest_pct', '', 0.3125, NULL)", "0.3125", "null", true, false},
	} {
		t.Run(name, func(t *testing.T) {
			userID := insertActivityToolUser(t, pool)
			activityID := insertActivityToolActivity(t, pool, userID, "Fallback analysis")
			if _, err := pool.Exec(ctx, `
				INSERT INTO activity_enrichments (activity_id, category, type, percentage, length_m) VALUES
					($1, 'surface', 'gravel', 100, 900), ($1, 'highway', 'path', 100, 900)`+tc.shares, activityID); err != nil {
				t.Fatalf("insert enrichments: %v", err)
			}
			if _, err := pool.Exec(ctx, `
				INSERT INTO activity_enrichment_meta (activity_id, path, resample_spacing_m)
				VALUES ($1, 'sql', 10)`, activityID); err != nil {
				t.Fatalf("insert enrichment meta: %v", err)
			}

			result, err := executeQueryActivityTerrainSummary(ctx, &Deps{DB: &database.DB{Pool: pool}, Readonly: pool}, userID, json.RawMessage(`{"days":30,"limit":10}`))
			if err != nil {
				t.Fatal(err)
			}
			// Through JSON, as the assistant receives it.
			body, err := json.Marshal(result)
			if err != nil {
				t.Fatal(err)
			}
			var decoded struct {
				Activities []map[string]json.RawMessage `json:"activities"`
			}
			if err := json.Unmarshal(body, &decoded); err != nil {
				t.Fatalf("decode %s: %v", body, err)
			}
			if len(decoded.Activities) != 1 {
				t.Fatalf("activities = %d, want 1 in %s", len(decoded.Activities), body)
			}
			got := decoded.Activities[0]
			// Both fields are always present: a number, or an explicit null.
			for field, want := range map[string]string{"forest_pct": tc.forest, "protected_pct": tc.protected} {
				if raw, ok := got[field]; !ok || string(raw) != want {
					t.Errorf("%s = %q (present: %v), want %s", field, raw, ok, want)
				}
			}
			var status map[string]any
			if err := json.Unmarshal(got["data_status"], &status); err != nil {
				t.Fatalf("decode data_status %s: %v", got["data_status"], err)
			}
			if status["forest"] != tc.hasForest || status["protected"] != tc.hasProtect || status["surfaces"] != true {
				t.Errorf("data_status = %v, want surfaces, forest: %v, protected: %v", status, tc.hasForest, tc.hasProtect)
			}
			if !strings.Contains(string(got["surfaces"]), "gravel") {
				t.Errorf("surfaces = %s, want the stored surface", got["surfaces"])
			}
		})
	}
}

// The nearest point is one the activity shows, not one of a part cut off.
func TestBuildWeatherSQLUsesShownPart(t *testing.T) {
	pool := testdb.Open(t)
	userID := uuid.NewString()
	activityID := insertWeatherToolActivity(t, pool, userID, true)
	insertWeatherToolReading(t, pool, activityID, time.Date(2026, 5, 12, 8, 30, 0, 0, time.UTC))
	for _, sql := range []string{
		`INSERT INTO activity_streams (activity_id, time, lat, lng, altitude_m) SELECT id, started_at + interval '50 minutes', 47.2, 11.3, 700 FROM activities WHERE id = $1`,
		`UPDATE activities SET started_at = started_at + interval '40 minutes' WHERE id = $1`,
		`INSERT INTO activity_edits (activity_id, user_id, edit_type, edit_data)
			SELECT id, user_id, 'trim', jsonb_build_object('trim_start', started_at, 'trim_end', ended_at) FROM activities WHERE id = $1`,
	} {
		if _, err := pool.Exec(t.Context(), sql, activityID); err != nil {
			t.Fatal(err)
		}
	}
	args := queryWeatherAtPointTimeArgs{ActivityID: activityID, AtTime: "2026-05-12T08:30:00Z"}
	deps := &Deps{DB: &database.DB{Pool: pool, ReadonlyPool: testdb.OpenReadonly(t)}}
	for column, build := range map[string]func(string, queryWeatherAtPointTimeArgs) (string, []any, error){
		"nearest_stream_lat": buildWeatherAtPointTimeSQL, "lat": buildWeatherActivityPointSQL,
	} {
		sql, params, err := build(userID, args)
		if err != nil {
			t.Fatal(err)
		}
		rows, err := queryActivityContextRows(t.Context(), deps, userID, sql, params...)
		if err != nil || len(rows) != 1 || rows[0][column] != 47.2 {
			t.Errorf("%s: %v, %v; want the point of the shown part", column, rows, err)
		}
	}
	// Without a shown position there is none, also if the recording has some.
	if _, err := pool.Exec(t.Context(), `UPDATE activities SET has_gps = false WHERE id = $1`, activityID); err != nil {
		t.Fatal(err)
	}
	sql, params, err := buildWeatherActivityPointSQL(userID, args)
	if err != nil {
		t.Fatal(err)
	}
	if rows, err := queryActivityContextRows(t.Context(), deps, userID, sql, params...); err != nil || len(rows) != 1 || rows[0]["lat"] != nil {
		t.Errorf("without a shown position: %v, %v", rows, err)
	}
}
