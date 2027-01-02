package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/gearmetrics"
)

func TestCreateGearWriteToolAuditAndIdempotency(t *testing.T) {
	fx := newGearToolFixture(t)
	ctx := context.Background()
	envelope := gearWriteEnvelope(t, fx, "create_gear")
	sessionID := uuid.NewString()
	toolCallID := "call-create-gear"
	args := json.RawMessage(`{"name":"Agent Bike","gear_type":"bike","brand":"Acme"}`)

	prepared, err := envelope.PrepareConfirmation(ctx, ToolExecutionRequest{
		Access: agent.Assistant(),
		UserID: fx.userID, SessionID: sessionID, ToolCallID: toolCallID, ToolName: "create_gear", Args: args,
	})
	if err != nil {
		t.Fatalf("PrepareConfirmation: %v", err)
	}
	if prepared == nil || !strings.Contains(prepared.Summary, "Agent Bike") {
		t.Fatalf("prepared summary = %#v", prepared)
	}

	confirmEnvelopeTool(t, envelope, sessionID, toolCallID)
	first, err := envelope.ExecuteConfirmed(ctx, ToolExecutionRequest{
		Access: agent.Assistant(),
		UserID: fx.userID, SessionID: sessionID, ToolCallID: toolCallID, ToolName: "create_gear", Args: args,
	})
	if err != nil {
		t.Fatalf("ExecuteConfirmed first: %v", err)
	}
	second, err := envelope.ExecuteConfirmed(ctx, ToolExecutionRequest{
		Access: agent.Assistant(),
		UserID: fx.userID, SessionID: sessionID, ToolCallID: toolCallID, ToolName: "create_gear", Args: args,
	})
	if err != nil {
		t.Fatalf("ExecuteConfirmed replay: %v", err)
	}
	if first.(map[string]any)["gear_id"] != second.(map[string]any)["gear_id"] {
		t.Fatalf("replay result = %#v, first = %#v", second, first)
	}

	var gearCount int
	if err := fx.pool.QueryRow(ctx,
		`SELECT count(*) FROM gear WHERE user_id = $1 AND name = 'Agent Bike'`,
		fx.userID,
	).Scan(&gearCount); err != nil {
		t.Fatalf("count gear: %v", err)
	}
	if gearCount != 1 {
		t.Fatalf("gear count = %d, want 1", gearCount)
	}

	var auditStatus string
	if err := fx.pool.QueryRow(ctx,
		`SELECT result_status FROM agent_audit_log WHERE user_id = $1 AND session_id = $2 AND tool_call_id = $3`,
		fx.userID, sessionID, toolCallID,
	).Scan(&auditStatus); err != nil {
		t.Fatalf("audit row: %v", err)
	}
	if auditStatus != "executed" {
		t.Fatalf("audit status = %s, want executed", auditStatus)
	}
}

func TestCreateGearRejectsComponentTypeAsTopLevelGear(t *testing.T) {
	fx := newGearToolFixture(t)
	ctx := context.Background()
	envelope := gearWriteEnvelope(t, fx, "create_gear")
	args := json.RawMessage(`{"name":"Synthetic Chain","gear_type":"bike.chain"}`)

	_, err := envelope.PrepareConfirmation(ctx, ToolExecutionRequest{
		Access: agent.Assistant(),
		UserID: fx.userID, SessionID: uuid.NewString(), ToolCallID: "call-create-component-type", ToolName: "create_gear", Args: args,
	})
	if err == nil || !strings.Contains(err.Error(), "gear_type names a component") {
		t.Fatalf("PrepareConfirmation err = %v, want component type rejection", err)
	}
}

func TestCreateGearStoresInitialComponents(t *testing.T) {
	fx := newGearToolFixture(t)
	ctx := context.Background()
	envelope := gearWriteEnvelope(t, fx, "create_gear")
	sessionID := uuid.NewString()
	toolCallID := "call-create-gear-components"
	args := json.RawMessage(`{
		"name":"Setup Bike",
		"gear_type":"bike.road",
		"components":[
			{"name":"Chain A","type":"bike.chain"},
			{"name":"Chain B","type":"bike.chain"}
		]
	}`)

	if _, err := envelope.PrepareConfirmation(ctx, ToolExecutionRequest{
		Access: agent.Assistant(),
		UserID: fx.userID, SessionID: sessionID, ToolCallID: toolCallID, ToolName: "create_gear", Args: args,
	}); err != nil {
		t.Fatalf("PrepareConfirmation: %v", err)
	}
	confirmEnvelopeTool(t, envelope, sessionID, toolCallID)
	result, err := envelope.ExecuteConfirmed(ctx, ToolExecutionRequest{
		Access: agent.Assistant(),
		UserID: fx.userID, SessionID: sessionID, ToolCallID: toolCallID, ToolName: "create_gear", Args: args,
	})
	if err != nil {
		t.Fatalf("ExecuteConfirmed: %v", err)
	}
	gearID, _ := result.(map[string]any)["gear_id"].(string)
	if gearID == "" {
		t.Fatalf("result = %#v, want gear_id", result)
	}
	var componentCount int
	var componentTypes []string
	if err := fx.pool.QueryRow(ctx, `SELECT count(*), array_agg(type ORDER BY name) FROM gear_components WHERE gear_id = $1`, gearID).Scan(&componentCount, &componentTypes); err != nil {
		t.Fatalf("count components: %v", err)
	}
	if componentCount != 2 {
		t.Fatalf("component count = %d, want 2", componentCount)
	}
	if len(componentTypes) != 2 || componentTypes[0] != "bike.chain" || componentTypes[1] != "bike.chain" {
		t.Fatalf("component types = %#v, want catalog keys", componentTypes)
	}
}

func TestCreateGearNormalizesGermanInitialComponentType(t *testing.T) {
	fx := newGearToolFixture(t)
	ctx := context.Background()
	envelope := gearWriteEnvelope(t, fx, "create_gear")
	sessionID := uuid.NewString()
	toolCallID := "call-create-gear-german-component"
	args := json.RawMessage(`{
		"name":"Label Type Bike",
		"gear_type":"bike.road",
		"components":[{"name":"Chain A","type":"Kette"}]
	}`)

	if _, err := envelope.PrepareConfirmation(ctx, ToolExecutionRequest{
		Access: agent.Assistant(),
		UserID: fx.userID, SessionID: sessionID, ToolCallID: toolCallID, ToolName: "create_gear", Args: args,
	}); err != nil {
		t.Fatalf("PrepareConfirmation: %v", err)
	}
	confirmEnvelopeTool(t, envelope, sessionID, toolCallID)
	result, err := envelope.ExecuteConfirmed(ctx, ToolExecutionRequest{
		Access: agent.Assistant(),
		UserID: fx.userID, SessionID: sessionID, ToolCallID: toolCallID, ToolName: "create_gear", Args: args,
	})
	if err != nil {
		t.Fatalf("ExecuteConfirmed: %v", err)
	}
	gearID, _ := result.(map[string]any)["gear_id"].(string)
	var componentType string
	if err := fx.pool.QueryRow(ctx, `SELECT type FROM gear_components WHERE gear_id = $1`, gearID).Scan(&componentType); err != nil {
		t.Fatalf("select component type: %v", err)
	}
	if componentType != "bike.chain" {
		t.Fatalf("component type = %q, want bike.chain", componentType)
	}
}

func TestCreateChainRotationTakesRotationMetrics(t *testing.T) {
	var schema struct {
		Properties struct {
			Metric struct{ Enum []gearmetrics.Metric } `json:"swap_interval_metric_key"`
			Name   struct{ MaxLength int }             `json:"name"`
		}
	}
	if err := json.Unmarshal(createChainRotationInputSchema, &schema); err != nil {
		t.Fatal(err)
	}
	if got, want := schema.Properties.Metric.Enum, gearmetrics.For(gearmetrics.Rotation); !slices.Equal(got, want) {
		t.Errorf("schema offers %v, want %v", got, want)
	}
	if got := schema.Properties.Name.MaxLength; got != database.MaxRotationName {
		t.Errorf("schema allows names of %d characters, want %d", got, database.MaxRotationName)
	}
	for _, d := range gearmetrics.Definitions() {
		args := fmt.Sprintf(`{"gear_id":"%s","name":"Rotation","component_ids":["%s","%s"],"swap_interval_metric_key":"%s","swap_interval_value":1}`,
			uuid.NewString(), uuid.NewString(), uuid.NewString(), d.Metric)
		if _, err := parseCreateChainRotationArgs(json.RawMessage(args)); (err == nil) != d.Metric.Is(gearmetrics.Rotation) {
			t.Errorf("%s: %v", d.Metric, err)
		}
	}
}

func TestCreateChainRotationWriteToolCreatesGroup(t *testing.T) {
	fx := newGearToolFixture(t)
	ctx := context.Background()
	componentA := fx.insertComponent(t, "Chain A", "bike.chain")
	componentB := fx.insertComponent(t, "Chain B", "bike.chain")
	envelope := gearWriteEnvelope(t, fx, "create_chain_rotation")
	sessionID := uuid.NewString()
	toolCallID := "call-create-chain-rotation"
	args := json.RawMessage(`{"gear_id":"` + fx.gearID + `","name":"Rotation","component_ids":["` + componentA + `","` + componentB + `"]}`)

	if _, err := envelope.PrepareConfirmation(ctx, ToolExecutionRequest{
		Access: agent.Assistant(),
		UserID: fx.userID, SessionID: sessionID, ToolCallID: toolCallID, ToolName: "create_chain_rotation", Args: args,
	}); err != nil {
		t.Fatalf("PrepareConfirmation: %v", err)
	}
	confirmEnvelopeTool(t, envelope, sessionID, toolCallID)
	result, err := envelope.ExecuteConfirmed(ctx, ToolExecutionRequest{
		Access: agent.Assistant(),
		UserID: fx.userID, SessionID: sessionID, ToolCallID: toolCallID, ToolName: "create_chain_rotation", Args: args,
	})
	if err != nil {
		t.Fatalf("ExecuteConfirmed: %v", err)
	}
	if result.(map[string]any)["member_count"] != 2 {
		t.Fatalf("result = %#v, want member_count 2", result)
	}

	var groupCount, memberCount int
	if err := fx.pool.QueryRow(ctx, `SELECT count(*) FROM chain_rotation_groups WHERE gear_id = $1`, fx.gearID).Scan(&groupCount); err != nil {
		t.Fatalf("count groups: %v", err)
	}
	if err := fx.pool.QueryRow(ctx, `
		SELECT count(*)
		FROM chain_rotation_members m
		JOIN chain_rotation_groups g ON g.id = m.group_id
		WHERE g.gear_id = $1`, fx.gearID).Scan(&memberCount); err != nil {
		t.Fatalf("count members: %v", err)
	}
	if groupCount != 1 || memberCount != 2 {
		t.Fatalf("groupCount=%d memberCount=%d, want 1/2", groupCount, memberCount)
	}
}

func TestAddGearComponentNormalizesGermanComponentType(t *testing.T) {
	fx := newGearToolFixture(t)
	ctx := context.Background()
	envelope := gearWriteEnvelope(t, fx, "add_gear_component")
	sessionID := uuid.NewString()
	toolCallID := "call-add-german-component-type"
	args := json.RawMessage(`{"gear_id":"` + fx.gearID + `","name":"Chain Label","type":"Kette"}`)

	if _, err := envelope.PrepareConfirmation(ctx, ToolExecutionRequest{
		Access: agent.Assistant(),
		UserID: fx.userID, SessionID: sessionID, ToolCallID: toolCallID, ToolName: "add_gear_component", Args: args,
	}); err != nil {
		t.Fatalf("PrepareConfirmation: %v", err)
	}
	confirmEnvelopeTool(t, envelope, sessionID, toolCallID)
	result, err := envelope.ExecuteConfirmed(ctx, ToolExecutionRequest{
		Access: agent.Assistant(),
		UserID: fx.userID, SessionID: sessionID, ToolCallID: toolCallID, ToolName: "add_gear_component", Args: args,
	})
	if err != nil {
		t.Fatalf("ExecuteConfirmed: %v", err)
	}
	componentID, _ := result.(map[string]any)["component_id"].(string)
	var componentType string
	if err := fx.pool.QueryRow(ctx, `SELECT type FROM gear_components WHERE id = $1`, componentID).Scan(&componentType); err != nil {
		t.Fatalf("select component type: %v", err)
	}
	if componentType != "bike.chain" {
		t.Fatalf("component type = %q, want bike.chain", componentType)
	}
}

func TestAddGearComponentPreservesPurchaseDate(t *testing.T) {
	fx := newGearToolFixture(t)
	ctx := t.Context()
	envelope := gearWriteEnvelope(t, fx, "add_gear_component")
	request := ToolExecutionRequest{
		Access: agent.Assistant(),
		UserID: fx.userID, SessionID: uuid.NewString(), ToolCallID: "call-add-dated-component", ToolName: "add_gear_component",
		Args: json.RawMessage(`{"gear_id":"` + fx.gearID + `","name":"Dated Chain","type":"chain","purchase_date":"2026-04-03"}`),
	}
	if _, err := envelope.PrepareConfirmation(ctx, request); err != nil {
		t.Fatalf("PrepareConfirmation: %v", err)
	}
	confirmEnvelopeTool(t, envelope, request.SessionID, request.ToolCallID)
	result, err := envelope.ExecuteConfirmed(ctx, request)
	if err != nil {
		t.Fatalf("ExecuteConfirmed: %v", err)
	}
	componentID, _ := result.(map[string]any)["component_id"].(string)
	if componentID == "" {
		t.Fatalf("missing component_id: %#v", result)
	}
	gear, err := fx.db.GetGear(ctx, fx.gearID)
	if err != nil {
		t.Fatalf("GetGear after confirmed create: %v", err)
	}
	if gear == nil || len(gear.Components) != 1 {
		t.Fatalf("gear after confirmed create = %#v, want one component", gear)
	}
	component := gear.Components[0]
	if component.ID != componentID || component.PurchaseDate == nil || *component.PurchaseDate != "2026-04-03" {
		t.Fatalf("created component = %#v, want returned component with purchase date", component)
	}
	if component.InstalledAt != nil || component.RemovedAt != nil {
		t.Fatalf("created status dates = %v/%v, want nil/nil", component.InstalledAt, component.RemovedAt)
	}
}

func TestSetActivityGearRejectsForeignGear(t *testing.T) {
	fx := newGearToolFixture(t)
	ctx := context.Background()
	activityID := fx.insertActivity(t, 1200, 600, 10, 10, 0, 0, 0)
	foreignUserID := fx.insertUser(t)
	foreignGearID := fx.insertGearForUser(t, foreignUserID, "Foreign Bike", "bike", "bike", false)
	envelope := gearWriteEnvelope(t, fx, "set_activity_gear")
	args := json.RawMessage(`{"activity_id":"` + activityID + `","gear_id":"` + foreignGearID + `","role_key":"primary"}`)

	_, err := envelope.PrepareConfirmation(ctx, ToolExecutionRequest{
		Access: agent.Assistant(),
		UserID: fx.userID, SessionID: uuid.NewString(), ToolCallID: "call-foreign-gear", ToolName: "set_activity_gear", Args: args,
	})
	if err == nil || !strings.Contains(err.Error(), "FORBIDDEN") {
		t.Fatalf("PrepareConfirmation err = %v, want FORBIDDEN", err)
	}
}

func TestSetActivityGearStoresUserSource(t *testing.T) {
	fx := newGearToolFixture(t)
	ctx := context.Background()
	activityID := fx.insertActivity(t, 1200, 600, 10, 10, 0, 0, 0)
	previous := fx.insertGear(t, "Previous", "bike", "bike", false)
	if _, err := database.SetPrimaryGearForActivityTx(ctx, fx.pool, activityID, previous, "user"); err != nil {
		t.Fatal(err)
	}
	envelope := gearWriteEnvelope(t, fx, "set_activity_gear")
	sessionID := uuid.NewString()
	args := json.RawMessage(`{"activity_id":"` + activityID + `","gear_id":"` + fx.gearID + `","role_key":"primary"}`)

	if _, err := envelope.PrepareConfirmation(ctx, ToolExecutionRequest{
		Access: agent.Assistant(),
		UserID: fx.userID, SessionID: sessionID, ToolCallID: "call-set-gear", ToolName: "set_activity_gear", Args: args,
	}); err != nil {
		t.Fatalf("PrepareConfirmation: %v", err)
	}
	confirmEnvelopeTool(t, envelope, sessionID, "call-set-gear")
	if _, err := envelope.ExecuteConfirmed(ctx, ToolExecutionRequest{
		Access: agent.Assistant(),
		UserID: fx.userID, SessionID: sessionID, ToolCallID: "call-set-gear", ToolName: "set_activity_gear", Args: args,
	}); err != nil {
		t.Fatalf("ExecuteConfirmed: %v", err)
	}

	var source string
	if err := fx.pool.QueryRow(ctx,
		`SELECT source FROM activity_gear_assignments WHERE activity_id = $1 AND role_key = 'primary'`,
		activityID,
	).Scan(&source); err != nil {
		t.Fatalf("select assignment source: %v", err)
	}
	if source != "user" {
		t.Fatalf("assignment source = %q, want user", source)
	}
	waitForAssignedGearUsage(t, fx, 1, 1200, previous)
}

func TestRetireGearWriteToolUpdatesStatus(t *testing.T) {
	fx := newGearToolFixture(t)
	ctx := context.Background()
	envelope := gearWriteEnvelope(t, fx, "retire_gear")
	sessionID := uuid.NewString()
	args := json.RawMessage(`{"gear_id":"` + fx.gearID + `","retirement_date_iso":"2026-05-12"}`)

	if _, err := envelope.PrepareConfirmation(ctx, ToolExecutionRequest{
		Access: agent.Assistant(),
		UserID: fx.userID, SessionID: sessionID, ToolCallID: "call-retire", ToolName: "retire_gear", Args: args,
	}); err != nil {
		t.Fatalf("PrepareConfirmation: %v", err)
	}
	confirmEnvelopeTool(t, envelope, sessionID, "call-retire")
	if _, err := envelope.ExecuteConfirmed(ctx, ToolExecutionRequest{
		Access: agent.Assistant(),
		UserID: fx.userID, SessionID: sessionID, ToolCallID: "call-retire", ToolName: "retire_gear", Args: args,
	}); err != nil {
		t.Fatalf("ExecuteConfirmed: %v", err)
	}

	var status string
	var retired bool
	if err := fx.pool.QueryRow(ctx, `SELECT status, is_retired FROM gear WHERE id = $1`, fx.gearID).Scan(&status, &retired); err != nil {
		t.Fatalf("select gear status: %v", err)
	}
	if status != "retired" || !retired {
		t.Fatalf("status=%s retired=%v, want retired/true", status, retired)
	}
}

func TestAddGearComponentRejectsForeignParentComponent(t *testing.T) {
	fx := newGearToolFixture(t)
	ctx := context.Background()
	foreignUserID := fx.insertUser(t)
	foreignGearID := fx.insertGearForUser(t, foreignUserID, "Foreign Bike", "bike", "bike", false)
	foreignComponentID := uuid.NewString()
	if _, err := fx.pool.Exec(ctx, `
		INSERT INTO gear_components (id, gear_id, name, type, status, is_retired)
		VALUES ($1, $2, 'Foreign Chain', 'chain', 'active', false)`,
		foreignComponentID, foreignGearID,
	); err != nil {
		t.Fatalf("insert foreign component: %v", err)
	}
	envelope := gearWriteEnvelope(t, fx, "add_gear_component")
	sessionID := uuid.NewString()
	args := json.RawMessage(`{"gear_id":"` + fx.gearID + `","name":"Child Chain","type":"chain","parent_component_id":"` + foreignComponentID + `"}`)

	if _, err := envelope.PrepareConfirmation(ctx, ToolExecutionRequest{
		Access: agent.Assistant(),
		UserID: fx.userID, SessionID: sessionID, ToolCallID: "call-add-component", ToolName: "add_gear_component", Args: args,
	}); err != nil {
		t.Fatalf("PrepareConfirmation: %v", err)
	}
	confirmEnvelopeTool(t, envelope, sessionID, "call-add-component")
	_, err := envelope.ExecuteConfirmed(ctx, ToolExecutionRequest{
		Access: agent.Assistant(),
		UserID: fx.userID, SessionID: sessionID, ToolCallID: "call-add-component", ToolName: "add_gear_component", Args: args,
	})
	if err == nil || !strings.Contains(err.Error(), "FORBIDDEN") {
		t.Fatalf("ExecuteConfirmed err = %v, want FORBIDDEN", err)
	}
}

func TestAddGearComponentAcceptsParentOnOtherOwnGear(t *testing.T) {
	fx := newGearToolFixture(t)
	ctx := t.Context()
	otherGearID := fx.insertGearForUser(t, fx.userID, "Second Bike", "bike", "bike", false)
	parentID := uuid.NewString()
	if _, err := fx.pool.Exec(ctx, `INSERT INTO gear_components (id, gear_id, name, type) VALUES ($1, $2, 'Chain', 'chain')`,
		parentID, otherGearID); err != nil {
		t.Fatal(err)
	}
	envelope := gearWriteEnvelope(t, fx, "add_gear_component")
	request := ToolExecutionRequest{
		Access: agent.Assistant(),
		UserID: fx.userID, SessionID: uuid.NewString(), ToolCallID: "call-add-component", ToolName: "add_gear_component",
		Args: json.RawMessage(`{"gear_id":"` + fx.gearID + `","name":"Child Chain","type":"chain","parent_component_id":"` + parentID + `"}`),
	}
	if _, err := envelope.PrepareConfirmation(ctx, request); err != nil {
		t.Fatal(err)
	}
	confirmEnvelopeTool(t, envelope, request.SessionID, request.ToolCallID)
	if _, err := envelope.ExecuteConfirmed(ctx, request); err != nil {
		t.Fatal(err)
	}
	var stored string
	if err := fx.pool.QueryRow(ctx, `SELECT parent_component_id::text FROM gear_components WHERE gear_id = $1 AND name = 'Child Chain'`,
		fx.gearID).Scan(&stored); err != nil || stored != parentID {
		t.Fatalf("stored parent = %q, err %v, want %s", stored, err, parentID)
	}
}

func TestRecordGearServiceEventRejectsForeignComponentAtPrepare(t *testing.T) {
	fx := newGearToolFixture(t)
	ctx := context.Background()
	foreignUserID := fx.insertUser(t)
	foreignGearID := fx.insertGearForUser(t, foreignUserID, "Foreign Bike", "bike", "bike", false)
	foreignComponentID := uuid.NewString()
	if _, err := fx.pool.Exec(ctx, `
		INSERT INTO gear_components (id, gear_id, name, type, status, is_retired)
		VALUES ($1, $2, 'Foreign Chain', 'chain', 'active', false)`,
		foreignComponentID, foreignGearID,
	); err != nil {
		t.Fatalf("insert foreign component: %v", err)
	}
	envelope := gearWriteEnvelope(t, fx, "record_gear_service_event")
	args := json.RawMessage(`{"component_id":"` + foreignComponentID + `","performed_at":"2026-05-13","description":"Cleaned"}`)

	_, err := envelope.PrepareConfirmation(ctx, ToolExecutionRequest{
		Access: agent.Assistant(),
		UserID: fx.userID, SessionID: uuid.NewString(), ToolCallID: "call-service", ToolName: "record_gear_service_event", Args: args,
	})
	if err == nil || !strings.Contains(err.Error(), "FORBIDDEN") {
		t.Fatalf("PrepareConfirmation err = %v, want FORBIDDEN", err)
	}
}

func TestUpdateGearDefaultPredicatesRejectsUnknownSport(t *testing.T) {
	fx := newGearToolFixture(t)
	ctx := context.Background()
	envelope := gearWriteEnvelope(t, fx, "update_gear_default_predicates")
	args := json.RawMessage(`{"gear_id":"` + fx.gearID + `","predicates":[{"sport_type":"not_a_sport"}]}`)

	_, err := envelope.PrepareConfirmation(ctx, ToolExecutionRequest{
		Access: agent.Assistant(),
		UserID: fx.userID, SessionID: uuid.NewString(), ToolCallID: "call-predicates", ToolName: "update_gear_default_predicates", Args: args,
	})
	if err == nil {
		t.Fatal("PrepareConfirmation accepted unknown sport predicate")
	}
}

func TestBatchSetActivityGearRequiresPreparedActivityIDs(t *testing.T) {
	ctx := context.Background()
	args := json.RawMessage(`{"gear_id":"` + uuid.NewString() + `","role_key":"primary","selection_ref":"s1:1"}`)

	_, err := BatchSetActivityGearTool().ExecuteWrite(ctx, nil, uuid.NewString(), args)
	if _, ok := errors.AsType[agent.ToolInputError](err); !ok {
		t.Fatalf("ExecuteWrite err = %v, want the arguments of a preparation", err)
	}
}

func TestBatchSetActivityGearSetsConcreteOwnedActivities(t *testing.T) {
	fx := newGearToolFixture(t)
	ctx := context.Background()
	activityA := fx.insertActivity(t, 1200, 600, 10, 10, 0, 0, 0)
	activityB := fx.insertActivity(t, 1300, 700, 20, 20, 0, 0, 0)
	previousA := fx.insertGear(t, "Previous A", "bike", "bike", false)
	previousB := fx.insertGear(t, "Previous B", "bike", "bike", false)
	for activity, gear := range map[string]string{activityA: previousA, activityB: previousB} {
		if _, err := database.SetPrimaryGearForActivityTx(ctx, fx.pool, activity, gear, "user"); err != nil {
			t.Fatal(err)
		}
	}
	envelope := gearWriteEnvelope(t, fx, "batch_set_activity_gear")
	sessionID := uuid.NewString()
	args := json.RawMessage(`{"gear_id":"` + fx.gearID + `","role_key":"primary","selection_ref":"` + previewRef(t, envelope.Deps, fx.userID, sessionID, `{"activity_ids":`+idList(activityA, activityB)+`}`) + `"}`)

	if _, err := envelope.PrepareConfirmation(ctx, ToolExecutionRequest{
		Access: agent.Assistant(),
		UserID: fx.userID, SessionID: sessionID, ToolCallID: "call-batch-concrete", ToolName: "batch_set_activity_gear", Args: args,
	}); err != nil {
		t.Fatalf("PrepareConfirmation: %v", err)
	}
	confirmEnvelopeTool(t, envelope, sessionID, "call-batch-concrete")
	result, err := envelope.ExecuteConfirmed(ctx, ToolExecutionRequest{
		Access: agent.Assistant(),
		UserID: fx.userID, SessionID: sessionID, ToolCallID: "call-batch-concrete", ToolName: "batch_set_activity_gear", Args: args,
	})
	if err != nil {
		t.Fatalf("ExecuteConfirmed: %v", err)
	}
	if result.(map[string]any)["affected_count"] != 2 {
		t.Fatalf("result = %#v, want affected_count 2", result)
	}

	var count int
	if err := fx.pool.QueryRow(ctx, `
		SELECT count(*)
		FROM activity_gear_assignments
		WHERE activity_id IN ($1, $2) AND gear_id = $3 AND role_key = 'primary' AND source = 'user'`,
		activityA, activityB, fx.gearID,
	).Scan(&count); err != nil {
		t.Fatalf("count assignments: %v", err)
	}
	if count != 2 {
		t.Fatalf("assignment count = %d, want 2", count)
	}
	waitForAssignedGearUsage(t, fx, 2, 2500, previousA, previousB)
}

// The envelope invokes the usage callback asynchronously after committing.
// Check both sides in one snapshot so a partial refresh cannot pass.
func waitForAssignedGearUsage(t *testing.T, fx gearToolFixture, activities, distance int, previous ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	for {
		var ready bool
		err := fx.pool.QueryRow(ctx, `SELECT
			count(*) FILTER (WHERE id=$2 AND total_activities=$3 AND total_distance_m=$4) = 1
			AND count(*) FILTER (WHERE id=ANY($5::uuid[]) AND total_activities=0 AND total_distance_m=0) = cardinality($5::uuid[])
			FROM gear WHERE user_id=$1`, fx.userID, fx.gearID, activities, distance, previous).Scan(&ready)
		if err != nil {
			t.Fatal(err)
		}
		if ready {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatal("old and new gear usage did not reflect the committed assignments")
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func TestBatchSetActivityGearRejectsChangedOwnershipBeforeScheduling(t *testing.T) {
	fx := newGearToolFixture(t)
	activity := fx.insertActivity(t, 1200, 600, 10, 10, 0, 0, 0)
	foreign := newGearToolFixture(t)
	other := foreign.insertActivity(t, 1300, 700, 20, 20, 0, 0, 0)
	ctx := t.Context()
	args := json.RawMessage(`{"gear_id":"` + fx.gearID + `","role_key":"primary","activity_ids":["` + activity + `","` + other + `"]}`)
	err := fx.db.WithUserTx(ctx, fx.userID, func(tx pgx.Tx) error {
		var hooks []func(context.Context)
		deps := &WriteExecutionDeps{Deps: &Deps{DB: fx.db}, Tx: tx, AfterCommit: &hooks}
		_, err := executeBatchSetActivityGear(ctx, deps, fx.userID, args)
		if err == nil || !strings.Contains(err.Error(), "FORBIDDEN") || len(hooks) != 0 {
			t.Fatalf("mixed ownership: err=%v hooks=%d", err, len(hooks))
		}
		var partial bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT FROM activity_gear_assignments WHERE user_id=$1 AND activity_id=$2)`, fx.userID, activity).Scan(&partial); err != nil {
			return err
		}
		if partial {
			t.Fatal("mixed ownership wrote the owned subset")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func gearWriteEnvelope(t *testing.T, fx gearToolFixture, allowedTools ...string) *ExecutionEnvelope {
	t.Helper()
	reg := NewRegistry()
	for _, tool := range WriteGearTools() {
		registerWorking(reg, tool)
	}
	return NewExecutionEnvelope(reg, &Deps{
		DB:       fx.db,
		Readonly: testdb.OpenReadonly(t),
		Audit:    agent.NewAuditWriter(fx.db),
		Confirm:  agent.NewConfirmationManager(5 * time.Minute),
		Access:   grantedAccess(allowedTools...),
	})
}

func TestAddGearComponentRejectsNonFinitePurchaseDate(t *testing.T) {
	fx := newGearToolFixture(t)
	ctx := context.Background()
	envelope := gearWriteEnvelope(t, fx, "add_gear_component")
	sessionID := uuid.NewString()
	run := func(callID, date string) error {
		args := json.RawMessage(`{"gear_id":"` + fx.gearID + `","name":"Wheel","type":"wheel","purchase_date":"` + date + `"}`)
		req := ToolExecutionRequest{Access: agent.Assistant(), UserID: fx.userID, SessionID: sessionID, ToolCallID: callID, ToolName: "add_gear_component", Args: args}
		if _, err := envelope.PrepareConfirmation(ctx, req); err != nil {
			t.Fatalf("PrepareConfirmation: %v", err)
		}
		confirmEnvelopeTool(t, envelope, sessionID, callID)
		_, err := envelope.ExecuteConfirmed(ctx, req)
		return err
	}
	if err := run("call-bad-date", "infinity"); err == nil || !strings.Contains(err.Error(), "INVALID_ARGUMENT") {
		t.Fatalf("infinity purchase date: err = %v, want INVALID_ARGUMENT", err)
	}
	if err := run("call-good-date", "2025-03-30"); err != nil {
		t.Fatalf("valid purchase date: %v", err)
	}
	var n int
	if err := fx.pool.QueryRow(ctx, `SELECT count(*) FROM gear_components WHERE gear_id = $1`, fx.gearID).Scan(&n); err != nil || n != 1 {
		t.Fatalf("components = %d (%v), want 1", n, err)
	}
}

func TestActivitySummaryAfterRemoval(t *testing.T) {
	if _, err := activitySummaryName(nil, uuid.NewString(), map[string]any{}); !errors.Is(err, agent.ErrToolForbidden) {
		t.Fatalf("missing activity: %v", err)
	}
}
