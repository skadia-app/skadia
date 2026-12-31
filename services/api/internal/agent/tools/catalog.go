package tools

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/skadia-app/skadia/services/api/internal/agent"
)

const toolSummaryMaxRunes = 90

// toolDependencies is the default Tool.Requires per tool: tools loaded
// together with a tool, so a model that loads one step of a workflow also
// gets the steps it depends on.
var toolDependencies = map[string][]string{
	// Bulk writes act on a previewed selection.
	"bulk_tag_activities":        {"preview_activity_selection"},
	"batch_set_activity_gear":    {"preview_activity_selection"},
	"start_recompute_activities": {"preview_activity_selection"},
	// Component writes need component ids, which the component list gives.
	"update_gear_component_status": {"gear_component_detail"},
	"record_gear_service_event":    {"gear_component_detail"},
	"create_chain_rotation":        {"gear_component_detail"},
	// Retroactive rule application follows a dry run.
	"apply_automation_rule_retroactively": {"dry_run_rule"},
	// Routing workflow: service status, place/feature resolution, coverage
	// and profiles before planning.
	"plan_route_between":          {"get_agent_service_status", "resolve_route_place", "get_routing_coverage", "list_routing_profiles"},
	"plan_route":                  {"get_agent_service_status", "resolve_route_feature", "get_routing_coverage", "list_routing_profiles"},
	"suggest_route_goal":          {"get_agent_service_status", "resolve_route_feature", "get_routing_coverage", "list_routing_profiles"},
	"analyze_route_points":        {"get_agent_service_status", "resolve_route_place"},
	"get_isochrone":               {"get_agent_service_status", "resolve_route_place"},
	"geocode_place":               {"get_agent_service_status"},
	"query_weather_at_point_time": {"get_agent_service_status"},
}

// capabilityAreaOrder is the directory order of capability areas.
var capabilityAreaOrder = []string{"activities", "routing", "segments", "gear", "documents_photos", "health_training", "automation_tags", "geo", "capabilities", "other"}

// CapabilityAreas returns the capability areas in directory order.
func CapabilityAreas() []agent.ToolArea {
	out := make([]agent.ToolArea, 0, len(capabilityAreaOrder))
	for _, area := range capabilityAreaOrder {
		out = append(out, agent.ToolArea{Name: area, Description: capabilityAreaDescription(area)})
	}
	return out
}

// RequiresClosure returns the transitive Requires of a tool in a stable order.
func (r *Registry) RequiresClosure(name string) []string {
	out := []string{}
	var visit func(string)
	visit = func(current string) {
		tool := r.tools[current]
		if tool == nil {
			return
		}
		for _, dep := range tool.Requires {
			if dep == name || slices.Contains(out, dep) {
				continue
			}
			out = append(out, dep)
			visit(dep)
		}
	}
	visit(name)
	return out
}

// toolSummary returns the first sentence of a description, cut to the
// directory line limit.
func toolSummary(description string) string {
	text := strings.TrimSpace(description)
	if idx := strings.Index(text, ". "); idx >= 0 {
		text = text[:idx+1]
	}
	if utf8.RuneCountInString(text) <= toolSummaryMaxRunes {
		return text
	}
	runes := []rune(text)
	cut := string(runes[:toolSummaryMaxRunes-1])
	if space := strings.LastIndex(cut, " "); space > toolSummaryMaxRunes/2 {
		cut = cut[:space]
	}
	return strings.TrimRight(cut, " ,;:") + "…"
}

// Route proposals are previews even though they use the ordinary read executor.
func (t *Tool) isPreview() bool {
	switch t.Name {
	case "plan_route", "plan_route_between", "suggest_route_goal":
		return true
	default:
		return t.AuditMode == AuditPreview
	}
}

// Catalog returns the view of the registry that rights allow. capability
// reports what the installation lacks for a tool; nil treats every capability
// as available. Without an account to resolve places for, every reference to
// a place counts as a saved one.
func (r *Registry) Catalog(req agent.ToolCatalogRequest, rights agent.AccessRights, capability func(*Tool) error) agent.ToolCatalog {
	return r.catalog(req, rights, capability, nil)
}

func (r *Registry) catalog(req agent.ToolCatalogRequest, rights agent.AccessRights, capability func(*Tool) error, saved savedPlaceCheck) agent.ToolCatalog {
	catalog := agent.ToolCatalog{
		ReadTools: map[string]bool{}, PreviewTools: map[string]bool{},
		Unavailable: map[string]string{}, Areas: CapabilityAreas(),
		DisabledAreas: rights.DisabledAreas(), RightsUnavailable: rights.Unavailable(),
	}
	question := decision{
		listing: true,
		rights:  rights,
		admin: func(tool *Tool) error {
			if tool.RequiresAdmin && !req.IsAdmin {
				return adminRequiredError(tool.Name)
			}
			return nil
		},
		capability: capability,
	}
	for _, name := range r.sortedNames() {
		tool := r.tools[name]
		write := tool.Permission != PermissionRead
		preview := tool.isPreview()
		if preview {
			catalog.PreviewTools[name] = true
		}
		catalog.ReadTools[name] = !write && !preview
		if no := r.decide(name, question); no != nil {
			catalog.Unavailable[name] = no.reason
			denied, _ := errors.AsType[*agent.AccessDeniedError](no.err)
			if write && denied != nil && denied.WriteDisabled && !catalog.RightsUnavailable {
				catalog.DisabledWrites++
			}
			continue
		}
		if name == "run_sql" && !req.SQLEnabled {
			catalog.Unavailable[name] = agent.ToolUnavailableDisabledByUser
			continue
		}
		area := "other"
		if tool.Capability != nil && tool.Capability.Area != "" {
			area = tool.Capability.Area
		}
		catalog.Visible = append(catalog.Visible, agent.ToolInfo{
			Name:     name,
			Area:     area,
			Summary:  toolSummary(tool.Description),
			Write:    write,
			Preview:  preview,
			Requires: r.RequiresClosure(name),
			NoReplay: tool.Replay == ReplayNever,
			ReplayCall: func(args json.RawMessage) bool {
				return r.mayReplay(tool, args, rights, saved)
			},
			Definition: tool.definition(),
		})
	}
	nameQueryArea(catalog)
	return catalog
}

// nameQueryArea says in the area text that queries are possible. In the
// domains mode the model sees areas, not tool names.
func nameQueryArea(catalog agent.ToolCatalog) {
	i := slices.IndexFunc(catalog.Visible, func(info agent.ToolInfo) bool { return info.Name == "run_sql" })
	if i < 0 {
		return
	}
	for j := range catalog.Areas {
		if catalog.Areas[j].Name == catalog.Visible[i].Area {
			catalog.Areas[j].Description = queryAreaDescription
		}
	}
}
