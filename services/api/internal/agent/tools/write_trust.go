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
func (r *AgentToolRuntime) ResultHasForeignText(toolName string, args json.RawMessage) bool {
	if r == nil || r.Registry == nil {
		return true
	}
	return RegistryResultHasForeignText(r.Registry, toolName, args)
}

// RegistryResultHasForeignText reports whether a result of the named
// registry tool can carry third-party text; unknown tools count as such.
func RegistryResultHasForeignText(reg *Registry, toolName string, args json.RawMessage) bool {
	tool, ok := reg.Get(toolName)
	if !ok {
		return true
	}
	return tool.ResultForeignText(args) != ForeignTextNone
}

var _ agent.ForeignTextClassifier = (*AgentToolRuntime)(nil)
