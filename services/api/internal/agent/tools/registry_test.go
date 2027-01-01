package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/agent/llmwire"
)

func TestGatewayRead(t *testing.T) {
	reg := NewRegistry()
	reg.Register(&Tool{
		Name:        "read_activity",
		Group:       GroupOther,
		ForeignText: ForeignTextNone,
		Rights:      rightsIn(agent.ScopePublic),
		Description: "Read an activity",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"}}}`),
		Permission:  PermissionRead,
		ExecuteRead: func(ctx context.Context, deps *Deps, userID string, args json.RawMessage) (any, error) {
			if userID != "user-1" {
				t.Fatalf("unexpected userID: %s", userID)
			}
			return map[string]string{"ok": "yes"}, nil
		},
	})

	result, err := readValue(t, reg, "read_activity", `{"id":"a1"}`)
	if err != nil {
		t.Fatalf("Read returned error: %v", err)
	}
	if result.(map[string]string)["ok"] != "yes" {
		t.Fatalf("unexpected result: %#v", result)
	}
}

// readValue runs a read as a user who enabled the write tool of these tests.
func readValue(t *testing.T, reg *Registry, name, args string) (any, error) {
	t.Helper()
	outcome, err := NewGateway(reg, &Deps{Access: grantedAccess("update_activity")}).Read(t.Context(), ReadRequest{
		Access: agent.Assistant(),
		UserID: "user-1", ToolName: name, Args: json.RawMessage(args),
	})
	return outcome.Result.Result, err
}

func TestGatewayReadUnknownTool(t *testing.T) {
	reg := NewRegistry()
	_, err := readValue(t, reg, "missing", "")
	if err == nil || !strings.Contains(err.Error(), "unknown tool") {
		t.Fatalf("expected unknown tool error, got %v", err)
	}
}

func TestGatewayReadRejectsWriteTool(t *testing.T) {
	reg := NewRegistry()
	reg.Register(&Tool{
		Name:        "update_activity",
		Group:       GroupOther,
		ForeignText: ForeignTextNone,
		Impact:      impactSingle,
		Rights:      rightsIn(agent.ScopePublic),
		Description: "Update an activity",
		InputSchema: json.RawMessage(`{"type":"object"}`),
		Permission:  PermissionWriteSafe,
		ExecuteRead: func(ctx context.Context, deps *Deps, userID string, args json.RawMessage) (any, error) {
			return "should not run", nil
		},
	})
	_, err := readValue(t, reg, "update_activity", "")
	if !errors.Is(err, ErrWriteToolRequiresEnvelope) {
		t.Fatalf("expected ErrWriteToolRequiresEnvelope, got %v", err)
	}
}

func TestRegistryValidateSchemas(t *testing.T) {
	reg := NewRegistry()
	reg.Register(&Tool{
		Name:        "broken",
		Group:       GroupOther,
		ForeignText: ForeignTextNone,
		Rights:      rightsIn(agent.ScopePublic),
		Description: "Broken schema",
		InputSchema: json.RawMessage(`{"type": 12}`),
		Permission:  PermissionRead,
	})

	err := reg.ValidateSchemas()
	if err == nil || !strings.Contains(err.Error(), "compile input schema for broken") {
		t.Fatalf("expected schema compile error, got %v", err)
	}
}

func TestCatalogFiltersWriteTools(t *testing.T) {
	reg := NewRegistry()
	reg.Register(&Tool{
		Name:        "read_activity",
		Group:       GroupOther,
		ForeignText: ForeignTextNone,
		Rights:      rightsIn(agent.ScopePublic),
		Description: "Read an activity",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"}}}`),
		Permission:  PermissionRead,
	})
	reg.Register(&Tool{
		Name:                 "update_activity",
		Group:                GroupOther,
		ForeignText:          ForeignTextNone,
		Impact:               impactSingle,
		Rights:               rightsIn(agent.ScopePublic),
		Description:          "Update an activity",
		InputSchema:          json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"}}}`),
		Permission:           PermissionWriteSafe,
		RequiresConfirmation: true,
		AuditMode:            AuditWrite,
	})

	request := agent.ToolCatalogRequest{Access: agent.Assistant()}
	settings := agent.DefaultAccessSettings()
	settings.AllowedWriteTools = []string{"update_activity"}
	if catalog := reg.Catalog(request, agent.NewAccessRights(settings), nil); len(catalog.Visible) != 1 || !offers(catalog, "read_activity") {
		t.Fatalf("expected only read tool, got %#v", catalog.Visible)
	}
	if catalog := reg.Catalog(request, defaultRights("update_activity"), nil); len(catalog.Visible) != 2 || !offers(catalog, "read_activity") || !offers(catalog, "update_activity") {
		t.Fatalf("expected read and allowed write tool, got %#v", catalog.Visible)
	}
}

func TestAgentCapabilityManifestTool(t *testing.T) {
	reg := NewRegistry()
	reg.Register(&Tool{Name: "query_activities", Group: GroupActivities, Rights: rightsIn(agent.ScopeActivities), ForeignText: ForeignTextNone, InputSchema: json.RawMessage(`{"type":"object"}`), Permission: PermissionRead})
	reg.Register(GetAgentServiceStatusTool())
	reg.Register(AgentCapabilityManifestTool(reg))

	result, err := readValue(t, reg, "get_agent_capability_manifest", `{}`)
	if err != nil {
		t.Fatalf("Read returned error: %v", err)
	}
	got := result.(map[string]any)
	if got["status"] != "ok" {
		t.Fatalf("status = %#v, want ok", got["status"])
	}
	capabilities := got["capabilities"].([]map[string]any)
	if len(capabilities) == 0 {
		t.Fatalf("capabilities missing: %#v", got)
	}
	if !strings.Contains(fmt.Sprint(capabilities), "query_activities") {
		t.Fatalf("capabilities not generated from registry: %#v", capabilities)
	}
	if !strings.Contains(fmt.Sprint(capabilities), "get_agent_service_status") {
		t.Fatalf("capabilities missing service status tool: %#v", capabilities)
	}
	if !strings.Contains(fmt.Sprint(got["tool_loading"]), "load_tools") {
		t.Fatalf("tool_loading does not describe load_tools: %#v", got["tool_loading"])
	}
}

func TestAgentToolRuntimePublicToolCallArgsFailsClosedForUnknownTools(t *testing.T) {
	reg := NewRegistry()
	reg.Register(&Tool{Name: "read_activity", Group: GroupOther, ForeignText: ForeignTextNone, Rights: rightsIn(agent.ScopePublic), InputSchema: json.RawMessage(`{"type":"object"}`), Permission: PermissionRead})
	runtime := NewAgentToolRuntime(NewGateway(reg, nil))

	if _, include := runtime.PublicToolCallArgs("missing_tool", json.RawMessage(`{"secret":"value"}`)); include {
		t.Fatal("PublicToolCallArgs exposed args for an unknown tool")
	}
	if args, include := runtime.PublicToolCallArgs("read_activity", json.RawMessage(`{"id":"a1"}`)); !include || string(args) != `{"id":"a1"}` {
		t.Fatalf("PublicToolCallArgs for read tool = include %v args %s", include, args)
	}
}

func TestCanonicalParamsPorted(t *testing.T) {
	if ModifierFilterParams["is_virtual"]["description"] == "" {
		t.Fatalf("modifier params missing is_virtual description")
	}
}

func TestCatalogRespectsGlobalWriteDisableAndAllowList(t *testing.T) {
	reg := writeRightsTestRegistry()
	settings := agent.DefaultAccessSettings()
	settings.AllowedWriteTools = []string{"update_activity"}
	if offers(reg.Catalog(agent.ToolCatalogRequest{Access: agent.Assistant()}, agent.NewAccessRights(settings), nil), "update_activity") {
		t.Fatal("disabled write tool is offered")
	}
	catalog := reg.Catalog(agent.ToolCatalogRequest{Access: agent.Assistant()}, defaultRights("update_activity"), nil)
	if !offers(catalog, "read_activity") || !offers(catalog, "update_activity") || offers(catalog, "delete_activity") {
		t.Fatalf("offer does not follow the allow list: %#v", catalog.Visible)
	}
}

func TestCatalogDefinitionsDoNotLeakMetadata(t *testing.T) {
	reg := writeRightsTestRegistry()
	var defs []llmwire.ToolDefinition
	for _, info := range reg.Catalog(agent.ToolCatalogRequest{Access: agent.Assistant()}, defaultRights("update_activity"), nil).Visible {
		defs = append(defs, info.Definition)
	}
	raw, err := json.Marshal(defs)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"permission", "audit_mode", "mutation_mode", "requires_confirmation"} {
		if jsonContains(raw, forbidden) {
			t.Fatalf("LLM tool definitions leaked %q in %s", forbidden, raw)
		}
	}
}

func writeRightsTestRegistry() *Registry {
	reg := NewRegistry()
	reg.Register(&Tool{
		Name:        "read_activity",
		Group:       GroupOther,
		ForeignText: ForeignTextNone,
		Rights:      rightsIn(agent.ScopePublic),
		Description: "Read activity",
		InputSchema: json.RawMessage(`{"type":"object"}`),
		Permission:  PermissionRead,
	})
	reg.Register(&Tool{
		Name:                 "update_activity",
		Group:                GroupOther,
		ForeignText:          ForeignTextNone,
		Impact:               impactSingle,
		Rights:               rightsIn(agent.ScopePublic),
		Description:          "Update activity",
		InputSchema:          json.RawMessage(`{"type":"object"}`),
		Permission:           PermissionWriteSafe,
		RequiresConfirmation: true,
		AuditMode:            AuditWrite,
		ExecuteWrite: func(ctx context.Context, deps *WriteExecutionDeps, userID string, args json.RawMessage) (any, error) {
			return map[string]any{"updated": true}, nil
		},
	})
	reg.Register(&Tool{
		Name:                 "delete_activity",
		Group:                GroupOther,
		ForeignText:          ForeignTextNone,
		Impact:               impactSingle,
		Rights:               rightsIn(agent.ScopePublic),
		Description:          "Delete activity",
		InputSchema:          json.RawMessage(`{"type":"object"}`),
		Permission:           PermissionWriteDestructive,
		RequiresConfirmation: true,
		AuditMode:            AuditWrite,
		ExecuteWrite: func(ctx context.Context, deps *WriteExecutionDeps, userID string, args json.RawMessage) (any, error) {
			return map[string]any{"deleted": true}, nil
		},
	})
	return reg
}

func jsonContains(raw []byte, value string) bool {
	var decoded any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return false
	}
	return containsStringValue(decoded, value)
}

func containsStringValue(v any, value string) bool {
	switch x := v.(type) {
	case string:
		return x == value
	case []any:
		for _, item := range x {
			if containsStringValue(item, value) {
				return true
			}
		}
	case map[string]any:
		for key, item := range x {
			if key == value || containsStringValue(item, value) {
				return true
			}
		}
	}
	return false
}

func TestModelToolSchemaRoots(t *testing.T) {
	reg := NewRegistry()
	RegisterAll(reg)
	for name, tool := range reg.tools {
		var root map[string]json.RawMessage
		if err := json.Unmarshal(tool.definition(agent.Assistant()).InputSchema, &root); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for _, keyword := range []string{"allOf", "anyOf", "oneOf", "not", "enum"} {
			if _, found := root[keyword]; found {
				t.Errorf("%s: unsupported top-level keyword %s", name, keyword)
			}
		}
	}
}
