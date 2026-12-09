import { describe, expect, it, vi } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, renderHook, waitFor } from '@testing-library/react'
import type { ReactNode } from 'react'
import type { ActiveJob } from '@/api/jobs'
import { invalidateQueriesForCompletedJob, isGeodataAreaJob, isUserRecomputeJob, useActiveJobs } from './useActiveJobs'

const jobsApi = vi.hoisted(() => ({ fetchActiveJobs: vi.fn() }))

vi.mock('@/api/jobs', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/jobs')>()),
  fetchActiveJobs: jobsApi.fetchActiveJobs,
}))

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

  it('refreshes the lift candidates and their inspector after a single-activity recompute', () => {
    const queryClient = new QueryClient()
    const invalidateSpy = vi.spyOn(queryClient, 'invalidateQueries')

    invalidateQueriesForCompletedJob(queryClient, makeJob({ job_type: 'activity_recompute', entity_id: 'activity-1' }))

    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['lift-candidates', 'activity-1'] })
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['lift-candidates-inspector', 'activity-1'] })
  })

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

  it('invalidates activity, lift and gear lookups after a derived data refresh', async () => {
    const queryClient = new QueryClient()
    const invalidateSpy = vi.spyOn(queryClient, 'invalidateQueries')

    invalidateQueriesForCompletedJob(queryClient, makeJob({ job_type: 'activity_derived_refresh' }))

    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['activities'] })
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['lift-candidates'] })
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['activity-track-summary'] })
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['summit-tile-version'] })
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['gear'] })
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

describe('geodata area runs', () => {
  it('refreshes the area overview when a run applying areas ends', () => {
    const queryClient = new QueryClient()
    const invalidateSpy = vi.spyOn(queryClient, 'invalidateQueries')
    invalidateQueriesForCompletedJob(
      queryClient,
      makeJob({ job_type: 'geodata.reconcile', task_key: 'geodata.reconcile' }),
    )
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['geodata-areas'] })
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['geodata-storage'] })
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['geodata-catalog'] })
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['geodata-available-areas'] })
    // The capabilities carry the geodata version that keys tile requests.
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['capabilities'] })
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['dem-region-status'] })
  })

  it('refreshes the area overview when an expert geodata job ends', () => {
    for (const jobType of ['brouter_segment_build', 'tile_build', 'osm_enrichment', 'dem_import']) {
      const queryClient = new QueryClient()
      const invalidateSpy = vi.spyOn(queryClient, 'invalidateQueries')
      invalidateQueriesForCompletedJob(queryClient, makeJob({ job_type: jobType }))
      expect(invalidateSpy, jobType).toHaveBeenCalledWith({ queryKey: ['geodata-areas'] })
      expect(invalidateSpy, jobType).toHaveBeenCalledWith({ queryKey: ['geodata-storage'] })
      expect(invalidateSpy, jobType).toHaveBeenCalledWith({ queryKey: ['osm-status'] })
    }
  })

  it('recognises geodata runs by task key or job type', () => {
    expect(isGeodataAreaJob({ job_type: 'other', task_key: 'geodata.refresh' })).toBe(true)
    expect(isGeodataAreaJob({ job_type: 'geodata.reconcile' })).toBe(true)
    expect(isGeodataAreaJob({ job_type: 'osm_import' })).toBe(false)
  })
})

describe('user recompute runs', () => {
  it('recognises the bulk recompute by job type or task key', () => {
    expect(isUserRecomputeJob({ job_type: 'activity_recompute_all' })).toBe(true)
    expect(isUserRecomputeJob({ job_type: 'other', task_key: 'activities.recompute' })).toBe(true)
    expect(isUserRecomputeJob({ job_type: 'activity_recompute' })).toBe(false)
  })

  it('refreshes status, schedules and history when a run starts and when it ends', async () => {
    jobsApi.fetchActiveJobs.mockResolvedValue({ jobs: [] })
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const wrapper = ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>
    )
    const { result } = renderHook(() => useActiveJobs(), { wrapper })
    await waitFor(() => expect(jobsApi.fetchActiveJobs).toHaveBeenCalled())
    await waitFor(() => expect(queryClient.getQueryData(['active-jobs'])).toBeDefined())
    const invalidateSpy = vi.spyOn(queryClient, 'invalidateQueries')

    act(() => {
      queryClient.setQueryData(['active-jobs'], {
        jobs: [makeJob({ id: 'bulk-1', job_type: 'activity_recompute_all', status: 'running' })],
      })
    })
    await waitFor(() => expect(result.current.isAnyActive).toBe(true))
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['recompute-status'] })
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['user-task-schedules'] })
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['user-task-runs'] })

    invalidateSpy.mockClear()
    act(() => {
      queryClient.setQueryData(['active-jobs'], {
        jobs: [makeJob({ id: 'bulk-1', job_type: 'activity_recompute_all', status: 'completed' })],
      })
    })
    await waitFor(() => expect(result.current.isAnyActive).toBe(false))
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['recompute-status'] })
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['user-task-runs'] })
  })

  it('leaves the run views alone for other jobs', async () => {
    jobsApi.fetchActiveJobs.mockResolvedValue({ jobs: [] })
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const wrapper = ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>
    )
    const { result } = renderHook(() => useActiveJobs(), { wrapper })
    await waitFor(() => expect(queryClient.getQueryData(['active-jobs'])).toBeDefined())
    const invalidateSpy = vi.spyOn(queryClient, 'invalidateQueries')

    act(() => {
      queryClient.setQueryData(['active-jobs'], {
        jobs: [makeJob({ id: 'osm-1', job_type: 'osm_import', status: 'running' })],
      })
    })
    await waitFor(() => expect(result.current.isAnyActive).toBe(true))
    expect(invalidateSpy).not.toHaveBeenCalledWith({ queryKey: ['recompute-status'] })
  })
})
