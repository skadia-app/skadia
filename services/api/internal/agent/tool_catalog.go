package agent

import (
	"context"
	"slices"
	"strings"
	"unicode/utf8"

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

// toolCatalog describes the tools visible to the user in this turn, with the
// tool schemas as the model sees them.
func (a *Agent) toolCatalog(ctx context.Context, prefs *ChatPreferences, isAdmin bool, profile *ModelProfile) ToolCatalog {
	return withModelFacingSchemas(a.registryToolCatalog(ctx, prefs, isAdmin, profile))
}

func (a *Agent) registryToolCatalog(ctx context.Context, prefs *ChatPreferences, isAdmin bool, profile *ModelProfile) ToolCatalog {
	req := ToolCatalogRequest{Prefs: prefs, IsAdmin: isAdmin, SQLEnabled: profileAllowsSQL(profile)}
	if provider, ok := a.tools.(ToolCatalogProvider); ok {
		return provider.ToolCatalog(ctx, req)
	}
	catalog := ToolCatalog{Unavailable: map[string]string{}, Areas: []ToolArea{{Name: "other", Description: "Tools"}}}
	for _, def := range a.toolDefinitions(nil, prefs, isAdmin) {
		if def.Name == "run_sql" && !req.SQLEnabled {
			catalog.Unavailable[def.Name] = ToolUnavailableDisabledByUser
			continue
		}
		catalog.Visible = append(catalog.Visible, ToolInfo{Name: def.Name, Area: "other", Summary: truncate(def.Description, 90), Definition: def})
	}
	slices.SortFunc(catalog.Visible, func(x, y ToolInfo) int { return strings.Compare(x.Name, y.Name) })
	return catalog
}

func toolDefinitionNames(tools []llmwire.ToolDefinition) []string {
	out := make([]string, 0, len(tools))
	for _, tool := range tools {
		out = append(out, tool.Name)
	}
	return out
}

func (a *Agent) toolDefinitions(filter []string, prefs *ChatPreferences, isAdmin bool) []llmwire.ToolDefinition {
	if a.tools == nil {
		return nil
	}
	if adminAware, ok := a.tools.(interface {
		DefinitionsForUser(filter []string, prefs *ChatPreferences, isAdmin bool) []llmwire.ToolDefinition
	}); ok {
		return adminAware.DefinitionsForUser(filter, prefs, isAdmin)
	}
	return a.tools.Definitions(filter, prefs)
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
