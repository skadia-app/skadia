import { apiClient } from './client'

export interface ActiveJob {
  id: string
  /** Id of the user the job belongs to; `system` for jobs of the installation (shown to admins). */
  user_id?: string
  job_type: // Activity recompute
    | 'segment_recompute'
    | 'segment_recalculation'
    | 'lift_recompute'
    | 'activity_recompute_all'
    | 'activity_recompute'
    | 'activity_derived_refresh'
    | 'recompute_multisport'
    // OSM pipeline
    | 'osm_import'
    | 'osm_enrichment'
    | 'osm_update'
    | 'osm_update_all'
    // Routing & coverage
    | 'routing_graph_build'
    | 'tile_build'
    | 'coverage_build'
    // BRouter
    | 'brouter_segment_build'
    | 'brouter_segment_download'
    // Photos
    | 'photo_preview_recompute'
    | 'photo_thumb_recompute'
    | 'photo_clip_embed'
    | 'photo_embed_backfill'
    | 'phash_backfill'
    // Syncs & imports
    | 'garmin_import'
    | 'agent.import'
    | 'garmin.fetch'
    | 'strava_import'
    | 'komoot_import'
    // Corrections & resets
    | 'elevation_reset'
    | 'elevation_correction'
    | 'distance_correction'
    | 'distance_reset'
    | 'dem_import'
    | 'dem_download'
    // Rules & enrichment
    | 'apply_rules'
    | 'rule_apply'
    | 'activity_re_enrich'
    | 'enrichment_backfill'
    | 'weather_backfill'
    | 'geocoding_backfill'
    // Storage & files
    | 'shadowfs_reconcile'
    | 'shadowfs_rename'
    | 'thumbnail_backfill'
    | 'meta_backfill'
    // Performance & training
    | 'recalc_best_efforts'
    | 'recompute_all_tss'
    | 'fusion_queue_compute'
    // Admin
    | 'osm_delete'
    | 'geodata.osm_update'
    | 'maintenance.purge_deleted_users'
    | 'device_orphan_cleanup'
    | 'compression_toggle'
    | 'segment_publish'
    // GDPR
    | 'gdpr_purge'
    | 'gdpr_export'
    | 'data_import'
    // Data import sub-jobs
    | 'data_import_enrichment'
    | 'heatmap_rebuild'
    | 'pmc_recalc'
    | 'best_efforts_recalc'
    | 'segment_matching'
    | 'counting_refresh'
    | 'segment_effort_zones'
    | 'privacy_tracks'
    // Value plausibility
    | 'value_check'
    | 'stream_recompute'
    | 'activity_sport_changes'
    | 'recording_group_sports'
    | 'value_transition'
    | 'value_bulk'
    | string
  entity_id?: string
  entity_name?: string
  status: 'running' | 'completed' | 'failed' | 'cancelled'
  phase?: // OSM pipeline phases (source: osm/pipeline.go, osm/osmium.go)
    | 'download'
    | 'filter'
    | 'import'
    | 'merge'
    | 'index'
    | 'optimize'
    | 'analyze'
    | 'enrichment'
    // OSM enrichment sub-phase (source: database/jobs.go comment, ActiveJobsIndicator.tsx)
    | 'splitting'
    // OSM import orchestration phases (source: handler/osm_import.go)
    | 'brouter_segments'
    | 'dem_download'
    | 'coverage'
    | 'tiles'
    // OSM admin/patch pipeline (source: handler/osm_admin.go)
    | 'patch'
    // DEM import phases (source: handler/elevation.go)
    | 'overview'
    | 'vacuum'
    // TimescaleDB compression phases (source: handler/admin_settings.go)
    | 'enabling compression'
    | 'removing compression policy'
    | 'decompressing chunks'
    // Multisport recompute phases (source: handler/recompute.go)
    | 'Zusammenfassen'
    // GDPR data import phases (source: handler_data_import.go)
    | 'data_import_files'
    | 'data_import_profile'
    | 'data_import_activities'
    | 'data_import_health'
    | `data_import_phase_${number}`
    // Value re-check dry run, set at insert (source: handler/lease_jobs.go)
    | 'value_check_preview'
    // Fusion candidate passes (source: database/fusion_pass.go)
    | 'fusion_full_check'
    | 'fusion_change_check'
    // Activity backfills beside a map data job (source: backfill/map_data_wait.go)
    | 'waiting_for_map_data'
    // Dynamic: BRouter preprocessing steps e.g. brouter_OsmFastCutter (source: osm/brouter.go)
    | `brouter_${string}`
    // Dynamic: per-region import progress e.g. region_1_europe (source: handler/osm_import.go)
    | `region_${string}`
    // Dynamic: multisport child label e.g. "Disziplin 1/3" (source: handler/recompute.go)
    | `Disziplin ${string}`
  progress_current: number
  progress_total: number
  started_at: string
  finished_at?: string
  error?: string
  message_code?: string
  status_code?: string
  entity_key?: string
  params?: Record<string, unknown>
  /**
   * Set when the job honours a cancel request (engine runs and converted
   * legacy jobs): its owner cancels it through the user API, an admin any.
   */
  cancellable?: boolean
  /** An admin asked to cancel; the job stops at its owner's next heartbeat. */
  cancel_requested?: boolean
  /** Task key of an engine run; absent for legacy jobs. */
  task_key?: string
}

export interface ActiveJobsResponse {
  jobs: ActiveJob[]
  pending_enrichments: number
}

export async function fetchActiveJobs(): Promise<ActiveJobsResponse> {
  return apiClient<ActiveJobsResponse>('/jobs/active')
}
