package handler

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/agent/tools"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// TestAgentOperationAnswers keeps the answers the settings page is built on.
// Run with UPDATE_AGENT_OPERATION_ANSWERS=1 to write the files anew.
func TestAgentOperationAnswers(t *testing.T) {
	at := time.Date(2031, 5, 4, 8, 30, 0, 0, time.UTC)
	day := 24 * time.Hour
	later := at.Add(2 * time.Hour)
	const planner, reader = "11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222"
	pending := tools.AccountOperation{
		ID: 42, AccessID: planner, AccessName: "Example planner", ToolName: "apply_automation_rule_retroactively", State: tools.OperationPending,
		RequestedAt: at, ExpiresAt: at.Add(30 * day), NeedsApproval: true,
		Summary: "Apply rule 'Evening rides' retroactively to 3 activities", Params: json.RawMessage(`{"rule":"Evening rides"}`),
		Preview:     json.RawMessage(`{"kind":"automation_rule","rule":{"name":"Evening rides","trigger_event":"on_import","is_active":true,"priority":0,"stop_on_match":false,"apply_retroactively":false,"conditions_logic":"and","conditions":[{"field":"sport_type","op":"eq","value":"cycling"}],"condition_groups":[],"actions":[{"action":"set_title","params":{"template":"Evening ride"}}],"branches":null},"target_names":{},"sensitive_actions":[],"filter":{"sport_type":"cycling"},"activity_count":3}`),
		PreviewHash: "a1b2",
	}
	changed := pending
	changed.Summary, changed.PreviewHash = "Apply rule 'Evening rides' retroactively to 4 activities", "c3d4"
	changed.Preview = bytes.Replace(pending.Preview, []byte(`"activity_count":3`), []byte(`"activity_count":4`), 1)
	approved := pending
	approved.State, approved.CompletedAt, approved.Preview, approved.PreviewHash = tools.OperationExecuted, &later, nil, ""
	declined := approved
	declined.State = tools.OperationDeclined
	direct := tools.AccountOperation{
		ID: 41, AccessID: reader, AccessName: "Example reader", AccessEnded: true, ToolName: "create_tag", State: tools.OperationExecuted,
		RequestedAt: at.Add(-day), ExpiresAt: at.Add(29 * day), CompletedAt: new(at.Add(-day)),
		Summary: "Create new tag 'Evening'", Params: json.RawMessage(`{"tag":"Evening","kind":"plain"}`),
	}
	expired, ended := approved, direct
	expired.ID, expired.State, expired.CompletedAt, expired.ExpiresAt = 40, tools.OperationExpired, nil, at.Add(-day)
	ended.ID, ended.State, ended.CompletedAt, ended.NeedsApproval = 39, tools.OperationEnded, nil, true

	accesses := []agentOperationAccess{{ID: planner, Name: "Example planner"}, {ID: reader, Name: "Example reader", Ended: true}}
	area := func(id agent.ReadScope, tools ...externalWriteTool) externalWriteArea {
		return externalWriteArea{id, tools}
	}
	tool := func(name string, approval tools.ExternalApprovalNeed, areas ...agent.ReadScope) externalWriteTool {
		return externalWriteTool{Name: name, Approval: approval, RequiresAreas: areas, Available: true}
	}
	for name, answer := range map[string]any{
		"access": externalAccessResponse{
			ID: planner, Name: "Example planner", ReadScopes: []agent.ReadScope{agent.ScopeActivities, agent.ScopeTags},
			WriteScopes: []agent.ReadScope{agent.ScopeTags}, Version: "1935736200000000",
			Status: "active", KeyPrefix: "sk_example12", CreatedAt: at, KeyCreatedAt: &at,
		},
		"access_update": map[string]any{
			"name": "Example planner", "read_scopes": []string{"activities", "tags"}, "write_scopes": []string{"tags"}, "version": "1935736200000000",
		},
		"access_update_outdated": model.ProblemDetail{
			Type: "about:blank", Title: "Conflict", Status: 409, Detail: "the access was changed in the meantime", Code: "access_changed", Instance: "/api/v1/agent/accesses/" + planner,
		},
		"rights_catalog_external": map[string]any{"external_write_areas": []externalWriteArea{
			area(agent.ScopeActivities, tool("rename_activity", tools.ApprovalNever, agent.ScopeActivities), tool("tag_activity", tools.ApprovalNever, agent.ScopeActivities, agent.ScopeTags)),
			area(agent.ScopeTags, tool("create_automation_rule", tools.ApprovalSometimes, agent.ScopeTags), tool("delete_tag", tools.ApprovalAlways, agent.ScopeTags)),
		}},
		"operations_pending": agentOperationListResponse{Operations: []agentOperationResponse{agentOperation(pending)}, Accesses: accesses},
		"operations_all": agentOperationListResponse{
			Operations: []agentOperationResponse{agentOperation(approved), agentOperation(direct), agentOperation(expired), agentOperation(ended)},
			NextBefore: new(int64(39)), Accesses: accesses,
		},
		"approve":          approveAgentOperationRequest{PreviewHash: "a1b2"},
		"approve_executed": agentDecisionResponse{Operation: agentOperation(approved)},
		"approve_changed":  agentDecisionResponse{Operation: agentOperation(changed), Changed: true},
		"approve_refused": agentOperationProblem{ProblemDetail: model.ProblemDetail{
			Type: "about:blank", Title: "Conflict", Status: 409, Detail: "the access may not read or change what the change needs",
			Code: "operation_area_closed", Instance: "/api/v1/agent/operations/42/approve",
		}, Areas: []string{"gear"}},
		"decline": agentDecisionResponse{Operation: agentOperation(declined)},
		"notification": model.Notification{
			ID: "33333333-3333-4333-8333-333333333333", UserID: "44444444-4444-4444-8444-444444444444", Category: "agent",
			Title: "Example planner: change awaits your approval", CreatedAt: at,
			Data: map[string]any{
				"key": "notifications.agent.changeWaiting", "message_key": "notifications.agent.changeWaiting",
				"params": map[string]any{"access": "Example planner", "access_id": planner}, "message_params": map[string]any{"access": "Example planner", "access_id": planner},
			},
		},
	} {
		got, err := json.MarshalIndent(answer, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, '\n')
		path := filepath.Join("testdata", "agent_operations", name+".json")
		if os.Getenv("UPDATE_AGENT_OPERATION_ANSWERS") == "1" {
			if err := os.WriteFile(path, got, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if want, err := os.ReadFile(path); err != nil || !bytes.Equal(got, want) {
			t.Errorf("%s differs from %s (%v):\n%s", name, path, err, got)
		}
	}
}

func TestAgentOperationWorkshopConflicts(t *testing.T) {
	for err, code := range map[error]string{database.ErrWorkshopBusy: "operation_busy", tools.ErrWorkshopOvertaken: "operation_workshop_overtaken"} {
		rec := httptest.NewRecorder()
		writeAgentOperationError(rec, httptest.NewRequest(http.MethodPost, "/approve", nil), err)
		var problem agentOperationProblem
		if json.Unmarshal(rec.Body.Bytes(), &problem) != nil || rec.Code != http.StatusConflict || problem.Code != code {
			t.Fatalf("%d: %s", rec.Code, rec.Body.String())
		}
	}
}
