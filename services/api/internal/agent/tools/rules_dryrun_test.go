package tools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestDryRunRuleToolPreviewsExistingRuleAndAudits(t *testing.T) {
	pool := testdb.Open(t)
	userID := insertActivityToolUser(t, pool)
	activityID := insertActivityToolActivity(t, pool, userID, "Regelrunde")
	tagID := insertActivityToolTag(t, pool, userID, "Preview")
	db := &database.DB{Pool: pool}
	rule, err := db.CreateRule(context.Background(), userID, &model.AutomationRuleCreate{
		Name:         "Preview Rule",
		Conditions:   json.RawMessage(`[{"field":"sport_type","op":"eq","value":"running"}]`),
		Actions:      json.RawMessage(`[{"action":"add_tag","params":{"tag_id":"` + tagID + `"}}]`),
		TriggerEvent: "on_import",
	})
	if err != nil {
		t.Fatalf("CreateRule: %v", err)
	}
	gateway := dryRunRuleGateway(pool)
	args := json.RawMessage(`{"rule_id":"` + rule.ID + `","sample_size":10}`)
	result, err := readPreview(context.Background(), gateway, ToolExecutionRequest{
		Access: agent.Assistant(),
		UserID: userID, SessionID: uuid.NewString(), ToolCallID: "call-dry-run", ToolName: "dry_run_rule", Args: args,
	})
	if err != nil {
		t.Fatalf("ExecutePreview: %v", err)
	}
	out := result.(map[string]any)
	if int(out["total_matched"].(float64)) != 1 {
		t.Fatalf("total_matched = %#v, want 1 in %#v", out["total_matched"], out)
	}
	matchedIDs := out["examples"].([]any)
	if len(matchedIDs) != 1 || matchedIDs[0].(map[string]any)["activity_id"] != activityID {
		t.Fatalf("examples = %#v, want %s", matchedIDs, activityID)
	}
	var status string
	if err := pool.QueryRow(context.Background(), `SELECT result_status FROM agent_audit_log WHERE user_id = $1 AND tool_call_id = 'call-dry-run'`, userID).Scan(&status); err != nil {
		t.Fatalf("select audit: %v", err)
	}
	if status != "executed" {
		t.Fatalf("audit status = %q, want executed", status)
	}
}

func TestDryRunRuleToolReturnsFirstMatchedBranchActions(t *testing.T) {
	pool := testdb.Open(t)
	userID := insertActivityToolUser(t, pool)
	activityID := insertActivityToolActivity(t, pool, userID, "Branchrunde")
	gateway := dryRunRuleGateway(pool)
	args := json.RawMessage(`{
		"rule_body": {
			"name": "Branch Preview",
			"trigger_event": "on_import",
			"branches": [
				{"type":"if","condition_groups":[{"logic":"and","conditions":[{"field":"sport_type","op":"eq","value":"cycling"}]}],"actions":[{"action":"set_name","params":{"template":"cycling"}}]},
				{"type":"else","actions":[{"action":"set_name","params":{"template":"fallback"}}]}
			]
		},
		"sample_size": 10
	}`)
	result, err := readPreview(context.Background(), gateway, ToolExecutionRequest{
		Access: agent.Assistant(),
		UserID: userID, SessionID: uuid.NewString(), ToolCallID: "call-dry-run-branch", ToolName: "dry_run_rule", Args: args,
	})
	if err != nil {
		t.Fatalf("ExecutePreview: %v", err)
	}
	out := result.(map[string]any)
	rows := out["examples"].([]any)
	if len(rows) != 1 {
		t.Fatalf("examples len = %d, want 1: %#v", len(rows), rows)
	}
	row := rows[0].(map[string]any)
	if out["else_matched"] != float64(1) || row["branch_type"] != "else" || row["activity_id"] != activityID || int(row["branch_index"].(float64)) != 1 {
		t.Fatalf("branch row = %#v, want activity %s branch 1", row, activityID)
	}
	encoded, _ := json.Marshal(row["actions"])
	if !strings.Contains(string(encoded), "set_name") || strings.Contains(string(encoded), "params") || strings.Contains(string(encoded), "fallback") {
		t.Fatalf("actions = %s, want only the chosen action name without parameters", encoded)
	}
}

func TestDryRunRuleToolRequiresExactlyOneRuleSource(t *testing.T) {
	pool := testdb.Open(t)
	userID := insertActivityToolUser(t, pool)
	gateway := dryRunRuleGateway(pool)
	_, err := readPreview(context.Background(), gateway, ToolExecutionRequest{
		Access: agent.Assistant(),
		UserID: userID, SessionID: uuid.NewString(), ToolCallID: "call-dry-run-invalid", ToolName: "dry_run_rule", Args: json.RawMessage(`{}`),
	})
	if err == nil || !strings.Contains(err.Error(), "exactly one") {
		t.Fatalf("ExecutePreview err = %v, want exactly one rule source", err)
	}
}

// readPreview runs a preview tool through the gateway and returns its value.
func readPreview(ctx context.Context, gateway *Gateway, req ToolExecutionRequest) (any, error) {
	outcome, err := gateway.Read(ctx, ReadRequest{ToolExecutionRequest: req})
	return outcome.Result.Result, err
}

func dryRunRuleGateway(pool *pgxpool.Pool) *Gateway {
	db := &database.DB{Pool: pool}
	reg := NewRegistry()
	registerWorking(reg, DryRunRuleTool())
	return NewGateway(reg, &Deps{
		Access:   grantedAccess(),
		DB:       db,
		Readonly: pool,
		Audit:    agent.NewAuditWriter(db),
	})
}

// The preview reads with the restricted role. It still finds out whether the
// rule may name a segment of somebody else.
func TestDryRunRuleToolOnSegment(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	userID, ownerID := insertActivityToolUser(t, pool), insertActivityToolUser(t, pool)
	activityID := insertActivityToolActivity(t, pool, userID, "Test ride")
	tagID := insertActivityToolTag(t, pool, userID, "Preview")
	segmentID := insertRiddenSegment(t, pool, ownerID, userID, activityID)
	db := singleToolDB(t)
	create := model.AutomationRuleCreate{
		Name: "Segment rule", TriggerEvent: "on_enrichment_complete",
		Conditions: json.RawMessage(`[{"field":"has_segment_effort","op":"eq","value":"` + segmentID + `"}]`),
		Actions:    json.RawMessage(`[{"action":"add_tag","params":{"tag_id":"` + tagID + `"}}]`),
	}
	rule, err := db.CreateRule(dbaccount.As(ctx, userID), userID, &create)
	if err != nil {
		t.Fatal(err)
	}
	reg := NewRegistry()
	RegisterRulePreviewTools(reg)
	gateway := NewGateway(reg, &Deps{Access: grantedAccess(), DB: db, Readonly: db.ReadonlyPool, Audit: agent.NewAuditWriter(db)})
	preview := func(name, args string) (int, error) {
		ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		result, err := readPreview(ctx, gateway, ToolExecutionRequest{
			Access: agent.Assistant(),
			UserID: userID, SessionID: uuid.NewString(), ToolCallID: name, ToolName: "dry_run_rule", Args: json.RawMessage(args),
		})
		if err != nil {
			return 0, err
		}
		return int(result.(map[string]any)["total_matched"].(float64)), nil
	}
	saved := `{"rule_id":"` + rule.ID + `"}`
	draft := `{"rule_body":{"name":"Draft","trigger_event":"on_enrichment_complete","conditions":` + string(create.Conditions) + `,"actions":` + string(create.Actions) + `}}`
	for name, args := range map[string]string{"saved": saved, "draft": draft} {
		if matched, err := preview(name, args); err != nil || matched != 1 {
			t.Errorf("%s rule: %d matches, error %v; want 1", name, matched, err)
		}
	}
	refused := func(name, args string) {
		t.Helper()
		if _, err := preview(name, args); err == nil || !strings.Contains(err.Error(), "invalid_reference") {
			t.Errorf("%s: error %v, want an invalid reference", name, err)
		}
	}
	if _, err := pool.Exec(ctx, `UPDATE users SET deleted_at = now() WHERE id = $1`, ownerID); err != nil {
		t.Fatal(err)
	}
	if matched, err := preview("saved-deleted", saved); err != nil || matched != 1 {
		t.Errorf("saved rule on a segment of a deleted account: %d matches, error %v; want 1", matched, err)
	}
	refused("draft-deleted", draft)
	if _, err := pool.Exec(ctx, `UPDATE segments SET visibility = 'private' WHERE id = $1`, segmentID); err != nil {
		t.Fatal(err)
	}
	if matched, err := preview("saved-private", saved); err != nil || matched != 0 {
		t.Errorf("private segment: %d, %v", matched, err)
	}
	refused("draft-private", draft)
}

// insertRiddenSegment stores a public segment with an effort of the rider.
func insertRiddenSegment(t *testing.T, pool *pgxpool.Pool, ownerID, riderID, activityID string) string {
	t.Helper()
	segmentID := uuid.NewString()
	t.Cleanup(func() {
		for _, sql := range []string{`DELETE FROM segment_efforts WHERE segment_id = $1`, `DELETE FROM segments WHERE id = $1`} {
			if _, err := pool.Exec(context.Background(), sql, segmentID); err != nil {
				t.Error(err)
			}
		}
	})
	for _, stmt := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO segments (id, created_by, name, sport_group, segment_type, visibility) VALUES ($1, $2, 'Test climb', 'bike', 'standard', 'public')`, []any{segmentID, ownerID}},
		{`INSERT INTO segment_versions (id, segment_id, version_number, track, valid_from, created_by)
			VALUES ($1, $1, 1, ST_GeomFromText('LINESTRING(10 0, 10.02 0)', 4326), CURRENT_DATE, $2)`, []any{segmentID, ownerID}},
		{`INSERT INTO segment_efforts (segment_id, segment_version_id, activity_id, user_id, started_at, elapsed_time_s) VALUES ($1, $1, $2, $3, now(), 100)`, []any{segmentID, activityID, riderID}},
	} {
		if _, err := pool.Exec(t.Context(), stmt.sql, stmt.args...); err != nil {
			t.Fatalf("%s: %v", stmt.sql, err)
		}
	}
	return segmentID
}

const sampleBody = `{"name":"Sample-private","is_active":false,"conditions":[{"field":"sport_type","op":"eq","value":"running"}],"actions":[{"action":"notify","params":{"template":"private-text"}}]}`

func TestRuleSampleStrictInput(t *testing.T) {
	for _, raw := range []string{
		`{"rule_id":" ","rule_body":` + sampleBody + `}`, `{"rule_id":"","rule_body":` + sampleBody + `}`, `{"rule_id":null,"rule_body":` + sampleBody + `}`,
		`{"rule_body":null}`, `{"rule_id":"not-a-uuid"}`, `{"rule_body":{},"rule_body":` + sampleBody + `}`,
		`{"rule_body":{"name":"x","name":"y"}}`, `{"rule_body":{"name":"x","extra":"private-text"}}`,
		`{"rule_body":` + sampleBody + `,"user_confirmed":true}`, `{"ruleBody":` + sampleBody + `}`, `{"rule_body":` + sampleBody + `,"RULE_BODY":{}}`,
	} {
		if _, _, err := decodeDryRunRuleArgs(json.RawMessage(raw)); err == nil || strings.Contains(err.Error(), "private") {
			t.Error(raw, err)
		}
		if got := agent.PublicRulePreviewArgs(json.RawMessage(raw)); string(got) != `{"rule_body":"[draft]"}` {
			t.Fatal(string(got))
		}
	}
	for _, part := range []string{`"sample_size":0`, `"sample_size":501`, `"sample_size":1.1`, `"limit":0`, `"limit":11`, `"offset":-1`, `"offset":1.2`, `"filter":{"since":""}`, `"filter":{"until":null}`, `"filter":{"since":"2024-02-01T00:00:00Z"}`, `"filter":{"since":"2024-03-01","until":"2024-02-29"}`, `"filter":{"sport_type":"missing"}`, `"filter":{"since":"2024-02-30"}`, `"filter":{"private-text":true}`} {
		raw := json.RawMessage(`{"rule_body":` + sampleBody + `,` + part + `}`)
		if string(agent.PublicRulePreviewArgs(raw)) != `{"rule_body":"[draft]"}` {
			t.Fatal(part)
		}
		if _, _, err := decodeDryRunRuleArgs(raw); err == nil {
			t.Error(part)
		}
	}
}

func TestRuleSamplePublicSelection(t *testing.T) {
	id := uuid.NewString()
	const options = `"sample_size":20,"limit":2,"offset":1,"filter":{"sport_type":"running","since":"2026-03-01"}`
	for _, source := range []string{`"rule_body":` + sampleBody, `"rule_id":"` + id + `"`} {
		raw := json.RawMessage(`{` + source + `,` + options + `}`)
		public := agent.PublicRulePreviewArgs(raw)
		if strings.Contains(string(public), "private") || !strings.Contains(string(public), options) || string(agent.PublicRulePreviewArgs(public)) != string(public) {
			t.Fatal(string(public))
		}
	}
	for _, opt := range []string{`"filter":{"extra":"secret"}`, `"filter":{"since":null}`, `"limit":null`, `"FILTER":{}`, `"offset":-1`} {
		raw := json.RawMessage(`{"rule_id":"` + id + `",` + opt + `}`)
		if got := agent.PublicRulePreviewArgs(raw); string(got) != `{"rule_body":"[draft]"}` {
			t.Fatal(string(got))
		}
	}
}

func TestRuleSamplePopulation(t *testing.T) {
	pool := testdb.Open(t)
	owner := insertActivityToolUser(t, pool)
	other := insertActivityToolUser(t, pool)
	ctx := t.Context()
	g := dryRunRuleGateway(pool)
	cfg := testdb.OpenReadonly(t).Config()
	cfg.MaxConns = 1
	reader, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	g.Deps.Readonly = reader
	request := func(opts string, total, evaluated int) map[string]any {
		t.Helper()
		short, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		v, err := readPreview(short, g, ToolExecutionRequest{Access: agent.Assistant(), UserID: owner, ToolName: "dry_run_rule", SessionID: uuid.NewString(), ToolCallID: uuid.NewString(), Args: json.RawMessage(`{"rule_body":` + sampleBody + opts + `}`)})
		if err != nil {
			t.Fatal(err)
		}
		out := v.(map[string]any)
		if out["is_active"] != false || out["total_activities"] != float64(total) || out["total_evaluated"] != float64(evaluated) || out["scan_capped"] != (total > evaluated) || out["changes_checked"] != false {
			t.Fatal(out)
		}
		return out
	}
	request("", 0, 0)
	insert := func(user string, n int, day string) {
		t.Helper()
		if _, err := pool.Exec(ctx, `INSERT INTO activities(user_id,title,sport_type,started_at) SELECT $1,E'Test\nRun','running',$2 FROM generate_series(1,$3::int)`, user, day, n); err != nil {
			t.Fatal(err)
		}
	}
	insert(other, 1, "2026-04-01 00:00:00+00")
	for _, n := range []int{50, 51, 500, 501} {
		count := map[int]int{50: 50, 51: 1, 500: 449, 501: 1}[n]
		insert(owner, count, "2026-04-01 00:00:00+00")
		out := request("", n, 50)
		if out["total_matched"] != float64(50) || out["next_offset"] != float64(3) || len(out["examples"].([]any)) != 3 {
			t.Fatal(out)
		}
		out = request(`,"sample_size":500,"limit":10,"offset":499`, n, min(n, 500))
		if out["total_matched"] != float64(min(n, 500)) || out["truncated"] != false || out["next_offset"] != nil || out["details_limited"] != true {
			t.Fatal(out)
		}
	}
	insert(owner, 1, "2026-03-31 23:59:59.999999+00")
	insert(owner, 1, "2026-04-02 00:00:00+00")
	request(`,"filter":{"since":"2026-04-01"}`, 502, 50)
	request(`,"filter":{"until":"2026-04-01"}`, 502, 50)
	out := request(`,"sample_size":1,"filter":{"since":"2026-04-01","until":"2026-04-01","sport_type":"running"}`, 501, 1)
	row := out["examples"].([]any)[0].(map[string]any)
	var first string
	if err := pool.QueryRow(ctx, `SELECT id FROM activities WHERE user_id=$1 AND started_at='2026-04-01T00:00:00Z' ORDER BY id DESC LIMIT 1`, owner).Scan(&first); err != nil {
		t.Fatal(err)
	}
	if row["activity_id"] != first || row["title"] != "Test Run" || row["day_utc"] != "2026-04-01" || row["actions"].([]any)[0].(map[string]any)["suppressed"] != true {
		t.Fatal(row)
	}
	if _, err := pool.Exec(ctx, `UPDATE activities SET import_pending_hash='unfinished' WHERE id=$1`, first); err != nil {
		t.Fatal(err)
	}
	out = request(`,"sample_size":2,"filter":{"until":"2026-04-01"}`, 502, 2)
	if out["skipped"] != float64(1) || out["total_matched"] != float64(1) || out["reason"] != "source_unavailable" {
		t.Fatal(out)
	}
}

func TestRuleSamplePermissionsAndTargets(t *testing.T) {
	fx := newGearToolFixture(t)
	owner, ctx := fx.userID, t.Context()
	other := fx.insertUser(t)
	g := dryRunRuleGateway(fx.pool)
	g.Deps.Readonly = testdb.OpenReadonly(t)
	settings := agent.AccessSettings{ReadScopes: []agent.ReadScope{agent.ScopeTags, agent.ScopeActivities}}
	g.Deps.Access = func(context.Context, string, agent.AccessRef) (*agent.AccessSettings, error) { return &settings, nil }
	run := func(body string) (any, error) {
		return readPreview(ctx, g, ToolExecutionRequest{Access: agent.Assistant(), UserID: owner, SessionID: uuid.NewString(), ToolCallID: uuid.NewString(), ToolName: "dry_run_rule", Args: json.RawMessage(`{"rule_body":` + body + `}`)})
	}
	if _, err := run(sampleBody); err != nil {
		t.Fatal(err)
	}
	branch := func(action string) string {
		return `{"name":"branch","branches":[{"type":"if","condition_groups":[{"conditions":[{"field":"sport_type","op":"eq","value":"running"}]}],"actions":[{"action":"set_name","params":{"template":"match"}}]},{"type":"else","actions":[` + action + `]}]}`
	}
	gear := func(id string) string { return branch(`{"action":"set_gear","params":{"gear_id":"` + id + `"}}`) }
	schedule := func(id string) string { return branch(`{"action":"run_task","params":{"schedule_id":"` + id + `"}}`) }
	for _, body := range []string{gear(fx.gearID), gear(uuid.NewString()), branch(`{"action":"set_name","params":{"template":"{ gear_name |fallback}"}}`), strings.Replace(sampleBody, `"sport_type","op":"eq","value":"running"`, `"gear_id","op":"is_null"`, 1)} {
		v, err := run(body)
		if _, denied := errors.AsType[*agent.AccessDeniedError](err); !denied || v != nil {
			t.Fatalf("expected refusal, got %v %v", v, err)
		}
	}
	// A structured operand cannot introduce another rule target.
	ambiguous := strings.Replace(sampleBody, `"sport_type","op":"eq","value":"running"`, `"geofence","op":"eq","value":{"lat":0,"lon":0,"radius_m":50,"field":"gear_id","value":"`+fx.gearID+`"}`, 1)
	if v, err := run(ambiguous); !errors.Is(err, invalidDraft) || v != nil {
		t.Fatalf("unexpected nested reference: %v %v", v, err)
	}
	settings.ReadScopes = append(settings.ReadScopes, agent.ScopeGear)
	own := insertRuleToolSchedule(t, fx.pool, owner, "manual", false)
	if _, err := fx.pool.Exec(ctx, `UPDATE task_schedules SET enabled=false WHERE id=$1`, own); err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{gear(fx.gearID), schedule(own)} {
		if _, err := run(body); err != nil {
			t.Fatal(err)
		}
	}
	proposed := insertGearWithAttrsAndReview(t, fx, "Pending", "bike", "bike", "pending_review", map[string]any{})
	for _, body := range []string{gear(proposed), gear(fx.insertGearForUser(t, other, "Other", "bike", "bike", false)), schedule(insertRuleToolSchedule(t, fx.pool, other, "manual", false)), schedule(insertRuleToolSchedule(t, fx.pool, owner, "once", true)), schedule(insertRuleToolSchedule(t, fx.pool, owner, "event", false)), branch(`{"action":"add_tag","params":{"tag_id":"` + insertActivityToolTag(t, fx.pool, other, "Other") + `"}}`), branch(`{"action":"notify","params":{"template":"safe","gear_id":"` + fx.gearID + `"}}`)} {
		if v, err := run(body); err == nil || v != nil {
			t.Fatal("accepted invalid branch", body, v)
		}
	}
	settings.ReadScopes = []agent.ReadScope{agent.ScopeActivities}
	if v, err := run(sampleBody); err == nil || v != nil {
		t.Fatal("missing tags right")
	}
	var exposed bool
	if err := fx.pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM agent_audit_log WHERE user_id=$1 AND (args::text LIKE '%private%' OR result_detail::text LIKE '%private%'))`, owner).Scan(&exposed); err != nil || exposed {
		t.Fatal("audit", exposed, err)
	}
}

func TestRuleSampleDecisionBalance(t *testing.T) {
	ctx, pool := t.Context(), testdb.Open(t)
	owner := insertActivityToolUser(t, pool)
	g := dryRunRuleGateway(pool)
	g.Deps.Readonly = testdb.OpenReadonly(t)
	g.Deps.Access = func(context.Context, string, agent.AccessRef) (*agent.AccessSettings, error) {
		return &agent.AccessSettings{ReadScopes: []agent.ReadScope{agent.ScopeActivities, agent.ScopeTags}}, nil
	}
	matched := insertActivityToolActivity(t, pool, owner, "Matched")
	missed := insertActivityToolActivity(t, pool, owner, "Missed")
	pending := insertActivityToolActivity(t, pool, owner, "Pending")
	tag := insertActivityToolTag(t, pool, owner, "Protected")
	for id, product := range map[string]string{matched: "Alpha", missed: "Beta", pending: "Gamma"} {
		var device string
		if err := pool.QueryRow(ctx, `INSERT INTO devices(user_id,type,product_name) VALUES($1,'recorder',$2) RETURNING id`, owner, product).Scan(&device); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `UPDATE activities SET recording_device_id=$1 WHERE id=$2`, device, id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, `UPDATE activities SET import_pending_hash='unfinished' WHERE id=$1`, pending); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO activity_tag_removals(activity_id,tag_id) VALUES($1,$2)`, matched, tag); err != nil {
		t.Fatal(err)
	}
	args := json.RawMessage(`{"rule_body":{"name":"Sample","conditions":[{"field":"recording_device_product_name","op":"eq","value":"Alpha"}],"actions":[{"action":"add_tag","params":{"tag_id":"` + tag + `"}}]}}`)
	result, err := readPreview(ctx, g, ToolExecutionRequest{Access: agent.Assistant(), UserID: owner, ToolName: "dry_run_rule", Args: args, SessionID: uuid.NewString(), ToolCallID: uuid.NewString()})
	if err != nil {
		t.Fatal(err)
	}
	out := result.(map[string]any)
	for k, want := range map[string]float64{"total_activities": 3, "total_evaluated": 3, "total_matched": 1, "condition_matched": 1, "else_matched": 0, "no_match": 1, "skipped": 1, "invalid": 0} {
		if out[k] != want {
			t.Errorf("%s = %v, want %v", k, out[k], want)
		}
	}
	if out["changes_checked"] != false || out["examples"].([]any)[0].(map[string]any)["activity_id"] != matched {
		t.Fatal(out)
	}
	assertActivityTagLinked(t, pool, matched, tag, false)
}

func TestRuleSampleStoredReferences(t *testing.T) {
	ctx, pool := t.Context(), testdb.Open(t)
	owner, other := insertActivityToolUser(t, pool), insertActivityToolUser(t, pool)
	db := &database.DB{Pool: pool}
	g := dryRunRuleGateway(pool)
	g.Deps.Readonly = testdb.OpenReadonly(t)
	rule := insertAutomationRuleToolRule(t, db, owner, "Sample")
	run := func(id, user string) (any, error) {
		return readPreview(ctx, g, ToolExecutionRequest{Access: agent.Assistant(), UserID: user, ToolName: "dry_run_rule", SessionID: uuid.NewString(), ToolCallID: uuid.NewString(), Args: json.RawMessage(`{"rule_id":"` + id + `"}`)})
	}
	_, missing := run(uuid.NewString(), owner)
	_, foreign := run(rule.ID, other)
	if missing == nil || foreign == nil || missing.Error() != foreign.Error() {
		t.Fatal(missing, foreign)
	}
	for _, n := range []int{0, 1} {
		if n == 1 {
			insertActivityToolActivity(t, pool, owner, "Sample")
		}
		for _, tc := range []struct{ cond, reason string }{
			{`[{"field":"has_tag","op":"eq","value":"` + uuid.NewString() + `"}]`, "invalid_reference"},
			{`[{"field":"time_of_day","op":"neq","value":"morgen"}]`, "legacy_time_of_day"},
			{`[{"field":"sport_type","op":"eq","value":"running"}]`, ""},
		} {
			if _, err := pool.Exec(ctx, `UPDATE automation_rules SET is_active=false,trigger_event='on_enrichment_complete',conditions=$2,condition_groups=NULL,actions=$3 WHERE id=$1`, rule.ID, tc.cond, `[{"action":"add_tag","params":{"tag_id":"`+uuid.NewString()+`"}}]`); err != nil {
				t.Fatal(err)
			}
			result, err := run(rule.ID, owner)
			if err != nil {
				t.Fatal(err)
			}
			got := result.(map[string]any)
			if tc.reason != "" {
				if got["reason"] != tc.reason || got["skipped"] != float64(n) || got["no_match"] != float64(0) {
					t.Fatal(got)
				}
			} else if got["total_matched"] != float64(n) || got["is_active"] != false {
				t.Fatal(got)
			}
		}
	}
	// An old time of day does not hide a fault behind it, whatever the selection.
	if _, err := pool.Exec(ctx, `UPDATE automation_rules SET conditions='[{"field":"time_of_day","op":"eq","value":"morgen"}]',actions='[{"action":"add_tag","params":{}}]' WHERE id=$1`, rule.ID); err != nil {
		t.Fatal(err)
	}
	for _, args := range []string{`{"rule_id":"` + rule.ID + `"}`, `{"rule_id":"` + rule.ID + `","filter":{"sport_type":"swimming"}}`} {
		if v, err := readPreview(ctx, g, ToolExecutionRequest{Access: agent.Assistant(), UserID: owner, ToolName: "dry_run_rule", SessionID: uuid.NewString(), ToolCallID: uuid.NewString(), Args: json.RawMessage(args)}); v != nil || !errors.Is(err, agent.ToolInputError("invalid rule definition")) {
			t.Fatal(v, err)
		}
	}
	if _, err := pool.Exec(ctx, `UPDATE automation_rules SET conditions='[{"field":"gear_id","op":"is_null"}]',actions='[{"action":"add_tag","params":{"tag_id":"`+uuid.NewString()+`"}}]' WHERE id=$1`, rule.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := run(rule.ID, owner); err != nil {
		t.Fatal(err)
	}
	g.Deps.Access = func(context.Context, string, agent.AccessRef) (*agent.AccessSettings, error) {
		return &agent.AccessSettings{ReadScopes: []agent.ReadScope{agent.ScopeTags, agent.ScopeActivities}}, nil
	}
	if v, err := run(rule.ID, owner); err == nil || v != nil {
		t.Fatal("gear scope revocation ignored")
	}
}

func TestRuleSampleNeverReplays(t *testing.T) {
	reg := NewRegistry()
	RegisterRulePreviewTools(reg)
	rights := defaultRights()
	if !rights.CanReadEveryArea() {
		t.Fatal("expected full rights")
	}
	for _, info := range reg.Catalog(agent.ToolCatalogRequest{Access: agent.Assistant()}, rights, nil).Visible {
		if info.Name == "dry_run_rule" {
			if !info.NoReplay || info.ReplayCall(json.RawMessage(`{"rule_id":"`+uuid.NewString()+`"}`)) || info.ReplayCall(json.RawMessage(`{"rule_body":`+sampleBody+`}`)) {
				t.Fatal("rule preview allowed in replay")
			}
			return
		}
	}
	t.Fatal("missing rule preview")
}
