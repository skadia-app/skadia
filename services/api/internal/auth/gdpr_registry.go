package auth

// TableCategory classifies how a user-related table is handled for GDPR export and deletion.
type TableCategory int

const (
	// Export — Primary user data; must be included in data export.
	Export TableCategory = iota
	// External — Externally sourced data (health, weather); should be exported.
	External
	// Derived — Derivable from primary data; regenerated on re-import.
	Derived
	// System — Security/transient data; not exported.
	System
	// Global — No user reference; no GDPR relevance.
	Global
)

// GDPRRegistry maps every user-related (and relevant global) table to its TableCategory.
// A compile-time test verifies this registry against the live DB schema — any table
// with a user_id column that is absent here will fail CI.
var GDPRRegistry = map[string]TableCategory{
	// -------------------------------------------------------------------------
	// Export — primary user data
	// -------------------------------------------------------------------------
	"users":                        Export,
	"activities":                   Export,
	"activity_edits":               Export,
	"activity_tags":                Export,
	"activity_tag_removals":        Export,
	"activity_gear_removals":       Export,
	"activity_photos":              Export,
	"activity_developer_apps":      Export,
	"agent_accesses":               Export, // names and rights of the agent accesses, never their keys
	"agent_operations":             Export, // change history without pending requests
	"agent_import_origins":         Export, // what agents imported from other services, and the receipts they recorded
	"automation_rules":             Export,
	"best_effort_exclusions":       Export,
	"best_efforts":                 Export, // ableitbar aber günstig; teuer zu recomputen
	"bike_setups":                  Export,
	"chain_rotation_groups":        Export,
	"chain_rotation_members":       Export,
	"chat_messages":                Export,
	"chat_sessions":                Export,
	"chat_write_trust":             Export, // per-model write-trust levels; identity is a hash, the API host is not stored
	"component_assignments":        Export,
	"custom_map_markers":           Export,
	"custom_maps":                  Export,
	"devices":                      Export,
	"file_attachments":             Export,
	"gear":                         Export,
	"workshop_assignment_reviews":  Export,
	"gear_distinct_pairs":          Export, // equipment the user keeps apart
	"workshop_requests":            Export,
	"workshop_operations":          Export,
	"workshop_accounts":            Export,
	"workshop_takeover_checks":     Export, // totals before and after the switch to the workshop history
	"gear_components":              Export,
	"gear_documents":               Export,
	"activity_gear_assignments":    Export, // gear-to-activity link with role/slot/quantity (Mig 000355)
	"gear_component_swap_events":   Export, // component swap history (Mig 000355)
	"gear_schema_definitions":      Export, // user-custom schema overrides (Mig 000355)
	"gear_service_events":          Export,
	"gear_service_intervals":       Export,
	"llm_user_config":              Export,
	"ml_user_settings":             Export,
	"oauth_connections":            Export,
	"planned_routes":               Export,
	"recording_group_members":      Export,
	"recording_groups":             Export,
	"route_photos":                 Export,
	"route_tags":                   Export,
	"routing_profiles":             Export,
	"segments":                     Export,
	"course_version_controls":      Export,
	"segment_versions":             Export, // Enthält die Geometrie (track, start_point, end_point); ohne diese ist ein importiertes Segment unbrauchbar. Purge via DELETE in gdpr.go (created_by NO ACTION).
	"segment_favorites":            Export, // Kann fremde Segment-IDs referenzieren → Importer muss skip+warn
	"target_places":                Export,
	"target_regions":               Export,
	"target_collections":           Export,
	"target_collection_members":    Export,
	"target_activity_observations": Export,
	"target_reports":               Export,
	"target_user_content":          Export,
	"tag_zones":                    Export,
	"tags":                         Export,
	"training_zones":               Export,
	"task_schedules":               Export, // user-scope task schedules (Mig task_engine); system rows have no user_id
	"geo_area_requests":            Export, // a user's requests for geodata areas (Mig geo_area_requests)
	"user_enrichment_settings":     Export,
	"user_file_schemas":            Export,
	"user_files":                   Export, // Metadaten; Binaries via ShadowFS
	"user_map_layers":              Export, // per-user custom tile-URL layers (Mig 000333)
	"user_privacy_zones":           Export,
	"user_readiness_preferences":   Export, // Setting (Mig 000343)
	"activity_value_decisions":     Export, // per-activity value decisions, file values and review state
	"device_value_rules":           Export, // per-device value policies
	"activity_fusion_memberships":  Export, // Join-Tabelle: welche Quell-Activity trägt welches Feld zur Merged-Activity bei. DeleteVia: CASCADE via activities(merged_id|source_id) und users(user_id)
	"workouts":                     Export,
	"workout_steps":                Export,

	// -------------------------------------------------------------------------
	// External — externally sourced; should be exported
	// -------------------------------------------------------------------------
	"activity_weather":          External,
	"health_blood_pressure":     External,
	"health_daily_summary":      External,
	"health_fitness_age":        External,
	"health_hrv_night_values":   External,
	"health_monitoring_samples": External,
	"health_readiness_scores":   External,
	"health_sleep":              External,
	"health_snapshots":          External, // ehem. health_hrv_snapshots, Mig 000113
	"health_spo2_snapshots":     External,
	"health_stress_snapshots":   External,
	"health_training_load":      External,
	"health_weight_entries":     External,
	"import_log":                External,

	// -------------------------------------------------------------------------
	// Derived — regenerated on re-import; exported for convenience only
	// -------------------------------------------------------------------------
	"activity_climb_pro_events": Derived,
	"activity_climbs":           Derived,
	"activity_detected_laps":    Derived,
	"activity_dive_gases":       Derived, // FIT-dive data, cascades from activities
	"activity_dive_settings":    Derived, // FIT-dive data, cascades from activities
	"activity_events":           Derived,
	"activity_geo_tags":         Derived,
	"activity_hr_data":          Derived,
	"activity_intervals":        Derived,
	"activity_jumps":            Derived,
	"activity_laps":             Derived,
	"activity_lengths":          Derived,
	// Export activity_lift_candidates
	// because rejected_by_user is user-authored data that is not regenerable
	// on re-import (unlike the detection results, which are derived).
	"activity_lift_candidates":                       Export,
	"activity_privacy_sections":                      Derived,
	"activity_rr_intervals":                          Derived,
	"activity_segment_laps":                          Derived,
	"activity_sensors":                               Derived,
	"activity_sets":                                  Derived,
	"activity_splits":                                Derived,
	"activity_split_summaries":                       Derived,
	"activity_stops":                                 Derived,
	"activity_streams":                               Derived,
	"activity_enrichments":                           Derived,
	"activity_enrichment_meta":                       Derived, // path (graph|sql) + resample_spacing_m; cascades via activity_id FK
	"activity_time_in_zone":                          Derived, // FIT-zone data, cascades from activities
	"activity_tracks":                                Derived,
	"activity_value_check_cache":                     Derived, // regenerable plausibility check results
	"activity_derived_recompute_queue":               Derived, // pending recompute markers, regenerable
	"activity_sport_changes":                         Derived, // work to refresh an activity already in the export
	"counting_companion_changes":                     Derived, // pending writes of settings already stored on activities
	"counting_changes":                               Derived, // pending refresh markers, deleted by the purge
	"activity_value_transitions":                     Derived, // pending value source transitions: transient requests; the resulting decision is exported with activity_value_decisions
	"analytics_cache":                                Derived,
	"enrichment_errors":                              Derived,
	"fusion_candidates":                              Derived,
	"fusion_pair_checks":                             Derived, // pairs already compared for fusion_candidates, regenerable
	"heatmap_lines":                                  Derived,
	"heatmap_points":                                 Derived,
	"heatmap_trail_matches":                          Derived,
	"pmc_daily":                                      Derived,
	"segment_efforts":                                Derived,
	"checkpoint_course_effort_controls":              Derived,
	"checkpoint_course_projection":                   Derived,
	"segment_leaderboard_equivalence_groups":         Derived,
	"segment_leaderboard_equivalence_group_versions": Derived,
	"segment_version_revisions":                      Derived,
	"route_course_profile_projection":                Derived,
	"target_object_search_projection":                Derived,
	"target_collection_summary_projection":           Derived,
	"governance_actor_target_projection":             Derived,
	"segments_legacy_sub_type_hints":                 Derived,
	"terra_incognita_cache":                          Derived,
	"user_daily_features":                            Derived,

	// -------------------------------------------------------------------------
	// System — security/transient; not exported
	// -------------------------------------------------------------------------
	"agent_audit_log":            System, // user_id SET NULL by design; args scrubbed on user deletion
	"agent_confirmations":        System, // transient confirmation coordination; ON DELETE CASCADE on users(id)
	"agent_rate_limits":          System, // transient per-user agent rate-limit counters; ON DELETE CASCADE on users(id)
	"agent_route_references":     System, // places and route previews handed out for 30 minutes; ON DELETE CASCADE on users(id)
	"api_idempotency_keys":       System, // transient 24h dedup state; ON DELETE CASCADE on users(id)
	"auth_audit_log":             System, // user_id SET NULL by design
	"auth_codes":                 System,
	"background_jobs":            System,
	"device_tokens":              System,
	"email_outbox":               System,
	"email_rate_limits":          System,
	"email_templates":            System,
	"gdpr_artifact_reservations": System,
	"server_settings":            System,
	"email_tokens":               System,
	"garmin_import_jobs":         System,
	"garmin_import_mappings":     System,
	"gear_idempotency_keys":      System, // transient dedup state; 24 h TTL enforced by the hourly scheduled job maintenance.idempotency_keys
	"workshop_invalidations":     System, // pending revision changes drained before commit
	"workshop_restore_notices":   System, // review notes about a restore on this installation; describe its archive, not account data
	// System: state is fully reproducible from automation_rules + gear; no historical signal lost.
	"gear_rule_action_state": System,
	// hotfolder_imports removed — table never existed in DB (stale aspirational entry, Mig cleanup)
	"import_queue":                         System, // transiente Import-Queue
	"import_ignored_photos":                System, // fingerprints of photos the import queue leaves out
	"deleted_recordings":                   System, // file, service IDs and times of deleted recordings, and the Komoot IDs of deleted routes, for imports
	"komoot_credentials":                   System,
	"agent_files":                          System, // files of agents that wait for their import, for a day unless it is unfinished
	"garmin_connections":                   System,
	"garmin_entries":                       System, // which activity belongs to which Garmin entry, for imports
	"garmin_health":                        System, // how far the health values of a Garmin account were read
	"notifications":                        System,
	"refresh_tokens":                       System,
	"segment_recalculation_runs":           System,
	"segment_recalculation_run_activities": System,
	"segment_recalculation_segment_state":  System,
	// Consent to publish or share on this instance. An imported segment is
	// always private and asks again, so the row has no meaning elsewhere.
	"segment_zone_confirmations": System,
	// Pending checks of efforts against the privacy zones, regenerable.
	"segment_effort_zone_checks": Derived,
	"privacy_track_refreshes":    Derived,
	// Non-portable route publication/access/governance state. Primary route,
	// course, and target objects are exportable separately; these rows are
	// local access-control, audit, immutable snapshot, or derived projection
	// state and must be regenerated or reapproved on another instance.
	"governance_actor_roles":            System,
	"governance_scope_target_bindings":  System,
	"governance_scopes":                 System,
	"object_access_grants":              System,
	"object_access_scopes":              System,
	"planned_route_snapshots":           System,
	"route_course_publications":         System,
	"route_course_relationships":        System,
	"route_profile_snapshots":           System,
	"route_publication_events":          System,
	"route_publication_privacy_reviews": System,
	"route_relationships":               System,
	"target_change_events":              System,
	"target_report_status_events":       System,
	"target_revision_snapshots":         System,
	"target_overlay_summary_projection": System,
	// reverse_geocode_cache: System-Kategorie gerechtfertigt trotz user-stammender
	// Koordinaten. Rationale: PK ist (lat*1000, lng*1000, provider, endpoint) = ~100m-Grid,
	// 30d TTL, keine user_id-Spalte. endpoint is a hash of the address of a service
	// a user entered, "" for the public ones; several users can share it. Cache dient rein der
	// Deduplizierung externer Nominatim/Photon-Lookups — Export wäre bedeutungslos
	// (generisch pro Grid-Zelle), Delete-on-User-Delete würde andere User schädigen.
	"reverse_geocode_cache": System,
	"strava_import_jobs":    System,
	"user_api_keys":         System, // credentials; ON DELETE CASCADE on users(id), never exported

	// -------------------------------------------------------------------------
	// Global — no user_id; no GDPR relevance
	// -------------------------------------------------------------------------
	"developer_field_definitions": Global, // FIT-Schema-Lookup, kein user_id
	// Map-layer admin tables — instance-wide, no user_id.
	"map_layers":              Global,
	"system_layer_visibility": Global,
	// sport_taxonomy removed — table never existed in DB (stale aspirational entry, Mig cleanup)
	"system_flags": Global,
	// Task engine worker registry — one row per API process, no user_id.
	"task_workers": Global,
	// Geodata areas, source files and grid cells — instance-wide, no user_id.
	"geo_areas":     Global,
	"geo_sources":   Global,
	"geo_artifacts": Global,
	// Offline map store: published archives, map state, superseded keys —
	// instance-wide, no user_id.
	"geo_offline_state":   Global,
	"geo_offline_cells":   Global,
	"geo_offline_garbage": Global,
	// Public notices about places, such as closed trails — instance-wide,
	// no user_id.
	"geo_notice_sources":  Global,
	"geo_notice_switches": Global,
	"geo_notices":         Global,
	"geo_notice_areas":    Global,
	"geo_notice_ways":     Global,
}

// ExportedTables lists all tables exported via exportTable() in export_tables.go.
// Used by compile-time tests to verify that every Export/External table is actually
// included in the data export.
// Keep in sync with the tables slice in exportUserDataInTx().
var ExportedTables = []string{
	"users", // exported as account.json + profile.json with field scrubbing
	"activities",
	"gear",
	"tags",
	"segments",
	"course_version_controls",
	"segment_versions",
	"target_places",
	"target_regions",
	"target_collections",
	"target_collection_members",
	"target_activity_observations",
	"target_reports",
	"target_user_content",
	"planned_routes",
	"activity_weather",
	"workouts",
	"workout_steps",
	"devices",
	"chat_sessions",
	"chat_messages",
	"agent_accesses",
	"agent_operations",
	"agent_import_origins",
	"chat_write_trust",
	"route_photos",
	"gear_documents",
	"activity_tags",
	"activity_tag_removals",
	"activity_gear_removals",
	"activity_photos",
	"user_privacy_zones",
	"custom_maps",
	"custom_map_markers",
	"automation_rules",
	"import_log",
	"user_enrichment_settings",
	"ml_user_settings",
	"user_file_schemas",
	"workshop_assignment_reviews",
	"gear_distinct_pairs",
	"workshop_requests",
	"workshop_operations",
	"workshop_accounts",
	"workshop_takeover_checks",
	"gear_components",
	"component_assignments",
	"gear_service_events",
	"bike_setups",
	"segment_favorites",
	"oauth_connections",
	"user_files",
	"user_map_layers",
	"user_readiness_preferences",
	"file_attachments",
	"training_zones",
	"task_schedules",
	"geo_area_requests",
	"activity_edits",
	"tag_zones",
	"route_tags",
	"gear_service_intervals",
	"chain_rotation_groups",
	"chain_rotation_members",
	"llm_user_config",
	"recording_groups",
	"recording_group_members",
	"best_efforts",
	"best_effort_exclusions",
	"activity_developer_apps",
	"routing_profiles",
	"activity_fusion_memberships",
	"activity_gear_assignments",
	"gear_component_swap_events",
	"gear_schema_definitions",
	// rejected_by_user is user-authored; activity_lift_candidates
	// must be exported so that soft-reject decisions survive a GDPR
	// import/export round-trip.
	"activity_lift_candidates",
	"activity_value_decisions",
	"device_value_rules",
	// Health tables are exported dynamically via database.AllHealthTables():
	"health_daily_summary",
	"health_sleep",
	"health_snapshots",
	"health_hrv_night_values",
	"health_monitoring_samples",
	"health_weight_entries",
	"health_blood_pressure",
	"health_fitness_age",
	"health_stress_snapshots",
	"health_spo2_snapshots",
	"health_training_load",
	"health_readiness_scores",
}

// commute_clusters is intentionally absent — table was dropped in Mig 000288.
// hotfolder_imports and sport_taxonomy were removed — never existed in DB (stale entries after Mig cleanup).
