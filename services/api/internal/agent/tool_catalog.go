package agent

import (
	"context"

	"github.com/skadia-app/skadia/services/api/internal/agent/llmwire"
)

// Reasons why a registered tool is not available to the caller.
const (
	ToolUnavailableDisabledByUser        = "disabled_by_user"
	ToolUnavailableCapabilityUnavailable = "capability_unavailable"
	ToolUnavailableAdminOnly             = "admin_only"
	ToolUnavailableUnknown               = "unknown"
)

// ToolInfo describes one tool visible to the caller.
type ToolInfo struct {
	Name string
	// Area groups tools for the directory and area loads.
	Area string
	// Summary is the first sentence of the description, at most 90 runes.
	Summary string
	Write   bool
	Preview bool
	// Requires lists tools that are loaded together with this tool.
	Requires []string
	// NoReplay marks tools whose results are never stored for or sent in
	// later turns (content depends on a data-sharing setting).
	NoReplay   bool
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
	// DisabledWrites counts write tools the user has not enabled.
	DisabledWrites int
	Areas          []ToolArea
}

// ToolCatalogRequest selects the caller-specific view of the registry.
type ToolCatalogRequest struct {
	Prefs      *ChatPreferences
	IsAdmin    bool
	SQLEnabled bool
}

// ToolCatalogProvider is implemented by tool runtimes that can describe their
// tools beyond plain definitions.
type ToolCatalogProvider interface {
	ToolCatalog(ctx context.Context, req ToolCatalogRequest) ToolCatalog
}

func (c ToolCatalog) lookup(name string) (ToolInfo, bool) {
	for _, info := range c.Visible {
		if info.Name == name {
			return info, true
		}
	}
	return ToolInfo{}, false
}
