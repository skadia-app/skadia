package tools

import "encoding/json"

// ForeignText says whether a tool result can carry text that third parties
// wrote and the user has not reviewed. Once such a result reaches the model,
// automatic write confirmation stops for the rest of the session.
type ForeignText string

const (
	// ForeignTextNone is the user's own data: names and texts entered in
	// Skadia, titles and descriptions from the user's own connected accounts
	// and imported files, instance configuration, and computed values.
	//
	// Place names on the user's own activities (placeNameColumns) also count
	// as "none", although they come from boundary data or an optional
	// reverse geocoder. This is a deliberate exception to the map-data rule
	// below: marking every activity read as external would turn automatic
	// confirmation off for almost every session. The residual risk is
	// accepted. Automatic activity titles, including matching alternatives,
	// contain the same map names. They share the single-line and length
	// bounds. Entered titles stay complete for subsequent edits.
	ForeignTextNone ForeignText = "none"
	// ForeignTextExternal is text written by third parties: document and
	// photo content, results of external services (geocoding, weather), names
	// from map data, and objects shared by other users.
	ForeignTextExternal ForeignText = "external"
)

// Valid reports whether f is an explicit classification.
func (f ForeignText) Valid() bool {
	return f == ForeignTextNone || f == ForeignTextExternal
}

// ResultForeignText returns the classification of one call's result. It fails
// closed: an undeclared or unknown value counts as external.
func (t *Tool) ResultForeignText(args json.RawMessage) ForeignText {
	if t == nil {
		return ForeignTextExternal
	}
	if t.ForeignTextFor != nil {
		if v := t.ForeignTextFor(args); v.Valid() {
			return v
		}
		return ForeignTextExternal
	}
	if t.ForeignText == ForeignTextNone {
		return ForeignTextNone
	}
	return ForeignTextExternal
}

// toolForeignText is the reviewed classification of every tool result.
// Register copies the entry into Tool.ForeignText when the tool does not
// declare one itself. Write tools return the records they wrote from the
// model's arguments and the user's own data, so they are all "none".
var toolForeignText = map[string]ForeignText{
	// Documents, photos.
	"get_gear_documents":       ForeignTextExternal,
	"search_documents":         ForeignTextExternal,
	"search_photos_by_content": ForeignTextExternal,
	// External services, including reads that may call them on demand.
	"geocode_place":               ForeignTextExternal,
	"query_weather_at_point_time": ForeignTextExternal,
	// Names from map data: geo, POI, way and route tools.
	"query_geo_features":         ForeignTextExternal,
	"query_activity_geo_context": ForeignTextExternal,
	// Lists the activity's geo tags (summit, pass, water, forest names).
	"query_activity_terrain_summary": ForeignTextExternal,
	"search_pois_nearby":             ForeignTextExternal,
	"search_pois_on_route":           ForeignTextExternal,
	"search_trails_by_difficulty":    ForeignTextExternal,
	"resolve_route_place":            ForeignTextExternal,
	"resolve_route_feature":          ForeignTextExternal,
	"plan_route":                     ForeignTextExternal,
	"plan_route_between":             ForeignTextExternal,
	"analyze_route_points":           ForeignTextExternal, // echoes resolved place names
	"get_routing_coverage":           ForeignTextExternal, // its points can come from map data or external geocoding
	"suggest_route_goal":             ForeignTextExternal,
	// The points of its coverage part can come from map data or external
	// geocoding; ForeignTextFor narrows calls without resolver refs.
	"get_agent_service_status": ForeignTextExternal,
	// Segments include public segments created by other users.
	"query_segments": ForeignTextExternal,
	// Worst case is a segment name; ForeignTextFor narrows other entity types.
	"resolve_entity": ForeignTextExternal,
	// Free SQL can read map tables and public segments.
	"run_sql": ForeignTextExternal,

	// The user's own records and computed values.
	"aggregate_stats":               ForeignTextNone,
	"aggregate_time_series":         ForeignTextNone,
	"compare_periods":               ForeignTextNone,
	"list_tags":                     ForeignTextNone,
	"list_automation_rules":         ForeignTextNone,
	"dry_run_rule":                  ForeignTextNone,
	"find_gear":                     ForeignTextNone,
	"gear_component_detail":         ForeignTextNone,
	"gear_list":                     ForeignTextNone,
	"gear_service_events":           ForeignTextNone,
	"gear_summary":                  ForeignTextNone,
	"get_activity_detail":           ForeignTextNone,
	"get_activity_tags":             ForeignTextNone,
	"get_agent_capability_manifest": ForeignTextNone,
	"get_analytics":                 ForeignTextNone,
	"get_background_job_status":     ForeignTextNone,
	"get_gear_for_activity":         ForeignTextNone,
	"get_gear_stats":                ForeignTextNone,
	"get_health_status":             ForeignTextNone,
	"get_isochrone":                 ForeignTextNone,
	"get_training_load":             ForeignTextNone,
	// Own profiles plus instance profiles (user_id IS NULL) and built-in
	// profile names: text an admin or the system wrote counts as trusted.
	"list_routing_profiles":      ForeignTextNone,
	"preview_activity_selection": ForeignTextNone,
	"query_activities":           ForeignTextNone,
	"query_coverage":             ForeignTextNone,
	"query_gear_maintenance":     ForeignTextNone,
	"query_records":              ForeignTextNone,
	"resolve_user_location":      ForeignTextNone,
	"search_routes":              ForeignTextNone,

	// Write tools.
	"add_gear_component":                  ForeignTextNone,
	"apply_automation_rule_retroactively": ForeignTextNone,
	"batch_set_activity_gear":             ForeignTextNone,
	"bulk_tag_activities":                 ForeignTextNone,
	"create_automation_rule":              ForeignTextNone,
	"create_chain_rotation":               ForeignTextNone,
	"create_gear":                         ForeignTextNone,
	"create_routing_profile_variant":      ForeignTextNone,
	"create_tag":                          ForeignTextNone,
	"delete_automation_rule":              ForeignTextNone,
	"delete_tag":                          ForeignTextNone,
	"disable_automation_rule":             ForeignTextNone,
	"enable_automation_rule":              ForeignTextNone,
	"merge_tags":                          ForeignTextNone,
	"record_gear_service_event":           ForeignTextNone,
	"record_health_metric":                ForeignTextNone,
	"rename_activity":                     ForeignTextNone,
	"retire_gear":                         ForeignTextNone,
	"save_planned_route":                  ForeignTextNone,
	"set_activity_gear":                   ForeignTextNone,
	"start_recompute_activities":          ForeignTextNone,
	"tag_activity":                        ForeignTextNone,
	"update_activity_metadata":            ForeignTextNone,
	"update_automation_rule":              ForeignTextNone,
	"update_gear_component_status":        ForeignTextNone,
	"update_gear_default_predicates":      ForeignTextNone,
	"update_gear_metadata":                ForeignTextNone,
	"update_tag":                          ForeignTextNone,
}

// toolForeignTextFor narrows a tool's classification per call.
var toolForeignTextFor = map[string]func(json.RawMessage) ForeignText{
	"resolve_entity":           resolveEntityForeignText,
	"get_agent_service_status": agentServiceStatusForeignText,
}

// resolveEntityForeignText: activities, gear, tags and planned routes are
// owned by the user; segment matches include public segments of others.
func resolveEntityForeignText(args json.RawMessage) ForeignText {
	var in struct {
		EntityType string `json:"entity_type"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return ForeignTextExternal
	}
	switch in.EntityType {
	case "activity", "gear", "tag", "route":
		return ForeignTextNone
	default:
		return ForeignTextExternal
	}
}

// agentServiceStatusForeignText: the resolver refs of the coverage part can
// come from map data or external geocoding. Calls that check no coverage or pass no refs carry only status
// values and admin/system-authored region labels.
func agentServiceStatusForeignText(args json.RawMessage) ForeignText {
	var in getAgentServiceStatusArgs
	if err := json.Unmarshal(args, &in); err != nil {
		return ForeignTextExternal
	}
	if !selectedStatusServices(in.Services)["coverage"] {
		return ForeignTextNone
	}
	for _, point := range in.Points {
		if point.Ref != "" {
			return ForeignTextExternal
		}
	}
	return ForeignTextNone
}
