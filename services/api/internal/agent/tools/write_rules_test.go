package tools

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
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

func TestWriteRuleToolsMetadata(t *testing.T) {
	reg := NewRegistry()
	RegisterRuleWriteTools(reg)
	for _, name := range []string{"create_automation_rule", "update_automation_rule", "delete_automation_rule", "enable_automation_rule", "disable_automation_rule"} {
		tool := reg.tools[name]
		if tool == nil {
			t.Fatalf("write tool %q was not registered", name)
		}
		wantPermission := PermissionWriteSafe
		if name == "delete_automation_rule" {
			wantPermission = PermissionWriteDestructive
		}
		if tool.Permission != wantPermission || !tool.RequiresConfirmation || !tool.IsUserOwned {
			t.Fatalf("unexpected write metadata for %s: %#v", name, tool)
		}
	}
	if err := reg.ValidateSchemas(); err != nil {
		t.Fatalf("rule tool schemas must validate: %v", err)
	}
}

func TestCreateAutomationRuleWriteToolCreatesRule(t *testing.T) {
	pool := testdb.Open(t)
	userID := insertActivityToolUser(t, pool)
	tagID := insertActivityToolTag(t, pool, userID, "Favorit")
	envelope := ruleWriteEnvelope(t, pool, userID, "create_automation_rule")
	sessionID := uuid.NewString()
	args := []byte(`{"name":"Favoritenregel","trigger_event":"on_import","conditions":[{"field":"has_gps","op":"eq","value":true}],"actions":[{"action":"add_tag","params":{"tag_id":"` + tagID + `"}}]}`)

	prepared, err := envelope.PrepareConfirmation(context.Background(), ToolExecutionRequest{
		Access: agent.Assistant(),
		UserID: userID, SessionID: sessionID, ToolCallID: "call-create-rule", ToolName: "create_automation_rule", Args: args,
	})
	if err != nil {
		t.Fatalf("PrepareConfirmation: %v", err)
	}
	if !strings.Contains(prepared.Summary, "on_import") {
		t.Fatalf("summary = %q, want trigger event", prepared.Summary)
	}
	confirmEnvelopeTool(t, envelope, sessionID, "call-create-rule")
	result, err := envelope.ExecuteConfirmed(context.Background(), ToolExecutionRequest{
		Access: agent.Assistant(),
		UserID: userID, SessionID: sessionID, ToolCallID: "call-create-rule", ToolName: "create_automation_rule", Args: args,
	})
	if err != nil {
		t.Fatalf("ExecuteConfirmed: %v", err)
	}
	ruleID := result.(map[string]any)["rule_id"].(string)
	var name, triggerEvent string
	var actions json.RawMessage
	if err := pool.QueryRow(context.Background(),
		`SELECT name, trigger_event, actions FROM automation_rules WHERE id = $1 AND user_id = $2`,
		ruleID, userID,
	).Scan(&name, &triggerEvent, &actions); err != nil {
		t.Fatalf("select rule: %v", err)
	}
	if name != "Favoritenregel" || triggerEvent != "on_import" || !strings.Contains(string(actions), tagID) {
		t.Fatalf("unexpected rule row: name=%q trigger=%q actions=%s", name, triggerEvent, actions)
	}
}

func TestCreateAutomationRuleWriteToolRejectsDescriptionAndUnknownAction(t *testing.T) {
	pool := testdb.Open(t)
	userID := insertActivityToolUser(t, pool)
	envelope := ruleWriteEnvelope(t, pool, userID, "create_automation_rule")

	_, err := envelope.PrepareConfirmation(context.Background(), ToolExecutionRequest{
		Access: agent.Assistant(),
		UserID: userID, SessionID: uuid.NewString(), ToolCallID: "call-rule-description", ToolName: "create_automation_rule", Args: []byte(`{"name":"Bad","description":"nope","trigger_event":"on_import","conditions":[],"actions":[]}`),
	})
	if err == nil {
		t.Fatal("PrepareConfirmation accepted unsupported description field")
	}

	_, err = envelope.PrepareConfirmation(context.Background(), ToolExecutionRequest{
		Access: agent.Assistant(),
		UserID: userID, SessionID: uuid.NewString(), ToolCallID: "call-rule-action", ToolName: "create_automation_rule", Args: []byte(`{"name":"Bad","trigger_event":"on_import","conditions":[],"actions":[{"action":"teleport","params":{}}]}`),
	})
	if err == nil {
		t.Fatal("PrepareConfirmation accepted unknown action")
	}
}

func TestCreateAutomationRuleWriteToolRejectsMalformedAgentArgs(t *testing.T) {
	pool := testdb.Open(t)
	userID := insertActivityToolUser(t, pool)
	envelope := ruleWriteEnvelope(t, pool, userID, "create_automation_rule")

	for name, args := range map[string][]byte{
		"missing action name":    []byte(`{"name":"Bad","trigger_event":"on_import","conditions":[],"actions":[{"params":{"tag_id":"` + uuid.NewString() + `"}}]}`),
		"object condition value": []byte(`{"name":"Bad","trigger_event":"on_import","conditions":[{"field":"distance_m","op":"gte","value":{"distance_m":21097}}],"actions":[{"action":"add_tag","params":{"tag_id":"` + uuid.NewString() + `"}}]}`),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := envelope.PrepareConfirmation(context.Background(), ToolExecutionRequest{
				Access: agent.Assistant(),
				UserID: userID, SessionID: uuid.NewString(), ToolCallID: "call-rule-malformed", ToolName: "create_automation_rule", Args: args,
			})
			if err == nil {
				t.Fatal("PrepareConfirmation accepted malformed agent args")
			}
		})
	}
}

func TestUpdateAutomationRuleWriteToolUpdatesActiveAndRejectsDescription(t *testing.T) {
	pool := testdb.Open(t)
	userID := insertActivityToolUser(t, pool)
	db := &database.DB{Pool: pool}
	rule := insertAutomationRuleToolRule(t, db, userID, "Alt")
	envelope := ruleWriteEnvelope(t, pool, userID, "update_automation_rule")
	sessionID := uuid.NewString()

	bad := []byte(`{"rule_id":"` + rule.ID + `","fields":{"description":"nope"}}`)
	if _, err := envelope.PrepareConfirmation(context.Background(), ToolExecutionRequest{
		Access: agent.Assistant(),
		UserID: userID, SessionID: uuid.NewString(), ToolCallID: "call-update-rule-description", ToolName: "update_automation_rule", Args: bad,
	}); err == nil {
		t.Fatal("PrepareConfirmation accepted unsupported description field")
	}

	args := []byte(`{"rule_id":"` + rule.ID + `","fields":{"name":"Neu","is_active":false}}`)
	if _, err := envelope.PrepareConfirmation(context.Background(), ToolExecutionRequest{
		Access: agent.Assistant(),
		UserID: userID, SessionID: sessionID, ToolCallID: "call-update-rule", ToolName: "update_automation_rule", Args: args,
	}); err != nil {
		t.Fatalf("PrepareConfirmation: %v", err)
	}
	confirmEnvelopeTool(t, envelope, sessionID, "call-update-rule")
	if _, err := envelope.ExecuteConfirmed(context.Background(), ToolExecutionRequest{
		Access: agent.Assistant(),
		UserID: userID, SessionID: sessionID, ToolCallID: "call-update-rule", ToolName: "update_automation_rule", Args: args,
	}); err != nil {
		t.Fatalf("ExecuteConfirmed: %v", err)
	}
	var name string
	var active bool
	if err := pool.QueryRow(context.Background(), `SELECT name, is_active FROM automation_rules WHERE id = $1`, rule.ID).Scan(&name, &active); err != nil {
		t.Fatalf("select rule: %v", err)
	}
	if name != "Neu" || active {
		t.Fatalf("rule = (%q, active=%v), want Neu false", name, active)
	}
}

func TestAutomationRuleWriteToolsRejectCrossUserAndToggle(t *testing.T) {
	pool := testdb.Open(t)
	userA := insertActivityToolUser(t, pool)
	userB := insertActivityToolUser(t, pool)
	db := &database.DB{Pool: pool}
	ruleB := insertAutomationRuleToolRule(t, db, userB, "Fremd")
	envelopeA := ruleWriteEnvelope(t, pool, userA, "update_automation_rule")

	_, err := envelopeA.PrepareConfirmation(context.Background(), ToolExecutionRequest{
		Access: agent.Assistant(),
		UserID: userA, SessionID: uuid.NewString(), ToolCallID: "call-cross-rule", ToolName: "update_automation_rule", Args: []byte(`{"rule_id":"` + ruleB.ID + `","fields":{"name":"Nope"}}`),
	})
	if err == nil || !strings.Contains(err.Error(), "FORBIDDEN") {
		t.Fatalf("PrepareConfirmation err = %v, want FORBIDDEN", err)
	}

	ruleA := insertAutomationRuleToolRule(t, db, userA, "Toggle")
	envelopeToggle := ruleWriteEnvelope(t, pool, userA, "disable_automation_rule", "enable_automation_rule")
	disableArgs := []byte(`{"rule_id":"` + ruleA.ID + `"}`)
	sessionID := uuid.NewString()
	if _, err := envelopeToggle.PrepareConfirmation(context.Background(), ToolExecutionRequest{
		Access: agent.Assistant(),
		UserID: userA, SessionID: sessionID, ToolCallID: "call-disable-rule", ToolName: "disable_automation_rule", Args: disableArgs,
	}); err != nil {
		t.Fatalf("PrepareConfirmation disable: %v", err)
	}
	confirmEnvelopeTool(t, envelopeToggle, sessionID, "call-disable-rule")
	if _, err := envelopeToggle.ExecuteConfirmed(context.Background(), ToolExecutionRequest{
		Access: agent.Assistant(),
		UserID: userA, SessionID: sessionID, ToolCallID: "call-disable-rule", ToolName: "disable_automation_rule", Args: disableArgs,
	}); err != nil {
		t.Fatalf("ExecuteConfirmed disable: %v", err)
	}
	var active bool
	if err := pool.QueryRow(context.Background(), `SELECT is_active FROM automation_rules WHERE id = $1`, ruleA.ID).Scan(&active); err != nil {
		t.Fatalf("select disabled: %v", err)
	}
	if active {
		t.Fatal("disable_automation_rule left rule active")
	}
}

func TestAutomationRuleTriggerEventAllowlistMatchesConstraint(t *testing.T) {
	pool := testdb.Open(t)
	var definition string
	if err := pool.QueryRow(context.Background(), `
		SELECT pg_get_constraintdef(oid)
		FROM pg_constraint
		WHERE conrelid = 'automation_rules'::regclass AND conname = 'chk_trigger_event'`,
	).Scan(&definition); err != nil {
		t.Fatalf("query chk_trigger_event: %v", err)
	}
	for event := range automationTriggerEvents {
		if !strings.Contains(definition, event) {
			t.Fatalf("trigger event %q missing from DB constraint %s", event, definition)
		}
	}
}

func insertAutomationRuleToolRule(t *testing.T, db *database.DB, userID, name string) *model.AutomationRule {
	t.Helper()
	rule, err := db.CreateRule(context.Background(), userID, &model.AutomationRuleCreate{
		Name:         name,
		Conditions:   json.RawMessage(`[{"field":"has_gps","op":"eq","value":true}]`),
		Actions:      json.RawMessage(`[{"action":"set_indoor","params":{"indoor":false}}]`),
		TriggerEvent: "on_import",
	})
	if err != nil {
		t.Fatalf("CreateRule: %v", err)
	}
	return rule
}

func ruleWriteEnvelope(t *testing.T, pool *pgxpool.Pool, userID string, allowedTools ...string) *ExecutionEnvelope {
	t.Helper()
	db := &database.DB{Pool: pool}
	reg := NewRegistry()
	registerWorking(reg, ApplyAutomationRuleRetroactivelyTool())
	for _, tool := range WriteRuleTools() {
		registerWorking(reg, tool)
	}
	return NewExecutionEnvelope(reg, &Deps{
		DB:       db,
		Readonly: testdb.OpenReadonly(t),
		Audit:    agent.NewAuditWriter(db),
		Confirm:  agent.NewConfirmationManager(5 * time.Minute),
		Access:   grantedAccess(allowedTools...),
	})
}

// run_task is a known action in the allowlist and in both tool schemas,
// which describe its schedule_id as an id the user provides.
func TestAutomationRuleToolsOfferRunTask(t *testing.T) {
	if _, ok := automationActionNames["run_task"]; !ok {
		t.Fatal("run_task missing from automationActionNames")
	}
	for name, schema := range map[string]json.RawMessage{"create": createAutomationRuleInputSchema, "update": updateAutomationRuleInputSchema} {
		var decoded struct {
			Defs struct {
				Action struct {
					Properties struct {
						Action struct {
							Enum []string `json:"enum"`
						} `json:"action"`
						Params struct {
							Properties struct {
								ScheduleID struct {
									Description string `json:"description"`
								} `json:"schedule_id"`
							} `json:"properties"`
						} `json:"params"`
					} `json:"properties"`
				} `json:"action"`
			} `json:"$defs"`
		}
		if err := json.Unmarshal(schema, &decoded); err != nil {
			t.Fatalf("%s schema: %v", name, err)
		}
		enum := decoded.Defs.Action.Properties.Action.Enum
		if !slices.Contains(enum, "run_task") || len(enum) != len(automationActionNames) {
			t.Fatalf("%s action enum = %v", name, enum)
		}
		if d := decoded.Defs.Action.Properties.Params.Properties.ScheduleID.Description; !strings.Contains(d, "ask the user") {
			t.Fatalf("%s schedule_id description = %q", name, d)
		}
	}
}

// insertRuleToolSchedule inserts a user schedule of userID with kind and
// interactive and returns its id.
func insertRuleToolSchedule(t *testing.T, pool *pgxpool.Pool, userID, kind string, interactive bool) string {
	t.Helper()
	var eventKey, runAt any
	switch kind {
	case "event":
		eventKey = "rule.tool.changed"
	case "once":
		runAt = time.Now().Add(48 * time.Hour)
	}
	var id string
	if err := pool.QueryRow(context.Background(), `
		INSERT INTO task_schedules (task_key, scope, user_id, kind, event_key, run_at, interactive)
		VALUES ('agenttools.rule_target', 'user', $1::uuid, $2, $3, $4, $5) RETURNING id::text`,
		userID, kind, eventKey, runAt, interactive).Scan(&id); err != nil {
		t.Fatalf("insert schedule: %v", err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM task_schedules WHERE id = $1::uuid`, id) })
	return id
}

// A run_task rule saved through the tool must name the caller's own,
// startable schedule; the shared write check refuses the others.
func TestCreateAutomationRuleWriteToolChecksRunTaskSchedule(t *testing.T) {
	pool := testdb.Open(t)
	userID := insertActivityToolUser(t, pool)
	other := insertActivityToolUser(t, pool)
	envelope := ruleWriteEnvelope(t, pool, userID, "create_automation_rule")
	var system string
	if err := pool.QueryRow(context.Background(), `
		INSERT INTO task_schedules (task_key, scope, kind) VALUES ('agenttools.rule_target', 'system', 'manual') RETURNING id::text`).Scan(&system); err != nil {
		t.Fatalf("insert system schedule: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM task_schedules WHERE id = $1::uuid`, system)
	})

	run := func(scheduleID string) (any, error) {
		t.Helper()
		sessionID, callID := uuid.NewString(), "call-run-task-"+uuid.NewString()[:8]
		args := []byte(`{"name":"Start","trigger_event":"on_import","conditions":[{"field":"has_gps","op":"eq","value":true}],"actions":[{"action":"run_task","params":{"schedule_id":"` + scheduleID + `"}}]}`)
		req := ToolExecutionRequest{Access: agent.Assistant(), UserID: userID, SessionID: sessionID, ToolCallID: callID, ToolName: "create_automation_rule", Args: args}
		if _, err := envelope.PrepareConfirmation(context.Background(), req); err != nil {
			return nil, err
		}
		confirmEnvelopeTool(t, envelope, sessionID, callID)
		return envelope.ExecuteConfirmed(context.Background(), req)
	}
	if _, err := run(insertRuleToolSchedule(t, pool, userID, "manual", false)); err != nil {
		t.Fatalf("own manual schedule: %v", err)
	}
	for name, id := range map[string]string{
		"foreign":     insertRuleToolSchedule(t, pool, other, "manual", false),
		"system":      system,
		"interactive": insertRuleToolSchedule(t, pool, userID, "once", true),
		"event":       insertRuleToolSchedule(t, pool, userID, "event", false),
		"unknown":     uuid.NewString(),
	} {
		if _, err := run(id); !errors.Is(err, database.ErrInvalidRuleReference) {
			t.Errorf("%s schedule: err = %v, want ErrInvalidRuleReference", name, err)
		}
	}
}

func TestRuleToolSchemaCoversBranchesAndExplicitClears(t *testing.T) {
	branch := `[{"type":"if","condition_groups":[{"conditions":[{"field":"gear_id","op":"is_null"},{"field":"has_sensor_type","op":"contains_all","value":["bike_power"]},{"field":"geofence","op":"eq","value":{"check":"dwell","lat":1,"lon":1,"radius_m":50,"min_dwell_s":1800}}]}],"actions":[{"action":"set_virtual","params":{"virtual":false}}]}]`
	if err := validateArgs("create_automation_rule", InputHelp{}, createAutomationRuleInputSchema, json.RawMessage(`{"name":"Sample","branches":`+branch+`}`)); err != nil {
		t.Fatal(err)
	}
	patch := json.RawMessage(`{"rule_id":"example","fields":{"branches":null,"condition_groups":null,"conditions":[{"field":"gear_id","op":"is_null"}]}}`)
	if err := validateArgs("update_automation_rule", InputHelp{}, updateAutomationRuleInputSchema, patch); err != nil {
		t.Fatal(err)
	}
	var in updateAutomationRuleArgs
	if err := json.Unmarshal(patch, &in); err != nil || in.Fields.ConditionGroups == nil || in.Fields.Branches == nil {
		t.Fatalf("explicit null lost: %+v %v", in, err)
	}
}

func TestAgentCreatesBranchRuleWithoutMirrors(t *testing.T) {
	pool := testdb.Open(t)
	user := insertActivityToolUser(t, pool)
	envelope := ruleWriteEnvelope(t, pool, user, "create_automation_rule", "update_automation_rule")
	execute := func(tool, args string) map[string]any {
		t.Helper()
		req := ToolExecutionRequest{Access: agent.Assistant(), UserID: user, SessionID: uuid.NewString(), ToolCallID: uuid.NewString(), ToolName: tool, Args: json.RawMessage(args)}
		if _, err := envelope.PrepareConfirmation(t.Context(), req); err != nil {
			t.Fatal(err)
		}
		confirmEnvelopeTool(t, envelope, req.SessionID, req.ToolCallID)
		result, err := envelope.ExecuteConfirmed(t.Context(), req)
		if err != nil {
			t.Fatal(err)
		}
		return result.(map[string]any)
	}
	action := `[{"action":"set_indoor","params":{"value":true}}]`
	created := execute("create_automation_rule", `{"name":"Branch only","branches":[{"type":"if","condition_groups":[{"conditions":[{"field":"gear_id","op":"is_null"}]}],"actions":`+action+`}]}`)
	id := created["rule_id"].(string)
	db := &database.DB{Pool: pool}
	r, err := db.GetRule(t.Context(), id, user)
	if err != nil || r == nil || !r.HasBranches() || string(r.Actions) != "[]" || string(r.Conditions) != "[]" || r.TriggerEvent != "on_import" {
		t.Fatalf("create: %+v, %v", r, err)
	}
	execute("update_automation_rule", `{"rule_id":"`+id+`","fields":{"branches":null,"condition_groups":null,"conditions":[{"field":"gear_id","op":"is_not_null"}],"actions":`+action+`}}`)
	r, err = db.GetRule(t.Context(), id, user)
	if err != nil || r == nil || r.HasBranches() || !strings.Contains(string(r.Actions), "indoor") {
		t.Fatalf("clear: %+v, %v", r, err)
	}
}

func TestRuleSummaryUsesStoredLogicWithoutChangingExecutionPatch(t *testing.T) {
	const raw = `[{"field":"sport_type","op":"eq","value":"mountain_biking"}]`
	args := json.RawMessage(`{"rule_id":"example","fields":{"conditions":` + raw + `}}`)
	in, err := decodeUpdateAutomationRuleArgs(args)
	if err != nil {
		t.Fatal(err)
	}
	current := model.AutomationRule{TriggerEvent: "on_import", ConditionsLogic: "and", Actions: json.RawMessage(`[{"action":"notify","params":{"template":"ok"}}]`)}
	if _, err := prepareCandidateRule(current, in.Fields, nil); err != nil {
		t.Fatal(err)
	}
	if string(*in.Fields.Conditions) != raw {
		t.Fatalf("rewrote conditions before execution: %s", *in.Fields.Conditions)
	}
	current.ConditionsLogic = "or"
	if _, err := prepareCandidateRule(current, in.Fields, nil); err == nil {
		t.Fatal("allowed a conjunction under stored OR logic")
	}
}

func TestCreateAutomationRuleToolIgnoresUncodedModifierNamedTags(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}
	userID := insertActivityToolUser(t, pool)

	customIndoor, err := db.CreateTag(ctx, userID, "Indoor", "#3B82F6", "#FFFFFF", false, nil, nil, "", nil, nil, nil)
	if err != nil {
		t.Fatalf("CreateTag custom Indoor: %v", err)
	}
	var uncodedEBikeID string
	if err := pool.QueryRow(ctx, `
		INSERT INTO tags (user_id, name, color, text_color, is_system, category, system_code)
		VALUES ($1, 'E-Bike', '#F59E0B', '#FFFFFF', true, 'system', NULL)
		RETURNING id::text`, userID,
	).Scan(&uncodedEBikeID); err != nil {
		t.Fatalf("insert uncoded E-Bike tag: %v", err)
	}
	codedIndoorID, _, err := database.EnsureSystemTagTx(ctx, pool, userID, "is_indoor", "Indoor", "#3B82F6", "#FFFFFF", "system", "")
	if err != nil {
		t.Fatalf("EnsureSystemTagTx is_indoor: %v", err)
	}

	envelope := ruleWriteEnvelope(t, pool, userID, "create_automation_rule")
	envelope.Deps.Readonly = pool

	// Custom "Indoor" tag (system_code=NULL) must NOT trigger conflict in create_automation_rule.
	argsCustom := json.RawMessage(`{"name":"Agent Custom Indoor","trigger_event":"on_import","conditions":[{"field":"has_gps","op":"eq","value":true}],"actions":[{"action":"set_indoor","params":{"indoor":false}},{"action":"add_tag","params":{"tag_id":"` + customIndoor.ID + `"}}]}`)
	if _, err := envelope.PrepareConfirmation(ctx, ToolExecutionRequest{
		Access: agent.Assistant(),
		UserID: userID, SessionID: uuid.NewString(), ToolCallID: "call-custom-indoor", ToolName: "create_automation_rule", Args: argsCustom,
	}); err != nil {
		t.Fatalf("custom Indoor tag unexpectedly failed confirmation: %v", err)
	}

	// Uncoded is_system=true "E-Bike" tag (system_code=NULL) must NOT trigger conflict.
	argsUncoded := json.RawMessage(`{"name":"Agent Uncoded EBike","trigger_event":"on_import","conditions":[{"field":"sport_type","op":"eq","value":"cycling"}],"actions":[{"action":"set_sport_type","params":{"sport_type":"cycling"}},{"action":"set_electric","params":{"electric":false}},{"action":"add_tag","params":{"tag_id":"` + uncodedEBikeID + `"}}]}`)
	if _, err := envelope.PrepareConfirmation(ctx, ToolExecutionRequest{
		Access: agent.Assistant(),
		UserID: userID, SessionID: uuid.NewString(), ToolCallID: "call-uncoded-ebike", ToolName: "create_automation_rule", Args: argsUncoded,
	}); err != nil {
		t.Fatalf("uncoded E-Bike tag unexpectedly failed confirmation: %v", err)
	}

	// Real coded system tag (is_system=true, system_code='is_indoor') MUST trigger conflict.
	argsCoded := json.RawMessage(`{"name":"Agent Coded Indoor","trigger_event":"on_import","conditions":[{"field":"has_gps","op":"eq","value":true}],"actions":[{"action":"set_indoor","params":{"indoor":false}},{"action":"add_tag","params":{"tag_id":"` + codedIndoorID + `"}}]}`)
	if _, err := envelope.PrepareConfirmation(ctx, ToolExecutionRequest{
		Access: agent.Assistant(),
		UserID: userID, SessionID: uuid.NewString(), ToolCallID: "call-coded-indoor", ToolName: "create_automation_rule", Args: argsCoded,
	}); err == nil || !strings.Contains(err.Error(), "action_conflicts_tag") {
		t.Fatalf("coded Indoor tag err = %v, want action_conflicts_tag", err)
	}
}

func TestRuleConfirmationPinsRevision(t *testing.T) {
	pool := testdb.Open(t)
	user := insertActivityToolUser(t, pool)
	db := &database.DB{Pool: pool}
	for _, tool := range []string{"update_automation_rule", "disable_automation_rule", "enable_automation_rule", "delete_automation_rule", "apply_automation_rule_retroactively"} {
		rule := insertAutomationRuleToolRule(t, db, user, tool)
		e := ruleWriteEnvelope(t, pool, user, tool)
		payload := map[string]any{"rule_id": rule.ID}
		if tool == "update_automation_rule" {
			payload["fields"] = map[string]string{"name": "Stale"}
		}
		args, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		req := ToolExecutionRequest{Access: agent.Assistant(), UserID: user, SessionID: uuid.NewString(), ToolCallID: uuid.NewString(), ToolName: tool, Args: args}
		if _, err := e.PrepareConfirmation(t.Context(), req); err != nil {
			t.Fatal(err)
		}
		name := tool + " edited"
		if _, err := db.UpdateRule(t.Context(), rule.ID, user, &model.AutomationRuleUpdate{Name: &name}); err != nil {
			t.Fatal(err)
		}
		confirmEnvelopeTool(t, e, req.SessionID, req.ToolCallID)
		if _, err := e.ExecuteConfirmed(t.Context(), req); !errors.Is(err, database.ErrRuleVersionMismatch) {
			t.Fatalf("%s: %v", tool, err)
		}
		got, err := db.GetRule(t.Context(), rule.ID, user)
		if err != nil || got.Name != name || !got.IsActive {
			t.Fatalf("%s: %#v %v", tool, got, err)
		}
	}
}

func TestRuleConfirmationRedactsDestinationsAndPinsBranchActions(t *testing.T) {
	ctx := t.Context()
	pool := testdb.Open(t)
	owner := insertActivityToolUser(t, pool)
	tag := insertActivityToolTag(t, pool, owner, "Archived")
	e := ruleWriteEnvelope(t, pool, owner, "create_automation_rule", "update_automation_rule")
	e.Deps.Readonly = testdb.OpenReadonly(t)
	branches := `[{"type":"if","condition_groups":[{"logic":"and","conditions":[{"field":"has_gps","op":"eq","value":true}]}],"actions":[{"action":"remove_tag","params":{"tag_id":"` + tag + `"}}]},
 {"type":"else","actions":[{"action":"webhook","params":{"url":"https://receiver.example/hook?key=private-value#hidden-part"}}]}]`
	req := ConfirmableActionRequest{Caller: CallerContext{Access: agent.Assistant()}, UserID: owner, SessionID: uuid.NewString(), ToolCallID: uuid.NewString(), ToolName: "create_automation_rule", Args: json.RawMessage(`{"name":"  Branch actions  ","branches":` + branches + `}`)}
	prepare := func() *PreparedAction {
		t.Helper()
		a, err := e.PrepareAction(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		preview, ok := a.Preview.(*ruleConfirmationPreview)
		if !ok || !a.Impact.RequireManualConfirm || preview.Rule["name"] != "Branch actions" || preview.TargetNames[tag] != "Archived" || len(preview.SensitiveActions) != 2 || !preview.SensitiveActions[1].Redacted || preview.SensitiveActions[1].URL != "https://receiver.example/hook" {
			t.Fatalf("invalid branch preview: %+v", a.Preview)
		}
		raw, err := json.Marshal(preview)
		if err != nil {
			t.Fatal(err)
		}
		id, err := parseActionID(a.ActionID)
		if err != nil {
			t.Fatal(err)
		}
		audit, err := e.loadActionAuditRow(ctx, id, owner)
		if err != nil {
			t.Fatal(err)
		}
		for _, value := range []string{string(raw), string(audit.Args), a.Summary} {
			if strings.Contains(value, "private-value") || strings.Contains(value, "hidden-part") || strings.Contains(value, "changed-query") || strings.Contains(value, owner) {
				t.Fatal("confirmation included private data")
			}
		}
		return a
	}
	action := prepare()
	if retry := prepare(); retry.ActionID != action.ActionID {
		t.Fatal("lost pending confirmation")
	}
	changed := strings.Replace(branches, "private-value", "changed-query", 1)
	req.Args = json.RawMessage(strings.Replace(string(req.Args), branches, changed, 1))
	if _, err := e.PrepareAction(ctx, req); err == nil {
		t.Fatal("reused confirmation with different private arguments")
	}
	confirmEnvelopeTool(t, e, req.SessionID, req.ToolCallID)
	result, err := e.ExecuteConfirmedAction(ctx, action.ActionID, owner)
	if err != nil {
		t.Fatal(err)
	}
	id := result.(map[string]any)["rule_id"].(string)
	rule, err := e.Deps.DB.GetRule(ctx, id, owner)
	if err != nil || rule == nil || !strings.Contains(string(rule.Branches), "private-value") || strings.Contains(string(rule.Branches), "changed-query") {
		t.Fatalf("stored rule did not match original confirmation: %v", err)
	}
	req.ToolCallID, req.ToolName = uuid.NewString(), "update_automation_rule"
	req.Args = json.RawMessage(`{"rule_id":"` + id + `","fields":{"branches":` + changed + `}}`)
	edit := prepare().Preview.(*ruleConfirmationPreview)
	if edit.Changes == nil || len(*edit.Changes) != 1 || (*edit.Changes)[0].Field != "branches" {
		t.Fatal("private parameter change missing from preview")
	}
}

func TestRuleConfirmationResolvesOnlyOwnedTargets(t *testing.T) {
	pool := testdb.Open(t)
	owner, other := insertActivityToolUser(t, pool), insertActivityToolUser(t, pool)
	own := insertActivityToolTag(t, pool, owner, "Local label")
	foreign := insertActivityToolTag(t, pool, other, "Other label")
	schedule := insertRuleToolSchedule(t, pool, owner, "manual", false)
	otherSchedule := insertRuleToolSchedule(t, pool, other, "manual", false)
	e := ruleWriteEnvelope(t, pool, owner, "create_automation_rule")
	for _, readonly := range []bool{false, true} {
		if readonly {
			e.Deps.Readonly = testdb.OpenReadonly(t)
		}
		args := json.RawMessage(`{"name":"Targets","conditions":[{"field":"has_tag","op":"eq","value":"` + own + `"}],"actions":[{"action":"remove_tag","params":{"tag_id":"` + foreign + `"}},{"action":"run_task","params":{"schedule_id":"` + schedule + `"}},{"action":"run_task","params":{"schedule_id":"` + otherSchedule + `"}}]}`)
		prepared, err := prepareRuleCreate(t.Context(), e.Deps, owner, args)
		if err != nil {
			t.Fatal(err)
		}
		names := prepared.Preview.(*ruleConfirmationPreview).TargetNames
		if len(names) != 2 || names[own] != "Local label" || names[schedule] != "agenttools.rule_target" {
			t.Fatalf("readonly=%v: target names = %v", readonly, names)
		}
	}
}

// A rule that uses the gear stays closed to an assistant that may not read the
// gear. Switching it off and deleting it take effects away and stay possible.
func TestAssistantKeepsGearRulesClosed(t *testing.T) {
	db, user := strictEnvelopeDB(t)
	fixture := testdb.Open(t)
	ctx := dbaccount.Authenticated(t.Context(), user, true, true)
	e := ruleWriteEnvelope(t, db.Pool, user)
	e.Deps.DB, e.Deps.Audit = db, agent.NewAuditWriter(db)
	access := &changingAccess{}
	e.Deps.Access = access.load
	open := func(missing ...agent.ReadScope) {
		access.settings = defaultSettings("create_automation_rule", "update_automation_rule", "enable_automation_rule",
			"disable_automation_rule", "delete_automation_rule", "apply_automation_rule_retroactively")
		access.revoke(missing...)
	}
	var gear string
	if err := fixture.QueryRow(t.Context(), `INSERT INTO gear (user_id, name, type, scope) VALUES ($1, 'Synthetic Bike', 'bike', 'bike') RETURNING id::text`, user).Scan(&gear); err != nil {
		t.Fatal(err)
	}
	state := func() (got string) {
		t.Helper()
		if err := fixture.QueryRow(t.Context(), `SELECT COALESCE(string_agg(id::text||':'||version||':'||is_active, ',' ORDER BY id), '') FROM automation_rules WHERE user_id=$1`, user).Scan(&got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	prepare := func(tool, args string) (ToolExecutionRequest, error) {
		req := ToolExecutionRequest{Access: agent.Assistant(), UserID: user, SessionID: uuid.NewString(), ToolCallID: uuid.NewString(), ToolName: tool, Args: json.RawMessage(args)}
		_, err := e.PrepareConfirmation(ctx, req)
		return req, err
	}
	run := func(tool, args string) map[string]any {
		t.Helper()
		req, err := prepare(tool, args)
		if err != nil {
			t.Fatalf("%s: %v", tool, err)
		}
		confirmEnvelopeTool(t, e, req.SessionID, req.ToolCallID)
		result, err := e.ExecuteConfirmed(ctx, req)
		if err != nil {
			t.Fatalf("%s: %v", tool, err)
		}
		out, _ := result.(map[string]any)
		return out
	}
	needsGear := func(what string, err error) {
		t.Helper()
		if denied, ok := errors.AsType[*agent.AccessDeniedError](err); !ok || !slices.Equal(denied.Areas, []agent.ReadScope{agent.ScopeGear}) {
			t.Errorf("%s: %v", what, err)
		}
	}
	const when = `[{"field":"sport_type","op":"eq","value":"cycling"}]`
	const calm = `[{"action":"set_name","params":{"template":"Synthetic"}}]`
	for name, parts := range map[string][2]string{
		"action":    {when, `[{"action":"set_gear","params":{"gear_id":"` + gear + `"}}]`},
		"title":     {when, `[{"action":"set_name","params":{"template":"With {gear_name}"}}]`},
		"condition": {`[{"field":"gear_id","op":"eq","value":"` + gear + `"}]`, calm},
	} {
		draft := `{"name":"Synthetic gear rule","conditions":` + parts[0] + `,"actions":` + parts[1] + `}`
		open()
		rule, _ := run("create_automation_rule", draft)["rule_id"].(string)
		other, _ := run("create_automation_rule", `{"name":"Synthetic calm rule","conditions":`+when+`,"actions":`+calm+`}`)["rule_id"].(string)
		id := `{"rule_id":"` + rule + `"}`
		calls := map[string][2]string{
			"create":        {"create_automation_rule", draft},
			"rename":        {"update_automation_rule", `{"rule_id":"` + rule + `","fields":{"name":"Synthetic new name"}}`},
			"take gear out": {"update_automation_rule", `{"rule_id":"` + rule + `","fields":{"conditions":` + when + `,"actions":` + calm + `}}`},
			"put gear in":   {"update_automation_rule", `{"rule_id":"` + other + `","fields":{"conditions":` + parts[0] + `,"actions":` + parts[1] + `}}`},
			"enable":        {"enable_automation_rule", id},
			"apply":         {"apply_automation_rule_retroactively", id},
		}
		before := state()
		for what, call := range calls {
			open(agent.ScopeGear)
			_, err := prepare(call[0], call[1])
			needsGear(name+", "+what, err)

			// The area closes while the confirmation is open.
			open()
			req, err := prepare(call[0], call[1])
			if err != nil {
				t.Fatalf("%s, %s: %v", name, what, err)
			}
			open(agent.ScopeGear)
			confirmEnvelopeTool(t, e, req.SessionID, req.ToolCallID)
			_, err = e.ExecuteConfirmed(ctx, req)
			needsGear(name+", confirmed "+what, err)
		}
		// Or while the confirmed change waits for its turn.
		open()
		req, err := prepare("enable_automation_rule", id)
		if err != nil {
			t.Fatal(err)
		}
		loads := 0
		e.Deps.Access = func(ctx context.Context, user string, ref agent.AccessRef) (*agent.AccessSettings, error) {
			if loads++; loads > 1 {
				access.revoke(agent.ScopeGear)
			}
			return access.load(ctx, user, ref)
		}
		confirmEnvelopeTool(t, e, req.SessionID, req.ToolCallID)
		_, err = e.ExecuteConfirmed(ctx, req)
		needsGear(name+", closed while waiting", err)
		e.Deps.Access = access.load
		if after := state(); after != before {
			t.Errorf("%s: the rules changed from %s to %s", name, before, after)
		}
		open()
		for _, what := range []string{"rename", "enable", "put gear in", "take gear out"} {
			run(calls[what][0], calls[what][1])
		}
		run("update_automation_rule", `{"rule_id":"`+rule+`","fields":{"conditions":`+parts[0]+`,"actions":`+parts[1]+`}}`)
		run("update_automation_rule", `{"rule_id":"`+other+`","fields":{"conditions":`+when+`,"actions":`+calm+`}}`)
		open(agent.ScopeGear)
		// Rules without gear stay open, and so does taking effects away.
		run("update_automation_rule", `{"rule_id":"`+other+`","fields":{"name":"Synthetic new name"}}`)
		run("enable_automation_rule", `{"rule_id":"`+other+`"}`)
		run("disable_automation_rule", id)
		run("delete_automation_rule", id)
	}
}
