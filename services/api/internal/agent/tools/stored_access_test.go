package tools

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
)

// Two gateways on one database stand for two API processes. A right the user
// takes back in one ends with the next call in the other.
func TestStoredRightsReachEveryInstance(t *testing.T) {
	db, userID := executionEnvelopeTestDB(t)
	reg, calls := recordingRegistry()
	const write = "create_gear"
	instance := func() *Gateway {
		confirm := agent.NewConfirmationManagerWithPool(db.Pool, time.Minute)
		t.Cleanup(confirm.Close)
		deps := actionDepsWithConfirm(db, userID, confirm)
		deps.Access = agent.StoredAccess(db)
		return NewGateway(reg, deps)
	}
	first, second := instance(), instance()
	save := func(access database.AgentAccess) {
		t.Helper()
		if err := db.SaveAssistantAccess(t.Context(), userID, access); err != nil {
			t.Fatal(err)
		}
	}
	read := func(gateway *Gateway, tool string) error {
		_, err := gateway.Read(t.Context(), ReadRequest{Access: agent.Assistant(), UserID: userID, SessionID: uuid.NewString(), ToolCallID: "call", ToolName: tool, Args: json.RawMessage(`{}`)})
		return err
	}
	prepare := func(gateway *Gateway, sessionID string) (*PreparedAction, error) {
		return gateway.PrepareAction(t.Context(), ConfirmableActionRequest{Caller: CallerContext{Access: agent.Assistant()}, UserID: userID, SessionID: sessionID, ToolCallID: "write", ToolName: write, Args: json.RawMessage(`{}`)})
	}
	offered := func(gateway *Gateway, tool string) bool {
		return offers(NewAgentToolRuntime(gateway).ToolCatalog(t.Context(), agent.ToolCatalogRequest{UserID: userID}), tool)
	}

	// Without a stored row the defaults apply: reading yes, writing no.
	if err := read(first, "gear_list"); err != nil || calls["gear_list"] != 1 {
		t.Fatalf("read with default rights: %v", err)
	}
	if _, err := prepare(first, uuid.NewString()); !errors.As(err, new(*agent.AccessDeniedError)) {
		t.Fatalf("write with default rights: %v", err)
	}

	save(database.AgentAccess{ReadScopes: []string{"gear", "health"}, WriteEnabled: true, AllowedWriteTools: []string{write}})
	sessionID := uuid.NewString()
	prepared, err := prepare(first, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	confirmEnvelopeTool(t, first.ExecutionEnvelope, sessionID, "write")

	save(database.AgentAccess{ReadScopes: []string{"health"}, WriteEnabled: true, AllowedWriteTools: []string{write}})
	denied, ok := errors.AsType[*agent.AccessDeniedError](read(second, "gear_list"))
	if !ok || !slices.Equal(denied.Areas, []agent.ReadScope{agent.ScopeGear}) {
		t.Fatalf("read in the other instance after the right was taken away: %v", denied)
	}
	if _, err := second.ExecuteConfirmedAction(t.Context(), prepared.ActionID, userID); !errors.As(err, new(*agent.AccessDeniedError)) {
		t.Fatalf("confirmed write in the other instance: %v", err)
	}
	if offered(second, "gear_list") || !offered(second, "get_health_status") {
		t.Error("the catalog of the other instance does not follow the stored rights")
	}
	if calls["gear_list"] != 1 || calls[write] != 0 {
		t.Errorf("calls = %v", calls)
	}
}
