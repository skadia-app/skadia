package tools

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

var trustTestModel = agent.LLMConfig{BackendType: "openai", BaseURL: "https://llm.example.test/v1", Model: "model-a"}

func TestDecideWriteTrustWithoutTrustStateAsks(t *testing.T) {
	impact := (&Tool{Impact: Impact{Objects: ObjectsOne}}).WriteImpactFor(json.RawMessage(`{}`))
	if d := DecideWriteTrust(context.Background(), agent.ToolRuntimeRequest{}, impact); d.Auto || d.Reason != agent.AutoConfirmUnavailable {
		t.Fatalf("decision without trust state = %+v, want ask (unavailable)", d)
	}
}

// decideRegistryWrite runs a registry write's prepared arguments through the
// production impact resolution and trust decision under level.
func decideRegistryWrite(t *testing.T, tool *Tool, args string, level agent.TrustLevel) agent.AutoConfirmDecision {
	t.Helper()
	const userID, sessionID = "00000000-0000-4000-8000-0000000000a1", "00000000-0000-4000-8000-0000000000a2"
	store := agent.NewMemoryTrustStore()
	store.AddSession(userID, sessionID)
	store.SetMaxAutoConfirmSetting("auto_all")
	identity, err := agent.ModelIdentityFor(trustTestModel)
	if err != nil {
		t.Fatalf("ModelIdentityFor: %v", err)
	}
	if err := store.SetModelLevel(context.Background(), userID, identity, level); err != nil {
		t.Fatalf("SetModelLevel: %v", err)
	}
	raw := json.RawMessage(args)
	req := agent.ToolRuntimeRequest{UserID: userID, SessionID: sessionID, ToolName: tool.Name, Args: raw, WriteTrust: agent.NewWriteTrustTurn(store, userID, sessionID, trustTestModel)}
	return DecideWriteTrust(context.Background(), req, tool.WriteImpactFor(raw))
}

func TestWriteTrustAutoSingleFollowsTheImpactRule(t *testing.T) {
	reg := NewRegistry()
	RegisterAll(reg)
	const a, b = "00000000-0000-4000-8000-00000000000a", "00000000-0000-4000-8000-00000000000b"
	cases := []struct {
		tool string
		args string
		auto bool
	}{
		{"rename_activity", `{"activity_id":"` + a + `","title":"Morning loop"}`, true},
		{"bulk_tag_activities", `{"tag_name":"Sample","mode":"add","prepared":true,"prepared_tag_id":"` + b + `","prepared_activity_ids":["` + a + `"]}`, true},
		{"bulk_tag_activities", `{"tag_name":"Sample","mode":"add","prepared":true,"prepared_tag_id":"` + b + `","prepared_activity_ids":["` + a + `","` + b + `"]}`, false},
		{"bulk_tag_activities", `{"tag_name":"Sample","mode":"add","prepared":true,"prepared_tag_id":"` + b + `","prepared_activity_ids":[]}`, false},
		{"bulk_tag_activities", `{"tag_name":"Sample","mode":"add","selection":{"days":7}}`, false},
		{"delete_tag", `{"tag_id":"` + a + `"}`, false},
		{"create_automation_rule", `{}`, false},
		{"start_recompute_activities", `{"activity_ids":["` + a + `"]}`, false},
	}
	for _, tc := range cases {
		tool, _ := reg.Get(tc.tool)
		d := decideRegistryWrite(t, tool, tc.args, agent.TrustAutoSingle)
		if d.Auto != tc.auto {
			t.Errorf("%s %s under auto_single = %+v, want auto %v", tc.tool, tc.args, d, tc.auto)
		}
		if !tc.auto && d.Reason != agent.AutoConfirmNotSingleObject {
			t.Errorf("%s %s asks for %q, want %q", tc.tool, tc.args, d.Reason, agent.AutoConfirmNotSingleObject)
		}
	}
	unclassified := &Tool{Name: "unclassified_write", Rights: rightsIn(agent.ScopePublic), Permission: PermissionWriteSafe}
	if d := decideRegistryWrite(t, unclassified, `{}`, agent.TrustAutoSingle); d.Auto {
		t.Fatalf("unclassified write under auto_single = %+v, want ask", d)
	}
}

// TestCreateGearWithDefaultPredicatesIsBroad: create_gear with default sport
// predicates makes the gear the default for future activities, so it asks
// under auto_single like update_gear_default_predicates; without them it is
// a single-object write.
func TestCreateGearWithDefaultPredicatesIsBroad(t *testing.T) {
	reg := NewRegistry()
	RegisterAll(reg)
	createGear, _ := reg.Get("create_gear")
	setDefaults, _ := reg.Get("update_gear_default_predicates")
	const plain = `{"name":"Sample bike","gear_type":"bike"}`
	const withDefaults = `{"name":"Sample bike","gear_type":"bike","applicable_sport_predicates":[{"sport_type":"cycling"}]}`
	const emptyDefaults = `{"name":"Sample bike","gear_type":"bike","applicable_sport_predicates":[]}`

	if d := decideRegistryWrite(t, createGear, plain, agent.TrustAutoSingle); !d.Auto {
		t.Fatalf("create_gear without predicates = %+v, want auto_single", d)
	}
	if d := decideRegistryWrite(t, createGear, emptyDefaults, agent.TrustAutoSingle); !d.Auto {
		t.Fatalf("create_gear with empty predicates = %+v, want auto_single", d)
	}
	if d := decideRegistryWrite(t, createGear, withDefaults, agent.TrustAutoSingle); d.Auto || d.Reason != agent.AutoConfirmNotSingleObject {
		t.Fatalf("create_gear with predicates = %+v, want ask (not_single_object)", d)
	}
	if d := decideRegistryWrite(t, setDefaults, `{}`, agent.TrustAutoSingle); d.Auto || d.Reason != agent.AutoConfirmNotSingleObject {
		t.Fatalf("update_gear_default_predicates = %+v, want ask (not_single_object)", d)
	}
	if got := createGear.WriteImpactFor(json.RawMessage(withDefaults)); !got.Broad {
		t.Fatalf("create_gear with predicates impact = %+v, want broad", got)
	}
	// auto_all runs broad writes within the object limit.
	if d := decideRegistryWrite(t, createGear, withDefaults, agent.TrustAutoAll); !d.Auto || d.Source != agent.ConfirmSourceAutoAll {
		t.Fatalf("create_gear with predicates under auto_all = %+v, want auto_all", d)
	}
}

func TestRegistryResultHasForeignText(t *testing.T) {
	reg := NewRegistry()
	RegisterAll(reg)
	cases := []struct {
		tool string
		args string
		want bool
	}{
		{"get_gear_documents", `{}`, true},
		{"query_activities", `{}`, false},
		{"resolve_entity", `{"entity_type":"gear"}`, false},
		{"resolve_entity", `{"entity_type":"segment"}`, true},
		{"update_gear_metadata", `{}`, false},
		{"no_such_tool", `{}`, true},
	}
	for _, tc := range cases {
		if got := RegistryResultHasForeignText(reg, tc.tool, json.RawMessage(tc.args)); got != tc.want {
			t.Errorf("RegistryResultHasForeignText(%s, %s) = %v, want %v", tc.tool, tc.args, got, tc.want)
		}
	}
}

type writeTrustRuntimeEnv struct {
	db        *database.DB
	userID    string
	sessionID string
	store     *agent.MemoryTrustStore
	runtime   *AgentToolRuntime
	writes    *int
}

func newWriteTrustRuntimeEnv(t *testing.T, confirm *agent.ConfirmationManager) writeTrustRuntimeEnv {
	t.Helper()
	db, userID := executionEnvelopeTestDB(t)
	if confirm == nil {
		confirm = agent.NewConfirmationManager(time.Minute)
	}
	writes := 0
	tool := testWriteTool("update_activity_title", func(context.Context, *WriteExecutionDeps, string, json.RawMessage) (any, error) {
		writes++
		return map[string]any{"updated": true}, nil
	})
	tool.Impact = Impact{Objects: ObjectsOne}
	reg := NewRegistry()
	reg.Register(tool)
	sessionID := uuid.NewString()
	store := agent.NewMemoryTrustStore()
	store.AddSession(userID, sessionID)
	return writeTrustRuntimeEnv{
		db:        db,
		userID:    userID,
		sessionID: sessionID,
		store:     store,
		runtime:   NewAgentToolRuntime(NewGateway(reg, actionDepsWithConfirm(db, userID, confirm))),
		writes:    &writes,
	}
}

func (env writeTrustRuntimeEnv) setLevel(t *testing.T, level agent.TrustLevel) {
	t.Helper()
	identity, err := agent.ModelIdentityFor(trustTestModel)
	if err != nil {
		t.Fatalf("ModelIdentityFor: %v", err)
	}
	if err := env.store.SetModelLevel(context.Background(), env.userID, identity, level); err != nil {
		t.Fatalf("SetModelLevel: %v", err)
	}
}

func (env writeTrustRuntimeEnv) request(toolCallID string, choiceStep bool) agent.ToolRuntimeRequest {
	return agent.ToolRuntimeRequest{
		UserID:     env.userID,
		SessionID:  env.sessionID,
		MessageID:  "msg-1",
		ToolCallID: toolCallID,
		ToolName:   "update_activity_title",
		Args:       json.RawMessage(`{"id":"a1"}`),
		ChoiceStep: choiceStep,
		WriteTrust: agent.NewWriteTrustTurn(env.store, env.userID, env.sessionID, trustTestModel),
	}
}

func auditRowSource(t *testing.T, db *database.DB, userID, sessionID, toolCallID string) (status string, source *string) {
	t.Helper()
	err := db.WithUserTx(context.Background(), userID, func(tx pgx.Tx) error {
		return tx.QueryRow(context.Background(), `
			SELECT result_status, confirmation_source FROM agent_audit_log
			WHERE user_id = $1 AND session_id = $2 AND tool_call_id = $3
		`, userID, sessionID, toolCallID).Scan(&status, &source)
	})
	if err != nil {
		t.Fatalf("read audit row: %v", err)
	}
	return status, source
}

func TestAgentRuntimeAutoConfirmsSingleWriteAndAuditsSource(t *testing.T) {
	env := newWriteTrustRuntimeEnv(t, nil)
	env.setLevel(t, agent.TrustAutoSingle)
	sink := &toolsCaptureSink{}

	res, err := env.runtime.Execute(context.Background(), env.request("call-auto", false), sink)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if *env.writes != 1 {
		t.Fatalf("writes = %d, want 1", *env.writes)
	}
	if res.Summary == "" {
		t.Fatal("result summary is empty")
	}
	if len(sink.events) != 1 {
		t.Fatalf("events = %+v, want exactly one auto-confirm event", sink.events)
	}
	evt := sink.events[0]
	if evt.Type != agent.EventToolAutoConfirmed || evt.ConfirmationSource != agent.ConfirmSourceAutoSingle ||
		evt.ToolCallID != "call-auto" || evt.Tool != "update_activity_title" || evt.ID != "msg-1" || evt.Summary == "" || evt.Preview == nil {
		t.Fatalf("auto-confirm event = %+v", evt)
	}
	raw, _ := json.Marshal(evt)
	var wire map[string]any
	_ = json.Unmarshal(raw, &wire)
	if wire["type"] != "chat.tool_auto_confirmed" || wire["confirmation_source"] != "auto_single" || wire["preview"] == nil {
		t.Fatalf("wire event = %s", raw)
	}
	status, source := auditRowSource(t, env.db, env.userID, env.sessionID, "call-auto")
	if status != string(ActionStatusExecuted) || source == nil || *source != agent.ConfirmSourceAutoSingle {
		t.Fatalf("audit = %s/%v, want executed/auto_single", status, source)
	}
}

func TestAgentRuntimeAutoConfirmStoresConfirmationSource(t *testing.T) {
	db, _ := executionEnvelopeTestDB(t)
	confirm := agent.NewConfirmationManagerWithPool(db.Pool, time.Minute)
	t.Cleanup(confirm.Close)
	env := newWriteTrustRuntimeEnv(t, confirm)
	env.setLevel(t, agent.TrustAutoAll)

	// The default instance cap lowers auto_all to auto_single.
	capped := &toolsCaptureSink{}
	if _, err := env.runtime.Execute(context.Background(), env.request("call-auto-capped", false), capped); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if len(capped.events) != 1 || capped.events[0].ConfirmationSource != agent.ConfirmSourceAutoSingle {
		t.Fatalf("capped events = %+v, want auto_single", capped.events)
	}

	env.store.SetMaxAutoConfirmSetting("auto_all")
	if _, err := env.runtime.Execute(context.Background(), env.request("call-auto-pg", false), &toolsCaptureSink{}); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	var source string
	if err := db.Pool.QueryRow(context.Background(), `
		SELECT COALESCE(source, '') FROM agent_confirmations WHERE session_id = $1 AND tool_call_id = $2
	`, env.sessionID, "call-auto-pg").Scan(&source); err != nil {
		t.Fatalf("read confirmation: %v", err)
	}
	if source != agent.ConfirmSourceAutoAll {
		t.Fatalf("agent_confirmations.source = %q, want auto_all", source)
	}
	if status, auditSource := auditRowSource(t, env.db, env.userID, env.sessionID, "call-auto-pg"); status != "executed" || auditSource == nil || *auditSource != agent.ConfirmSourceAutoAll {
		t.Fatalf("audit = %s/%v, want executed/auto_all", status, auditSource)
	}
}

// runAskingWrite runs a write that must ask, answers the confirmation with
// resp and returns the confirmation request event.
func runAskingWrite(t *testing.T, env writeTrustRuntimeEnv, req agent.ToolRuntimeRequest, resp *agent.ConfirmResponse) agent.SSEEvent {
	t.Helper()
	sink := &toolsCaptureSink{eventsCh: make(chan agent.SSEEvent, 4)}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := env.runtime.Execute(ctx, req, sink)
		done <- err
	}()
	var evt agent.SSEEvent
	select {
	case evt = <-sink.eventsCh:
	case err := <-done:
		t.Fatalf("Execute returned before asking: %v", err)
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for confirmation request")
	}
	if evt.Type != agent.EventToolConfirmRequest {
		t.Fatalf("first event = %+v, want confirmation request", evt)
	}
	if resp == nil {
		cancel()
	} else if !env.runtime.Deps.Confirm.Resolve(req.SessionID, req.ToolCallID, *resp) {
		t.Fatal("Resolve returned false")
	}
	select {
	case err := <-done:
		t.Logf("Execute returned: %v", err)
	case <-time.After(2 * time.Second):
		t.Fatal("Execute did not return")
	}
	return evt
}

func TestAgentRuntimeAskPathsAuditTheirSource(t *testing.T) {
	cases := []struct {
		name       string
		level      agent.TrustLevel
		choiceStep bool
		resp       *agent.ConfirmResponse
		wantReason string
		wantStatus string
		wantSource string
		wantWrites int
	}{
		{"user confirms", agent.TrustAsk, false, &agent.ConfirmResponse{Confirmed: true, Source: "user"}, agent.AutoConfirmModelNotTrusted, "executed", agent.ConfirmSourceUser, 1},
		{"user declines", agent.TrustAsk, false, &agent.ConfirmResponse{Confirmed: false, Source: "user"}, agent.AutoConfirmModelNotTrusted, "declined", agent.ConfirmSourceDeclined, 0},
		{"timeout", agent.TrustAsk, false, &agent.ConfirmResponse{Confirmed: false, Source: "timeout"}, agent.AutoConfirmModelNotTrusted, "timeout", agent.ConfirmSourceTimeout, 0},
		{"cancelled turn", agent.TrustAsk, false, nil, agent.AutoConfirmModelNotTrusted, "declined", agent.ConfirmSourceCancelled, 0},
		{"choice step asks under auto_all", agent.TrustAutoAll, true, &agent.ConfirmResponse{Confirmed: true, Source: "user"}, agent.AutoConfirmChoiceStep, "executed", agent.ConfirmSourceUser, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newWriteTrustRuntimeEnv(t, nil)
			env.setLevel(t, tc.level)
			callID := "call-" + uuid.NewString()[:8]
			evt := runAskingWrite(t, env, env.request(callID, tc.choiceStep), tc.resp)
			if evt.AutoConfirmReason != tc.wantReason {
				t.Fatalf("auto_confirm_reason = %q, want %q", evt.AutoConfirmReason, tc.wantReason)
			}
			status, source := auditRowSource(t, env.db, env.userID, env.sessionID, callID)
			if status != tc.wantStatus || source == nil || *source != tc.wantSource {
				t.Fatalf("audit = %s/%v, want %s/%s", status, source, tc.wantStatus, tc.wantSource)
			}
			if *env.writes != tc.wantWrites {
				t.Fatalf("writes = %d, want %d", *env.writes, tc.wantWrites)
			}
		})
	}
}

func TestAgentRuntimeConfirmRequestOffersSessionGrantForSingleWrites(t *testing.T) {
	env := newWriteTrustRuntimeEnv(t, nil)
	evt := runAskingWrite(t, env, env.request("call-offer", false), &agent.ConfirmResponse{Confirmed: false, Source: "user"})
	if !evt.SessionAutoConfirmOffer {
		t.Fatalf("confirm request = %+v, want session grant offer for a single write", evt)
	}
	identity, err := agent.ModelIdentityFor(trustTestModel)
	if err != nil {
		t.Fatalf("ModelIdentityFor: %v", err)
	}
	if evt.ModelIdentityHash != identity.Hash {
		t.Fatalf("model_identity_hash = %q, want the turn's model %q", evt.ModelIdentityHash, identity.Hash)
	}
	raw, _ := json.Marshal(evt)
	var wire map[string]any
	_ = json.Unmarshal(raw, &wire)
	if wire["model_identity_hash"] != identity.Hash {
		t.Fatalf("wire event = %s, want model_identity_hash", raw)
	}
	env.store.SetMaxAutoConfirmSetting("ask")
	evt = runAskingWrite(t, env, env.request("call-no-offer", false), &agent.ConfirmResponse{Confirmed: false, Source: "user"})
	if evt.SessionAutoConfirmOffer {
		t.Fatal("session grant offered although the instance cap is ask")
	}
}

// TestAgentRuntimeConfirmRequestOmitsUnknownModelIdentity: without a trust
// turn or with a model whose identity cannot be derived, the confirmation
// request names no model and offers no session grant.
func TestAgentRuntimeConfirmRequestOmitsUnknownModelIdentity(t *testing.T) {
	env := newWriteTrustRuntimeEnv(t, nil)
	noTurn := env.request("call-no-turn", false)
	noTurn.WriteTrust = nil
	invalid := env.request("call-no-identity", false)
	invalid.WriteTrust = agent.NewWriteTrustTurn(env.store, env.userID, env.sessionID, agent.LLMConfig{Model: "model-a"})
	for _, req := range []agent.ToolRuntimeRequest{noTurn, invalid} {
		evt := runAskingWrite(t, env, req, &agent.ConfirmResponse{Confirmed: false, Source: "user"})
		if evt.ModelIdentityHash != "" || evt.SessionAutoConfirmOffer || evt.AutoConfirmReason != agent.AutoConfirmUnavailable {
			t.Fatalf("%s: confirm request = %+v, want no model hash and no offer", req.ToolCallID, evt)
		}
		raw, _ := json.Marshal(evt)
		var wire map[string]any
		_ = json.Unmarshal(raw, &wire)
		if _, ok := wire["model_identity_hash"]; ok {
			t.Fatalf("%s: wire event = %s, want no model_identity_hash", req.ToolCallID, raw)
		}
	}
}

func TestAgentRuntimeSessionGrantAutoConfirmsWithSessionSource(t *testing.T) {
	env := newWriteTrustRuntimeEnv(t, nil)
	identity, _ := agent.ModelIdentityFor(trustTestModel)
	if err := env.store.SetSessionAutoConfirm(context.Background(), env.userID, env.sessionID, identity.Hash); err != nil {
		t.Fatalf("SetSessionAutoConfirm: %v", err)
	}
	sink := &toolsCaptureSink{}
	if _, err := env.runtime.Execute(context.Background(), env.request("call-session", false), sink); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if len(sink.events) != 1 || sink.events[0].ConfirmationSource != agent.ConfirmSourceAutoSession {
		t.Fatalf("events = %+v, want one auto_session confirmation", sink.events)
	}
	if _, source := auditRowSource(t, env.db, env.userID, env.sessionID, "call-session"); source == nil || *source != agent.ConfirmSourceAutoSession {
		t.Fatalf("audit source = %v, want auto_session", source)
	}
}

// TestAgentRuntimeAsksForBroadCallUnderAutoSingle: a write that acts broadly
// for these arguments asks under auto_single through the prepared action.
func TestAgentRuntimeAsksForBroadCallUnderAutoSingle(t *testing.T) {
	env := newWriteTrustRuntimeEnv(t, nil)
	env.setLevel(t, agent.TrustAutoSingle)
	tool, _ := env.runtime.Registry.Get("update_activity_title")
	tool.Impact.BroadWhen = func(json.RawMessage) bool { return true }
	evt := runAskingWrite(t, env, env.request("call-broad", false), &agent.ConfirmResponse{Confirmed: false, Source: "user"})
	if evt.AutoConfirmReason != agent.AutoConfirmNotSingleObject || evt.SessionAutoConfirmOffer {
		t.Fatalf("confirm request = %+v, want ask (not_single_object) without session grant offer", evt)
	}
	if *env.writes != 0 {
		t.Fatalf("writes = %d, want 0", *env.writes)
	}
}

// Exercise the prepared impact rather than deriving sensitivity from the
// request. A condition-only edit can retain a stored sensitive action.
func TestPreparedRuleWriteTrust(t *testing.T) {
	ctx := t.Context()
	pool := testdb.Open(t)
	owner := insertActivityToolUser(t, pool)
	db := &database.DB{Pool: pool}
	const sensitive = `[{"action":"set_field","params":{"field":"hide_map","value":true}}]`
	const ordinary = `[{"action":"set_indoor","params":{"indoor":true}}]`
	const conditions = `[{"field":"has_gps","op":"eq","value":true}]`
	rule, err := db.CreateRule(ctx, owner, &model.AutomationRuleCreate{Name: "Visibility", Conditions: json.RawMessage(conditions), Actions: json.RawMessage(sensitive), TriggerEvent: "on_import", Priority: 9, StopOnMatch: true})
	if err != nil {
		t.Fatal(err)
	}
	insertActivityToolActivity(t, pool, owner, "Run")
	insertActivityToolActivity(t, pool, insertActivityToolUser(t, pool), "Other run")
	store := agent.NewMemoryTrustStore()
	session := uuid.NewString()
	store.AddSession(owner, session)
	store.SetMaxAutoConfirmSetting("auto_all")
	identity, err := agent.ModelIdentityFor(trustTestModel)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetModelLevel(ctx, owner, identity, agent.TrustAutoAll); err != nil {
		t.Fatal(err)
	}
	id := `"rule_id":"` + rule.ID + `"`
	for _, tc := range []struct {
		name, tool, args     string
		manual, auto, active bool
	}{
		{"create", "create_automation_rule", `{"name":"New","is_active":false,"conditions":` + conditions + `,"actions":` + sensitive + `}`, true, false, false},
		{"ordinary", "create_automation_rule", `{"name":"New","conditions":` + conditions + `,"actions":` + ordinary + `}`, false, true, true},
		{"condition edit", "update_automation_rule", `{` + id + `,"fields":{"conditions":[{"field":"has_gps","op":"eq","value":false}]}}`, true, false, true},
		{"remove sensitive action", "update_automation_rule", `{` + id + `,"fields":{"actions":` + ordinary + `}}`, false, true, true},
		{"enable", "enable_automation_rule", `{` + id + `}`, true, false, true},
		{"disable", "disable_automation_rule", `{` + id + `}`, false, true, false},
		{"delete", "delete_automation_rule", `{` + id + `}`, false, true, true},
		{"apply", "apply_automation_rule_retroactively", `{` + id + `,"sport_type":"running","from":"2000-01-01"}`, false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := ruleWriteEnvelope(t, pool, owner, tc.tool)
			e.Deps.Readonly = testdb.OpenReadonly(t)
			req := ConfirmableActionRequest{UserID: owner, SessionID: session, ToolCallID: uuid.NewString(), ToolName: tc.tool, Args: json.RawMessage(tc.args)}
			first, err := e.PrepareAction(ctx, req)
			if err != nil {
				t.Fatal(err)
			}
			retry, err := e.PrepareAction(ctx, req)
			if err != nil || retry.ActionID != first.ActionID || retry.Impact != first.Impact {
				t.Fatalf("pending retry: %+v, %v", retry, err)
			}
			turn := agent.NewWriteTrustTurn(store, owner, session, trustTestModel)
			decision := DecideWriteTrust(ctx, agent.ToolRuntimeRequest{WriteTrust: turn}, retry.Impact)
			if retry.Impact.RequireManualConfirm != tc.manual || decision.Auto != tc.auto || tc.manual && decision.Reason != agent.AutoConfirmSensitiveAction {
				t.Fatalf("impact=%+v decision=%+v", retry.Impact, decision)
			}
			if retry.Impact.Destructive != (tc.name == "delete") {
				t.Fatalf("destructive impact: %+v", retry.Impact)
			}
			p, ok := first.Preview.(*ruleConfirmationPreview)
			if !ok || p.Kind != "automation_rule" || p.Rule["is_active"] != tc.active || p.Rule["trigger_event"] != "on_import" || p.Rule["conditions"] == nil || p.Rule["actions"] == nil {
				t.Fatalf("preview = %+v", first.Preview)
			}
			if tc.tool != "create_automation_rule" && (p.Rule["priority"] != float64(9) || p.Rule["stop_on_match"] != true) {
				t.Fatalf("lost stored fields: %+v", p.Rule)
			}
			if (p.Changes != nil) != (tc.tool == "update_automation_rule") || p.Changes != nil && len(*p.Changes) != 1 {
				t.Fatalf("changes = %+v", p.Changes)
			}
			if tc.name == "condition edit" && (*p.Changes)[0].Field != "conditions" {
				t.Fatalf("changes = %+v", p.Changes)
			}
			if tc.name == "apply" && (p.Filter == nil || p.Filter.SportType != "running" || p.Filter.From != "2000-01-01" || p.ActivityCount == nil || *p.ActivityCount != 1 || !retry.Impact.Broad) {
				t.Fatalf("retroactive preview = %+v", p)
			}
		})
	}
}
