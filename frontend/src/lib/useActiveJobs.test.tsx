import { act, renderHook } from '@testing-library/react'
import type { ReactNode } from 'react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type { ActiveJob, ActiveJobsResponse } from '@/api/jobs'
import { invalidateQueriesForCompletedJob, useActiveJobs } from './useActiveJobs'
import { resetAccountWideInvalidationThrottle } from './valueCheckInvalidation'

const jobsMocks = vi.hoisted(() => ({ fetchActiveJobs: vi.fn() }))

vi.mock('@/api/jobs', () => ({ fetchActiveJobs: jobsMocks.fetchActiveJobs }))

function makeJob(overrides: Partial<ActiveJob>): ActiveJob {
  return {
    id: 'job-1',
    job_type: 'activity_recompute',
    status: 'completed',
    progress_current: 1,
    progress_total: 1,
    started_at: '2026-04-26T00:00:00Z',
    ...overrides,
  }
}

describe('invalidateQueriesForCompletedJob', () => {
  it('invalidates the finished activity summary for single-activity recomputes', async () => {
    const queryClient = new QueryClient()
    const invalidateSpy = vi.spyOn(queryClient, 'invalidateQueries')

    invalidateQueriesForCompletedJob(
      queryClient,
      makeJob({
        job_type: 'activity_recompute',
        entity_id: 'activity-1',
      }),
    )

    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['activity', 'activity-1'] })
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['activity-track-summary', 'activity-1'] })
  })

  it.each(['activity_recompute', 'activity_recompute_all'])(
    'refreshes the value check of the activity after a single-activity %s',
    jobType => {
      const queryClient = new QueryClient()
      const invalidateSpy = vi.spyOn(queryClient, 'invalidateQueries')

      invalidateQueriesForCompletedJob(queryClient, makeJob({ job_type: jobType, entity_id: 'activity-1' }))

      expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['activity-value-check', 'activity-1'] })
      expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['activity-value-check-status', 'activity-1'] })
    },
  )

  it('invalidates activity and lift candidate lookups after lift recomputes', async () => {
    const queryClient = new QueryClient()
    const invalidateSpy = vi.spyOn(queryClient, 'invalidateQueries')

    invalidateQueriesForCompletedJob(
      queryClient,
      makeJob({
        job_type: 'lift_recompute',
        entity_id: 'activity-1',
      }),
    )

    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['activity', 'activity-1'] })
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['lift-candidates', 'activity-1'] })
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['lift-candidates-inspector', 'activity-1'] })
  })

  it('invalidates the detail activity after single-activity recompute-all jobs', async () => {
    const queryClient = new QueryClient()
    const invalidateSpy = vi.spyOn(queryClient, 'invalidateQueries')

    invalidateQueriesForCompletedJob(
      queryClient,
      makeJob({
        job_type: 'activity_recompute_all',
        entity_id: 'activity-1',
      }),
    )

    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['activity', 'activity-1'] })
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['lift-candidates', 'activity-1'] })
  })

  it('invalidates multisport child lookups and all track summaries after multisport recompute', async () => {
    const queryClient = new QueryClient()
    const invalidateSpy = vi.spyOn(queryClient, 'invalidateQueries')

    invalidateQueriesForCompletedJob(
      queryClient,
      makeJob({
        job_type: 'recompute_multisport',
        entity_id: 'parent-1',
      }),
    )

    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['activity-children', 'parent-1'] })
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['activity-track-summary'] })
  })

  it('refreshes the value check of the parent and of the re-checked children after a multisport recompute', () => {
    const queryClient = new QueryClient()
    const invalidateSpy = vi.spyOn(queryClient, 'invalidateQueries')

    invalidateQueriesForCompletedJob(queryClient, makeJob({ job_type: 'recompute_multisport', entity_id: 'parent-1' }))

    // The child ids are not known here, so the whole value-check roots go stale.
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['activity-value-check'] })
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['activity-value-check-status'] })
  })

  it('invalidates all track summaries after enrichment backfill and imports', async () => {
    const queryClient = new QueryClient()
    const invalidateSpy = vi.spyOn(queryClient, 'invalidateQueries')

    invalidateQueriesForCompletedJob(queryClient, makeJob({ job_type: 'backfill_activity_enrichments' }))
    invalidateQueriesForCompletedJob(queryClient, makeJob({ job_type: 'data_import' }))

    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['activity-track-summary'] })
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['activities'] })
  })

  it('invalidates the summit tile version when enrichment or imports change summit visits', async () => {
    for (const jobType of [
      'activity_recompute',
      'activity_recompute_all',
      'backfill_activity_enrichments',
      'data_import_enrichment',
      'data_import',
      'garmin_import',
    ]) {
      const queryClient = new QueryClient()
      const invalidateSpy = vi.spyOn(queryClient, 'invalidateQueries')

      invalidateQueriesForCompletedJob(queryClient, makeJob({ job_type: jobType, entity_id: 'activity-1' }))

      expect(invalidateSpy, jobType).toHaveBeenCalledWith({ queryKey: ['summit-tile-version'] })
    }
  })

  it('invalidates the latest data export lookup after GDPR exports finish', async () => {
    const queryClient = new QueryClient()
    const invalidateSpy = vi.spyOn(queryClient, 'invalidateQueries')

    invalidateQueriesForCompletedJob(queryClient, makeJob({ job_type: 'gdpr_export' }))

    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['data-export-latest'] })
  })

  it('invalidates segment lookups after visible segment recalculation jobs finish', async () => {
    const queryClient = new QueryClient()
    const invalidateSpy = vi.spyOn(queryClient, 'invalidateQueries')

    invalidateQueriesForCompletedJob(
      queryClient,
      makeJob({
        job_type: 'segment_recalculation',
        entity_id: 'segment-1',
      }),
    )

    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['segment', 'segment-1'] })
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['segment-performances', 'segment-1'] })
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['segments'] })
  })

  it('invalidates fusion queue, recording groups, and notifications after fusion_queue_compute finishes', async () => {
    const queryClient = new QueryClient()
    const invalidateSpy = vi.spyOn(queryClient, 'invalidateQueries')

    invalidateQueriesForCompletedJob(queryClient, makeJob({ job_type: 'fusion_queue_compute' }))

    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['fusion-queue'] })
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['recording-groups'] })
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['recording-groups-badge'] })
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['notifications'] })
  })
})

describe('useActiveJobs transitions of value jobs', () => {
  const notification = vi.fn()

  beforeEach(() => {
    resetAccountWideInvalidationThrottle()
    notification.mockReset()
    vi.stubGlobal('Notification', Object.assign(notification, { permission: 'granted' }))
    Object.defineProperty(document, 'hidden', { configurable: true, get: () => true })
  })
  afterEach(() => {
    vi.unstubAllGlobals()
    Object.defineProperty(document, 'hidden', { configurable: true, get: () => false })
  })

  async function setupHook(first: ActiveJob[]) {
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    queryClient.setQueryData<ActiveJobsResponse>(['active-jobs'], { jobs: first, pending_enrichments: 0 })
    jobsMocks.fetchActiveJobs.mockResolvedValue({ jobs: first, pending_enrichments: 0 })
    const invalidateSpy = vi.spyOn(queryClient, 'invalidateQueries')
    const wrapper = ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>
    )
    renderHook(() => useActiveJobs(), { wrapper })
    await act(async () => {
      await new Promise(resolve => setTimeout(resolve, 0))
    })
    // Query notifications reach the observer on the next tick.
    const push = (jobs: ActiveJob[]) =>
      act(async () => {
        queryClient.setQueryData<ActiveJobsResponse>(['active-jobs'], { jobs, pending_enrichments: 0 })
        await new Promise(resolve => setTimeout(resolve, 0))
      })
    return { invalidateSpy, push }
  }

  it('running → cancelled refreshes account-wide without a desktop notification', async () => {
    const { invalidateSpy, push } = await setupHook([makeJob({ job_type: 'value_check', status: 'running' })])
    invalidateSpy.mockClear()
    await push([makeJob({ job_type: 'value_check', status: 'cancelled' })])
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['activities'] })
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['activity-value-check'] })
    expect(notification).not.toHaveBeenCalled()
  })

  it('a completed real run notifies and refreshes; a completed dry run only notifies', async () => {
    const { invalidateSpy, push } = await setupHook([
      makeJob({ id: 'real', job_type: 'value_check', status: 'running' }),
      makeJob({ id: 'dry', job_type: 'value_check', status: 'running', phase: 'value_check_preview' }),
    ])
    invalidateSpy.mockClear()
    await push([
      makeJob({ id: 'real', job_type: 'value_check', status: 'running' }),
      makeJob({ id: 'dry', job_type: 'value_check', status: 'completed', phase: 'value_check_preview' }),
    ])
    expect(invalidateSpy).not.toHaveBeenCalled()
    expect(notification).toHaveBeenCalledTimes(1)

    await push([makeJob({ id: 'real', job_type: 'value_check', status: 'completed' })])
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['activities'] })
    expect(notification).toHaveBeenCalledTimes(2)
  })

  it('a derived recompute first seen completed refreshes account-wide without a notification', async () => {
    // A short re-check after a tag, group or sport change can start and end
    // between two job snapshots: it is never seen running.
    const { invalidateSpy, push } = await setupHook([])
    invalidateSpy.mockClear()
    await push([makeJob({ id: 'recompute', job_type: 'stream_recompute', status: 'completed' })])
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['activity-value-check'] })
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['activities'] })
    expect(notification).not.toHaveBeenCalled()
  })

  it('jobs already completed at the first snapshot refresh nothing', async () => {
    const { invalidateSpy, push } = await setupHook([
      makeJob({ id: 'recompute', job_type: 'stream_recompute', status: 'completed' }),
    ])
    invalidateSpy.mockClear()
    await push([makeJob({ id: 'recompute', job_type: 'stream_recompute', status: 'completed' })])
    expect(invalidateSpy).not.toHaveBeenCalled()
  })
})
