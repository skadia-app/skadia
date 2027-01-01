package tools

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// accessesWith answers for the named accesses only.
func accessesWith(settings map[agent.AccessRef]agent.AccessSettings) agent.AccessLoader {
	return func(_ context.Context, _ string, access agent.AccessRef) (*agent.AccessSettings, error) {
		if found, ok := settings[access]; ok {
			return &found, nil
		}
		return nil, database.ErrAccessNotFound
	}
}

// Two accesses of one account are kept apart in the list, in a call and in a
// free query, and neither takes on the rights of the assistant.
func TestEveryAccessHasItsOwnRights(t *testing.T) {
	db, userID := strictEnvelopeDB(t)
	if err := db.OpenReadonly(t.Context(), testdb.ReadonlyDSN(t)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.ReadonlyPool.Close)
	rides, garage := storedAccess(t, userID, "activities", "sql"), storedAccess(t, userID, "gear", "sql")
	ctx := dbaccount.As(t.Context(), userID)
	if err := db.SaveAssistantAccess(ctx, userID, database.AgentAccess{ReadScopes: []string{"health"}}); err != nil {
		t.Fatal(err)
	}
	reg, calls := recordingRegistry()
	sql := NewRegistry()
	sql.Register(RunSQLTool())
	deps := &Deps{DB: db, SQLAgent: agent.NewSQLAgent(db), Audit: agent.NewAuditWriter(db), Access: agent.StoredAccess(db)}
	gateway, queries := NewGateway(reg, deps), NewGateway(sql, deps)

	tools := map[string]string{"query_activities": "activities", "gear_list": "gear", "get_health_status": "health"}
	for _, tc := range []struct {
		access agent.AccessRef
		area   string
	}{{rides, "activities"}, {garage, "gear"}, {agent.Assistant(), "health"}} {
		catalog, err := gateway.Catalog(ctx, agent.ToolCatalogRequest{UserID: userID, Access: tc.access, SQLEnabled: true})
		if err != nil {
			t.Fatal(err)
		}
		for name, area := range tools {
			clear(calls)
			open := area == tc.area
			_, err := gateway.Read(ctx, ReadRequest{UserID: userID, Access: tc.access, ToolName: name, Args: json.RawMessage(`{}`)})
			if denied := errors.As(err, new(*agent.AccessDeniedError)); offers(catalog, name) != open || denied == open || (calls[name] == 1) != open {
				t.Errorf("%s with the rights for %s: listed %t, %v, %d runs", name, tc.area, offers(catalog, name), err, calls[name])
			}
		}
		if tc.access.IsAssistant() {
			continue
		}
		for table, area := range map[string]string{"activities": "activities", "gear": "gear"} {
			args, _ := json.Marshal(map[string]string{"sql": "SELECT count(*) FROM " + table})
			_, err := queries.Read(ctx, ReadRequest{UserID: userID, Access: tc.access, SessionID: uuid.NewString(), ToolCallID: table, ToolName: "run_sql", Args: args})
			if open := area == tc.area; open != (err == nil) || !open && !errors.As(err, new(*agent.AccessDeniedError)) {
				t.Errorf("query of %s with the rights for %s: %v", table, tc.area, err)
			}
		}
	}
}

// storedAccess stores an external access of the account.
func storedAccess(t *testing.T, userID string, scopes ...string) agent.AccessRef {
	t.Helper()
	var id string
	if err := testdb.Open(t).QueryRow(t.Context(), `
		INSERT INTO agent_accesses (user_id, kind, name, read_scopes)
		VALUES ($1, 'external', $2, to_jsonb($3::text[])) RETURNING id::text`, userID, "Agent "+uuid.NewString()[:8], append([]string{}, scopes...)).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return agent.ExternalAccess(id)
}

// Without an access that is found, nothing is allowed: no data, no change and
// not even the map. The assistant could do all of it here.
func TestUnknownAccessMayDoNothing(t *testing.T) {
	db, userID := strictEnvelopeDB(t)
	_, other := executionEnvelopeTestDB(t)
	ctx := dbaccount.As(t.Context(), userID)
	reg, calls := recordingRegistry()
	scopes := make([]string, 0)
	for _, scope := range agent.ReadScopes() {
		scopes = append(scopes, string(scope.ID))
	}
	if err := db.SaveAssistantAccess(ctx, userID, database.AgentAccess{ReadScopes: scopes, WriteEnabled: true, AllowedWriteTools: writeToolNames(reg)}); err != nil {
		t.Fatal(err)
	}
	var assistantID string
	if err := testdb.Open(t).QueryRow(ctx, `SELECT id::text FROM agent_accesses WHERE user_id = $1`, userID).Scan(&assistantID); err != nil {
		t.Fatal(err)
	}
	stored := agent.StoredAccess(db)
	accesses := map[string]agent.AccessRef{
		"none":              {},
		"unknown":           agent.ExternalAccess(uuid.NewString()),
		"no ID":             agent.ExternalAccess("synthetic"),
		"empty ID":          agent.ExternalAccess(""),
		"other account":     storedAccess(t, other, scopes...),
		"ID of the chat":    agent.ExternalAccess(assistantID),
		"cannot be loaded":  storedAccess(t, userID, scopes...),
		"nothing but found": storedAccess(t, userID),
	}
	for name, access := range accesses {
		t.Run(name, func(t *testing.T) {
			load := stored
			if name == "cannot be loaded" {
				load = func(context.Context, string, agent.AccessRef) (*agent.AccessSettings, error) {
					return nil, errors.New("synthetic failure")
				}
			}
			gateway := NewGateway(reg, &Deps{Access: load})
			request := agent.ToolCatalogRequest{UserID: userID, Access: access, SQLEnabled: true}
			catalog, err := gateway.Catalog(ctx, request)
			if name == "nothing but found" {
				// The difference an entrance can rely on, and what the
				// others must not get.
				if err != nil || catalog.RightsUnavailable || !offers(catalog, publicTool(t, reg)) {
					t.Errorf("an access without areas: %v, %d tools", err, len(catalog.Visible))
				}
				return
			}
			if err == nil || !catalog.RightsUnavailable || len(catalog.Visible) != 0 {
				t.Errorf("list = %v, %d tools, unavailable %t", err, len(catalog.Visible), catalog.RightsUnavailable)
			}
			clear(calls)
			for _, tool := range reg.Names() {
				described, _ := reg.Get(tool)
				call := ToolExecutionRequest{UserID: userID, Access: access, SessionID: uuid.NewString(), ToolCallID: "call", ToolName: tool, Args: validArgs(described)}
				_, read := gateway.Read(ctx, ReadRequest{ToolExecutionRequest: call, CanAsk: true})
				_, write := gateway.PrepareAction(ctx, ConfirmableActionRequest{UserID: userID, SessionID: call.SessionID, ToolCallID: "call", ToolName: tool, Args: call.Args, Caller: CallerContext{Access: access}})
				for step, err := range map[string]error{"call": read, "decision": gateway.Authorize(ctx, call), "change": write} {
					denied, ok := errors.AsType[*agent.AccessDeniedError](err)
					if step == "change" && described.Permission == PermissionRead {
						ok = err != nil // no change at all
						denied = &agent.AccessDeniedError{Reason: agent.ToolUnavailableRights}
					}
					if !ok || denied.Reason != agent.ToolUnavailableRights {
						t.Errorf("%s of %s: %v", step, tool, err)
					}
				}
			}
			if len(calls) != 0 {
				t.Errorf("tools ran: %v", calls)
			}
		})
	}
	// The counter-test: the same tools answer the assistant.
	gateway := NewAgentToolRuntime(NewGateway(reg, &Deps{Access: stored}))
	if catalog := gateway.ToolCatalog(ctx, agent.ToolCatalogRequest{UserID: userID, SQLEnabled: true}); len(catalog.Visible) != len(reg.Names()) {
		t.Errorf("the assistant sees %d of %d tools: %v", len(catalog.Visible), len(reg.Names()), catalog.Unavailable)
	}
}

// The last check before a change reads over the connection the change holds.
func TestStoredAccessInTransaction(t *testing.T) {
	db, userID := strictEnvelopeDB(t)
	program := storedAccess(t, userID, "gear")
	ctx := dbaccount.As(t.Context(), userID)
	if err := db.SaveAssistantAccess(ctx, userID, database.AgentAccess{ReadScopes: []string{"health"}}); err != nil {
		t.Fatal(err)
	}
	err := db.WithUserTx(ctx, userID, func(tx pgx.Tx) error {
		// Only the transaction sees the change.
		if _, err := tx.Exec(ctx, `UPDATE agent_accesses SET read_scopes = read_scopes || '["tags"]' WHERE user_id = $1`, userID); err != nil {
			return err
		}
		for access, area := range map[agent.AccessRef]agent.ReadScope{program: agent.ScopeGear, agent.Assistant(): agent.ScopeHealth} {
			rights, err := agent.StoredAccess(db).Rights(agent.ReadAccessIn(ctx, tx), userID, access)
			if want := []agent.ReadScope{area, agent.ScopeTags}; err != nil || !rights.CanRead(area) || !rights.CanRead(agent.ScopeTags) || len(rights.ReadableAreas()) != len(want) {
				t.Errorf("%s: %v, %v", access, rights.ReadableAreas(), err)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func publicTool(t *testing.T, reg *Registry) string {
	t.Helper()
	for _, name := range reg.Names() {
		if tool, _ := reg.Get(name); tool.Audience == AudienceEveryone && slices.Equal(tool.Rights.Areas, []agent.ReadScope{agent.ScopePublic}) {
			return name
		}
	}
	t.Fatal("no public tool")
	return ""
}

// A prepared change keeps the access it was asked for through, and the rights
// of that access decide when it starts.
func TestChangeBelongsToItsAccess(t *testing.T) {
	for name, revoke := range map[string]bool{"kept": false, "taken back": true} {
		t.Run(name, func(t *testing.T) {
			db, userID := executionEnvelopeTestDB(t)
			writes := 0
			reg := NewRegistry()
			reg.Register(testWriteTool("update_activity", func(context.Context, *WriteExecutionDeps, string, json.RawMessage) (any, error) {
				writes++
				return map[string]any{"status": "ok"}, nil
			}))
			program := agent.ExternalAccess(uuid.NewString())
			allowed := defaultSettings("update_activity")
			settings := map[agent.AccessRef]agent.AccessSettings{program: allowed, agent.Assistant(): allowed}
			deps := actionDeps(t, db, userID)
			deps.Access = accessesWith(settings)
			gateway := NewGateway(reg, deps)
			req := ConfirmableActionRequest{UserID: userID, SessionID: uuid.NewString(), ToolCallID: "write", ToolName: "update_activity", Args: json.RawMessage(`{"id":"a"}`), Caller: CallerContext{Access: program}}
			action, err := gateway.PrepareAction(t.Context(), req)
			if err != nil {
				t.Fatal(err)
			}
			if revoke {
				settings[program] = defaultSettings()
			}
			confirmEnvelopeTool(t, gateway.ExecutionEnvelope, req.SessionID, req.ToolCallID)
			_, err = gateway.ExecuteConfirmedAction(t.Context(), action.ActionID, userID)
			if denied := errors.As(err, new(*agent.AccessDeniedError)); denied != revoke || (writes == 0) != revoke {
				t.Errorf("%v after %d writes", err, writes)
			}
		})
	}
}

func TestStoredAccessOfAChange(t *testing.T) {
	id := uuid.NewString()
	for name, tc := range map[string]struct {
		detail string
		want   agent.AccessRef
	}{
		"no detail":          {"", agent.Assistant()},
		"before the access":  {`{"caller":{"transport":"internal_chat"}}`, agent.Assistant()},
		"chat":               {`{"caller":{"access":"assistant"}}`, agent.Assistant()},
		"program":            {`{"caller":{"access":"external:` + id + `"}}`, agent.ExternalAccess(id)},
		"named none":         {`{"caller":{"access":""}}`, agent.AccessRef{}},
		"unknown":            {`{"caller":{"access":"synthetic"}}`, agent.AccessRef{}},
		"cannot be read":     {`{"caller":`, agent.AccessRef{}},
		"access of no shape": {`{"caller":{"access":7}}`, agent.AccessRef{}},
	} {
		if got := callerFromDetail(json.RawMessage(tc.detail)).Access; got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
	for _, access := range []agent.AccessRef{{}, agent.Assistant(), agent.ExternalAccess(id)} {
		raw, err := json.Marshal(actionDetail{Caller: CallerContext{Access: access}})
		if got := callerFromDetail(raw).Access; err != nil || got != access {
			t.Errorf("%q comes back as %q from %s, %v", access, got, raw, err)
		}
	}
}
