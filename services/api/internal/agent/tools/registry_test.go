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

func TestRegistryExecuteRead(t *testing.T) {
	reg := NewRegistry()
	reg.Register(&Tool{
		Name:        "read_activity",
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

	result, err := reg.ExecuteRead(context.Background(), nil, "user-1", "read_activity", json.RawMessage(`{"id":"a1"}`))
	if err != nil {
		t.Fatalf("ExecuteRead returned error: %v", err)
	}
	if result.(map[string]string)["ok"] != "yes" {
		t.Fatalf("unexpected result: %#v", result)
	}
}

func TestRegistryExecuteReadUnknownTool(t *testing.T) {
	reg := NewRegistry()
	_, err := reg.ExecuteRead(context.Background(), nil, "user-1", "missing", nil)
	if err == nil || !strings.Contains(err.Error(), "unknown tool") {
		t.Fatalf("expected unknown tool error, got %v", err)
	}
}

func TestRegistryExecuteReadRejectsWriteTool(t *testing.T) {
	reg := NewRegistry()
	reg.Register(&Tool{
		Name:        "update_activity",
		Description: "Update an activity",
		InputSchema: json.RawMessage(`{"type":"object"}`),
		Permission:  PermissionWriteSafe,
		ExecuteRead: func(ctx context.Context, deps *Deps, userID string, args json.RawMessage) (any, error) {
			return "should not run", nil
		},
	})
	_, err := reg.ExecuteRead(context.Background(), nil, "user-1", "update_activity", nil)
	if !errors.Is(err, ErrWriteToolRequiresEnvelope) {
		t.Fatalf("expected ErrWriteToolRequiresEnvelope, got %v", err)
	}
}

func TestRegistryValidateSchemas(t *testing.T) {
	reg := NewRegistry()
	reg.Register(&Tool{
		Name:        "broken",
		Description: "Broken schema",
		InputSchema: json.RawMessage(`{"type": 12}`),
		Permission:  PermissionRead,
	})

	err := reg.ValidateSchemas()
	if err == nil || !strings.Contains(err.Error(), "compile input schema for broken") {
		t.Fatalf("expected schema compile error, got %v", err)
	}
}

func TestRegistryDefinitionsFilterWriteTools(t *testing.T) {
	reg := NewRegistry()
	reg.Register(&Tool{
		Name:        "read_activity",
		Description: "Read an activity",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"}}}`),
		Permission:  PermissionRead,
	})
	reg.Register(&Tool{
		Name:                 "update_activity",
		Description:          "Update an activity",
		InputSchema:          json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"}}}`),
		Permission:           PermissionWriteSafe,
		RequiresConfirmation: true,
		AuditMode:            AuditWrite,
	})

	defs := reg.Definitions([]string{"read_activity", "update_activity"}, &agent.ChatPreferences{
		ChatWriteToolsEnabled: false,
		ChatAllowedWriteTools: []string{"update_activity"},
	})
	if len(defs) != 1 || defs[0].Name != "read_activity" {
		t.Fatalf("expected only read tool, got %#v", defs)
	}

	defs = reg.Definitions([]string{"read_activity", "update_activity"}, &agent.ChatPreferences{
		ChatWriteToolsEnabled: true,
		ChatAllowedWriteTools: []string{"update_activity"},
	})
	if len(defs) != 2 || defs[0].Name != "read_activity" || defs[1].Name != "update_activity" {
		t.Fatalf("expected read and allowed write tool, got %#v", defs)
	}
}

func TestRegistryAddEnabledWriteTools(t *testing.T) {
	reg := NewRegistry()
	reg.Register(&Tool{Name: "read_activity", InputSchema: json.RawMessage(`{"type":"object"}`), Permission: PermissionRead})
	reg.Register(&Tool{Name: "delete_activity", InputSchema: json.RawMessage(`{"type":"object"}`), Permission: PermissionWriteDestructive})
	reg.Register(&Tool{Name: "update_activity", InputSchema: json.RawMessage(`{"type":"object"}`), Permission: PermissionWriteSafe})

	filter := reg.AddEnabledWriteTools([]string{"read_activity"}, &agent.ChatPreferences{
		ChatWriteToolsEnabled: true,
		ChatAllowedWriteTools: []string{"update_activity"},
	})
	if strings.Join(filter, ",") != "read_activity" {
		t.Fatalf("unexpected filter: %#v", filter)
	}
}

func TestAgentCapabilityManifestTool(t *testing.T) {
	reg := NewRegistry()
	reg.Register(&Tool{Name: "query_activities", InputSchema: json.RawMessage(`{"type":"object"}`), Permission: PermissionRead})
	reg.Register(GetAgentServiceStatusTool())
	reg.Register(AgentCapabilityManifestTool(reg))

	result, err := reg.ExecuteRead(context.Background(), nil, "user-1", "get_agent_capability_manifest", json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("ExecuteRead returned error: %v", err)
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
	reg.Register(&Tool{Name: "read_activity", InputSchema: json.RawMessage(`{"type":"object"}`), Permission: PermissionRead})
	runtime := NewAgentToolRuntime(reg, nil, nil)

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

func TestRegistryDefinitionsRespectGlobalWriteDisableAndAllowList(t *testing.T) {
	reg := writeRightsTestRegistry()
	disabled := &agent.ChatPreferences{ChatWriteToolsEnabled: false, ChatAllowedWriteTools: []string{"update_activity"}}

	if hasLLMTool(reg.Definitions(nil, disabled), "update_activity") {
		t.Fatal("disabled write tool reached model definitions")
	}
	gotFilter := reg.AddEnabledWriteTools([]string{"read_activity"}, disabled)
	if len(gotFilter) != 1 || gotFilter[0] != "read_activity" {
		t.Fatalf("disabled AddEnabledWriteTools = %#v, want original filter only", gotFilter)
	}

	enabled := &agent.ChatPreferences{ChatWriteToolsEnabled: true, ChatAllowedWriteTools: []string{"update_activity"}}
	gotFilter = reg.AddEnabledWriteTools([]string{"read_activity"}, enabled)
	if len(gotFilter) != 1 || gotFilter[0] != "read_activity" {
		t.Fatalf("enabled AddEnabledWriteTools = %#v, want original filter only", gotFilter)
	}
	defs := reg.Definitions([]string{"read_activity", "update_activity"}, enabled)
	if len(defs) < 2 || defs[0].Name != "read_activity" || defs[1].Name != "update_activity" {
		t.Fatalf("definitions order = %#v, want filter order", defs)
	}
	if !hasLLMTool(defs, "update_activity") {
		t.Fatalf("allowed write tool missing from model definitions: %#v", defs)
	}
	if hasLLMTool(defs, "delete_activity") {
		t.Fatalf("disallowed write tool reached model definitions: %#v", defs)
	}
}

func TestRegistryDefinitionsDoNotLeakMetadata(t *testing.T) {
	reg := writeRightsTestRegistry()
	prefs := &agent.ChatPreferences{ChatWriteToolsEnabled: true, ChatAllowedWriteTools: []string{"update_activity"}}
	raw, err := json.Marshal(reg.Definitions(nil, prefs))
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
		Description: "Read activity",
		InputSchema: json.RawMessage(`{"type":"object"}`),
		Permission:  PermissionRead,
	})
	reg.Register(&Tool{
		Name:                 "update_activity",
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

func hasLLMTool(defs []llmwire.ToolDefinition, name string) bool {
	for _, def := range defs {
		if def.Name == name {
			return true
		}
	}
	return false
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
