import { useQuery, useQueryClient } from '@tanstack/react-query'
import type { QueryClient } from '@tanstack/react-query'
import { useEffect, useRef } from 'react'
import { fetchActiveJobs } from '@/api/jobs'
import type { ActiveJob } from '@/api/jobs'
import { getJobNotificationTitle } from '@/lib/jobLabels'
import { invalidateForFinishedValueJob, invalidateValueCheck } from '@/lib/valueCheckInvalidation'
import { VALUE_CHECK_ROOT, VALUE_CHECK_STATUS_ROOT } from '@/lib/valueCheckQueryKeys'

export type { ActiveJob }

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
  if (invalidateForFinishedValueJob(queryClient, job, jobs)) return

  if ((job.job_type === 'segment_recompute' || job.job_type === 'segment_recalculation') && job.entity_id) {
    queryClient.invalidateQueries({ queryKey: ['segment', job.entity_id] })
    queryClient.invalidateQueries({ queryKey: ['segment-performances', job.entity_id] })
    queryClient.invalidateQueries({ queryKey: ['segments'] })
    return
  }

  if (job.job_type === 'activity_recompute' && job.entity_id) {
    queryClient.invalidateQueries({ queryKey: ['activity', job.entity_id] })
    queryClient.invalidateQueries({ queryKey: ['activity-streams', job.entity_id] })
    queryClient.invalidateQueries({ queryKey: ['activity-track', job.entity_id] })
    queryClient.invalidateQueries({ queryKey: ['activity-sensors', job.entity_id] })
    queryClient.invalidateQueries({ queryKey: ['activity-track-summary', job.entity_id] })
    // Lift candidates may change when reprocess includes the lift module — refresh
    // so the activity-detail review modal/banner reacts to newly detected rides.
    queryClient.invalidateQueries({ queryKey: ['lift-candidates', job.entity_id] })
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
    job.job_type === 'backfill_activity_enrichments' ||
    job.job_type === 'data_import_enrichment'
  ) {
    queryClient.invalidateQueries({ queryKey: ['activities'] })
    queryClient.invalidateQueries({ queryKey: ['activity-track-summary'] })
    // Bulk reprocessing reruns lift detection on all activities — broadcast-invalidate.
    queryClient.invalidateQueries({ queryKey: ['lift-candidates'] })
    queryClient.invalidateQueries({ queryKey: ['summit-tile-version'] })
    if (job.entity_id) {
      queryClient.invalidateQueries({ queryKey: ['activity', job.entity_id] })
      queryClient.invalidateQueries({ queryKey: ['activity-streams', job.entity_id] })
      queryClient.invalidateQueries({ queryKey: ['activity-track', job.entity_id] })
      queryClient.invalidateQueries({ queryKey: ['activity-sensors', job.entity_id] })
      queryClient.invalidateQueries({ queryKey: ['activity-track-summary', job.entity_id] })
      queryClient.invalidateQueries({ queryKey: ['lift-candidates', job.entity_id] })
      queryClient.invalidateQueries({ queryKey: ['lift-candidates-inspector', job.entity_id] })
      // A single-activity reprocess re-checks the totals even when no
      // effective value changed (so no derived recompute follows).
      invalidateValueCheck(queryClient, job.entity_id)
    }
    return
  }

  if (job.job_type === 'osm_import') {
    queryClient.invalidateQueries({ queryKey: ['osm-status'] })
    queryClient.invalidateQueries({ queryKey: ['osm-regions-status'] })
    return
  }

  if (job.job_type === 'osm_enrichment') {
    queryClient.invalidateQueries({ queryKey: ['osm-status'] })
    queryClient.invalidateQueries({ queryKey: ['osm-regions'] })
    return
  }

  if (job.job_type === 'garmin_import' || job.job_type === 'strava_import' || job.job_type === 'komoot_import') {
    queryClient.invalidateQueries({ queryKey: ['activities'] })
    queryClient.invalidateQueries({ queryKey: ['activity-track-summary'] })
    queryClient.invalidateQueries({ queryKey: ['summit-tile-version'] })
    return
  }

  if (job.job_type === 'fusion_queue_compute') {
    queryClient.invalidateQueries({ queryKey: ['fusion-queue'] })
    queryClient.invalidateQueries({ queryKey: ['recording-groups'] })
    queryClient.invalidateQueries({ queryKey: ['recording-groups-badge'] })
    queryClient.invalidateQueries({ queryKey: ['notifications'] })
    return
  }

  if (job.job_type === 'gdpr_export') {
    queryClient.invalidateQueries({ queryKey: ['data-export-latest'] })
    return
  }

  if (job.job_type === 'data_import') {
    queryClient.invalidateQueries({ queryKey: ['activities'] })
    queryClient.invalidateQueries({ queryKey: ['tags'] })
    queryClient.invalidateQueries({ queryKey: ['gear'] })
    queryClient.invalidateQueries({ queryKey: ['segments'] })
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
const SILENT_REFRESH_JOB_TYPES: ReadonlySet<string> = new Set(['fusion_queue_compute', 'stream_recompute'])

export function useActiveJobs() {
  const queryClient = useQueryClient()
  const prevJobsRef = useRef<ActiveJob[]>([])
  const initializedRef = useRef(false)

  const { data } = useQuery({
    queryKey: ['active-jobs'],
    queryFn: fetchActiveJobs,
    // SSE delivers data every 5s via setQueryData. This 120s poll is a safety net
    // for edge cases (suspended tabs, SSE failure, leader crash).
    refetchInterval: 120_000,
    refetchIntervalInBackground: false,
    refetchOnWindowFocus: true,
    staleTime: 30_000,
  })

  // Invalidate affected queries when jobs complete.
  useEffect(() => {
    if (!data) return
    const prev = prevJobsRef.current
    const current = data.jobs

    for (const job of current) {
      const prevJob = prev.find(j => j.id === job.id)
      const wasRunning = prevJob?.status === 'running'
      const newlyCompletedSilentRefresh =
        initializedRef.current && !prevJob && SILENT_REFRESH_JOB_TYPES.has(job.job_type) && job.status === 'completed'

      if (wasRunning && (job.status === 'completed' || job.status === 'failed')) {
        const suppressDesktopNotification = job.job_type === 'fusion_queue_compute' && job.status === 'completed'
        if (
          !suppressDesktopNotification &&
          document.hidden &&
          'Notification' in window &&
          Notification.permission === 'granted'
        ) {
          const title = getJobNotificationTitle(job)
          new Notification(title, { icon: '/favicon.ico' })
        }
      }
      // A user-cancelled job notifies nobody (the user asked for it) but may
      // have changed data up to the point it stopped.
      if ((wasRunning && (job.status === 'completed' || job.status === 'cancelled')) || newlyCompletedSilentRefresh) {
        invalidateQueriesForCompletedJob(queryClient, job, current)
      }
    }

    prevJobsRef.current = current
    initializedRef.current = true
  }, [data, queryClient])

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
