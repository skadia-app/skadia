package agent

// followUpWriteTools lists, per capability area, the write tools for the
// usual changes to a single object. After a turn that used tools of an area,
// the enabled ones are preloaded in the next turn, so a follow-up such as
// "rename the first one" finds its tool without loading it first. The lists
// do not depend on the message text and are kept short on purpose.
var followUpWriteTools = map[string][]string{
	"activities":      {"rename_activity", "update_activity_metadata", "tag_activity"},
	"gear":            {"update_gear_component_status", "update_gear_metadata", "record_gear_service_event"},
	"health_training": {"record_health_metric"},
	"routing":         {"save_planned_route"},
}

// entityReadTools lists, per entity type of resolve_entity, read tools that
// work on a resolved entity. Once resolve_entity has run for a type, they are
// loaded for the following steps, so the model can look the entity up
// without loading tools first.
var entityReadTools = map[string][]string{
	"activity": {"get_activity_detail", "get_activity_tags", "get_gear_for_activity"},
	"gear":     {"get_gear_stats", "gear_component_detail", "query_gear_maintenance"},
	"segment":  {"query_segments"},
}

// EntityReadTools returns a copy of the read tools per entity type.
func EntityReadTools() map[string][]string {
	out := make(map[string][]string, len(entityReadTools))
	for entity, names := range entityReadTools {
		out[entity] = append([]string(nil), names...)
	}
	return out
}

// FollowUpWriteTools returns a copy of the follow-up write tools per area.
func FollowUpWriteTools() map[string][]string {
	out := make(map[string][]string, len(followUpWriteTools))
	for area, names := range followUpWriteTools {
		out[area] = append([]string(nil), names...)
	}
	return out
}

// unroutedCoreReadTools defines the deterministic core-first, capability-gated-last
// order of the core fill in the preselection.
func unroutedCoreReadTools(profile *ModelProfile) []string {
	core := []string{
		"query_activities",
		"aggregate_stats",
		"aggregate_time_series",
		"query_records",
		"compare_periods",
		"get_activity_detail",
		"get_activity_tags",
		"get_health_status",
		"get_training_load",
		"get_analytics",
		"find_gear",
		"get_gear_stats",
		"gear_list",
		"gear_summary",
		"query_gear_maintenance",
		"gear_component_detail",
		"gear_service_events",
		"get_gear_for_activity",
		"query_segments",
		"query_geo_features",
		"query_activity_geo_context",
		"search_routes",
		"resolve_entity",
		"preview_activity_selection",
		"dry_run_rule",
		"get_background_job_status",
		"get_agent_service_status",
	}
	if profileAllowsSQL(profile) {
		core = append(core, "run_sql")
	}
	capabilityGated := []string{
		"search_documents",
		"get_gear_documents",
		"search_photos_by_content",
		"geocode_place",
		"resolve_user_location",
		"resolve_route_place",
		"resolve_route_feature",
		"analyze_route_points",
		"get_routing_coverage",
		"list_routing_profiles",
		"plan_route_between",
		"plan_route",
		"suggest_route_goal",
		"query_weather_at_point_time",
		"query_activity_terrain_summary",
		"search_pois_nearby",
		"search_trails_by_difficulty",
		"search_pois_on_route",
		"get_isochrone",
		"query_coverage",
	}
	return append(append(core, capabilityGated...), workshopReads...)
}

func profileAllowsSQL(profile *ModelProfile) bool {
	return profile != nil && profile.EnableSQLAgent
}
