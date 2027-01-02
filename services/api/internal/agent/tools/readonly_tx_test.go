package tools

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/ml"
	"github.com/skadia-app/skadia/services/api/internal/sport"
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
	previewRes, err := executePreviewActivitySelection(ctx, &PreviewExecutionDeps{Readonly: db.ReadonlyPool, today: selectionToday}, userA, json.RawMessage(`{"days":30,"sample_size":10}`))
	if err != nil {
		t.Fatalf("executePreviewActivitySelection on skadia_readonly: %v", err)
	}
	previewMap := previewRes.(map[string]any)
	if previewMap["count"] != 1 {
		t.Fatalf("preview_activity_selection count = %#v, want 1", previewMap["count"])
	}

	// 3. dry_run_rule must succeed on skadia_readonly with RLS context set.
	reg := NewRegistry()
	registerWorking(reg, DryRunRuleTool())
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
		Access:     agent.Assistant(),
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
	mlServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"embedding": photoSearchVector(), "dim": 1152})
	}))
	defer mlServer.Close()

	gateway := NewGateway(catalogTestRegistry(), &Deps{
		DB: db, Readonly: db.ReadonlyPool, Audit: agent.NewAuditWriter(db), Access: grantedAccess(), ML: ml.NewClient(mlServer.URL),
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
		outcome, err := gateway.Read(t.Context(), ReadRequest{Access: agent.Assistant(), UserID: userID, SessionID: uuid.NewString(), ToolCallID: tc.area, ToolName: tc.tool, Args: json.RawMessage(tc.args)})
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

// readerDeps returns the deps of an installation with the read-only access
// set up: read tools run under the read-only role.
func readerDeps(t testing.TB, db *database.DB) *Deps {
	t.Helper()
	return &Deps{DB: db, Readonly: testdb.OpenReadonly(t)}
}

// readCallsWithoutReader holds the arguments of the tools that refuse an
// empty call before they read. The IDs name nothing that exists. The tools
// that ask the routing or coverage service get no arguments, so the test
// sends nothing over the network.
var readCallsWithoutReader = map[string]string{
	"workshop_mounts":             `{"gear_id":"00000000-0000-4000-8000-000000000001"}`,
	"workshop_places":             `{"gear_id":"00000000-0000-4000-8000-000000000001","type_key":"bike.chain"}`,
	"compare_periods":             `{"period1_start":"2025-01-01","period1_end":"2025-01-31","period2_start":"2025-02-01","period2_end":"2025-02-28"}`,
	"list_tags":                   `{}`,
	"list_automation_rules":       `{}`,
	"dry_run_rule":                `{"rule_id":"00000000-0000-4000-8000-000000000003"}`,
	"gear_component_detail":       `{"gear_id":"00000000-0000-4000-8000-000000000001"}`,
	"gear_service_events":         `{"gear_id":"00000000-0000-4000-8000-000000000001"}`,
	"geocode_place":               `{"query":"Synthetic Place"}`,
	"get_activity_detail":         `{"activity_id":"00000000-0000-4000-8000-000000000002"}`,
	"get_activity_tags":           `{"activity_id":"00000000-0000-4000-8000-000000000002"}`,
	"get_gear_documents":          `{"gear_id":"00000000-0000-4000-8000-000000000001"}`,
	"get_gear_for_activity":       `{"activity_id":"00000000-0000-4000-8000-000000000002"}`,
	"query_weather_at_point_time": `{"activity_id":"00000000-0000-4000-8000-000000000002"}`,
	"resolve_entity":              `{"entity_type":"route","query":"test"}`,
	"resolve_route_feature":       `{"query":"Synthetic Peak"}`,
	"resolve_route_place":         `{"query":"Synthetic Place"}`,
	"run_sql":                     `{"sql":"SELECT 1"}`,
	"search_documents":            `{"query":"note"}`,
	"search_pois_on_route":        `{"route_geometry":"{\"type\":\"LineString\",\"coordinates\":[[11.2,47.1],[11.21,47.11]]}"}`,
}

// answersWithoutReader lists the read tools that do not report a missing
// read-only access, each with the reason.
var answersWithoutReader = map[string]string{
	"analyze_route_points":          "works on the given points and on routing files, reads no account data",
	"gear_summary":                  "reads the account's gear totals through the main pool",
	"get_agent_capability_manifest": "describes the tools, reads no data",
	"get_agent_service_status":      "reports the state of the routing services; reads the routing profile through the main pool",
	"prepare_file_upload":           "signs a short-lived upload grant for the requesting access",
	"get_import_status":             "reads import states through the service bound to the account",
	"get_change_status":             "reads the changes of the calling program through a service bound to the account",
	"get_isochrone":                 "searches the loaded routing graph, reads no database",
	"get_routing_coverage":          "checks routing files; reads the routing profile through the main pool",
	"list_routing_profiles":         "reads the routing profiles through the main pool",
	"plan_route":                    "plans through the routing service; reads the routing profile through the main pool",
	"plan_route_between":            "plans through the routing service; reads the routing profile through the main pool",
	"suggest_route_goal":            "works on the given points and on routing files; reads the routing profile through the main pool",
	"query_coverage":                "reads the coverage grids, no account data",
}

// Without the read-only access a tool does not read through the owner pool
// in its place: it reports that it is not available, and returns no data.
func TestToolsWithoutReaderAreUnavailable(t *testing.T) {
	owner := testdb.Open(t)
	ctx := context.Background()
	db := &database.DB{Pool: owner}
	userID := insertActivityToolUser(t, owner)
	insertActivityToolActivity(t, owner, userID, "Synthetic Morning Run")

	deps := &Deps{DB: db, Audit: agent.NewAuditWriter(db), Access: grantedAccess("bulk_tag_activities")}
	if pool, err := readonlyPool(deps); pool != nil || !errors.Is(err, agent.ReaderUnavailableError{}) {
		t.Fatalf("readonlyPool without a reader = %v, %v; want no pool and ReaderUnavailableError", pool, err)
	}

	t.Run("every registered read tool", func(t *testing.T) {
		all := NewRegistry()
		RegisterAll(all)
		everything := agent.DefaultAccessSettings()
		everything.ReadScopes = append(everything.ReadScopes, agent.ScopeDocumentsText)
		rights := agent.WithAccessRights(ctx, agent.NewAccessRights(everything))
		toolDeps := &Deps{DB: db, SQLAgent: agent.NewSQLAgent(db)}
		for name, reason := range answersWithoutReader {
			if tool, ok := all.Get(name); !ok || tool.ExecuteRead == nil || strings.TrimSpace(reason) == "" {
				t.Errorf("answersWithoutReader names %q, which is no registered read tool or has no reason", name)
			}
		}
		for _, name := range all.Names() {
			tool, _ := all.Get(name)
			args := json.RawMessage(`{}`)
			if call, ok := readCallsWithoutReader[name]; ok {
				args = json.RawMessage(call)
			}
			var got any
			var err error
			switch {
			case tool.ExecuteRead != nil:
				got, err = tool.ExecuteRead(rights, toolDeps, userID, args)
			case tool.ExecutePreview != nil:
				got, err = tool.ExecutePreview(rights, &PreviewExecutionDeps{}, userID, args)
			default:
				continue
			}
			_, unavailable := errors.AsType[agent.ReaderUnavailableError](err)
			if _, answers := answersWithoutReader[name]; answers {
				if unavailable {
					t.Errorf("%s is listed as answering without a reader, but reports that it is not available", name)
				}
				continue
			}
			if !unavailable || got != nil {
				t.Errorf("%s without a reader = %v, %v; want no result and ReaderUnavailableError", name, got, err)
			}
		}
	})

	// The tools that take a routing profile find the profile of the account
	// through the main pool, and no profile of that name for another account.
	t.Run("a routing profile of the account", func(t *testing.T) {
		all := NewRegistry()
		RegisterAll(all)
		name := "Synthetic Hiking " + uuid.NewString()
		profile, err := db.CreateRoutingProfile(ctx, userID, name, "hiking", []sport.Predicate{{Sport: "hiking"}}, sport.ModifierFilters{}, []byte(`{"profile":"hiking"}`))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_, _ = owner.Exec(context.Background(), `DELETE FROM routing_profiles WHERE id = $1`, profile.ID)
		})
		toolDeps := &Deps{DB: db}
		key, _ := json.Marshal(name)
		for tool, args := range map[string]string{
			"get_routing_coverage":     `{"profile_key":` + string(key) + `}`,
			"get_agent_service_status": `{"services":["coverage"],"bbox":{"min_lat":47.1,"min_lng":11.2,"max_lat":47.11,"max_lng":11.21},"profile_key":` + string(key) + `}`,
		} {
			registered, _ := all.Get(tool)
			for _, account := range []string{userID, uuid.NewString()} {
				got, err := registered.ExecuteRead(reading(ctx), toolDeps, account, json.RawMessage(args))
				if err != nil {
					t.Fatalf("%s: %v", tool, err)
				}
				coverage, _ := got.(map[string]any)
				if nested, ok := coverage["coverage"].(map[string]any); ok {
					coverage = nested
				}
				status, _ := coverage["profile"].(map[string]any)
				want := "ok"
				if account != userID {
					want = routeStatusBlocked
				}
				if status["status"] != want {
					t.Errorf("%s for the account %s: profile %v, want the status %q", tool, account, status, want)
				}
			}
		}
	})

	// A write tool that selects its activities through the reader stops
	// before it prepares anything.
	prepared, err := prepareBulkTagActivities(ctx, deps, userID, json.RawMessage(`{"tag_name":"synthetic","mode":"add"}`), &selectionReference{})
	if prepared != nil || !errors.Is(err, agent.ReaderUnavailableError{}) {
		t.Fatalf("bulk_tag_activities without a reader = %v, %v; want nothing prepared and ReaderUnavailableError", prepared, err)
	}
	if got := agent.FailedCall(agent.Assistant(), "bulk_tag_activities", err); got.Outcome != agent.OutcomeBlocked || got.ReasonCode != "unavailable" || got.Result != nil {
		t.Fatalf("refused write = %+v, want a blocked call without data", got)
	}

	reg := NewRegistry()
	RegisterActivityTools(reg)
	runtime := NewAgentToolRuntime(NewGateway(reg, deps))
	call := func(tool, args string) (agent.ToolRuntimeResult, error) {
		return runtime.Execute(ctx, agent.ToolRuntimeRequest{
			UserID: userID, SessionID: uuid.NewString(), ToolCallID: "call-" + tool, ToolName: tool, Args: json.RawMessage(args),
		}, nil)
	}
	t.Run("through the runtime", func(t *testing.T) {
		got, err := call("query_activities", `{"days":30,"limit":10}`)
		if !errors.Is(err, agent.ReaderUnavailableError{}) || !strings.Contains(err.Error(), "READONLY_DATABASE_URL") {
			t.Fatalf("error = %v, want ReaderUnavailableError naming the setting", err)
		}
		if got.Outcome != agent.OutcomeBlocked || got.ReasonCode != "unavailable" || got.Result != nil {
			t.Fatalf("result = %+v, want a blocked call without data", got)
		}
	})

	// Positive control: the same call answers once the reader is there.
	deps.Readonly = testdb.OpenReadonly(t)
	got, err := call("query_activities", `{"days":30,"limit":10}`)
	if err != nil || got.Outcome != agent.OutcomeSucceeded {
		t.Fatalf("with a reader: %+v, %v", got, err)
	}
	if acts := got.Result.(map[string]any)["activities"].([]map[string]any); len(acts) != 1 || acts[0]["title"] != "Synthetic Morning Run" {
		t.Fatalf("with a reader: activities = %#v", acts)
	}
}

func TestReaderAccountContinuity(t *testing.T) {
	for name, mode := range map[string]dbaccount.Mode{"off": dbaccount.Off, "report": dbaccount.Report, "strict": dbaccount.Strict} {
		t.Run(name, func(t *testing.T) {
			var expected map[string]uint64
			if mode != dbaccount.Off {
				expected = map[string]uint64{"invalid account setting": 12}
			}
			pool, sw := strict.OpenProbe(t, mode, expected)
			db := &database.DB{Pool: pool, Accounts: sw}
			if err := db.OpenReadonly(t.Context(), testdb.ReadonlyDSN(t)); err != nil {
				t.Fatal(err)
			}
			defer db.ReadonlyPool.Close()
			id, other := uuid.NewString(), uuid.NewString()
			own := dbaccount.As(t.Context(), id)
			for _, ctx := range []context.Context{own, dbaccount.AsAgent(own), dbaccount.AsReadOnly(dbaccount.AsAgent(own))} {
				for _, user := range []string{id, other, id} {
					mismatch := user != id && mode != dbaccount.Off
					check := func(step string, err error) {
						t.Helper()
						if mismatch && !errors.Is(err, dbaccount.ErrCrossed) || !mismatch && err != nil {
							t.Fatalf("%s mismatch=%t: %v", step, mismatch, err)
						}
					}
					read := func(tx pgx.Tx) error {
						if mismatch {
							t.Fatal("unexpected callback")
						}
						var got, login string
						if err := tx.QueryRow(ctx, "SELECT current_setting('app.current_user_id'),current_user").Scan(&got, &login); err != nil {
							return err
						}
						if got != user || login != dbrole.ForDatabase(dbrole.Readonly, tx.Conn().Config().Database) {
							t.Fatal(got, login)
						}
						return nil
					}
					check("tool", withReadonlyPoolUserTx(ctx, db.ReadonlyPool, user, read))
					check("preview", db.RulePreviewTx(ctx, user, func(tx pgx.Tx) error {
						if err := read(tx); err != nil {
							return err
						}
						_, err := db.PreviewTagRemovals(ctx, tx, user, []string{uuid.NewString()})
						return err
					}))
					_, err := db.GetMaintenanceAlerts(ctx, user, "")
					check("maintenance", err)
					rows, _, err := agent.NewSQLAgent(db).ExecuteSQL(ctx, "SELECT 1 AS n", user, nil, 1)
					check("sql", err)
					if !mismatch && len(rows) != 1 {
						t.Fatal("missing row")
					}
				}
			}
		})
	}
}
