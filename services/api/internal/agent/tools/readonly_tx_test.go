package tools

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestReadonlyPoolPrefersReadonlyOverOwnerPool(t *testing.T) {
	owner := testdb.Open(t)
	roDSN := testdb.ReadonlyDSN(t)

	db := &database.DB{Pool: owner}
	if err := db.OpenReadonly(context.Background(), roDSN); err != nil {
		t.Fatalf("OpenReadonly: %v", err)
	}
	defer db.ReadonlyPool.Close()

	got, err := readonlyPool(&Deps{DB: db})
	if err != nil {
		t.Fatalf("readonlyPool: %v", err)
	}
	if got != db.ReadonlyPool {
		t.Fatal("readonlyPool returned owner DB.Pool instead of DB.ReadonlyPool")
	}

	gotExplicit, err := readonlyPool(&Deps{DB: db, Readonly: db.ReadonlyPool})
	if err != nil {
		t.Fatalf("readonlyPool with explicit Readonly: %v", err)
	}
	if gotExplicit != db.ReadonlyPool {
		t.Fatal("readonlyPool did not return deps.Readonly")
	}
}

func TestReadAndPreviewToolsRunWithSkadiaReadonlyAndRLSIsolation(t *testing.T) {
	owner := testdb.Open(t)
	roDSN := testdb.ReadonlyDSN(t)
	ctx := context.Background()

	db := &database.DB{Pool: owner}
	if err := db.OpenReadonly(ctx, roDSN); err != nil {
		t.Fatalf("OpenReadonly: %v", err)
	}
	defer db.ReadonlyPool.Close()

	userA := insertActivityToolUser(t, owner)
	userB := insertActivityToolUser(t, owner)
	insertActivityToolActivity(t, owner, userA, "User A Trail Run")
	insertActivityToolActivity(t, owner, userB, "User B Secret Ride")

	deps := &Deps{
		DB:       db,
		Readonly: db.ReadonlyPool,
		Audit:    agent.NewAuditWriter(db),
	}

	// 1. query_activities must succeed on skadia_readonly and isolate userA from userB.
	actRes, err := executeQueryActivities(ctx, deps, userA, json.RawMessage(`{"days":30,"limit":10}`))
	if err != nil {
		t.Fatalf("executeQueryActivities on skadia_readonly: %v", err)
	}
	actMap := actRes.(map[string]any)
	acts := actMap["activities"].([]map[string]any)
	if len(acts) != 1 || acts[0]["title"] != "User A Trail Run" {
		t.Fatalf("userA activities = %#v, want only User A Trail Run", acts)
	}

	// 2. preview_activity_selection must succeed on skadia_readonly with RLS context set.
	previewRes, err := executePreviewActivitySelection(ctx, &PreviewExecutionDeps{Readonly: db.ReadonlyPool}, userA, json.RawMessage(`{"days":30,"sample_size":10}`))
	if err != nil {
		t.Fatalf("executePreviewActivitySelection on skadia_readonly: %v", err)
	}
	previewMap := previewRes.(map[string]any)
	if previewMap["count"] != 1 {
		t.Fatalf("preview_activity_selection count = %#v, want 1", previewMap["count"])
	}

	// 3. dry_run_rule must succeed on skadia_readonly with RLS context set.
	reg := NewRegistry()
	reg.Register(DryRunRuleTool())
	deps.Access = grantedAccess()
	gateway := NewGateway(reg, deps)
	dryRunArgs := json.RawMessage(`{
		"rule_body": {
			"name": "Running check",
			"condition_groups": [{"logic":"and","conditions":[{"field":"sport_type","op":"eq","value":"running"}]}],
			"actions": [{"action":"set_name","params":{"template":"matched"}}]
		}
	}`)
	dryRunRes, err := gateway.Read(ctx, ReadRequest{
		UserID:     userA,
		SessionID:  uuid.NewString(),
		ToolCallID: "call-ro-dryrun",
		ToolName:   "dry_run_rule",
		Args:       dryRunArgs,
	})
	if err != nil {
		t.Fatalf("dry_run_rule on skadia_readonly: %v", err)
	}
	dryRunMap := dryRunRes.Result.Result.(map[string]any)
	if dryRunMap["total_evaluated"].(float64) != 1 || dryRunMap["total_matched"].(float64) != 1 {
		t.Fatalf("dry_run_rule result = %#v, want 1 evaluated and 1 matched", dryRunMap)
	}

	// 4. Additional read tools across health (incl. health_daily_summary), gear
	//    (incl. gear_service_events/intervals), photos, segments, routes, and
	//    background_jobs must all execute cleanly under skadia_readonly + RLS.
	toolChecks := []struct {
		name string
		fn   func(context.Context, *Deps, string, json.RawMessage) (any, error)
		args string
	}{
		{name: "get_health_status", fn: executeGetHealthStatus, args: `{"aspect":"all","days":30}`},
		{name: "get_gear_stats", fn: executeGetGearStats, args: `{}`},
		{name: "query_gear_maintenance", fn: executeQueryGearMaintenance, args: `{}`},
		{name: "search_photos_by_content", fn: executeSearchPhotosByContent, args: `{"query":"mountain"}`},
		{name: "query_segments", fn: executeQuerySegments, args: `{}`},
		{name: "search_routes", fn: executeSearchRoutes, args: `{}`},
		{name: "get_background_job_status", fn: executeGetBackgroundJobStatus, args: `{"job_id":"` + uuid.NewString() + `"}`},
		{name: "resolve_entity_route", fn: executeResolveEntity, args: `{"entity_type":"route","query":"test"}`},
	}
	for _, tc := range toolChecks {
		if _, err := tc.fn(ctx, deps, userA, json.RawMessage(tc.args)); err != nil {
			t.Errorf("tool %s failed on skadia_readonly: %v", tc.name, err)
		}
	}
}

// The readonly pool shares the policies of the SQL agent role, but not its
// limit to data areas: tools, maintenance alerts and the rule simulation read
// every area without the setting free queries need.
func TestReadonlyReadersNeedNoSQLAreas(t *testing.T) {
	db := openRunSQLTestDB(t)
	userID, activityID := uuid.NewString(), uuid.NewString()
	seedPhotoSearchRows(t, db, userID, activityID, uuid.NewString(), "Synthetic lake tour")
	clearToolTestRows(t, db.Pool, "health_daily_summary", userID)
	t.Cleanup(func() { _, _ = db.Pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID) })
	for _, sql := range []string{
		`INSERT INTO health_daily_summary (user_id, calendar_date, source_type, resting_heart_rate) VALUES ($1, (now() AT TIME ZONE 'UTC')::date, 'garmin', 47)`,
		`INSERT INTO tags (user_id, name) VALUES ($1, 'Synthetic tag')`,
		`INSERT INTO planned_routes (user_id, name, sport_type, profile, geometry, waypoints, segments)
			VALUES ($1, 'Synthetic route', 'hiking', 'hiking-mountain', ST_GeomFromText('LINESTRING(7 47, 7.1 47.1)', 4326), '[]', '[]')`,
		`WITH bike AS (INSERT INTO gear (user_id, name, type, scope) VALUES ($1, 'Synthetic bike', 'bike', 'bike') RETURNING id),
			chain AS (INSERT INTO gear_components (gear_id, name, type, total_distance_m) SELECT id, 'Synthetic chain', 'chain', 5000 FROM bike RETURNING id)
			INSERT INTO gear_service_intervals (component_id, name, metric_key, interval_type, interval_value)
			SELECT id, 'Synthetic service', 'distance_m', 'distance_m', 1000 FROM chain`,
	} {
		if _, err := db.Pool.Exec(t.Context(), sql, userID); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	var role string
	if err := db.ReadonlyPool.QueryRow(t.Context(), `SELECT current_user`).Scan(&role); err != nil || role != dbrole.ForDatabase(dbrole.Readonly, db.Pool.Config().ConnConfig.Database) {
		t.Fatalf("the readonly pool reads as %q (%v)", role, err)
	}
	ml := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"embedding": photoSearchVector(), "dim": 1152})
	}))
	defer ml.Close()

	gateway := NewGateway(catalogTestRegistry(), &Deps{
		DB: db, Readonly: db.ReadonlyPool, Audit: agent.NewAuditWriter(db), Access: grantedAccess(), MLBaseURL: ml.URL,
	})
	for _, tc := range []struct{ area, tool, args, want string }{
		{"activities", "query_activities", `{"date_from":"2026-05-01","limit":10}`, "Synthetic lake tour"},
		{"health", "get_health_status", `{"aspect":"resting_hr"}`, "47"},
		{"gear", "gear_list", `{}`, "Synthetic bike"},
		{"photos", "search_photos_by_content", `{"query":"lake"}`, activityID},
		{"tags", "resolve_entity", `{"entity_type":"tag","query":"Synthetic tag"}`, "Synthetic tag"},
		{"routes", "resolve_entity", `{"entity_type":"route","query":"Synthetic route"}`, "Synthetic route"},
		{"rules", "dry_run_rule", `{"rule_body":{"name":"Synthetic rule","condition_groups":[{"logic":"and","conditions":[{"field":"sport_type","op":"eq","value":"running"}]}],"actions":[{"action":"set_name","params":{"template":"matched"}}]}}`, `"total_matched":1`},
	} {
		outcome, err := gateway.Read(t.Context(), ReadRequest{UserID: userID, SessionID: uuid.NewString(), ToolCallID: tc.area, ToolName: tc.tool, Args: json.RawMessage(tc.args)})
		raw, _ := json.Marshal(outcome.Result.Result)
		if err != nil || !strings.Contains(string(raw), tc.want) {
			t.Errorf("%s through %s: %v, %s", tc.area, tc.tool, err, raw)
		}
	}
	alerts, err := db.GetMaintenanceAlerts(t.Context(), userID, "")
	if err != nil || len(alerts) != 1 || alerts[0].ComponentName != "Synthetic chain" {
		t.Errorf("maintenance alerts = %+v, %v", alerts, err)
	}
}
