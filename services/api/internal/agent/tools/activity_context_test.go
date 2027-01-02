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
	selection, err := args.selection(fixedAgentToolDay)
	if err != nil {
		t.Fatalf("selection returned error: %v", err)
	}
	sql, params := buildActivityTerrainSummarySQL("00000000-0000-0000-0000-000000000001", args, selection, database.OutingCalendar{})

	for _, want := range []string{
		"FROM activities a",
		"a.user_id = $1",
		"a.id = ANY($2::uuid[])",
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
	if got := selection.criteria["activity_ids"]; got == nil {
		t.Fatalf("criteria missing activity_ids: %#v", selection.criteria)
	}
}

func TestBuildActivityTerrainSummarySQLUsesSelectionFilters(t *testing.T) {
	args := queryActivityTerrainSummaryArgs{
		TitleQuery: "training loop",
		SportQuery: "Gravel",
		DateFrom:   "2026-05-01",
		DateTo:     "2026-05-12",
	}
	selection, err := args.selection(fixedAgentToolDay)
	if err != nil {
		t.Fatalf("selection returned error: %v", err)
	}
	sql, params := buildActivityTerrainSummarySQL("user-1", args, selection, database.OutingCalendar{})
	for _, want := range []string{
		"local_day >= $2::date",
		"local_day <= $3::date",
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
	if selection.criteria["title_search"] != "training loop" {
		t.Fatalf("criteria title_search = %#v, want training loop", selection.criteria["title_search"])
	}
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
