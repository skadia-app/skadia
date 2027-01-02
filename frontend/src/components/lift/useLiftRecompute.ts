import { useCallback } from 'react'
import { useIsMutating, useQuery, useQueryClient } from '@tanstack/react-query'
import { fetchActiveJobs } from '@/api/jobs'
import type { ActiveJobsResponse } from '@/api/jobs'
import { invalidateAfterLiftChange } from '@/lib/activityEditInvalidation'

const POLL_MS = 2000

function isRunning(data: ActiveJobsResponse | undefined, activityId: string): boolean {
  return !!data?.jobs.some(
    job => job.job_type === 'lift_recompute' && job.entity_id === activityId && job.status === 'running',
  )
}

/** The requests that start a detection use this key, so every view of the activity knows that one is being started. */
export function liftRecomputeKey(activityId: string) {
  return ['lift-recompute', activityId]
}

/**
 * A new detection replaces the lifts of the activity and the decisions about them. Until it has ended, `locked`
 * keeps the lift actions closed. The app shell reloads the lifts and the totals when a run it has seen ends.
 */
export function useLiftRecompute(activityId: string) {
  const client = useQueryClient()
  const { data: running = false } = useQuery({
    queryKey: ['active-jobs'],
    queryFn: fetchActiveJobs,
    select: data => isRunning(data, activityId),
    staleTime: 30_000,
    refetchInterval: query => (isRunning(query.state.data, activityId) ? POLL_MS : false),
  })
  const starting = useIsMutating({ mutationKey: liftRecomputeKey(activityId) }) > 0

  /** Call it when the server has started a detection or says that one is running. */
  const follow = useCallback(async () => {
    await client.invalidateQueries({ queryKey: ['active-jobs'] })
    // A short run can be over before any job list showed it, and then nobody sees it end.
    if (isRunning(client.getQueryData<ActiveJobsResponse>(['active-jobs']), activityId)) return
    invalidateAfterLiftChange(client, activityId)
  }, [client, activityId])

  return { running, locked: running || starting, follow }
}
