import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { QueryClient, QueryClientProvider, useQuery } from '@tanstack/react-query'
import { act, render, renderHook, waitFor } from '@testing-library/react'
import type { ReactNode } from 'react'
import ActiveJobsIndicator from '@/components/ActiveJobsIndicator'
import { UserProvider } from '@/providers/UserProvider'
import type { ActiveJob, ActiveJobsResponse } from '@/api/jobs'
import * as authApi from '@/api/auth'
import { resetAuthSession } from './authSession'
import { invalidateQueriesForCompletedJob, isGeodataAreaJob, isUserRecomputeJob, useActiveJobs } from './useActiveJobs'
import { countingRefreshInvalidation } from './countingInvalidation'
import { ACCOUNT_WIDE_INVALIDATION_GAP_MS } from './invalidationThrottle'
import { resetAccountWideInvalidationThrottle } from './valueCheckInvalidation'

const jobsApi = vi.hoisted(() => ({ fetchActiveJobs: vi.fn() }))

vi.mock('@/api/jobs', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/jobs')>()),
  fetchActiveJobs: jobsApi.fetchActiveJobs,
}))

function makeWrapper(queryClient: QueryClient) {
  queryClient.setQueryData(['me'], {
    user_id: 'user-a',
    is_admin: false,
    locale: 'de',
    units: 'metric',
  })
  return ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={queryClient}>
      <UserProvider>
        <ActiveJobsIndicator />
        {children}
      </UserProvider>
    </QueryClientProvider>
  )
}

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

  it('refreshes the lift candidates after a single-activity recompute', () => {
    const queryClient = new QueryClient()
    const invalidateSpy = vi.spyOn(queryClient, 'invalidateQueries')

    invalidateQueriesForCompletedJob(queryClient, makeJob({ job_type: 'activity_recompute', entity_id: 'activity-1' }))

    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['lift-candidates', 'activity-1'] })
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

  it.each(['activity_recompute', 'activity_recompute_all'])(
    'refreshes each activity-scoped reader once after %s',
    jobType => {
      const queryClient = new QueryClient()
      const invalidateSpy = vi.spyOn(queryClient, 'invalidateQueries')
      invalidateQueriesForCompletedJob(queryClient, makeJob({ job_type: jobType, entity_id: 'activity-1' }))
      const scopedKeys = invalidateSpy.mock.calls
        .map(([filters]) => filters?.queryKey)
        .filter(key => key?.[1] === 'activity-1')
      expect(scopedKeys).toEqual([
        ['activity', 'activity-1'],
        ['activity-streams', 'activity-1'],
        ['activity-track', 'activity-1'],
        ['activity-sensors', 'activity-1'],
        ['activity-track-summary', 'activity-1'],
        ['lift-candidates', 'activity-1'],
        ['activity-value-check', 'activity-1'],
        ['activity-value-check-status', 'activity-1'],
      ])
    },
  )

  it('loads other cached activities again when they are opened after a recompute', () => {
    const queryClient = new QueryClient()
    const invalidateSpy = vi.spyOn(queryClient, 'invalidateQueries')
    queryClient.setQueryData(['activity', 'other-recording'], {})
    invalidateQueriesForCompletedJob(queryClient, makeJob({ entity_id: 'activity-1' }))
    expect(queryClient.getQueryState(['activity', 'other-recording'])?.isInvalidated).toBe(true)
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['activity'], refetchType: 'none' })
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
    for (const key of ['gear', 'gear-list', 'gear-detail', 'gear-costs', 'maintenance-alerts', 'workshop'])
      expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: [key] })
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
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['sport-colors'] })
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['sport-type-stats'] })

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
      expect(invalidateSpy, jobType).toHaveBeenCalledWith({ queryKey: ['summit-collection-all'] })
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
    const keys = [['segment', 'segment-1'], ['segment-performances', 'segment-1'], ['segments']]
    for (const key of keys) queryClient.setQueryData(key, {})

    invalidateQueriesForCompletedJob(
      queryClient,
      makeJob({
        job_type: 'segment_recalculation',
        entity_id: 'segment-1',
      }),
    )

    for (const key of keys) expect(queryClient.getQueryState(key)?.isInvalidated).toBe(true)
  })

  it.each([
    'rule_apply',
    'apply_rules',
    'garmin_import',
    'strava_import',
    'komoot_import',
    'data_import',
    'activity_sport_changes',
    'recording_group_sports',
    'counting_refresh',
    'stream_recompute',
  ])('refreshes leaderboards after %s, which can change the sport or day of activities', job_type => {
    const queryClient = new QueryClient()
    const keys = [
      ['segment-leaderboard', 's'],
      ['segment-versions', 's'],
      ['segment-performances', 's'],
    ]
    for (const key of keys) queryClient.setQueryData(key, {})
    countingRefreshInvalidation.reset()
    resetAccountWideInvalidationThrottle()
    invalidateQueriesForCompletedJob(queryClient, makeJob({ job_type, status: 'completed' }))
    for (const key of keys) expect(queryClient.getQueryState(key)?.isInvalidated, key[0]).toBe(true)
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
    expect(isGeodataAreaJob({ job_type: 'geodata.segment_format' })).toBe(true)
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
    const wrapper = makeWrapper(queryClient)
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
    const wrapper = makeWrapper(queryClient)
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

describe('useActiveJobs job transitions', () => {
  const notification = vi.fn()

  beforeEach(() => {
    resetAccountWideInvalidationThrottle()
    countingRefreshInvalidation.reset()
    notification.mockReset()
    localStorage.setItem('skadia-job-notifications:user-a', 'on')
    vi.stubGlobal('Notification', Object.assign(notification, { permission: 'granted' }))
    Object.defineProperty(document, 'hidden', { configurable: true, get: () => true })
  })
  afterEach(() => {
    vi.unstubAllGlobals()
    localStorage.clear()
    Reflect.deleteProperty(navigator, 'locks')
    Object.defineProperty(document, 'hidden', { configurable: true, get: () => false })
  })

  async function setupHook(first: ActiveJob[]) {
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    queryClient.setQueryData<ActiveJobsResponse>(['active-jobs'], { jobs: first, pending_enrichments: 0 })
    jobsApi.fetchActiveJobs.mockResolvedValue({ jobs: first, pending_enrichments: 0 })
    const invalidateSpy = vi.spyOn(queryClient, 'invalidateQueries')
    const wrapper = makeWrapper(queryClient)
    const { result } = renderHook(() => useActiveJobs(), { wrapper })
    await act(async () => {
      await new Promise(resolve => setTimeout(resolve, 0))
    })
    // Query notifications reach the observer on the next tick.
    const push = (jobs: ActiveJob[]) =>
      act(async () => {
        queryClient.setQueryData<ActiveJobsResponse>(['active-jobs'], { jobs, pending_enrichments: 0 })
        await new Promise(resolve => setTimeout(resolve, 0))
      })
    return { invalidateSpy, push, result, queryClient }
  }

  it('handles a completion once with the indicator and another jobs reader', async () => {
    const job = makeJob({ job_type: 'gdpr_export', status: 'running' })
    const { invalidateSpy, push, result } = await setupHook([job])
    expect(result.current.isAnyActive).toBe(true)
    await push([{ ...job, status: 'completed' }])
    expect(result.current.isAnyActive).toBe(false)
    expect(notification).toHaveBeenCalledTimes(1)
    expect(
      invalidateSpy.mock.calls.filter(([filters]) => filters?.queryKey?.[0] === 'data-export-latest'),
    ).toHaveLength(1)
    await push([{ ...job, status: 'completed' }])
    expect(notification).toHaveBeenCalledTimes(1)
    expect(invalidateSpy).toHaveBeenCalledTimes(1)
  })

  it('names only the kind of job and replaces the same notice of another tab', async () => {
    const job = makeJob({ job_type: 'gdpr_export', status: 'running', entity_name: 'Morning loop' })
    const { push } = await setupHook([job])

    await push([{ ...job, status: 'completed' }])

    expect(notification).toHaveBeenCalledExactlyOnceWith(
      expect.not.stringContaining('Morning loop'),
      expect.objectContaining({ tag: 'job-1' }),
    )
  })

  it.each([
    [
      'another tab is visible',
      () =>
        Object.defineProperty(navigator, 'locks', {
          configurable: true,
          value: {
            query: async () => ({ held: [{ name: 'skadia-visible-tab' }] }),
            request: async () => undefined,
          },
        }),
    ],
    [
      'only another account switched notices on',
      () => {
        localStorage.clear()
        localStorage.setItem('skadia-job-notifications:user-b', 'on')
      },
    ],
  ])('stays quiet when %s', async (_reason, arrange) => {
    arrange()
    const job = makeJob({ job_type: 'gdpr_export', status: 'running' })
    const { push } = await setupHook([job])

    await push([{ ...job, status: 'completed' }])

    expect(notification).not.toHaveBeenCalled()
  })

  it('refreshes after a completion although the browser refuses to show the notification', async () => {
    notification.mockImplementation(() => {
      throw new TypeError('Illegal constructor')
    })
    const job = makeJob({ job_type: 'gdpr_export', status: 'running' })
    const { invalidateSpy, push } = await setupHook([job])

    await push([{ ...job, status: 'completed' }])

    expect(notification).toHaveBeenCalledTimes(1)
    expect(invalidateSpy).toHaveBeenCalled()
  })

  it.each([false, true])('handles completion without a profile (session reset: %s)', async resetSession => {
    const profile = vi.spyOn(authApi, 'getMe').mockRejectedValue(new Error('Profile unavailable'))
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const job = makeJob({ job_type: 'gdpr_export', status: 'running' })
    queryClient.setQueryData(['active-jobs'], { jobs: [job] })
    const invalidateSpy = vi.spyOn(queryClient, 'invalidateQueries')
    const wrapper = ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={queryClient}>
        <UserProvider>
          <ActiveJobsIndicator />
          {children}
        </UserProvider>
      </QueryClientProvider>
    )
    const { result } = renderHook(() => useActiveJobs(), { wrapper })
    try {
      await waitFor(() => expect(result.current?.isAnyActive).toBe(true))
      expect(queryClient.getQueryState(['me'])?.status).toBe('error')
      if (resetSession) {
        await act(async () => {
          resetAuthSession()
          queryClient.setQueryData(['active-jobs'], { jobs: [{ ...job, status: 'completed' }] })
          await new Promise(resolve => setTimeout(resolve, 0))
        })
        expect(notification).not.toHaveBeenCalled()
        expect(invalidateSpy).not.toHaveBeenCalled()
        await act(async () => {
          queryClient.setQueryData(['active-jobs'], { jobs: [job] })
          await new Promise(resolve => setTimeout(resolve, 0))
        })
      }
      await act(async () => {
        queryClient.setQueryData(['active-jobs'], { jobs: [{ ...job, status: 'completed' }] })
        await new Promise(resolve => setTimeout(resolve, 0))
      })
      // Without the profile, the account whose switch counts is unknown.
      expect(notification).not.toHaveBeenCalled()
      expect(invalidateSpy).toHaveBeenCalledExactlyOnceWith({ queryKey: ['data-export-latest'] })
    } finally {
      profile.mockRestore()
    }
  })

  it.each(['garmin_import', 'strava_import', 'data_import', 'activity_derived_refresh'])(
    'reads the workshop again after %s',
    async job_type => {
      const job = makeJob({ job_type, status: 'running' })
      const { invalidateSpy, push } = await setupHook([job])
      await push([{ ...job, status: 'completed' }])
      expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['workshop'] })
    },
  )

  it('does not repeat completion effects when a route reader remounts', async () => {
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const job = makeJob({ job_type: 'gdpr_export', status: 'running' })
    queryClient.setQueryData(['active-jobs'], { jobs: [job] })
    const Wrapper = makeWrapper(queryClient)
    function Reader() {
      const { isAnyActive } = useActiveJobs()
      return <output>{isAnyActive ? 'running' : 'idle'}</output>
    }
    const view = render(
      <Wrapper>
        <Reader key="first" />
      </Wrapper>,
    )
    const invalidateSpy = vi.spyOn(queryClient, 'invalidateQueries')
    await act(async () => {
      queryClient.setQueryData(['active-jobs'], { jobs: [{ ...job, status: 'completed' }] })
      await new Promise(resolve => setTimeout(resolve, 0))
    })
    expect(notification).toHaveBeenCalledTimes(1)
    expect(invalidateSpy).toHaveBeenCalledTimes(1)
    view.rerender(
      <Wrapper>
        <Reader key="second" />
      </Wrapper>,
    )
    expect(view.getByText('idle')).toBeInTheDocument()
    expect(notification).toHaveBeenCalledTimes(1)
    expect(invalidateSpy).toHaveBeenCalledTimes(1)
  })

  it('rebaselines on account changes and handles the new account’s next transition', async () => {
    const job = makeJob({ job_type: 'gdpr_export', status: 'running' })
    const { queryClient, invalidateSpy, push } = await setupHook([job])
    await act(async () => {
      resetAuthSession()
      queryClient.setQueryData(['me'], { user_id: 'user-b', locale: 'de', units: 'metric' })
      localStorage.setItem('skadia-job-notifications:user-b', 'on')
      queryClient.setQueryData(['active-jobs'], { jobs: [{ ...job, status: 'completed' }] })
      await new Promise(resolve => setTimeout(resolve, 0))
    })
    expect(notification).not.toHaveBeenCalled()
    expect(invalidateSpy).not.toHaveBeenCalled()
    await push([{ ...job, id: 'next-job', status: 'running' }])
    await push([{ ...job, id: 'next-job', status: 'completed' }])
    expect(notification).toHaveBeenCalledTimes(1)
    expect(invalidateSpy).toHaveBeenCalledTimes(1)
  })

  it('keeps the first loaded snapshot silent after waiting without job data', async () => {
    let resolveJobs!: (response: ActiveJobsResponse) => void
    jobsApi.fetchActiveJobs.mockReturnValue(
      new Promise<ActiveJobsResponse>(resolve => {
        resolveJobs = resolve
      }),
    )
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const invalidateSpy = vi.spyOn(queryClient, 'invalidateQueries')
    const { result } = renderHook(() => useActiveJobs(), { wrapper: makeWrapper(queryClient) })
    expect(result.current.loaded).toBe(false)
    await act(async () => {
      resolveJobs({ jobs: [makeJob({ job_type: 'stream_recompute' })], pending_enrichments: 0 })
    })
    await waitFor(() => expect(result.current.loaded).toBe(true))
    expect(notification).not.toHaveBeenCalled()
    expect(invalidateSpy).not.toHaveBeenCalled()
  })

  it.each(['completed', 'failed'] as const)('refreshes device choices after a %s bulk run', async status => {
    const job = makeJob({ job_type: 'activity_recompute_all', status: 'running' })
    const { invalidateSpy, push } = await setupHook([job])
    invalidateSpy.mockClear()
    await push([{ ...job, status }])
    for (const key of ['devices', 'device', 'device-activities', 'devices-recorders', 'devices-all']) {
      expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: [key] })
    }
  })

  it.each([
    ['running', 'failed'],
    ['unseen', 'completed'],
    ['unseen', 'failed'],
    ['unseen', 'cancelled'],
  ] as const)('refreshes restored colors once for an import that was %s and %s', async (before, status) => {
    const job = makeJob({ job_type: 'data_import', status: 'running' })
    const { invalidateSpy, push } = await setupHook(before === 'running' ? [job] : [])
    invalidateSpy.mockClear()
    await push([{ ...job, status }])
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['sport-colors'] })
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['sport-type-stats'] })
    invalidateSpy.mockClear()
    await push([{ ...job, status }])
    expect(invalidateSpy).not.toHaveBeenCalledWith({ queryKey: ['sport-colors'] })
  })

  it.each([
    'fusion_queue_compute',
    'garmin_import',
    'agent.import',
    'garmin.fetch',
    'strava_import',
    'komoot_import',
    'data_import',
  ] as const)('refreshes the case count after a short or failed %s', async job_type => {
    const { invalidateSpy, push } = await setupHook([])
    for (const status of ['completed', 'failed', 'cancelled'] as const) {
      invalidateSpy.mockClear()
      await push([makeJob({ id: status, job_type, status })])
      expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['recording-groups-badge'] })
      if (job_type === 'fusion_queue_compute')
        expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['recording-groups'] })
    }
  })

  it.each(['garmin_import', 'strava_import', 'komoot_import', 'data_import'])(
    'refreshes the profile and training zones after %s',
    job_type => {
      const client = new QueryClient()
      const invalidate = vi.spyOn(client, 'invalidateQueries')
      invalidateQueriesForCompletedJob(client, makeJob({ job_type }))
      for (const key of ['user-profile', 'training-zones']) {
        expect(invalidate).toHaveBeenCalledWith({ queryKey: [key] })
      }
    },
  )

  it.each(['garmin_import', 'strava_import', 'komoot_import', 'data_import'])(
    'refreshes lists, statistics and the open questions after %s',
    job_type => {
      const client = new QueryClient()
      const keys = [
        ['activities', 'x'],
        ['calendar-activities', 'x'],
        ['lifetime-stats', 'x'],
        ['analytics', 'readiness'],
        ['health', 'hrv'],
        ['summit-collection', 'x'],
        ['import-queue'],
        ['import-queue-count'],
      ]
      for (const key of keys) client.setQueryData(key, {})
      invalidateQueriesForCompletedJob(client, makeJob({ job_type }))
      for (const key of keys) expect(client.getQueryState(key)?.isInvalidated, String(key)).toBe(true)
    },
  )

  it('refreshes totals and lists after the lift detection ran again', () => {
    const client = new QueryClient()
    const keys = [
      ['activity', 'a'],
      ['activities', 'x'],
      ['lifetime-stats', 'x'],
      ['lift-candidates', 'a'],
    ]
    for (const key of keys) client.setQueryData(key, {})
    invalidateQueriesForCompletedJob(client, makeJob({ job_type: 'lift_recompute', entity_id: 'a' }))
    for (const key of keys) expect(client.getQueryState(key)?.isInvalidated, String(key)).toBe(true)
  })

  it('refreshes the training load after a partially failed recompute', async () => {
    const job = makeJob({ job_type: 'stream_recompute', status: 'running' })
    const { invalidateSpy, push } = await setupHook([job])
    invalidateSpy.mockClear()
    await push([{ ...job, status: 'failed' }])
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['calendar-pmc'] })
  })

  it('refreshes activities and gear after a partially failed enrichment backfill', async () => {
    const job = makeJob({ job_type: 'enrichment_backfill', status: 'running' })
    const { invalidateSpy, push } = await setupHook([job])
    invalidateSpy.mockClear()
    await push([{ ...job, status: 'failed' }])
    for (const key of ['activities', 'activity', 'gear', 'lift-candidates', 'summit-tile-version']) {
      expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: [key] })
    }
  })

  it.each(['cancelled', 'shutdown'])('does not notify for an enrichment backfill stopped by %s', async error => {
    const job = makeJob({ job_type: 'enrichment_backfill', status: 'running' })
    const { invalidateSpy, push } = await setupHook([job])
    invalidateSpy.mockClear()
    await push([{ ...job, status: 'failed', error }])
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['activities'] })
    expect(notification).not.toHaveBeenCalled()
  })

  describe.each(['rule_apply', 'apply_rules'])('%s', jobType => {
    it.each([
      ['completed', undefined, 'completed'],
      ['failed', 'activity failed', 'failed'],
      ['failed', 'cancelled', 'cancelled'],
      ['failed', 'shutdown', 'cancelled'],
      ['cancelled', undefined, 'cancelled'],
    ] as const)('refreshes changed data after %s (%s)', async (status, error, displayStatus) => {
      const job = makeJob({ job_type: jobType, entity_id: 'rule-1', status: 'running' })
      const { invalidateSpy, push, result } = await setupHook([job])
      await push([{ ...job, status, error }])
      expect(result.current.jobs[0].status).toBe(displayStatus)
      expect(notification).toHaveBeenCalledTimes(displayStatus === 'cancelled' ? 0 : 1)
      for (const key of [
        'automation-rules',
        'rule-preview',
        'activities',
        'activities-infinite',
        'activity',
        'tags',
        'tag-activities',
        'gear',
        'gear-list',
        'gear-detail',
      ]) {
        expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: [key] })
      }
    })

    it.each(['completed', 'failed', 'cancelled'] as const)(
      'silently refreshes once when first seen %s between snapshots',
      async status => {
        const historical = makeJob({ job_type: jobType, status, id: 'old' })
        const { invalidateSpy, push } = await setupHook([historical])
        expect(invalidateSpy).not.toHaveBeenCalled()
        const recent = makeJob({ job_type: jobType, status })
        await push([historical, recent])
        expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['automation-rules'] })
        invalidateSpy.mockClear()
        await push([recent])
        expect(invalidateSpy).not.toHaveBeenCalled()
        expect(notification).not.toHaveBeenCalled()
      },
    )
  })

  it('running → cancelled refreshes account-wide without a desktop notification', async () => {
    const { invalidateSpy, push } = await setupHook([makeJob({ job_type: 'value_check', status: 'running' })])
    invalidateSpy.mockClear()
    await push([makeJob({ job_type: 'value_check', status: 'cancelled' })])
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['activities'] })
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['activity-value-check'] })
    expect(notification).not.toHaveBeenCalled()
  })

  it.each(['completed', 'failed'] as const)(
    'a fetch from Garmin that %s refreshes without a notification',
    async status => {
      const job = makeJob({ job_type: 'garmin.fetch', status: 'running' })
      const { invalidateSpy, push } = await setupHook([job])
      await push([{ ...job, status }])
      expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['activities'] })
      expect(notification).not.toHaveBeenCalled()
    },
  )

  it.each([
    ['running', 'completed'],
    ['running', 'failed'],
    ['unseen', 'completed'],
    ['unseen', 'failed'],
  ] as const)('reloads the lifts after a detection that was %s and %s', async (before, status) => {
    const job = makeJob({ job_type: 'lift_recompute', entity_id: 'activity-1', status: 'running' })
    const { invalidateSpy, push } = await setupHook(before === 'running' ? [job] : [])
    invalidateSpy.mockClear()
    await push([{ ...job, status }])
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['activity', 'activity-1'] })
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['lift-candidates', 'activity-1'] })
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

  it.each(['completed', 'failed'] as const)(
    'refreshes statistics after a counting refresh seen running that %s',
    async status => {
      const job = makeJob({ job_type: 'counting_refresh', status: 'running' })
      const { invalidateSpy, push } = await setupHook([job])
      invalidateSpy.mockClear()
      await push([{ ...job, status }])
      for (const key of ['analytics', 'gear', 'segment', 'summit-tile-version', 'activities']) {
        expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: [key] })
      }
      expect(notification).not.toHaveBeenCalled()
    },
  )

  it.each([
    [true, 'completed', 0],
    [true, 'failed', 1],
    [false, 'completed', 1],
  ] as const)(
    'reports load jobs according to origin and result (automatic %s, %s)',
    async (automatic, status, count) => {
      const job = makeJob({
        job_type: 'recompute_all_tss',
        status: 'running',
        params: automatic ? { automatic: true } : undefined,
      })
      const { push } = await setupHook([job])
      await push([{ ...job, status }])
      expect(notification).toHaveBeenCalledTimes(count)
    },
  )

  it.each([
    ['running', 'completed'],
    ['running', 'failed'],
    ['unseen', 'completed'],
    ['unseen', 'failed'],
  ] as const)('refreshes the training load after a recalculation that was %s and %s', async (before, status) => {
    const job = makeJob({ job_type: 'recompute_all_tss', status: 'running' })
    const { invalidateSpy, push } = await setupHook(before === 'running' ? [job] : [])
    invalidateSpy.mockClear()
    await push([{ ...job, status }])
    for (const key of ['analytics', 'calendar-pmc', 'activity', 'activities', 'user-profile', 'training-zones']) {
      expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: [key] })
    }
  })

  it.each([
    ['running', 'completed'],
    ['running', 'failed'],
    ['unseen', 'completed'],
    ['unseen', 'failed'],
  ] as const)(
    'silently refreshes values, ranks and tiles after a sport change that was %s and %s',
    async (before, status) => {
      const job = makeJob({ job_type: 'activity_sport_changes', status: 'running' })
      const { invalidateSpy, push } = await setupHook(before === 'running' ? [job] : [])
      invalidateSpy.mockClear()
      await push([{ ...job, status }])
      for (const key of ['activity', 'activity-value-check', 'activities', 'gear', 'segment', 'summit-tile-version']) {
        expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: [key] })
      }
      expect(notification).not.toHaveBeenCalled()
    },
  )

  it.each([
    ['running', 'completed'],
    ['running', 'failed'],
    ['unseen', 'completed'],
    ['unseen', 'failed'],
  ] as const)(
    'silently refreshes groups and questions after comparing group sports that was %s and %s',
    async (before, status) => {
      const job = makeJob({ job_type: 'recording_group_sports', status: 'running' })
      const { invalidateSpy, push } = await setupHook(before === 'running' ? [job] : [])
      invalidateSpy.mockClear()
      await push([{ ...job, status }])
      for (const key of [
        'activity',
        'activities',
        'gear',
        'recording-group',
        'recording-groups',
        'recording-group-members',
        'fusion-queue',
        'import-queue-count',
      ]) {
        expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: [key] })
      }
      expect(notification).not.toHaveBeenCalled()
    },
  )

  it.each([
    ['statistics', 'analytics', 'counting_refresh'],
    ['leaderboards', 'segment-leaderboard', 'recording_group_sports'],
    ['leaderboard choices', 'segment-versions', 'recording_group_sports'],
  ])('refreshes %s (%s) once more after several %s jobs in a row', (_, key, job_type) => {
    vi.useFakeTimers()
    try {
      countingRefreshInvalidation.reset()
      resetAccountWideInvalidationThrottle()
      const queryClient = new QueryClient()
      const invalidateSpy = vi.spyOn(queryClient, 'invalidateQueries')
      const refreshes = () => invalidateSpy.mock.calls.filter(([f]) => f?.queryKey?.[0] === key).length
      const job = makeJob({ job_type, status: 'completed' })
      invalidateQueriesForCompletedJob(queryClient, job)
      const first = refreshes()
      expect(first).toBeGreaterThan(0)
      invalidateQueriesForCompletedJob(queryClient, job)
      invalidateQueriesForCompletedJob(queryClient, job)
      expect(refreshes()).toBe(first)
      vi.advanceTimersByTime(ACCOUNT_WIDE_INVALIDATION_GAP_MS)
      expect(refreshes()).toBe(2 * first)
    } finally {
      vi.useRealTimers()
    }
  })

  it.each(['completed', 'failed'] as const)(
    'refreshes the segments after a check against the privacy zones that %s',
    async status => {
      const job = makeJob({ id: 'zones', job_type: 'segment_effort_zones', status: 'running' })
      const { invalidateSpy, push } = await setupHook([job])
      invalidateSpy.mockClear()
      await push([{ ...job, status }])
      for (const key of [
        'segment',
        'segment-leaderboard',
        'segment-versions',
        'segment-prs',
        'activity-segments',
        'map-segments',
      ]) {
        expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: [key] })
      }
      expect(notification).not.toHaveBeenCalled()
    },
  )

  it.each(['completed', 'failed'] as const)('says nothing about a %s refresh of what others see', async status => {
    const job = makeJob({ id: 'tracks', job_type: 'privacy_tracks', status: 'running' })
    const { invalidateSpy, push } = await setupHook([job])
    invalidateSpy.mockClear()
    await push([{ ...job, status }])
    expect(invalidateSpy).not.toHaveBeenCalledWith({ queryKey: ['terra-incognita'] })
    expect(notification).not.toHaveBeenCalled()
  })

  describe.each(['segment_recompute', 'segment_recalculation'])('%s', job_type => {
    it.each(['completed', 'failed'] as const)('refreshes open results when %s even between snapshots', async status => {
      const job = makeJob({ job_type, entity_id: 'segment-1', status: 'running' })
      const { push, queryClient } = await setupHook([])
      const load = vi.fn(async () => 'new')
      const { result } = renderHook(
        () =>
          useQuery({
            queryKey: ['segment-leaderboard', job.entity_id, 'cycling'],
            queryFn: load,
            initialData: 'old',
            staleTime: Infinity,
          }),
        { wrapper: ({ children }) => <QueryClientProvider client={queryClient}>{children}</QueryClientProvider> },
      )
      const keys = ['segment-performances', 'segment-prs', 'segment-prs-global-top', 'activity-segments']
      for (const key of keys) queryClient.setQueryData([key, 'id'], {})
      await push([{ ...job, status }])
      await waitFor(() => expect(result.current.data).toBe('new'))
      for (const key of keys) expect(queryClient.getQueryState([key, 'id'])?.isInvalidated).toBe(true)
      expect(notification).not.toHaveBeenCalled()

      const next = { ...job, id: 'next' }
      await push([next, { ...next, id: 'parallel' }])
      await push([
        { ...next, status },
        { ...next, id: 'parallel', status },
      ])
      await waitFor(() => expect(result.current.isFetching).toBe(false))
      expect(load).toHaveBeenCalledTimes(2)
    })

    it('does not keep the answer of a first load that started before the run ended', async () => {
      const { push, queryClient } = await setupHook([])
      const answers: ((value: string) => void)[] = []
      const { result } = renderHook(
        () =>
          useQuery({
            queryKey: ['segment-performances', 'segment-1'],
            queryFn: () => new Promise<string>(resolve => answers.push(resolve)),
            staleTime: Infinity,
          }),
        { wrapper: ({ children }) => <QueryClientProvider client={queryClient}>{children}</QueryClientProvider> },
      )
      await waitFor(() => expect(answers).toHaveLength(1))
      await push([makeJob({ job_type, entity_id: 'segment-1', status: 'completed' })])
      await waitFor(() => expect(answers).toHaveLength(2))
      answers[0]('old')
      answers[1]('new')
      await waitFor(() => expect(result.current.data).toBe('new'))
    })

    it('keeps results stale when a run ends during a reload nobody watches any more', async () => {
      const { push, queryClient } = await setupHook([])
      const queryKey = ['segment-performances', 'segment-1']
      let answer!: (value: string) => void
      queryClient.setQueryData(queryKey, 'old')
      const load = queryClient.prefetchQuery({ queryKey, queryFn: () => new Promise<string>(r => (answer = r)) })
      await push([makeJob({ job_type, entity_id: 'segment-1', status: 'completed' })])
      answer('old')
      await load
      await waitFor(() => expect(queryClient.isFetching({ queryKey })).toBe(0))
      expect(queryClient.getQueryState(queryKey)?.isInvalidated).toBe(true)
    })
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
