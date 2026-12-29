package tools

import (
	"encoding/json"
	"maps"
	"slices"

	"github.com/skadia-app/skadia/services/api/internal/agent"
)

// ToolRights declares whose data a tool touches. A call is allowed only when
// every area it needs is readable. An undeclared tool is never allowed.
//
// The area is the one whose personal data the tool reads. A tool that
// evaluates conditions over the rows of another area, or lists that area's
// rows in its result, needs that area too; a reference on a row of its own
// area does not count. A tool is public only when it reads nothing but map
// data or service status and takes no planning step with the user's profiles.
//
// These areas decide rights. ToolCapability.Area groups tools for models with
// a small context window and must stay independent of them.
type ToolRights struct {
	// Areas are all needed. The first one is the group in the settings.
	Areas []agent.ReadScope
	// Property names the argument that decides the area of a call; ByValue
	// maps each value of its enum to an area. Used instead of Areas.
	Property string
	ByValue  map[string]agent.ReadScope
}

// Declared reports whether the rights name at least one area.
func (r ToolRights) Declared() bool {
	return len(r.Areas) > 0 || len(r.ByValue) > 0
}

// areasFor returns the areas of one call. ok is false when the arguments do
// not decide it.
func (r ToolRights) areasFor(args json.RawMessage) (areas []agent.ReadScope, ok bool) {
	if len(r.ByValue) == 0 {
		return r.Areas, len(r.Areas) > 0
	}
	var in map[string]any
	if json.Unmarshal(args, &in) != nil {
		return nil, false
	}
	value, _ := in[r.Property].(string)
	area, ok := r.ByValue[value]
	return []agent.ReadScope{area}, ok
}

// missing returns the areas a call needs and rights does not grant. ok is true
// when nothing is missing. listing asks for the tool as a whole: one readable
// area is enough when the arguments decide it.
func (r ToolRights) missing(rights agent.AccessRights, args json.RawMessage, listing bool) (areas []agent.ReadScope, ok bool) {
	if listing && len(r.ByValue) > 0 {
		for _, value := range slices.Sorted(maps.Keys(r.ByValue)) {
			if rights.CanRead(r.ByValue[value]) {
				return nil, true
			}
			areas = append(areas, r.ByValue[value])
		}
		return areas, false
	}
	needed, ok := r.areasFor(args)
	if !ok {
		return nil, false
	}
	for _, area := range needed {
		if !rights.CanRead(area) {
			areas = append(areas, area)
		}
	}
	return areas, len(areas) == 0
}

func rightsIn(areas ...agent.ReadScope) ToolRights { return ToolRights{Areas: areas} }

// toolRights is the reviewed declaration of every tool. Register copies the
// entry into Tool.Rights.
var toolRights = map[string]ToolRights{
	"aggregate_stats":            rightsIn(agent.ScopeActivities),
	"aggregate_time_series":      rightsIn(agent.ScopeActivities),
	"compare_periods":            rightsIn(agent.ScopeActivities),
	"get_activity_detail":        rightsIn(agent.ScopeActivities),
	"get_activity_tags":          rightsIn(agent.ScopeActivities, agent.ScopeTags),
	"get_background_job_status":  rightsIn(agent.ScopeActivities),
	"preview_activity_selection": rightsIn(agent.ScopeActivities),
	"query_activities":           rightsIn(agent.ScopeActivities),
	// Visited places come from the user's activities.
	"query_activity_geo_context":     rightsIn(agent.ScopeActivities),
	"query_activity_terrain_summary": rightsIn(agent.ScopeActivities),
	"query_geo_features":             rightsIn(agent.ScopeActivities),
	"query_records":                  rightsIn(agent.ScopeActivities),
	"query_segments":                 rightsIn(agent.ScopeActivities),
	// Also accepts plain coordinates, but has no argument that tells both apart.
	"query_weather_at_point_time": rightsIn(agent.ScopeActivities),
	// Searches the routes of activities, not saved routes.
	"search_routes": rightsIn(agent.ScopeActivities),

	"get_health_status": rightsIn(agent.ScopeHealth),
	"get_training_load": rightsIn(agent.ScopeHealth),

	"find_gear":              rightsIn(agent.ScopeGear),
	"gear_component_detail":  rightsIn(agent.ScopeGear),
	"gear_list":              rightsIn(agent.ScopeGear),
	"gear_service_events":    rightsIn(agent.ScopeGear),
	"gear_summary":           rightsIn(agent.ScopeGear),
	"get_gear_for_activity":  rightsIn(agent.ScopeGear),
	"get_gear_stats":         rightsIn(agent.ScopeGear),
	"query_gear_maintenance": rightsIn(agent.ScopeGear),

	"get_gear_documents": rightsIn(agent.ScopeDocuments),
	"search_documents":   rightsIn(agent.ScopeDocuments),

	"search_photos_by_content": rightsIn(agent.ScopePhotos),

	// Planning reads the user's own routing profiles.
	"analyze_route_points":  rightsIn(agent.ScopePlanning),
	"list_routing_profiles": rightsIn(agent.ScopePlanning),
	"plan_route":            rightsIn(agent.ScopePlanning),
	"plan_route_between":    rightsIn(agent.ScopePlanning),
	"suggest_route_goal":    rightsIn(agent.ScopePlanning),

	// Also searches the user's saved places.
	"geocode_place":         rightsIn(agent.ScopeRoutes),
	"resolve_user_location": rightsIn(agent.ScopeRoutes),

	"list_automation_rules": rightsIn(agent.ScopeTags),
	"list_tags":             rightsIn(agent.ScopeTags),

	// Evaluates free conditions over the user's activities and lists the hits.
	"dry_run_rule": rightsIn(agent.ScopeTags, agent.ScopeActivities),

	"run_sql": rightsIn(agent.ScopeSQL),

	"get_agent_capability_manifest": rightsIn(agent.ScopePublic),
	"get_agent_service_status":      rightsIn(agent.ScopePublic),
	"get_isochrone":                 rightsIn(agent.ScopePublic),
	"get_routing_coverage":          rightsIn(agent.ScopePublic),
	"query_coverage":                rightsIn(agent.ScopePublic),
	"resolve_route_feature":         rightsIn(agent.ScopePublic),
	"resolve_route_place":           rightsIn(agent.ScopePublic),
	"search_pois_nearby":            rightsIn(agent.ScopePublic),
	"search_pois_on_route":          rightsIn(agent.ScopePublic),
	"search_trails_by_difficulty":   rightsIn(agent.ScopePublic),

	"resolve_entity": {Property: "entity_type", ByValue: map[string]agent.ReadScope{
		"activity": agent.ScopeActivities,
		"segment":  agent.ScopeActivities,
		"gear":     agent.ScopeGear,
		"tag":      agent.ScopeTags,
		"route":    agent.ScopeRoutes,
	}},
	"get_analytics": {Property: "analysis", ByValue: map[string]agent.ReadScope{
		"readiness":        agent.ScopeHealth,
		"correlations":     agent.ScopeHealth,
		"anomaly":          agent.ScopeActivities,
		"clustering":       agent.ScopeActivities,
		"dfa_alpha1":       agent.ScopeActivities,
		"route_similarity": agent.ScopeActivities,
	}},

	// Writes.
	"bulk_tag_activities":        rightsIn(agent.ScopeActivities),
	"rename_activity":            rightsIn(agent.ScopeActivities),
	"start_recompute_activities": rightsIn(agent.ScopeActivities),
	"tag_activity":               rightsIn(agent.ScopeActivities),
	"update_activity_metadata":   rightsIn(agent.ScopeActivities),

	"add_gear_component":             rightsIn(agent.ScopeGear),
	"batch_set_activity_gear":        rightsIn(agent.ScopeGear),
	"create_chain_rotation":          rightsIn(agent.ScopeGear),
	"create_gear":                    rightsIn(agent.ScopeGear),
	"record_gear_service_event":      rightsIn(agent.ScopeGear),
	"retire_gear":                    rightsIn(agent.ScopeGear),
	"set_activity_gear":              rightsIn(agent.ScopeGear),
	"update_gear_component_status":   rightsIn(agent.ScopeGear),
	"update_gear_default_predicates": rightsIn(agent.ScopeGear),
	"update_gear_metadata":           rightsIn(agent.ScopeGear),

	"record_health_metric": rightsIn(agent.ScopeHealth),

	"apply_automation_rule_retroactively": rightsIn(agent.ScopeTags),
	"create_automation_rule":              rightsIn(agent.ScopeTags),
	"create_tag":                          rightsIn(agent.ScopeTags),
	"delete_automation_rule":              rightsIn(agent.ScopeTags),
	"delete_tag":                          rightsIn(agent.ScopeTags),
	"disable_automation_rule":             rightsIn(agent.ScopeTags),
	"enable_automation_rule":              rightsIn(agent.ScopeTags),
	"merge_tags":                          rightsIn(agent.ScopeTags),
	"update_automation_rule":              rightsIn(agent.ScopeTags),
	"update_tag":                          rightsIn(agent.ScopeTags),

	"create_routing_profile_variant": rightsIn(agent.ScopePlanning),

	"save_planned_route": rightsIn(agent.ScopeRoutes),
}

// RequiredAreas returns every area a tool needs: its own and those of the
// tools it depends on, in display order. Tools with an area per call have
// none.
func (r *Registry) RequiredAreas(name string) []agent.ReadScope {
	needed := map[agent.ReadScope]bool{}
	for _, tool := range append([]string{name}, r.RequiresClosure(name)...) {
		if t := r.tools[tool]; t != nil {
			for _, area := range t.Rights.Areas {
				needed[area] = true
			}
		}
	}
	out := []agent.ReadScope{}
	for _, scope := range agent.ReadScopes() {
		if needed[scope.ID] {
			out = append(out, scope.ID)
		}
	}
	return out
}

// WriteTools lists the registered write tools by area and name.
func (r *Registry) WriteTools() []agent.WriteToolInfo {
	out := []agent.WriteToolInfo{}
	for _, scope := range agent.ReadScopes() {
		for _, name := range r.sortedNames() {
			tool := r.tools[name]
			if tool.Permission == PermissionRead || len(tool.Rights.Areas) == 0 || tool.Rights.Areas[0] != scope.ID {
				continue
			}
			out = append(out, agent.WriteToolInfo{
				Name:                 name,
				Area:                 scope.ID,
				RequiresAreas:        r.RequiredAreas(name),
				Destructive:          tool.Permission == PermissionWriteDestructive,
				RequiresAdmin:        tool.RequiresAdmin,
				RequiredCapabilities: tool.RequiredCapabilities,
			})
		}
	}
	return out
}
