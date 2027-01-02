import { i18n } from '@/i18n/i18n'
import type { ActiveJob, ActiveJobsResponse } from '@/api/jobs'
import { prepareMessageParams } from '@/lib/messageParams'

export const JOB_TYPE_LABEL_KEYS: Record<string, string> = {
  osm_import: 'osmImport',
  osm_enrichment: 'osmEnrichment',
  osm_update: 'osmUpdate',
  osm_update_all: 'osmUpdateAll',
  garmin_import: 'garminImport',
  'agent.import': 'agentImport',
  'garmin.fetch': 'garminFetch',
  strava_import: 'stravaImport',
  komoot_import: 'komootImport',
  data_import: 'dataImport',
  data_import_enrichment: 'dataImportEnrichment',
  gdpr_export: 'gdprExport',
  gdpr_purge: 'gdprPurge',
  segment_recompute: 'segmentRecompute',
  segment_recalculation: 'segmentRecalculation',
  lift_recompute: 'liftRecompute',
  segment_publish: 'segmentPublish',
  segment_matching: 'segmentMatching',
  activity_recompute: 'activityRecompute',
  activity_recompute_all: 'activityRecomputeAll',
  activity_derived_refresh: 'activityDerivedRefresh',
  activity_re_enrich: 'activityReEnrich',
  backfill_activity_enrichments: 'backfillActivityEnrichments',
  backfill_activity_countries: 'backfillActivityCountries',
  recompute_multisport: 'recomputeMultisport',
  photo_preview_recompute: 'photoPreviewRecompute',
  photo_thumb_recompute: 'photoThumbRecompute',
  photo_clip_embed: 'photoClipEmbed',
  photo_embed_backfill: 'photoEmbedBackfill',
  phash_backfill: 'phashBackfill',
  thumbnail_backfill: 'thumbnailBackfill',
  meta_backfill: 'metaBackfill',
  elevation_reset: 'elevationReset',
  elevation_correction: 'elevationCorrection',
  distance_correction: 'distanceCorrection',
  distance_reset: 'distanceReset',
  dem_import: 'demImport',
  dem_download: 'demDownload',
  apply_rules: 'applyRules',
  rule_apply: 'ruleApply',
  routing_graph_build: 'routingGraphBuild',
  tile_build: 'tileBuild',
  brouter_segment_build: 'brouterSegmentBuild',
  brouter_segment_download: 'brouterSegmentDownload',
  coverage_build: 'coverageBuild',
  enrichment_backfill: 'enrichmentBackfill',
  weather_backfill: 'weatherBackfill',
  geocoding_backfill: 'geocodingBackfill',
  heatmap_rebuild: 'heatmapRebuild',
  pmc_recalc: 'pmcRecalc',
  recalc_best_efforts: 'recalcBestEfforts',
  recalc_best_efforts_all: 'recalcBestEffortsAll',
  best_efforts_recalc: 'bestEffortsRecalc',
  recompute_all_tss: 'recomputeAllTss',
  fusion_queue_compute: 'fusionQueueCompute',
  counting_refresh: 'countingRefresh',
  shadowfs_reconcile: 'shadowfsReconcile',
  shadowfs_rename: 'shadowfsRename',
  compression_toggle: 'compressionToggle',
  device_orphan_cleanup: 'deviceOrphanCleanup',
  admin_stream_dedup: 'adminStreamDedup',
  workshop_takeover: 'workshopTakeover',
  osm_delete: 'osmDelete',
  'geodata.osm_update': 'geodataOsmUpdate',
  'geodata.reconcile': 'geodataReconcile',
  'geodata.refresh': 'geodataRefresh',
  'geodata.rebuild_derived': 'geodataRebuildDerived',
  'geodata.segment_format': 'geodataSegmentFormat',
  'geodata.change_area': 'geodataChangeArea',
  'geodata.offline_map': 'geodataOfflineMap',
  'geo_notices.digitize_the_planet': 'trailClosures',
  'geo_notices.weather_dwd': 'weatherWarnings',
  'geo_notices.avalanche_euregio': 'avalancheReports',
  'geo_notices.avalanche_carinthia': 'avalancheReports',
  'geo_notices.avalanche_bavaria': 'avalancheReports',
  'geo_notices.avalanche_switzerland': 'avalancheReports',
  'maintenance.purge_deleted_users': 'maintenancePurgeDeletedUsers',
  value_check: 'valueCheck',
  stream_recompute: 'streamRecompute',
  activity_sport_changes: 'activitySportChanges',
  recording_group_sports: 'recordingGroupSports',
  value_transition: 'valueTransition',
  value_bulk: 'valueBulk',
  segment_effort_zones: 'segmentEffortZones',
  privacy_tracks: 'privacyTracks',
}

const JOB_STATUS_LABEL_KEYS = new Set(['running', 'completed', 'failed', 'cancelled'])
// Statuses with a dedicated jobs.notification.<status> sentence; others use the generic "subject: status" form.
const JOB_NOTIFICATION_STATUSES = new Set(['running', 'completed', 'failed'])

const JOB_PHASE_LABEL_KEYS: Record<string, string> = {
  enrichment: 'enrichment',
  value_check_preview: 'valueCheckPreview',
  fusion_full_check: 'fusionFullCheck',
  fusion_change_check: 'fusionChangeCheck',
  splitting: 'splitting',
  download: 'download',
  filter: 'filter',
  import: 'import',
  merge: 'merge',
  index: 'index',
  optimize: 'optimize',
  analyze: 'analyze',
  brouter_segments: 'brouterSegments',
  dem_download: 'demDownload',
  coverage: 'coverage',
  tiles: 'tiles',
  patch: 'patch',
  overview: 'overview',
  vacuum: 'vacuum',
  'enabling compression': 'enablingCompression',
  'removing compression policy': 'removingCompressionPolicy',
  'decompressing chunks': 'decompressingChunks',
  Multisport: 'multisport',
  Zusammenfassen: 'summarize',
  waiting_for_map_data: 'waitingForMapData',
  data_import_files: 'dataImportFiles',
  data_import_profile: 'dataImportProfile',
  data_import_activities: 'dataImportActivities',
  data_import_health: 'dataImportHealth',
}

export function getJobTypeLabel(jobType: string): string {
  const labelKey = JOB_TYPE_LABEL_KEYS[jobType]
  if (!labelKey) {
    // Hidden maintenance tasks share one generic label.
    if (jobType.startsWith('maintenance.')) return i18n.t('jobs.type.maintenance')
    return i18n.t('jobs.type.unknownCode')
  }
  return i18n.t(`jobs.type.${labelKey}`)
}

export function isSegmentRecalculationJob(job: Pick<ActiveJob, 'job_type'>): boolean {
  return job.job_type === 'segment_recompute' || job.job_type === 'segment_recalculation'
}

// A run over all affected rides still belongs to the account that started it.
export function hasOwnSegmentRecalculation(jobs: readonly ActiveJob[], segmentId?: string, userId?: string): boolean {
  if (!segmentId || !userId) return false
  return jobs.some(
    job =>
      job.user_id === userId &&
      job.entity_id === segmentId &&
      job.status === 'running' &&
      isSegmentRecalculationJob(job),
  )
}

export function isRuleApplyJob(job: Pick<ActiveJob, 'job_type'>): boolean {
  return job.job_type === 'rule_apply' || job.job_type === 'apply_rules'
}

// Backfills and rule runs store a cancellation or orderly shutdown as a failed
// row with a stop code. Keep the job indicator and settings consistent for
// both polling and streamed snapshots, including desktop notifications.
export function selectDisplayJobs(data: ActiveJobsResponse): ActiveJobsResponse {
  return {
    ...data,
    jobs: data.jobs.map(job =>
      (job.job_type === 'enrichment_backfill' || isRuleApplyJob(job)) &&
      job.status === 'failed' &&
      (job.error === 'cancelled' || job.error === 'shutdown')
        ? { ...job, status: 'cancelled' }
        : job,
    ),
  }
}

export function getJobStatusLabel(status: string): string {
  if (!JOB_STATUS_LABEL_KEYS.has(status)) {
    return i18n.t('jobs.status.unknownCode')
  }
  return i18n.t(`jobs.status.${status}`)
}

export function getJobPhaseLabel(phase: string): string {
  const labelKey = JOB_PHASE_LABEL_KEYS[phase]
  if (labelKey) return i18n.t(`jobs.phase.${labelKey}`)
  // Steps of applying a geodata area report their step id as the phase.
  const geodataStepKey = `geodata.steps.${phase}`
  if (phase !== 'unknown' && i18n.exists(geodataStepKey)) return i18n.t(geodataStepKey)
  if (phase.startsWith('landmarks:')) return i18n.t('jobs.phase.landmarks')
  if (phase.startsWith('region_')) return i18n.t('jobs.phase.region')
  if (phase.startsWith('brouter_')) return i18n.t('jobs.phase.brouterDynamic')
  const dataImportPhase = phase.match(/^data_import_phase_(\d+)$/)
  if (dataImportPhase) return i18n.t('jobs.phase.dataImportPhase', { phase: dataImportPhase[1] })
  if (phase.startsWith('Disziplin ')) return i18n.t('jobs.phase.discipline')
  return i18n.t('jobs.phase.unknownCode')
}

// Phases the job list names for every job type: a value re-check preview
// must not read as a run that changes data.
const JOB_ROW_PHASES = new Set(['value_check_preview'])

// Phases a row names only while the job runs: they say what the progress counts
// or why there is none.
const RUNNING_JOB_ROW_PHASES = new Set(['fusion_full_check', 'fusion_change_check', 'waiting_for_map_data'])

/** The phase label a job row shows under its type label, or null. */
export function getJobRowPhaseLabel(job: Pick<ActiveJob, 'phase' | 'status'>): string | null {
  if (!job.phase) return null
  const named = JOB_ROW_PHASES.has(job.phase) || (job.status === 'running' && RUNNING_JOB_ROW_PHASES.has(job.phase))
  return named ? getJobPhaseLabel(job.phase) : null
}

export function getJobMessageLabel(job: Pick<ActiveJob, 'message_code' | 'params'>): string | null {
  if (!job.message_code) return null
  const params = prepareMessageParams(job.params, job.message_code).params
  // With the params: a text with plural forms only exists for a count.
  if (!i18n.exists(job.message_code, params)) return null
  return i18n.t(job.message_code, params)
}

export function getJobNotificationTitle(
  job: Pick<ActiveJob, 'job_type' | 'entity_name' | 'message_code' | 'params'> & { status: string },
): string {
  const structuredMessage = getJobMessageLabel(job)
  if (structuredMessage) {
    return structuredMessage
  }

  const label = getJobTypeLabel(job.job_type)
  const subject = job.entity_name
    ? i18n.t('jobs.notification.subjectWithEntity', { label, entity: job.entity_name })
    : label
  if (!JOB_NOTIFICATION_STATUSES.has(job.status)) {
    return i18n.t('jobs.notification.unknownStatus', { subject, status: getJobStatusLabel(job.status) })
  }
  return i18n.t(`jobs.notification.${job.status}`, { subject })
}

export const JOB_TYPE_LABELS: Record<string, string> = new Proxy(
  {},
  {
    get(_target, prop) {
      return typeof prop === 'string' && prop in JOB_TYPE_LABEL_KEYS ? getJobTypeLabel(prop) : undefined
    },
  },
) as Record<string, string>
