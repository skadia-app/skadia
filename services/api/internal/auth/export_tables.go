package auth

import (
	"archive/zip"
	"context"
	"fmt"
	"sort"

	"github.com/skadia-app/skadia/services/api/internal/publicerr"
)

// gdprExportTableSpec describes one table to export: ZIP path, source table
// name, and the static WHERE clause (which uses $1 for the user UUID).
type gdprExportTableSpec struct {
	zipPath string
	table   string
	where   string
}

// gdprExportTables returns the static list of non-health tables to export.
// Used both pre-TX (for column introspection) and inside the TX (for the
// actual data queries) to guarantee they operate on the same set.
func gdprExportTables() []gdprExportTableSpec {
	userTargetObjectWhere := "owner_user_id = $1 OR created_by = $1"
	userTargetCollectionMemberWhere := "added_by = $1 OR collection_id IN (SELECT id FROM target_collections WHERE owner_user_id = $1 OR created_by = $1) OR (member_kind = 'place' AND member_id IN (SELECT id FROM target_places WHERE owner_user_id = $1 OR created_by = $1)) OR (member_kind = 'region' AND member_id IN (SELECT id FROM target_regions WHERE owner_user_id = $1 OR created_by = $1)) OR (member_kind = 'collection' AND member_id IN (SELECT id FROM target_collections WHERE owner_user_id = $1 OR created_by = $1)) OR (member_kind = 'course' AND member_id IN (SELECT id FROM segments WHERE created_by = $1)) OR (member_kind = 'route_publication' AND member_id IN (SELECT id FROM route_course_publications WHERE actor_user_id = $1))"
	const bestEffortWhere = "user_id = $1 AND activity_id IN (SELECT id FROM public.activities WHERE user_id = $1)"
	userTargetOverlayWhere := "user_id = $1 OR activity_id IN (SELECT id FROM activities WHERE user_id = $1)"
	userTargetReportWhere := "author_user_id = $1 OR source_activity_id IN (SELECT id FROM activities WHERE user_id = $1)"
	return []gdprExportTableSpec{
		{"data/profile.json", "users", "id = $1"},
		{"data/activities.json", "activities", "user_id = $1 ORDER BY started_at DESC"},
		{"data/gear.json", "gear", "user_id = $1"},
		{"data/tags.json", "tags", "user_id = $1"},
		{"data/segments.json", "segments", "created_by = $1"},
		{"data/course_version_controls.json", "course_version_controls", "segment_id IN (SELECT id FROM segments WHERE created_by = $1) ORDER BY segment_version_id, sequence_index"},
		{"data/segment_versions.json", "segment_versions", "segment_id IN (SELECT id FROM segments WHERE created_by = $1) ORDER BY segment_id, version_number"},
		{"data/target_places.json", "target_places", userTargetObjectWhere},
		{"data/target_regions.json", "target_regions", userTargetObjectWhere},
		{"data/target_collections.json", "target_collections", userTargetObjectWhere},
		{"data/target_collection_members.json", "target_collection_members", userTargetCollectionMemberWhere},
		{"data/target_activity_observations.json", "target_activity_observations", userTargetOverlayWhere},
		{"data/target_reports.json", "target_reports", userTargetReportWhere},
		{"data/target_user_content.json", "target_user_content", userTargetOverlayWhere},
		{"data/planned_routes.json", "planned_routes", "user_id = $1"},
		{"data/activity_weather.json", "activity_weather", "activity_id IN (SELECT id FROM activities WHERE user_id = $1)"},
		{"data/workouts.json", "workouts", "user_id = $1"},
		{"data/workout_steps.json", "workout_steps", "workout_id IN (SELECT id FROM workouts WHERE user_id = $1) ORDER BY workout_id, message_index"},
		{"data/devices.json", "devices", "user_id = $1"},
		{"data/device_value_rules.json", "device_value_rules", "user_id = $1 ORDER BY device_id, metric"},
		{"data/chat_sessions.json", "chat_sessions", "user_id = $1"},
		{"data/chat_messages.json", "chat_messages", "session_id IN (SELECT id FROM chat_sessions WHERE user_id = $1) ORDER BY created_at"},
		{"data/agent_accesses.json", "agent_accesses", "user_id = $1"},
		{"data/agent_operations.json", "agent_operations", "user_id = $1"},
		{"data/agent_import_origins.json", "agent_import_origins", "user_id = $1 ORDER BY accepted_at"},
		{"data/chat_write_trust.json", "chat_write_trust", "user_id = $1 ORDER BY created_at"},
		{"data/route_photos.json", "route_photos", "user_id = $1"},
		{"data/gear_documents.json", "gear_documents", "user_id = $1"},
		{"data/activity_tags.json", "activity_tags", "activity_id IN (SELECT id FROM activities WHERE user_id = $1)"},
		{"data/activity_tag_removals.json", "activity_tag_removals", "activity_id IN (SELECT id FROM activities WHERE user_id = $1)"},
		{"data/activity_gear_removals.json", "activity_gear_removals", "activity_id IN (SELECT id FROM activities WHERE user_id = $1)"},
		{"data/activity_photos.json", "activity_photos", "user_id = $1 ORDER BY activity_id, created_at"},
		{"data/user_privacy_zones.json", "user_privacy_zones", "user_id = $1"},
		{"data/custom_maps.json", "custom_maps", "user_id = $1"},
		{"data/custom_map_markers.json", "custom_map_markers", "user_id = $1"},
		{"data/automation_rules.json", "automation_rules", "user_id = $1"},
		{"data/import_log.json", "import_log", "user_id = $1 ORDER BY created_at DESC"},
		{"data/user_enrichment_settings.json", "user_enrichment_settings", "user_id = $1"},
		{"data/ml_user_settings.json", "ml_user_settings", "user_id = $1"},
		{"data/user_file_schemas.json", "user_file_schemas", "user_id = $1"},
		{"data/workshop_requests.json", "workshop_requests", "user_id = $1 ORDER BY recorded_at, id"},
		{"data/workshop_operations.json", "workshop_operations", "user_id = $1 ORDER BY sequence"},
		{"data/workshop_accounts.json", "workshop_accounts", "user_id = $1"},
		// Before the switch the row only schedules the background job.
		{"data/workshop_takeover_checks.json", "workshop_takeover_checks", "user_id = $1 AND outcome = 'activated'"},
		{"data/gear_components.json", "gear_components", "user_id = $1"},
		{"data/component_assignments.json", "component_assignments", "component_id IN (SELECT id FROM gear_components WHERE user_id = $1)"},
		{"data/gear_service_events.json", "gear_service_events", "component_id IN (SELECT id FROM gear_components WHERE user_id = $1) ORDER BY performed_at DESC"},
		{"data/gear_distinct_pairs.json", "gear_distinct_pairs", "user_id = $1 ORDER BY gear_a, gear_b"},
		{"data/bike_setups.json", "bike_setups", "gear_id IN (SELECT id FROM gear WHERE user_id = $1)"},
		{"data/segment_favorites.json", "segment_favorites", "user_id = $1 ORDER BY created_at DESC"},
		{"data/oauth_connections.json", "oauth_connections", "user_id = $1"},
		{"data/user_files.json", "user_files", "user_id = $1 ORDER BY created_at DESC"},
		{"data/user_map_layers.json", "user_map_layers", "user_id = $1 ORDER BY sort_order, id"},
		{"data/user_readiness_preferences.json", "user_readiness_preferences", "user_id = $1"},
		{"data/file_attachments.json", "file_attachments", "user_id = $1 ORDER BY created_at DESC"},
		{"data/training_zones.json", "training_zones", "user_id = $1"},
		{"data/activity_edits.json", "activity_edits", "user_id = $1"},
		{"data/tag_zones.json", "tag_zones", "tag_id IN (SELECT id FROM tags WHERE user_id = $1)"},
		{"data/route_tags.json", "route_tags", "route_id IN (SELECT id FROM planned_routes WHERE user_id = $1)"},
		{"data/gear_service_intervals.json", "gear_service_intervals", "component_id IN (SELECT id FROM gear_components WHERE user_id = $1)"},
		{"data/chain_rotation_groups.json", "chain_rotation_groups", "user_id = $1"},
		{"data/chain_rotation_members.json", "chain_rotation_members", "group_id IN (SELECT id FROM chain_rotation_groups WHERE user_id = $1)"},
		{"data/llm_user_config.json", "llm_user_config", "user_id = $1"},
		{"data/recording_groups.json", "recording_groups", "user_id = $1"},
		{"data/recording_group_members.json", "recording_group_members", "group_id IN (SELECT id FROM recording_groups WHERE user_id = $1)"},
		{"data/best_efforts.json", "best_efforts", bestEffortWhere + " ORDER BY achieved_at DESC"},
		{"data/best_effort_exclusions.json", "best_effort_exclusions", bestEffortWhere},
		{"data/activity_developer_apps.json", "activity_developer_apps", "activity_id IN (SELECT id FROM activities WHERE user_id = $1)"},
		{"data/routing_profiles.json", "routing_profiles", "user_id = $1"},
		{"data/activity_fusion_memberships.json", "activity_fusion_memberships", "merged_id IN (SELECT id FROM activities WHERE user_id = $1) AND source_id IN (SELECT id FROM activities WHERE user_id = $1)"},
		{"data/workshop_assignment_reviews.json", "workshop_assignment_reviews", "user_id = $1 ORDER BY activity_id, gear_id"},
		{"data/activity_gear_assignments.json", "activity_gear_assignments", "user_id = $1 ORDER BY created_at DESC"},
		{"data/gear_component_swap_events.json", "gear_component_swap_events", "user_id = $1 ORDER BY swap_date DESC"},
		{"data/gear_schema_definitions.json", "gear_schema_definitions", "user_id = $1"},
		// rejected_by_user is user-authored; join through activities
		// to scope by user_id (activity_lift_candidates has no direct user_id column).
		{"data/activity_lift_candidates.json", "activity_lift_candidates", "activity_id IN (SELECT id FROM activities WHERE user_id = $1) ORDER BY activity_id, started_at"},
		// Only the user's own schedules; system schedules carry no user_id.
		{"data/task_schedules.json", "task_schedules", "scope = 'user' AND user_id = $1 ORDER BY created_at, id"},
		{"data/geo_area_requests.json", "geo_area_requests", "user_id = $1 ORDER BY created_at, id"},
		{"data/activity_value_decisions.json", "activity_value_decisions", "user_id = $1 ORDER BY activity_id, metric"},
	}
}

// gdprAllTableNames returns every table that the export touches — the static
// list plus all health tables. Used to drive pre-TX column introspection.
func gdprAllTableNames(specs []gdprExportTableSpec, healthTables []string) []string {
	out := make([]string, 0, len(specs)+len(healthTables))
	for _, s := range specs {
		out = append(out, s.table)
	}
	out = append(out, healthTables...)
	return out
}

// gdprCategoriesForManifest derives the {"primary": [...], "external": [...]}
// structure from the GDPRRegistry. The lists are alphabetically sorted so the
// manifest output is stable across runs.
func gdprCategoriesForManifest() map[string][]string {
	var primary, external []string
	for table, cat := range GDPRRegistry {
		switch cat {
		case Export:
			primary = append(primary, table)
		case External:
			external = append(external, table)
		}
	}
	sort.Strings(primary)
	sort.Strings(external)
	return map[string][]string{
		"primary":  primary,
		"external": external,
	}
}

// exportAllTables runs all table exports within the given transaction, using
// pre-cached column metadata from `colCache`. Returns entity counts and a list
// of per-table export errors. A non-empty error slice means the export is
// incomplete and should be marked as failed.
func (h *Handler) exportAllTables(ctx context.Context, zw *zip.Writer, tx querier, userID string,
	colCache map[string][]columnInfo, specs []gdprExportTableSpec, healthTables []string,
) (map[string]int, []exportTableError) {
	counts := make(map[string]int)
	var errs []exportTableError

	// User data exported via profile.json (SELECT * minus deny-list).
	// account.json removed — was redundant subset.

	for _, t := range specs {
		n, err := exportTable(ctx, zw, tx, t.zipPath, t.table, t.where, colCache[t.table], userID)
		// Only record counts for fully-successful tables. A partial-row count
		// from an errored export is misleading: the importer should treat the
		// table as missing (incomplete_tables list) rather than as "X rows".
		if err != nil {
			errs = append(errs, exportTableError{Table: t.table, Error: publicerr.Text(err)})
		} else if n > 0 {
			counts[t.table] = n
		}
	}

	// Health data (TimescaleDB hypertables).
	for _, table := range healthTables {
		n, err := exportTable(ctx, zw, tx, fmt.Sprintf("data/health/%s.json", table), table, "user_id = $1", colCache[table], userID)
		if err != nil {
			errs = append(errs, exportTableError{Table: table, Error: publicerr.Text(err)})
		} else if n > 0 {
			counts[table] = n
		}
	}

	return counts, errs
}
