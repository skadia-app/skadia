package agent

import "slices"

type ToolPlan struct {
	Intent         AgentIntent
	BroadToolScope bool
	RequiredTools  []string
	OptionalTools  []string
	Tools          []string
	OmittedTools   []ToolOmission
	Reason         string
}

func BuildToolPlan(query string, profile *ModelProfile, prefs *ChatPreferences) ToolPlan {
	if isCapabilityQuestion(query) {
		intent := AgentIntent{
			Operation:      IntentRead,
			Domains:        []string{"capabilities"},
			Entities:       []IntentEntity{EntityUnknown},
			WriteRequested: false,
			Reason:         "capability-question",
		}
		return ToolPlan{
			Intent:        intent,
			RequiredTools: []string{"get_agent_capability_manifest"},
			Tools:         []string{"get_agent_capability_manifest"},
			Reason:        intent.Reason,
		}
	}
	intent := ClassifyAgentIntent(query, profile)
	if isWeatherCapabilityQuestion(query) {
		intent.Domains = []string{"routing"}
		intent.Entities = []IntentEntity{EntityWeather}
		return ToolPlan{
			Intent:        intent,
			RequiredTools: []string{"get_agent_service_status"},
			Tools:         []string{"get_agent_service_status"},
			Reason:        "weather-capability-question",
		}
	}

	broadToolScope := profile != nil && !profile.UseRouter
	required, optional := readToolsForIntent(query, intent, profile)
	writeTools, writeOmissions := writeToolsForIntent(query, intent, prefs)
	if intent.WriteRequested {
		required = appendUniqueToolNames(required, writeTools...)
		if intent.Operation == IntentBulkUpdate {
			if containsAnyTool(writeTools, "bulk_tag_activities", "batch_set_activity_gear", "start_recompute_activities", "update_activity_metadata") ||
				(len(writeTools) == 0 && !containsIntentEntity(intent.Entities, EntityRule)) {
				required = appendUniqueToolNames(required, "preview_activity_selection")
			}
			if containsToolName(writeTools, "apply_automation_rule_retroactively") || containsIntentEntity(intent.Entities, EntityRule) {
				required = appendUniqueToolNames(required, "dry_run_rule")
			}
		}
	}
	if broadToolScope {
		optional = appendUniqueToolNames(optional, unroutedCoreReadTools(profile)...)
	}

	limit := 6
	if profile != nil && profile.MaxTools > 0 {
		limit = profile.MaxTools
	}
	tools, omittedNames := mergeToolPlanNames(required, optional, limit)
	omitted := append(toolLimitOmissions(omittedNames), writeOmissions...)
	return ToolPlan{
		Intent:         intent,
		BroadToolScope: broadToolScope,
		RequiredTools:  required,
		OptionalTools:  optional,
		Tools:          tools,
		OmittedTools:   omitted,
		Reason:         intent.Reason,
	}
}

func readToolsForIntent(query string, intent AgentIntent, profile *ModelProfile) ([]string, []string) {
	q := normalizeQuery(query)

	// Pure distance-only routing queries keep the compact 5-tool set to fit
	// tight 4k context budgets without pulling optional tools.
	if len(intent.Domains) > 0 && intent.Domains[0] == "routing" && isDistanceOnlyRoutingQuery(q) {
		return routingRequiredTools(q), nil
	}

	var required []string
	var primaryOptional []string
	var secondaryOptional []string

	for idx, domain := range intent.Domains {
		isPrimary := idx == 0
		if intent.IsFallback && !isPrimary {
			// For low-confidence fallback queries ("Hallo"), keep secondary
			// health as optional rather than inflating required tools.
			secondaryOptional = appendUniqueToolNames(secondaryOptional, "get_health_status", "get_analytics")
			continue
		}
		domReq, domOpt := readToolsForDomain(q, domain, intent, profile, isPrimary)
		if isPrimary {
			required = appendUniqueToolNames(required, domReq...)
			primaryOptional = appendUniqueToolNames(primaryOptional, domOpt...)
		} else {
			required = appendUniqueToolNames(required, domReq...)
			secondaryOptional = appendUniqueToolNames(secondaryOptional, domOpt...)
		}
	}

	optional := appendUniqueToolNames(nil, primaryOptional...)
	optional = appendUniqueToolNames(optional, secondaryOptional...)

	if containsIntentEntity(intent.Entities, EntityRule) {
		if isRulePreviewQuery(q) {
			required = appendUniqueToolNames(required, "dry_run_rule")
		} else {
			optional = appendUniqueToolNames(optional, "dry_run_rule")
		}
	}

	// Analytical / explicit SQL promotion for non-routing primary domains
	// (or explicit routing coverage queries) when SQL Agent is enabled.
	primaryIsRouting := len(intent.Domains) > 0 && intent.Domains[0] == "routing"
	if profileAllowsSQL(profile) && (!primaryIsRouting || isRoutingCoverageQuery(q)) {
		if isExplicitSQLQuestion(q) || isAnalyticalSQLQuestion(q) {
			optional = insertToolAt(optional, "run_sql", 2)
		}
	}

	return required, optional
}

func readToolsForDomain(q, domain string, intent AgentIntent, profile *ModelProfile, isPrimary bool) ([]string, []string) {
	switch domain {
	case "routing":
		if !isPrimary {
			opt := []string{"get_agent_service_status", "resolve_route_place", "search_routes"}
			if isRoutePOIQuery(q) {
				opt = appendUniqueToolNames([]string{"search_pois_on_route"}, opt...)
			}
			return nil, opt
		}
		return routingRequiredTools(q), routingOptionalTools(q, profile)

	case "segments":
		if !isPrimary {
			return []string{"query_segments"}, []string{"resolve_entity"}
		}
		optional := []string{"resolve_entity"}
		if profileAllowsSQL(profile) {
			optional = append(optional, "run_sql")
		}
		return []string{"query_segments"}, optional

	case "documents":
		if !isPrimary {
			return []string{"search_documents"}, []string{"get_gear_documents"}
		}
		return []string{"search_documents"}, []string{"get_gear_documents", "find_gear", "resolve_entity"}

	case "photos":
		return []string{"search_photos_by_content"}, nil

	case "gear":
		return gearToolsForQuery(q, intent, profile, isPrimary)

	case "health":
		if !isPrimary {
			return []string{"get_health_status"}, []string{"get_analytics"}
		}
		return []string{"get_health_status"}, []string{"get_analytics"}

	case "training":
		if !isPrimary {
			return []string{"get_training_load"}, []string{"get_analytics"}
		}
		return []string{"get_training_load"}, []string{"aggregate_time_series", "compare_periods", "get_analytics"}

	case "geo":
		return geoToolsForQuery(q, isPrimary)

	default: // "activities"
		if !isPrimary {
			return activityRequiredTools(q)[:1], []string{"aggregate_stats", "get_activity_detail"}
		}
		return activityRequiredTools(q), activityOptionalTools(q, profile)
	}
}

func gearToolsForQuery(q string, intent AgentIntent, profile *ModelProfile, isPrimary bool) ([]string, []string) {
	var primaryTool string
	switch {
	case hasAnyWord(q, "service-events", "services", "wartungen", "service", "zuletzt gewartet", "wann gewachst", "wann gewechselt") ||
		hasAnyWordPrefix(q, "servicehistorie", "wartungshistorie"):
		primaryTool = "gear_service_events"
	case hasAnyWord(q, "fällig", "faellig", "überfällig", "ueberfaellig", "verschleiß", "verschleiss", "abnutzung") ||
		hasWordPrefix(q, "wartung"):
		primaryTool = "query_gear_maintenance"
	case containsIntentEntity(intent.Entities, EntityGearPart):
		primaryTool = "gear_component_detail"
	case hasAnyWord(q, "zusammenfassung", "summary", "gesamtübersicht", "gesamtuebersicht", "überblick", "ueberblick", "status"):
		primaryTool = "gear_summary"
	case hasAnyWord(q, "liste", "list", "auflisten", "übersicht", "uebersicht", "alle") ||
		hasAnyWord(q, "welche ausrüstung", "welche ausruestung", "welche fahrräder", "welche fahrraeder", "welche schuhe", "welche räder", "welche raeder"):
		primaryTool = "gear_list"
	default:
		primaryTool = "find_gear"
	}

	if !isPrimary {
		return []string{primaryTool}, []string{"find_gear", "get_gear_stats"}
	}

	required := []string{primaryTool}
	if primaryTool == "gear_component_detail" || primaryTool == "gear_service_events" {
		required = appendUniqueToolNames(required, "find_gear")
	}
	if containsIntentEntity(intent.Entities, EntityDocument) {
		required = appendUniqueToolNames(required, "get_gear_documents")
	}

	optional := appendUniqueToolNames(nil,
		"find_gear",
		"get_gear_stats",
		"query_gear_maintenance",
		"gear_list",
		"gear_summary",
		"gear_component_detail",
		"gear_service_events",
		"get_gear_for_activity",
		"get_gear_documents",
	)
	if profileAllowsSQL(profile) {
		optional = appendUniqueToolNames(optional, "run_sql")
	}
	return required, optional
}

func geoToolsForQuery(q string, isPrimary bool) ([]string, []string) {
	if !isPrimary {
		return []string{"query_geo_features"}, []string{"query_activity_geo_context"}
	}
	required := []string{"query_geo_features"}
	if hasAnyWord(q, "sac", "mtb skala", "s0", "s1", "s2", "s3", "s4", "s5", "t1", "t2", "t3", "t4", "t5", "t6") ||
		hasWordPrefix(q, "schwierigkeit") {
		required = appendUniqueToolNames(required, "search_trails_by_difficulty")
	}
	if hasAnyWord(q, "poi", "pois", "einkehr", "brunnen", "trinkwasser", "wasserstelle", "café", "cafe", "restaurant", "gasthaus", "alm") ||
		hasAnyWordPrefix(q, "hütte", "huette") {
		required = appendUniqueToolNames(required, "search_pois_nearby")
	}
	if hasAnyWord(q, "terrain", "untergrund", "bodenbelag", "oberfläche", "oberflaeche", "asphalt", "schotter") {
		required = appendUniqueToolNames(required, "query_activity_terrain_summary")
	}
	optional := []string{
		"query_activity_geo_context",
		"search_routes",
		"resolve_entity",
		"search_pois_nearby",
		"search_trails_by_difficulty",
		"query_activity_terrain_summary",
	}
	return required, optional
}

func routingRequiredTools(q string) []string {
	tools := []string{"get_agent_service_status", "geocode_place", "resolve_user_location"}
	if isDistanceOnlyRoutingQuery(q) {
		return appendUniqueToolNames(tools, "resolve_route_place", "analyze_route_points")
	}

	matchedSpecific := false
	hasPointToPoint := isPointToPointRoutingQuery(q)
	hasGoal := isRoutingGoalQuery(q)
	if hasPointToPoint {
		matchedSpecific = true
		tools = appendUniqueToolNames(tools, "resolve_route_place", "analyze_route_points", "get_routing_coverage", "list_routing_profiles", "plan_route_between")
	}
	if hasGoal {
		matchedSpecific = true
		tools = appendUniqueToolNames(tools, "resolve_route_feature", "analyze_route_points", "get_routing_coverage", "list_routing_profiles", "suggest_route_goal")
		if !hasPointToPoint {
			tools = appendUniqueToolNames(tools, "plan_route")
		}
	}
	if isIsochroneQuery(q) {
		matchedSpecific = true
		tools = appendUniqueToolNames(tools, "resolve_route_place", "get_isochrone")
	}
	if isRoutePOIQuery(q) {
		matchedSpecific = true
		tools = appendUniqueToolNames(tools, "search_pois_on_route")
		if !hasPointToPoint && !hasGoal {
			tools = appendUniqueToolNames(tools, "search_pois_nearby")
		}
	}
	if (hasAnyWord(q, "sac", "mtb skala", "s0", "s1", "s2", "s3", "s4", "s5", "t1", "t2", "t3", "t4", "t5", "t6") || hasWordPrefix(q, "schwierigkeit")) &&
		(hasAnyWord(q, "trail", "trails", "weg", "wege", "pfad", "pfade") || hasWordSuffix(q, "trail", 5)) {
		matchedSpecific = true
		tools = appendUniqueToolNames(tools, "search_trails_by_difficulty")
	}
	if !matchedSpecific {
		tools = appendUniqueToolNames(tools, "resolve_route_place", "analyze_route_points")
	}
	if isRoutingWeatherQuery(q) {
		tools = appendUniqueToolNames(tools, "query_weather_at_point_time")
	}
	if isRoutingCoverageQuery(q) {
		tools = appendUniqueToolNames(tools, "get_routing_coverage", "query_coverage")
	}
	return tools
}

func routingOptionalTools(q string, profile *ModelProfile) []string {
	if isDistanceOnlyRoutingQuery(q) {
		return nil
	}
	tools := []string{"resolve_route_feature", "query_geo_features", "search_routes"}
	if isRoutingGoalQuery(q) {
		tools = appendUniqueToolNames(tools, "plan_route", "query_activity_terrain_summary", "search_pois_nearby", "search_trails_by_difficulty")
	}
	tools = appendUniqueToolNames(tools, "search_pois_on_route", "get_isochrone")
	if profileAllowsSQL(profile) && isRoutingCoverageQuery(q) {
		tools = appendUniqueToolNames(tools, "run_sql")
	}
	return tools
}

func activityRequiredTools(q string) []string {
	switch {
	case hasAnyWord(q, "job", "jobs", "auftrag", "background") || hasAnyWordPrefix(q, "job-status", "recompute-status"):
		return []string{"get_background_job_status"}
	case hasAnyWord(q, "vergleich", "vergleiche", "vorjahr", "compare", "gegenüber", "gegenueber"):
		return []string{"compare_periods"}
	case hasAnyWord(q, "trend", "trends", "pro jahr", "pro monat", "jahresvergleich") || hasWordPrefix(q, "zeitreihe"):
		return []string{"aggregate_time_series"}
	case hasAnyWord(q, "höchste", "hoechste", "highest", "schnellste", "fastest", "längste", "laengste", "longest", "rekord", "record") ||
		hasWordPrefix(q, "bestwert"):
		return []string{"query_records"}
	case hasAnyWord(q, "wie viele", "wieviele", "how many", "gesamt", "summe"):
		return []string{"aggregate_stats"}
	default:
		return []string{"query_activities"}
	}
}

func activityOptionalTools(q string, profile *ModelProfile) []string {
	tools := []string{"get_activity_detail", "aggregate_stats", "aggregate_time_series", "query_records", "compare_periods", "preview_activity_selection", "resolve_entity"}
	if hasAnyWord(q, "gear", "rad", "bike") || hasAnyWordPrefix(q, "ausrüstung", "ausruestung", "fahrrad", "schuh") {
		tools = insertToolAt(tools, "get_gear_for_activity", 1)
	}
	if hasAnyWord(q, "terrain", "untergrund", "bodenbelag", "oberfläche", "oberflaeche") {
		tools = insertToolAt(tools, "query_activity_terrain_summary", 1)
	}
	if hasAnyWord(q, "job", "jobs", "auftrag", "background") {
		tools = insertToolAt(tools, "get_background_job_status", 0)
	}
	if profileAllowsSQL(profile) && (isExplicitSQLQuestion(q) || isAnalyticalSQLQuestion(q)) {
		tools = insertToolAt(tools, "run_sql", 2)
	}
	return tools
}

// unroutedCoreReadTools defines the deterministic core-first, capability-gated-last
// fill order used when profile.UseRouter == false (BroadToolScope == true).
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

func writeToolsForIntent(query string, intent AgentIntent, prefs *ChatPreferences) ([]string, []ToolOmission) {
	candidates := writeToolCandidatesForIntent(query, intent)
	omitted := []ToolOmission{}
	if !intent.WriteRequested {
		if prefs != nil && prefs.ChatWriteToolsEnabled {
			for _, name := range prefs.ChatAllowedWriteTools {
				omitted = appendToolOmission(omitted, ToolOmission{Name: name, Reason: "write_intent_not_requested"})
			}
		}
		return nil, omitted
	}
	if len(candidates) == 0 {
		return nil, []ToolOmission{{Name: "write_tool", Reason: "unsupported_write_entity"}}
	}
	if prefs == nil || !prefs.ChatWriteToolsEnabled {
		for _, name := range candidates {
			omitted = appendToolOmission(omitted, ToolOmission{Name: name, Reason: "write_permission_disabled"})
		}
		return nil, omitted
	}
	allowed := map[string]bool{}
	for _, name := range prefs.ChatAllowedWriteTools {
		allowed[name] = true
	}
	out := []string{}
	for _, name := range candidates {
		if allowed[name] {
			out = appendUniqueToolNames(out, name)
		} else {
			omitted = appendToolOmission(omitted, ToolOmission{Name: name, Reason: "write_permission_disabled"})
		}
	}
	return out, omitted
}

func writeToolCandidatesForIntent(query string, intent AgentIntent) []string {
	candidates := []string{}
	q := normalizeQuery(query)

	switch intent.Operation {
	case IntentCreate:
		if containsIntentEntity(intent.Entities, EntityRule) {
			candidates = append(candidates, "create_automation_rule")
		}
		componentCreate := containsIntentEntity(intent.Entities, EntityGearPart)
		existingGearComponentCreate := componentCreate && referencesExistingGear(q)
		if containsIntentEntity(intent.Entities, EntityGear) && !existingGearComponentCreate && !containsIntentEntity(intent.Entities, EntityRule) {
			candidates = append(candidates, "create_gear")
		}
		if componentCreate {
			if hasGearServiceEventContext(q) {
				candidates = append(candidates, "record_gear_service_event")
			} else {
				candidates = append(candidates, "add_gear_component")
			}
		}
		if containsIntentEntity(intent.Entities, EntityGearSet) {
			candidates = append(candidates, "create_chain_rotation")
		}
		if containsIntentEntity(intent.Entities, EntityHealth) && hasSupportedHealthMetricHint(q) {
			candidates = append(candidates, "record_health_metric")
		}
		if containsIntentEntity(intent.Entities, EntityTag) && !containsIntentEntity(intent.Entities, EntityRule) {
			explicitNewTag := hasAnyWord(q, "neuen tag", "neuer tag", "tag anlegen", "tag erstellen", "create tag", "new tag")
			if containsIntentEntity(intent.Entities, EntityActivity) && !explicitNewTag {
				candidates = append(candidates, "tag_activity")
			} else {
				candidates = append(candidates, "create_tag")
			}
		}
		if containsIntentEntity(intent.Entities, EntityRoute) && hasRoutingProfileContext(q) {
			candidates = append(candidates, "create_routing_profile_variant")
		}

	case IntentUpdate:
		if containsIntentEntity(intent.Entities, EntityRule) {
			switch {
			case isRuleEnableVerb(q):
				candidates = append(candidates, "enable_automation_rule")
			case isRuleDisableVerb(q):
				candidates = append(candidates, "disable_automation_rule")
			case isRuleRetroactiveApplyVerb(q):
				candidates = append(candidates, "apply_automation_rule_retroactively")
			default:
				candidates = append(candidates, "update_automation_rule")
			}
		}
		if containsIntentEntity(intent.Entities, EntityTag) && !containsIntentEntity(intent.Entities, EntityRule) {
			switch {
			case isTagMergeVerb(q):
				candidates = append(candidates, "merge_tags")
			case containsIntentEntity(intent.Entities, EntityActivity) || hasAnyWord(q, "tagge", "taggen", "versehe"):
				candidates = append(candidates, "tag_activity")
			default:
				candidates = append(candidates, "update_tag")
			}
		}
		if containsIntentEntity(intent.Entities, EntityGear) && !containsIntentEntity(intent.Entities, EntityRule) && !hasRecomputeContext(q) {
			switch {
			case isGearRetireVerb(q):
				candidates = append(candidates, "retire_gear")
			case hasGearDefaultPredicateContext(q):
				candidates = append(candidates, "update_gear_default_predicates")
			case isGearActivityAssignment(q, intent.Entities):
				candidates = append(candidates, "set_activity_gear")
			default:
				candidates = append(candidates, "update_gear_metadata")
			}
		}
		if containsIntentEntity(intent.Entities, EntityGearPart) {
			switch {
			case hasGearServiceEventContext(q):
				candidates = append(candidates, "record_gear_service_event")
			case hasGearComponentStatusContext(q):
				candidates = append(candidates, "update_gear_component_status")
			default:
				candidates = append(candidates, "update_gear_component_status", "record_gear_service_event")
			}
		}
		if containsIntentEntity(intent.Entities, EntityHealth) && hasSupportedHealthMetricHint(q) {
			candidates = append(candidates, "record_health_metric")
		}
		if containsIntentEntity(intent.Entities, EntityActivity) &&
			!containsIntentEntity(intent.Entities, EntityRule) &&
			!containsIntentEntity(intent.Entities, EntityTag) &&
			!containsIntentEntity(intent.Entities, EntityGear) {
			switch {
			case hasAnyWord(q, "rename", "benenne", "umbenennen", "titel", "name"):
				candidates = append(candidates, "rename_activity")
			case hasRecomputeContext(q):
				candidates = append(candidates, "start_recompute_activities")
			default:
				candidates = append(candidates, "update_activity_metadata", "rename_activity")
			}
		} else if containsIntentEntity(intent.Entities, EntityActivity) && hasRecomputeContext(q) {
			candidates = append(candidates, "start_recompute_activities")
		}
		if containsIntentEntity(intent.Entities, EntityRoute) && hasRoutingProfileContext(q) {
			candidates = append(candidates, "create_routing_profile_variant")
		}

	case IntentBulkUpdate:
		switch {
		case containsIntentEntity(intent.Entities, EntityRule) && isRuleRetroactiveApplyVerb(q):
			candidates = append(candidates, "apply_automation_rule_retroactively")
		case hasRecomputeContext(q):
			candidates = append(candidates, "start_recompute_activities")
		case containsIntentEntity(intent.Entities, EntityTag):
			candidates = append(candidates, "bulk_tag_activities")
		case containsIntentEntity(intent.Entities, EntityGear) && hasActivityGearAssignmentContext(q, intent.Entities):
			candidates = append(candidates, "batch_set_activity_gear")
		case containsIntentEntity(intent.Entities, EntityActivity):
			candidates = append(candidates, "update_activity_metadata")
		}

	case IntentDelete:
		if containsIntentEntity(intent.Entities, EntityTag) {
			candidates = append(candidates, "delete_tag")
		}
		if containsIntentEntity(intent.Entities, EntityRule) {
			candidates = append(candidates, "delete_automation_rule")
		}

	case IntentSave:
		candidates = append(candidates, "save_planned_route")
	}

	return appendUniqueToolNames(nil, candidates...)
}

func isRuleEnableVerb(q string) bool {
	return hasAnyWord(q, "aktiviere", "aktivieren", "enable", "einschalten") ||
		(hasWord(q, "schalte") && hasWord(q, "ein"))
}

func isRuleDisableVerb(q string) bool {
	return hasAnyWord(q, "deaktiviere", "deaktivieren", "disable", "ausschalten", "pausiere", "pausieren") ||
		(hasWord(q, "schalte") && hasWord(q, "aus"))
}

func isRuleRetroactiveApplyVerb(q string) bool {
	return hasAnyWord(q, "rückwirkend", "rueckwirkend", "retroactive", "retroactively", "anwenden", "apply") ||
		(hasWord(q, "wende") && hasWord(q, "an"))
}

func isRulePreviewQuery(q string) bool {
	return hasAnyWord(q, "dry-run", "dry run", "vorschau", "preview", "testen", "teste", "simulieren", "simuliere") ||
		(hasAnyWord(q, "würde", "wuerde") && hasAnyWord(q, "treffen", "matchen", "match", "auslösen", "ausloesen"))
}

func isTagMergeVerb(q string) bool {
	return hasAnyWord(q, "zusammenführen", "zusammenfuehren", "verschmelze", "verschmelzen", "merge", "zusammenlegen") ||
		(hasAnyWord(q, "führe", "fuehre") && hasWord(q, "zusammen"))
}

func isGearRetireVerb(q string) bool {
	return hasAnyWord(q, "stilllegen", "still legen", "ausmustern", "mustere", "retire", "archivieren", "archiviere") ||
		(hasWord(q, "lege") && hasWord(q, "still"))
}

func hasGearDefaultPredicateContext(q string) bool {
	return hasAnyWord(q, "standard", "default", "predicate", "predicates", "automatisch zuweisen") ||
		hasAnyWordPrefix(q, "prädikat", "praedikat", "standardausrüstung", "standardausruestung", "standard-gear", "standardrad", "standardschuh")
}

func isGearActivityAssignment(q string, entities []IntentEntity) bool {
	if hasAnyWord(q, "zuweisen", "zuordnen", "ordne") || (hasWord(q, "weise") && hasWord(q, "zu")) {
		return true
	}
	return containsIntentEntity(entities, EntityActivity) && !hasAnyWord(q, "metadaten", "gewicht", "weight", "marke", "brand", "modell", "model", "name")
}

func hasGearServiceEventContext(q string) bool {
	return hasAnyWord(q, "service", "gewachst", "gewartet", "repariert", "entlüftet", "entlueftet", "maintenance") ||
		hasWordPrefix(q, "wartung")
}

func hasGearComponentStatusContext(q string) bool {
	return hasAnyWord(q, "status", "aktiv", "active", "eingelagert", "stored", "ausgemustert", "retired", "stilllegen", "austauschen", "wechseln")
}

func hasSupportedHealthMetricHint(q string) bool {
	return hasAnyWord(q, "hrv", "rmssd", "sleep", "gewicht", "weight", "body_fat", "body fat") ||
		hasAnyWordPrefix(q, "schlaf", "körperfett", "koerperfett", "körpergewicht", "koerpergewicht")
}

func hasRoutingProfileContext(q string) bool {
	return hasAnyWord(q, "profil", "profile", "variante", "variant", "routing profile") ||
		hasAnyWordPrefix(q, "routenprofil", "routingprofil", "profilvariante")
}

func referencesExistingGear(q string) bool {
	hasExisting := hasAnyWord(q, "meinem", "meiner", "meinen", "meines", "mein", "meine", "bestehenden", "vorhandenen")
	hasNewBike := hasAnyWord(q, "neues fahrrad", "neuen fahrrad", "neues rad", "neuen rad", "neues test", "neues rennrad", "neuen rennrad") ||
		hasAnyWordPrefix(q, "neues test-")
	return hasExisting && !hasNewBike
}

func mergeToolPlanNames(required, optional []string, limit int) ([]string, []string) {
	if limit <= 0 {
		limit = len(required) + len(optional)
	}
	out := []string{}
	omitted := []string{}
	for _, name := range required {
		if !containsToolName(out, name) {
			out = append(out, name)
		}
	}
	for _, name := range optional {
		if containsToolName(out, name) {
			continue
		}
		if len(out) < limit {
			out = append(out, name)
		} else {
			omitted = append(omitted, name)
		}
	}
	return out, omitted
}

func insertToolAt(values []string, tool string, index int) []string {
	filtered := make([]string, 0, len(values)+1)
	for _, v := range values {
		if v != tool {
			filtered = append(filtered, v)
		}
	}
	if index < 0 {
		index = 0
	}
	if index > len(filtered) {
		index = len(filtered)
	}
	out := make([]string, 0, len(filtered)+1)
	out = append(out, filtered[:index]...)
	out = append(out, tool)
	out = append(out, filtered[index:]...)
	return out
}

func containsAnyTool(values []string, wants ...string) bool {
	for _, w := range wants {
		if containsToolName(values, w) {
			return true
		}
	}
	return false
}

func toolLimitOmissions(names []string) []ToolOmission {
	out := make([]ToolOmission, 0, len(names))
	for _, name := range names {
		out = appendToolOmission(out, ToolOmission{Name: name, Reason: "profile_tool_limit"})
	}
	return out
}

func appendToolOmission(values []ToolOmission, value ToolOmission) []ToolOmission {
	if value.Name == "" {
		return values
	}
	for _, existing := range values {
		if existing.Name == value.Name && existing.Reason == value.Reason {
			return values
		}
	}
	return append(values, value)
}

func containsIntentEntity(values []IntentEntity, want IntentEntity) bool {
	return slices.Contains(values, want)
}

func profileAllowsSQL(profile *ModelProfile) bool {
	return profile != nil && profile.EnableSQLAgent
}

func isExplicitSQLQuestion(q string) bool {
	return hasAnyWord(q, "sql", "datenbank", "database", "schema", "join")
}

func isAnalyticalSQLQuestion(q string) bool {
	return hasAnyWord(q,
		"vs", "versus", "vergleich", "vergleiche",
		"korrelation", "zusammenhang",
		"pro wochentag", "nach wochentag",
		"nach sportart", "pro sportart",
		"gruppiert", "aufschlüsselung", "aufschluesselung",
		"verteilung", "verhältnis", "verhaeltnis", "median",
	)
}

func isCapabilityQuestion(query string) bool {
	q := normalizeQuery(query)
	return hasAnyWord(q,
		"welche tools",
		"welche funktionen",
		"was kannst du",
		"was kann der agent",
		"what tools",
		"what can you do",
		"available tools",
		"capabilities",
	)
}

func isWeatherCapabilityQuestion(query string) bool {
	q := normalizeQuery(query)
	return hasAnyWord(q, "wetterdaten", "wettertools", "weather tools", "weather capabilities") &&
		hasAnyWord(q, "kannst du", "können", "koennen", "welche", "what")
}
