package tools

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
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
