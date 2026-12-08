package agent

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
	return append(core, capabilityGated...)
}

func profileAllowsSQL(profile *ModelProfile) bool {
	return profile != nil && profile.EnableSQLAgent
}
