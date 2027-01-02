package agent

import (
	"context"
	"encoding/json"
	"unicode/utf8"

	"github.com/skadia-app/skadia/services/api/internal/agent/llmwire"
)

// Reasons why a registered tool is not available to the caller.
const (
	ToolUnavailableDisabledByUser        = "disabled_by_user"
	ToolUnavailableCapabilityUnavailable = "capability_unavailable"
	ToolUnavailableAdminOnly             = "admin_only"
	ToolUnavailableUnknown               = "unknown"
	// ToolUnavailableRights: the user's rights could not be loaded.
	ToolUnavailableRights = "rights_unavailable"
	// ToolUnavailableNotForAccess: the tool exists only for other accesses.
	ToolUnavailableNotForAccess = "not_for_this_access"
)

// ToolInfo describes one tool visible to the caller.
type ToolInfo struct {
	Name string
	// Area groups tools for the directory and area loads.
	Area string
	// Summary is the first sentence of the description, at most 90 runes.
	Summary string
	Write   bool
	// Destructive marks a write that deletes or merges entries.
	Destructive bool
	Preview     bool
	// Requires lists tools that are loaded together with this tool.
	Requires []string
	// NoReplay marks tools whose results are never stored for or sent in
	// later turns (content depends on a data-sharing setting).
	NoReplay bool
	// ReplayCall reports whether the result of one earlier call may be shown
	// again under the rights in effect now. Nil allows every call.
	ReplayCall func(args json.RawMessage) bool
	Definition llmwire.ToolDefinition
}

// ToolArea describes one capability area in directory order.
type ToolArea struct {
	Name        string
	Description string
}

// ToolCatalog is the set of tools a caller can use in a turn plus the reasons
// for every registered tool that is not available.
type ToolCatalog struct {
	// Visible is sorted by tool name.
	Visible     []ToolInfo
	Unavailable map[string]string
	// ReadTools includes unavailable reads for classifying skipped attempts.
	ReadTools map[string]bool
	// PreviewTools keeps skipped previews out of the evidence for reads.
	PreviewTools map[string]bool
	// DisabledWrites counts write tools the user has not enabled. A tool
	// that only lacks a data area is not among them.
	DisabledWrites int
	// DisabledAreas are the data areas the user switched off.
	DisabledAreas []ReadScope
	// RightsUnavailable says that the user's rights could not be loaded.
	RightsUnavailable bool
	Areas             []ToolArea
}

// ToolCatalogRequest selects the caller-specific view of the registry.
type ToolCatalogRequest struct {
	Profile ProfileResolution
	UserID  string
	Access  AccessRef
	IsAdmin bool
	// SQLEnabled is the model profile's release of free queries. It can only
	// narrow what the user granted.
	SQLEnabled bool
}

func (c ToolCatalog) lookup(name string) (ToolInfo, bool) {
	for _, info := range c.Visible {
		if info.Name == name {
			return info, true
		}
	}
	return ToolInfo{}, false
}

// toolCatalog describes the tools visible to the user in this turn, with the
// tool schemas as the model sees them.
func (a *Agent) toolCatalog(ctx context.Context, userID string, isAdmin bool, profile *ModelProfile) ToolCatalog {
	if a.tools == nil {
		return ToolCatalog{Unavailable: map[string]string{}}
	}
	return WithModelFacingSchemas(a.tools.ToolCatalog(ctx, ToolCatalogRequest{
		UserID: userID, IsAdmin: isAdmin, Profile: ProfileResolutionFrom(ctx), SQLEnabled: profileAllowsSQL(profile),
	}))
}

func toolDefinitionNames(tools []llmwire.ToolDefinition) []string {
	out := make([]string, 0, len(tools))
	for _, tool := range tools {
		out = append(out, tool.Name)
	}
	return out
}

func truncate(value string, max int) string {
	if max <= 0 || utf8.RuneCountInString(value) <= max {
		return value
	}
	count := 0
	for idx := range value {
		if count == max {
			return value[:idx]
		}
		count++
	}
	return value
}
