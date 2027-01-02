package tools

import (
	"context"
	"encoding/json"

	"github.com/skadia-app/skadia/services/api/internal/agent"
)

func AgentCapabilityManifestTool(reg *Registry) *Tool {
	return &Tool{
		Name:  "get_agent_capability_manifest",
		Group: GroupCapabilities,
		// Lists what the assistant can do; no other access has use for it.
		Audience:    AudienceChat,
		Rights:      rightsIn(agent.ScopePublic),
		ForeignText: ForeignTextNone,
		Description: "List the assistant capability areas, representative tools, and relevant limits. Use this for questions about what the assistant can do or which tools are available.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
		Permission:  PermissionRead,
		AuditMode:   AuditNone,
		ExecuteRead: func(ctx context.Context, deps *Deps, userID string, raw json.RawMessage) (any, error) {
			return executeAgentCapabilityManifest(reg, agent.AccessRightsFrom(ctx), agent.ProfileResolutionFrom(ctx)), nil
		},
	}
}

func executeAgentCapabilityManifest(reg *Registry, rights agent.AccessRights, profile agent.ProfileResolution) map[string]any {
	capabilities := []map[string]any(nil)
	if reg != nil {
		capabilities = reg.CapabilityManifest(rights, profile)
	}
	manifest := map[string]any{
		"status":       "ok",
		"capabilities": capabilities,
		"tool_loading": map[string]any{
			"default": "Every tool the user may use is reachable in every turn. Depending on the context window the model sees all tool definitions, or a tool directory or area directory and loads definitions with load_tools.",
			"writes":  "Write tools are reachable when the user enabled them in the chat settings; every change is previewed and confirmed by the user.",
		},
	}
	if off := rights.DisabledAreas(); len(off) > 0 {
		manifest["disabled_data_areas"] = off
	}
	return manifest
}
