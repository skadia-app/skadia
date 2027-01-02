package tools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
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
		{"bulk_tag_activities", `{"tag_id":"` + b + `","tag_name":"Sample","mode":"add","activity_ids":["` + a + `"]}`, true},
		{"bulk_tag_activities", `{"tag_id":"` + b + `","tag_name":"Sample","mode":"add","activity_ids":["` + a + `","` + b + `"]}`, false},
		{"bulk_tag_activities", `{"tag_id":"` + b + `","tag_name":"Sample","mode":"add","activity_ids":[]}`, false},
		{"bulk_tag_activities", `{"tag_name":"Sample","mode":"add","selection_ref":"s1:1"}`, false},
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
	own := map[string]any{"gear": []map[string]any{{"name": "Road"}}}
	suggested := map[string]any{"gear": []map[string]any{{"name": "Road"}, {"name": "Offer", "review_status": "rejected"}}}
	cases := []struct {
		tool, args string
		result     any
		want       bool
	}{
		{"get_gear_documents", `{}`, nil, true},
		{"query_activities", `{}`, suggested, false},
		{"gear_list", `{}`, own, false},
		{"gear_list", `{}`, suggested, true},
		{"gear_list", `{}`, nil, false},
		{"gear_list", `{}`, func() {}, true},
		{"get_activity_detail", `{}`, map[string]any{"activity": map[string]any{"gear_name": "Offer", "gear_review_status": "pending_review"}}, true},
		{"resolve_entity", `{"entity_type":"gear"}`, own, false},
		{"resolve_entity", `{"entity_type":"gear"}`, suggested, true},
		{"resolve_entity", `{"entity_type":"segment"}`, own, true},
		{"update_gear_metadata", `{}`, suggested, false},
		{"no_such_tool", `{}`, own, true},
	}
	for _, tc := range cases {
		if got := RegistryResultHasForeignText(reg, tc.tool, json.RawMessage(tc.args), tc.result); got != tc.want {
			t.Errorf("RegistryResultHasForeignText(%s, %s) = %v, want %v", tc.tool, tc.args, got, tc.want)
		}
	}
	// A stored finding only narrows tools whose result decides.
	for _, tc := range []struct {
		tool, args             string
		withFinding, withoutIt bool
	}{
		{"gear_list", `{}`, false, true},
		{"resolve_entity", `{"entity_type":"gear"}`, false, true},
		{"query_activities", `{}`, false, false},
		{"get_gear_documents", `{}`, true, true},
		{"no_such_tool", `{}`, true, true},
	} {
		if got := RegistryStoredResultHasForeignText(reg, tc.tool, json.RawMessage(tc.args), true); got != tc.withFinding {
			t.Errorf("stored %s with a finding = %v", tc.tool, got)
		}
		if got := RegistryStoredResultHasForeignText(reg, tc.tool, json.RawMessage(tc.args), false); got != tc.withoutIt {
			t.Errorf("stored %s without a finding = %v", tc.tool, got)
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
	registerWorking(reg, tool)
	session, err := db.CreateSession(t.Context(), userID)
	if err != nil {
		t.Fatal(err)
	}
	sessionID := session.ID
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
	} else if resp.Source != agent.ConfirmSourceTimeout && !env.runtime.Deps.Confirm.ResolveChat(ctx, req.UserID, req.SessionID, agent.ChatAnswer{ConfirmationID: evt.ConfirmationID, ToolCallID: req.ToolCallID, Confirmed: resp.Confirmed}) {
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
			var manager *agent.ConfirmationManager
			if tc.wantSource == agent.ConfirmSourceTimeout {
				manager = agent.NewConfirmationManager(150 * time.Millisecond)
				defer manager.Close()
			}
			env := newWriteTrustRuntimeEnv(t, manager)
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
			req := ConfirmableActionRequest{Caller: CallerContext{Access: agent.Assistant()}, UserID: owner, SessionID: session, ToolCallID: uuid.NewString(), ToolName: tc.tool, Args: json.RawMessage(tc.args)}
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

func TestChatConfirmationSoleOwner(t *testing.T) {
	for _, shared := range []bool{false, true} {
		env := newWriteTrustRuntimeEnv(t, nil)
		other := env.runtime
		if shared {
			a := agent.NewConfirmationManagerWithPool(env.db.Pool, time.Minute)
			b := agent.NewConfirmationManagerWithPool(env.db.Pool, time.Minute)
			t.Cleanup(a.Close)
			t.Cleanup(b.Close)
			env.runtime.Deps.Confirm = a
			other = NewAgentToolRuntime(NewGateway(env.runtime.Registry, actionDepsWithConfirm(env.db, env.userID, b)))
		}
		ctx := t.Context()
		req := env.request("reuse", false)
		sink := &toolsCaptureSink{eventsCh: make(chan agent.SSEEvent, 4)}
		done := make(chan error, 1)
		go func() { _, err := env.runtime.Execute(ctx, req, sink); done <- err }()
		var event agent.SSEEvent
		select {
		case event = <-sink.eventsCh:
		case err := <-done:
			t.Fatalf("returned without confirmation: %v", err)
		case <-time.After(2 * time.Second):
			t.Fatal("no question")
		}
		if event.ConfirmationID == "" {
			t.Fatal("missing card ID")
		}
		second := &toolsCaptureSink{}
		retry, cancel := context.WithTimeout(ctx, time.Second)
		result, err := other.Execute(retry, req, second)
		cancel()
		if err != nil || len(second.events) > 0 || result.Outcome != agent.OutcomeUnknown || result.ReasonCode != "in_progress" || !strings.Contains(result.Summary, "pending") {
			t.Fatalf("retry: %+v %v", result, err)
		}
		if err := other.RecordDeclined(ctx, toExecutionRequest(req, AuditWrite), "cancelled"); err == nil {
			t.Fatal("another caller cancelled the chat")
		}
		if !other.Deps.Confirm.ResolveChat(ctx, env.userID, env.sessionID, agent.ChatAnswer{ToolCallID: req.ToolCallID, ConfirmationID: event.ConfirmationID, Confirmed: true}) {
			t.Fatal("resolution failed")
		}
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(4 * time.Second):
			t.Fatal("owner missed answer")
		}
		if *env.writes != 1 || len(sink.events) != 2 || sink.events[1].ConfirmationID != event.ConfirmationID {
			t.Fatal("wrong execution or delivery")
		}
	}
}

func TestChatConfirmationLostOwnerDoesNotExpireFromAuditTime(t *testing.T) {
	env := newWriteTrustRuntimeEnv(t, nil)
	ctx := t.Context()
	req := env.request("orphan", false)
	p, err := env.runtime.prepareAction(ctx, ConfirmableActionRequest{UserID: req.UserID, SessionID: req.SessionID, ToolName: req.ToolName, ToolCallID: req.ToolCallID, Args: req.Args, Caller: CallerContext{Access: agent.Assistant(), Transport: "internal_chat"}}, true)
	if err != nil {
		t.Fatal(err)
	}
	p.registration.Detach()
	id, err := parseActionID(p.ActionID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.db.Pool.Exec(ctx, `UPDATE agent_audit_log SET requested_at=now()-interval '1 hour',result_detail=NULL WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	env.runtime.Deps.Confirm = agent.NewConfirmationManager(time.Minute)
	defer env.runtime.Deps.Confirm.Close()
	status, err := env.runtime.GetActionStatus(ctx, p.ActionID, env.userID)
	if err != nil || status.Status != ActionStatusPending || !status.ExpiresAt.IsZero() {
		t.Fatalf("guessed expiry: %+v %v", status, err)
	}
	if _, err := env.runtime.ExecuteConfirmedAction(ctx, p.ActionID, env.userID); err == nil {
		t.Fatal("replayed orphan")
	}
}

func TestChatConfirmationSendFailure(t *testing.T) {
	for _, automatic := range []bool{false, true} {
		env := newWriteTrustRuntimeEnv(t, nil)
		failOn, source := agent.EventToolConfirmed, agent.ConfirmSourceUser
		if automatic {
			env.setLevel(t, agent.TrustAutoSingle)
			failOn, source = agent.EventToolAutoConfirmed, agent.ConfirmSourceAutoSingle
		}
		ctx := t.Context()
		req := env.request("broken", false)
		sink := &failingGuardrailSink{failOnType: failOn, onSend: func(e agent.SSEEvent) {
			if e.Type == agent.EventToolConfirmRequest {
				env.runtime.Deps.Confirm.ResolveChat(ctx, env.userID, env.sessionID, agent.ChatAnswer{ConfirmationID: e.ConfirmationID, ToolCallID: e.ToolCallID, Confirmed: true})
			}
		}}
		if _, err := env.runtime.Execute(ctx, req, sink); err == nil || *env.writes != 0 {
			t.Fatal("executed after output failure")
		}
		status, src := auditRowSource(t, env.db, env.userID, env.sessionID, req.ToolCallID)
		if status != "error" || src == nil || *src != source {
			t.Fatalf("lost confirmed decision: %s %v", status, src)
		}
	}
}

func TestChatConfirmationDeclineBeforeSendFailure(t *testing.T) {
	for _, shared := range []bool{false, true} {
		env := newWriteTrustRuntimeEnv(t, nil)
		ctx := t.Context()
		resolver := env.runtime.Deps.Confirm
		if shared {
			// Suppress notification and polling reads. The cancellation
			// must retain the decision it sees under the row lock.
			pool := testdb.OpenFailing(t, "FROM unnest($1::uuid[],$2::text[])")
			env.runtime.Deps.Confirm = agent.NewConfirmationManagerWithPool(pool, time.Minute)
			resolver = agent.NewConfirmationManagerWithPool(env.db.Pool, time.Minute)
			t.Cleanup(resolver.Close)
		}
		t.Cleanup(env.runtime.Deps.Confirm.Close)
		req := env.request("decline-on-send", false)
		sink := &failingGuardrailSink{failOnType: agent.EventToolConfirmRequest, onSend: func(e agent.SSEEvent) {
			answer := agent.ChatAnswer{ToolCallID: e.ToolCallID, ConfirmationID: e.ConfirmationID, Confirmed: false}
			if !resolver.ResolveChat(ctx, req.UserID, req.SessionID, answer) {
				t.Error("decline failed")
			}
		}}
		_, err := env.runtime.Execute(ctx, req, sink)
		status, source := auditRowSource(t, env.db, req.UserID, req.SessionID, req.ToolCallID)
		if err == nil || *env.writes != 0 || status != "declined" || source == nil || *source != agent.ConfirmSourceDeclined {
			t.Errorf("shared=%t: err=%v writes=%d audit=%s/%v", shared, err, *env.writes, status, source)
		}
	}
}

func TestChatConfirmationCancellationAuditFailure(t *testing.T) {
	for _, persistent := range []bool{false, true} {
		env := newWriteTrustRuntimeEnv(t, nil)
		ctx := t.Context()
		env.setLevel(t, agent.TrustAutoSingle)
		manager := agent.NewConfirmationManagerWithPool(env.db.Pool, time.Minute)
		t.Cleanup(manager.Close)
		env.runtime.Deps.Confirm = manager
		const update = "UPDATE agent_audit_log"
		once := &testdb.FailStatement{Match: func(sql string, _ []any) bool { return strings.Contains(sql, update) }}
		cfg := env.db.Pool.Config()
		cfg.ConnConfig.Tracer = once
		if persistent {
			cfg.ConnConfig.Tracer = testdb.FailQueries(update)
		}
		pool, err := pgxpool.NewWithConfig(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(pool.Close)
		env.runtime.Deps.Audit = agent.NewAuditWriter(&database.DB{Pool: pool})
		req := env.request("cancel-audit", false)
		sink := &failingGuardrailSink{failOnType: agent.EventToolAutoConfirmed}
		_, err = env.runtime.Execute(ctx, req, sink)
		if err == nil || !strings.Contains(err.Error(), "sse broken pipe") || *env.writes != 0 {
			t.Fatalf("send failure: %v, writes=%d", err, *env.writes)
		}
		status, source := auditRowSource(t, env.db, req.UserID, req.SessionID, req.ToolCallID)
		if persistent {
			if !errors.Is(err, context.Canceled) || status != "pending" || source != nil {
				t.Fatalf("lost audit failure: %v, status=%s source=%v", err, status, source)
			}
		} else {
			once.Require(t)
			if status != "error" || source == nil || *source != agent.ConfirmSourceAutoSingle {
				t.Fatalf("audit retry: status=%s source=%v", status, source)
			}
		}
		var revoked bool
		err = env.db.Pool.QueryRow(ctx, `
			SELECT status='cancelled' AND source=$4 AND metadata->>'confirmed'='true'
				AND args='{}'::jsonb AND consumed_at IS NULL
			FROM agent_confirmations WHERE user_id=$1 AND session_id=$2 AND tool_call_id=$3`,
			req.UserID, req.SessionID, req.ToolCallID, agent.ConfirmSourceAutoSingle).Scan(&revoked)
		if err != nil || !revoked {
			t.Fatalf("lost decision or retained approval: %v", err)
		}
	}
}

func TestChatConfirmationExactArguments(t *testing.T) {
	a := json.RawMessage(`{"items":[1.0,12e-1,9007199254740993]}`)
	if !jsonEqualRaw(auditArgsJSON(a), json.RawMessage(`{"items":[1,1.20,9007199254740993]}`)) || jsonEqualRaw(auditArgsJSON(a), json.RawMessage(`{"items":[1,1.2,9007199254740992]}`)) {
		t.Fatal("audit changed numeric identity")
	}
}

func TestChatConfirmationAutoFallback(t *testing.T) {
	ctx := t.Context()
	manager := agent.NewConfirmationManager(time.Minute)
	defer manager.Close()
	owner, err := manager.RegisterChat(ctx, agent.PendingConfirm{UserID: "user", SessionID: "session", ToolCallID: "call", ActionID: "action", Tool: "tool"})
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Detach()
	sink := &guardrailCaptureSink{onSend: func(e agent.SSEEvent) {
		if e.Type == agent.EventToolConfirmRequest {
			if e.ConfirmationID != owner.ID() || e.AutoConfirmReason != agent.AutoConfirmUnavailable || !e.ExpiresAt.Equal(owner.ExpiresAt()) {
				t.Error("fallback replaced registration")
			}
			manager.ResolveChat(ctx, "user", "session", agent.ChatAnswer{ToolCallID: "call", ConfirmationID: e.ConfirmationID, Confirmed: true})
		}
	}}
	decision := agent.AutoConfirmDecision{Auto: true, Source: "invalid"}
	resp, err := requestWriteDecision(ctx, ctx, sink, owner, agent.SSEEvent{ToolCallID: "call", Tool: "tool"}, decision, nil)
	if err != nil || !resp.Confirmed || resp.Source != agent.ConfirmSourceUser {
		t.Fatalf("manual fallback: %+v %v", resp, err)
	}
	if _, err := requestWriteDecision(ctx, ctx, sink, owner, agent.SSEEvent{}, decision, nil); err != errDecisionUnknown {
		t.Fatal("asked again after resolution")
	}
}

func TestChatConfirmationCancelBeforeExecution(t *testing.T) {
	for _, mode := range []string{"disconnect", "deadline-local", "deadline-shared"} {
		t.Run(mode, func(t *testing.T) { checkBlockedExecution(t, mode) })
	}
}

func checkBlockedExecution(t *testing.T, mode string) {
	env := newWriteTrustRuntimeEnv(t, nil)
	if mode != "disconnect" {
		const ttl = 700 * time.Millisecond
		if mode == "deadline-local" {
			env.runtime.Deps.Confirm = agent.NewConfirmationManager(ttl)
		} else {
			env.runtime.Deps.Confirm = agent.NewConfirmationManagerWithPool(env.db.Pool, ttl)
		}
	}
	defer env.runtime.Deps.Confirm.Close()
	req := env.request("waiting", false)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	for range cap(actionSlots) {
		actionSlots <- struct{}{}
	}
	defer func() {
		for range cap(actionSlots) {
			<-actionSlots
		}
	}()
	sink := &toolsCaptureSink{eventsCh: make(chan agent.SSEEvent, 2)}
	done := make(chan error, 1)
	go func() { _, err := env.runtime.Execute(ctx, req, sink); done <- err }()
	select {
	case event := <-sink.eventsCh:
		if !env.runtime.Deps.Confirm.ResolveChat(ctx, req.UserID, req.SessionID, agent.ChatAnswer{ToolCallID: req.ToolCallID, ConfirmationID: event.ConfirmationID, Confirmed: true}) {
			t.Fatal("missing registration")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no question")
	}
	select {
	case <-sink.eventsCh:
	case <-time.After(2 * time.Second):
		t.Fatal("no decision")
	}
	if mode == "disconnect" {
		cancel()
	}
	select {
	case err := <-done:
		if err == nil || *env.writes != 0 {
			t.Fatal("executed after cancellation")
		}
	case <-time.After(3 * time.Second):
		cancel()
		select {
		case err := <-done:
			t.Fatalf("slot wait exceeded the registration deadline: %v", err)
		case <-time.After(6 * time.Second):
			t.Fatal("slot wait outlived cancellation and cleanup")
		}
	}
	status, source := auditRowSource(t, env.db, req.UserID, req.SessionID, req.ToolCallID)
	if status != "error" || source == nil || *source != agent.ConfirmSourceUser {
		t.Fatalf("missing audit completion: %s %v", status, source)
	}
}

func TestChatConfirmationRetryBeforeRegistration(t *testing.T) {
	env := newWriteTrustRuntimeEnv(t, nil)
	ctx := t.Context()
	req := env.request("reserved", false)
	row := auditRowFromAction(ConfirmableActionRequest{Caller: CallerContext{Access: agent.Assistant()}, UserID: req.UserID, SessionID: req.SessionID, ToolCallID: req.ToolCallID, Args: req.Args}, req.ToolName)
	row.ResultDetail = json.RawMessage(`{"interactive":true,"caller":{"transport":"internal_chat"}}`)
	if claimed, _, err := env.runtime.audit().ClaimPendingChecked(ctx, row, nil); err != nil || !claimed {
		t.Fatalf("claim: %v", err)
	}
	sink := &toolsCaptureSink{}
	if _, err := env.runtime.Execute(ctx, req, sink); !errors.Is(err, agent.ErrConfirmationConflict) || len(sink.events) > 0 || *env.writes != 0 {
		t.Fatalf("retry without registration: %v", err)
	}
}
