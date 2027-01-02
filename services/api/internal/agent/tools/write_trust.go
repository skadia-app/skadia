package tools

import (
	"context"
	"encoding/json"

	"github.com/skadia-app/skadia/services/api/internal/agent"
)

// DecideWriteTrust decides whether a prepared write with the resolved impact
// (Tool.WriteImpactFor) may run without a click. Runtimes without trust
// state always ask.
func DecideWriteTrust(ctx context.Context, req agent.ToolRuntimeRequest, impact agent.WriteImpact) agent.AutoConfirmDecision {
	if req.WriteTrust == nil {
		return agent.AutoConfirmDecision{Reason: agent.AutoConfirmUnavailable}
	}
	return req.WriteTrust.Decide(ctx, req.ChoiceStep, impact)
}

// ResultHasForeignText implements agent.ForeignTextClassifier. Unknown tools
// count as third-party text.
func (r *AgentToolRuntime) ResultHasForeignText(toolName string, args json.RawMessage, cleared bool) bool {
	if r == nil || r.Registry == nil {
		return true
	}
	return RegistryStoredResultHasForeignText(r.Registry, toolName, args, cleared)
}

// RegistryResultHasForeignText reports whether this result of the named
// registry tool can carry third-party text; unknown tools count as such.
func RegistryResultHasForeignText(reg *Registry, toolName string, args json.RawMessage, result any) bool {
	return registryHasForeignText(reg, toolName, args, func() bool { return namesSuggestedGear(result) })
}

// RegistryStoredResultHasForeignText is RegistryResultHasForeignText for a
// call of an earlier turn. cleared is what was stored about its whole result
// then. It counts only where the result itself decides, and a call stored
// without it can carry such text.
func RegistryStoredResultHasForeignText(reg *Registry, toolName string, args json.RawMessage, cleared bool) bool {
	return registryHasForeignText(reg, toolName, args, func() bool { return !cleared })
}

func registryHasForeignText(reg *Registry, toolName string, args json.RawMessage, suggestedGear func() bool) bool {
	tool, ok := reg.Get(toolName)
	if !ok {
		return true
	}
	switch tool.ResultForeignText(args) {
	case ForeignTextNone:
		return false
	case ForeignTextSuggestedGear:
		return suggestedGear()
	default:
		return true
	}
}

var _ agent.ForeignTextClassifier = (*AgentToolRuntime)(nil)
