import { useQuery, useQueryClient } from '@tanstack/react-query'
import type { QueryClient } from '@tanstack/react-query'
import { useEffect, useRef } from 'react'
import { GEODATA_AREAS_KEY, GEODATA_AVAILABLE_AREAS_KEY, GEODATA_CATALOG_KEY, GEODATA_STORAGE_KEY } from '@/api/geodata'
import type { MeData } from '@/api/auth'
import { fetchActiveJobs } from '@/api/jobs'
import { USER_PROFILE_KEY } from '@/hooks/useUserProfile'
import { CAPABILITIES_QUERY_KEY } from '@/hooks/useCapabilities'
import type { ActiveJob } from '@/api/jobs'
import { countingRefreshInvalidation } from '@/lib/countingInvalidation'
import { invalidateOpenPairs } from '@/lib/fusionCacheInvalidation'
import { invalidateSportReaders } from '@/lib/sportConflictInvalidation'
import { getJobNotificationTitle, isRuleApplyJob, isSegmentRecalculationJob, selectDisplayJobs } from '@/lib/jobLabels'
import {
  ACTIVITY_LIST_QUERY_KEYS,
  invalidateForFinishedValueJob,
  invalidateSegmentGearResults,
  invalidateSegmentResults,
  invalidateValueCheck,
} from '@/lib/valueCheckInvalidation'
import { VALUE_CHECK_ROOT, VALUE_CHECK_STATUS_ROOT } from '@/lib/valueCheckQueryKeys'
import { authSession } from './authSession'
import { announceVisibleTab, jobNotificationsOn, notifyUnlessVisible } from './browserNotifications'
import { invalidateGearReads, invalidateImportedSportSettings } from '@/lib/queryKeys'

export type { ActiveJob }

/** Task keys of geodata runs whose end changes the areas of the Daten tab. */
const GEODATA_AREA_TASKS = new Set(['geodata.reconcile', 'geodata.refresh', 'geodata.segment_format'])

/**
 * Expert geodata jobs outside the area runs (local segment build, landmark
 * rebuild, enrichment, elevation import): their end changes cells and
 * inventory that the area rows show.
 */
const GEODATA_EXPERT_JOB_TYPES = new Set(['brouter_segment_build', 'tile_build', 'osm_enrichment', 'dem_import'])

/** Whether the job is a run of a geodata task that changes areas. */
export function isGeodataAreaJob(job: Pick<ActiveJob, 'job_type' | 'task_key'>): boolean {
  return GEODATA_AREA_TASKS.has(job.task_key ?? '') || GEODATA_AREA_TASKS.has(job.job_type)
}

/**
 * Refetches the area overview and what a geodata run changes, including the
 * capabilities: their geodata version keys the tile requests.
 */
export function invalidateGeodataAreaQueries(queryClient: QueryClient) {
  queryClient.invalidateQueries({ queryKey: GEODATA_AREAS_KEY })
  queryClient.invalidateQueries({ queryKey: GEODATA_AVAILABLE_AREAS_KEY })
  queryClient.invalidateQueries({ queryKey: GEODATA_STORAGE_KEY })
  queryClient.invalidateQueries({ queryKey: GEODATA_CATALOG_KEY })
  queryClient.invalidateQueries({ queryKey: CAPABILITIES_QUERY_KEY })
  queryClient.invalidateQueries({ queryKey: ['osm-status'] })
  queryClient.invalidateQueries({ queryKey: ['dem-region-status'] })
}

function invalidateDeviceQueries(queryClient: QueryClient) {
  for (const key of ['devices', 'device', 'device-activities', 'devices-recorders', 'devices-all']) {
    queryClient.invalidateQueries({ queryKey: [key] })
  }
}

function invalidateActivityRecomputeQueries(queryClient: QueryClient, activityId: string) {
  // Reprocessing can also change the lift candidates shown in the review UI.
  for (const key of [
    'activity',
    'activity-streams',
    'activity-track',
    'activity-sensors',
    'activity-track-summary',
    'lift-candidates',
    'lift-candidates-inspector',
  ]) {
    queryClient.invalidateQueries({ queryKey: [key, activityId] })
  }
  // Its tags can be new, and the other recordings of its group show them. Those
  // load when they are opened next, as many of these jobs can end in a row.
  queryClient.invalidateQueries({ queryKey: ['activity'], refetchType: 'none' })
}

function changesSegmentResults(job: ActiveJob): boolean {
  return isSegmentRecalculationJob(job) || job.job_type === 'segment_effort_zones'
}

/** Whether the job is a run of the recompute that users start or schedule. */
export function isUserRecomputeJob(job: Pick<ActiveJob, 'job_type' | 'task_key'>): boolean {
  return job.job_type === 'activity_recompute_all' || job.task_key === 'activities.recompute'
}

/**
 * Refreshes what shows a user's recompute runs (the status of the reprocess
 * page, the schedules and the run history); those views do not poll while
 * nothing runs, so a run that starts or ends is announced here.
 */
export function invalidateRecomputeRunQueries(queryClient: QueryClient) {
  queryClient.invalidateQueries({ queryKey: ['recompute-status'] })
  queryClient.invalidateQueries({ queryKey: ['user-task-schedules'] })
  queryClient.invalidateQueries({ queryKey: ['user-task-runs'] })
}

/**
 * Query invalidation for a job that just finished. `jobs` is the active-jobs
 * list the job was read from; value-related jobs look at it to decide whether
 * an account-wide refresh is due.
 */
export function invalidateQueriesForCompletedJob(
  queryClient: QueryClient,
  job: ActiveJob,
  jobs: readonly ActiveJob[] = [],
) {
  // Besides the values, a new sport changes tiles, gear usage and segment ranks.
  if (job.job_type === 'activity_sport_changes' || job.job_type === 'recording_group_sports') {
    countingRefreshInvalidation.request(queryClient)
  }
  if (job.job_type === 'recording_group_sports') {
    // New recordings can open or settle the question of their group, and a
    // sport chosen for the group answers their import questions. The segment
    // results are part of the refresh above, which many jobs in a row share.
    invalidateOpenPairs(queryClient)
    invalidateSportReaders(queryClient)
  }
  if (job.job_type === 'recompute_all_tss' || isActivityImport(job) || job.job_type === 'data_import') {
    queryClient.invalidateQueries({ queryKey: USER_PROFILE_KEY })
    queryClient.invalidateQueries({ queryKey: ['training-zones'] })
  }
  if (invalidateForFinishedValueJob(queryClient, job, jobs)) return
  if (job.job_type === 'counting_refresh') {
    countingRefreshInvalidation.request(queryClient)
    return
  }
  if (isGeodataAreaJob(job)) {
    invalidateGeodataAreaQueries(queryClient)
    return
  }

  if (isRuleApplyJob(job)) {
    // The entity ID identifies a rule. Its run can change many activities.
    for (const key of [
      'automation-rules',
      'rule-preview',
      ...ACTIVITY_LIST_QUERY_KEYS,
      'activities-search',
      'activities-for-reprocess',
      'activity',
      'activity-children',
      'tags',
      'tag-delete-impact',
      'tag-merge-preview',
    ]) {
      queryClient.invalidateQueries({ queryKey: [key] })
    }
    // Rules can set the sport, subtype and motor.
    invalidateSegmentResults(queryClient)
    invalidateGearReads(queryClient)
    return
  }

  if (changesSegmentResults(job)) {
    invalidateSegmentResults(queryClient)
    return
  }

  if (job.job_type === 'activity_recompute' || job.job_type === 'recompute_multisport' || isUserRecomputeJob(job)) {
    invalidateDeviceQueries(queryClient)
  }

  if (job.job_type === 'activity_recompute' && job.entity_id) {
    invalidateActivityRecomputeQueries(queryClient, job.entity_id)
    // Re-enrichment recreates the activity's summit and pass visits.
    queryClient.invalidateQueries({ queryKey: ['summit-tile-version'] })
    // The reprocess re-checks the totals even when no effective value changed
    // (so no derived recompute follows).
    invalidateValueCheck(queryClient, job.entity_id)
    return
  }

  if (job.job_type === 'lift_recompute' && job.entity_id) {
    queryClient.invalidateQueries({ queryKey: ['activity', job.entity_id] })
    queryClient.invalidateQueries({ queryKey: ['lift-candidates', job.entity_id] })
    queryClient.invalidateQueries({ queryKey: ['lift-candidates-inspector', job.entity_id] })
    return
  }

  if (job.job_type === 'recompute_multisport') {
    queryClient.invalidateQueries({ queryKey: ['activities'] })
    if (job.entity_id) {
      queryClient.invalidateQueries({ queryKey: ['activity', job.entity_id] })
      queryClient.invalidateQueries({ queryKey: ['activity-children', job.entity_id] })
      // Multisport re-processing reruns lift detection on the parent activity.
      queryClient.invalidateQueries({ queryKey: ['lift-candidates', job.entity_id] })
    } else {
      // No entity_id — broadcast-invalidate all lift-candidate lists.
      queryClient.invalidateQueries({ queryKey: ['lift-candidates'] })
    }
    queryClient.invalidateQueries({ queryKey: ['activity-track-summary'] })
    // The parent and its children are re-checked; the children's ids are not
    // known here, so every value-check read is marked stale.
    queryClient.invalidateQueries({ queryKey: [VALUE_CHECK_ROOT] })
    queryClient.invalidateQueries({ queryKey: [VALUE_CHECK_STATUS_ROOT] })
    return
  }

  if (
    job.job_type === 'activity_recompute_all' ||
    job.job_type === 'activity_derived_refresh' ||
    job.job_type === 'enrichment_backfill' ||
    job.job_type === 'backfill_activity_enrichments' ||
    job.job_type === 'data_import_enrichment'
  ) {
    queryClient.invalidateQueries({ queryKey: ['activities'] })
    queryClient.invalidateQueries({ queryKey: ['activity-track-summary'] })
    // Bulk reprocessing reruns lift detection on all activities — broadcast-invalidate.
    queryClient.invalidateQueries({ queryKey: ['lift-candidates'] })
    queryClient.invalidateQueries({ queryKey: ['summit-tile-version'] })
    if (job.job_type === 'enrichment_backfill') {
      queryClient.invalidateQueries({ queryKey: ['activity'] })
    }
    if (job.job_type === 'enrichment_backfill' || job.job_type === 'activity_derived_refresh') {
      // Gear assignments are among the derived data these jobs rewrite.
      invalidateGearReads(queryClient)
      invalidateSegmentGearResults(queryClient)
    }
    if (job.entity_id) {
      invalidateActivityRecomputeQueries(queryClient, job.entity_id)
      // A single-activity reprocess re-checks the totals even when no
      // effective value changed (so no derived recompute follows).
      invalidateValueCheck(queryClient, job.entity_id)
    }
    return
  }

  if (GEODATA_EXPERT_JOB_TYPES.has(job.job_type)) {
    invalidateGeodataAreaQueries(queryClient)
    return
  }

  if (job.job_type === 'osm_import') {
    queryClient.invalidateQueries({ queryKey: ['osm-status'] })
    return
  }

  if (isActivityImport(job)) {
    // An import can also correct the sport of an activity that is already there.
    invalidateSegmentResults(queryClient)
    invalidateOpenPairs(queryClient)
    queryClient.invalidateQueries({ queryKey: ['activities'] })
    invalidateGearReads(queryClient)
    queryClient.invalidateQueries({ queryKey: ['activity-track-summary'] })
    queryClient.invalidateQueries({ queryKey: ['summit-tile-version'] })
    return
  }

  if (job.job_type === 'fusion_queue_compute') {
    invalidateOpenPairs(queryClient)
    queryClient.invalidateQueries({ queryKey: ['recording-groups'] })
    queryClient.invalidateQueries({ queryKey: ['notifications'] })
    return
  }

  if (job.job_type === 'gdpr_export') {
    queryClient.invalidateQueries({ queryKey: ['data-export-latest'] })
    return
  }

  if (job.job_type === 'data_import') {
    invalidateOpenPairs(queryClient)
    invalidateImportedSportSettings(queryClient)
    queryClient.invalidateQueries({ queryKey: ['activities'] })
    queryClient.invalidateQueries({ queryKey: ['tags'] })
    invalidateGearReads(queryClient)
    invalidateSegmentResults(queryClient)
    queryClient.invalidateQueries({ queryKey: ['activity-track-summary'] })
    queryClient.invalidateQueries({ queryKey: ['summit-tile-version'] })
  }
}

/**
 * Background jobs the server starts on its own that can start and finish
 * between two job snapshots: one first seen completed still refreshes its
 * queries (without a desktop notification). A derived recompute after a tag,
 * group or sport change re-checks the totals of a few activities in seconds.
 */
const SILENT_REFRESH_JOB_TYPES: ReadonlySet<string> = new Set([
  'counting_refresh',
  'stream_recompute',
  'activity_sport_changes',
  'recording_group_sports',
  'activity_recompute',
  'activity_recompute_all',
  'recompute_all_tss',
  'recompute_multisport',
  'segment_effort_zones',
])

function isActivityImport(job: ActiveJob) {
  return job.job_type === 'garmin_import' || job.job_type === 'strava_import' || job.job_type === 'komoot_import'
}

/** Jobs that save step by step: a failed one may have changed activities or results before. */
const PARTIAL_RESULT_JOB_TYPES: ReadonlySet<string> = new Set([
  'counting_refresh',
  'recompute_all_tss',
  'segment_effort_zones',
  'stream_recompute',
  'activity_sport_changes',
  'recording_group_sports',
])

/** Follow-up work of the server that it starts again after a failure. */
const RESTARTED_JOB_TYPES: ReadonlySet<string> = new Set([
  'counting_refresh',
  'segment_effort_zones',
  'privacy_tracks',
  'activity_sport_changes',
  'recording_group_sports',
])

/**
 * Follow-up work of the server is no news for the user when it is done, and no
 * failure either if the server starts the next job itself.
 */
function endsSilently(job: ActiveJob): boolean {
  return (
    RESTARTED_JOB_TYPES.has(job.job_type) ||
    (job.status === 'completed' &&
      (job.job_type === 'fusion_queue_compute' ||
        (job.job_type === 'recompute_all_tss' && job.params?.automatic === true)))
  )
}

/** Own completion effects once in the signed-in app shell, not in each jobs reader. */
export function useActiveJobTransitions(jobs: ActiveJob[] | undefined) {
  const queryClient = useQueryClient()
  const session = authSession
  const history = useRef<{ session: typeof session; jobs: ActiveJob[] | undefined }>({
    session,
    jobs: undefined,
  })

  useEffect(announceVisibleTab, [])

  // Invalidate affected queries when jobs complete.
  useEffect(() => {
    // Ignore a snapshot rendered before logout or an account change.
    if (session !== authSession) return
    if (!jobs) {
      history.current = { session, jobs: undefined }
      return
    }
    const previous = history.current.session === session ? history.current.jobs : undefined
    const initialized = previous !== undefined
    const prev = previous ?? []
    const current = jobs
    let segmentResultsChanged = false

    for (const job of current) {
      const prevJob = prev.find(j => j.id === job.id)
      const wasRunning = prevJob?.status === 'running'
      const newlyCompletedSilentRefresh =
        initialized && !prevJob && SILENT_REFRESH_JOB_TYPES.has(job.job_type) && job.status === 'completed'
      const partlyFailed =
        initialized && (wasRunning || !prevJob) && PARTIAL_RESULT_JOB_TYPES.has(job.job_type) && job.status === 'failed'

      if (wasRunning && (job.status === 'completed' || job.status === 'failed')) {
        const userId = queryClient.getQueryData<MeData>(['me'])?.user_id
        if (!endsSilently(job) && document.hidden && jobNotificationsOn(userId)) {
          // Only the kind of job: the notice also shows on a locked screen.
          void notifyUnlessVisible(getJobNotificationTitle({ job_type: job.job_type, status: job.status }), job.id)
        }
      }
      // A user-cancelled job notifies nobody (the user asked for it) but may
      // have changed data up to the point it stopped.
      // Bulk runs can commit data before a failure, or
      // finish between snapshots without ever appearing as running.
      const bulkRunEnded =
        (job.job_type === 'enrichment_backfill' ||
          job.job_type === 'data_import' ||
          isActivityImport(job) ||
          job.job_type === 'fusion_queue_compute' ||
          isRuleApplyJob(job) ||
          isSegmentRecalculationJob(job)) &&
        initialized &&
        (wasRunning || !prevJob) &&
        job.status !== 'running'
      if (
        (wasRunning && (job.status === 'completed' || job.status === 'cancelled')) ||
        newlyCompletedSilentRefresh ||
        partlyFailed ||
        bulkRunEnded
      ) {
        // Many segment runs can end in one snapshot; one refresh covers them.
        if (changesSegmentResults(job)) segmentResultsChanged = true
        else invalidateQueriesForCompletedJob(queryClient, job, current)
      } else if (isGeodataAreaJob(job) && initialized) {
        // A geodata run changes area states when it starts and also when it
        // fails (each failed area records its reason).
        const started = job.status === 'running' && !wasRunning
        const failed = wasRunning && job.status === 'failed'
        if (started || failed) invalidateGeodataAreaQueries(queryClient)
      }
      if (initialized && isUserRecomputeJob(job)) {
        const started = job.status === 'running' && !wasRunning
        const ended = job.status !== 'running' && (wasRunning || !prevJob)
        // Earlier activities may have been reassigned before a bulk run failed.
        if (ended && job.status === 'failed') invalidateDeviceQueries(queryClient)
        if (started || ended) invalidateRecomputeRunQueries(queryClient)
      }
    }
    if (segmentResultsChanged) invalidateSegmentResults(queryClient)

    history.current = { session, jobs: current }
  }, [jobs, queryClient, session])
}

export function useActiveJobs() {
  const { data } = useQuery({
    queryKey: ['active-jobs'],
    queryFn: fetchActiveJobs,
    select: selectDisplayJobs,
    // SSE delivers changes within about 5s and a full snapshot every 60s via
    // setQueryData. This 120s poll is a safety net for edge cases (suspended
    // tabs, SSE failure, leader crash).
    refetchInterval: 120_000,
    refetchIntervalInBackground: false,
    refetchOnWindowFocus: true,
    staleTime: 30_000,
  })

  const jobs = data?.jobs ?? []
  const isAnyActive = jobs.some(j => j.status === 'running')

  function isJobActiveForEntity(entityId: string): boolean {
    return jobs.some(j => j.entity_id === entityId && j.status === 'running')
  }

  function getJobForEntity(entityId: string): ActiveJob | undefined {
    return jobs.find(j => j.entity_id === entityId)
  }

  return { jobs, loaded: data !== undefined, isAnyActive, isJobActiveForEntity, getJobForEntity }
}
