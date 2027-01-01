import { QueryClient, QueryClientProvider, useQuery } from '@tanstack/react-query'
import { act, renderHook } from '@testing-library/react'
import type { ReactNode } from 'react'
import { I18nextProvider } from 'react-i18next'
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from 'vitest'

import { ApiError } from '@/api/client'
import type { Activity } from '@/api/types'
import type {
  ValueCheck,
  ValueCheckJobCounts,
  ValueCheckStatus,
  ValueJob,
  ValueJobAccepted,
  ValueMetricState,
  ValueTransition,
} from '@/api/valueCheck'
import { i18n } from '@/i18n/i18n'
import { setActivityDetail } from '@/lib/activityDetailCache'
import {
  invalidateAfterDerivedRecompute,
  invalidateAfterSplit,
  invalidateAfterValueDecision,
  invalidateAfterValueRun,
  invalidateValueCheck,
} from '@/lib/valueCheckInvalidation'
import {
  DETAIL_SEED_FRESH_MS,
  STATUS_POLL_LIMIT_MS,
  isRecomputePolled,
  useActivityValueCheck,
  useDeviceRuleApply,
  useValueCheckPolling,
  useValueCheckSettle,
  useValueCheckRun,
  useValueDecision,
  useValueJob,
} from './useActivityValueCheck'

const mocks = vi.hoisted(() => ({
  apiClient: vi.fn(),
  addToast: vi.fn(),
}))

vi.mock('@/api/client', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/client')>()),
  apiClient: mocks.apiClient,
}))

vi.mock('@/lib/toast', () => ({
  useToast: () => ({ addToast: mocks.addToast, removeToast: vi.fn(), clearGroup: vi.fn() }),
}))

vi.mock('@/lib/valueCheckInvalidation', async importOriginal => {
  const actual = await importOriginal<typeof import('@/lib/valueCheckInvalidation')>()
  return {
    ...actual,
    invalidateValueCheck: vi.fn(actual.invalidateValueCheck),
    invalidateAfterValueDecision: vi.fn(actual.invalidateAfterValueDecision),
    invalidateAfterDerivedRecompute: vi.fn(actual.invalidateAfterDerivedRecompute),
    invalidateAfterSplit: vi.fn(actual.invalidateAfterSplit),
    invalidateAfterValueRun: vi.fn(actual.invalidateAfterValueRun),
  }
})

// ── Synthetic fixtures ──────────────────────────────────────────────────────

function metric(overrides: Partial<ValueMetricState> = {}): ValueMetricState {
  return {
    effective_source: 'file',
    effective_value: 12000,
    file_value: 12000,
    file_origin: 'device_session',
    candidates: [],
    suggested: null,
    verdict: 'plausible',
    reason_code: null,
    decision: null,
    fallback: false,
    review_state: null,
    acknowledged_at: null,
    version: 1,
    transition: null,
    split_pending: false,
    ...overrides,
  }
}

function check(overrides: Partial<ValueCheck> = {}): ValueCheck {
  return {
    stale: false,
    derived_fields: [],
    recompute_pending: false,
    algorithm_version: 1,
    distance: metric(),
    elevation: metric({ effective_value: 300, file_value: 300 }),
    moving_time: metric({ effective_value: 3600, file_value: 3600 }),
    ...overrides,
  }
}

function pending(overrides: Partial<ValueTransition> = {}): ValueTransition {
  return {
    target_source: 'gps',
    clear: false,
    state: 'pending',
    failed_code: null,
    requested_at: '2026-01-02T10:00:00Z',
    ...overrides,
  }
}

function statusOf(vc: ValueCheck): ValueCheckStatus {
  return {
    recompute_pending: vc.recompute_pending,
    metrics: {
      distance: { version: vc.distance.version, transition: vc.distance.transition },
      elevation: { version: vc.elevation.version, transition: vc.elevation.transition },
      moving_time: { version: vc.moving_time.version, transition: vc.moving_time.transition },
    },
  }
}

// ── API stub ────────────────────────────────────────────────────────────────

interface Server {
  full: ValueCheck | null
  status: ValueCheckStatus | null
  fullCalls: number
  statusCalls: number
}

let server: Server

function routeApi(path: string): Promise<unknown> {
  if (/^\/activities\/[^/]+\/value-check$/.test(path)) {
    server.fullCalls++
    return Promise.resolve({ value_check: server.full })
  }
  if (/^\/activities\/[^/]+\/value-check\/status$/.test(path)) {
    server.statusCalls++
    return Promise.resolve(server.status ?? (server.full ? statusOf(server.full) : null))
  }
  return Promise.reject(new Error(`unexpected request ${path}`))
}

function newClient() {
  return new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 24 * 60 * 60 * 1000 } } })
}

function wrapperFor(qc: QueryClient) {
  return function Wrapper({ children }: { children: ReactNode }) {
    return (
      <I18nextProvider i18n={i18n}>
        <QueryClientProvider client={qc}>{children}</QueryClientProvider>
      </I18nextProvider>
    )
  }
}

// Advances fake time, then lets the work the query client schedules with a
// zero delay run (notifications, refetches started from effects): a zero-delay
// timer created while the fake clock ticks only runs on a later tick.
async function advance(ms: number) {
  await act(async () => {
    await vi.advanceTimersByTimeAsync(ms)
  })
  for (let i = 0; i < 3; i++) {
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1)
    })
  }
}

/** The page's combination: value check, settle edges, polling state. */
function usePage(id: string) {
  const valueCheck = useActivityValueCheck(id)
  useValueCheckSettle(id, valueCheck, {})
  const polling = useValueCheckPolling(id)
  return { valueCheck, polling }
}

beforeAll(async () => {
  await i18n.changeLanguage('en')
})

beforeEach(() => {
  vi.useFakeTimers()
  vi.clearAllMocks()
  server = { full: check(), status: null, fullCalls: 0, statusCalls: 0 }
  mocks.apiClient.mockImplementation((path: string) => routeApi(path))
})

afterEach(() => {
  vi.useRealTimers()
})

// ── useActivityValueCheck ───────────────────────────────────────────────────

describe('useActivityValueCheck seed', () => {
  it('seeds from a cached detail that carries the value check', () => {
    const qc = newClient()
    const seeded = check({ distance: metric({ version: 4 }) })
    qc.setQueryData(['activity', 'a1'], { id: 'a1', value_check: seeded })
    const { result } = renderHook(() => useActivityValueCheck('a1'), { wrapper: wrapperFor(qc) })
    expect(result.current).toEqual(seeded)
  })

  it('seeds null for a detail whose value check is null', () => {
    const qc = newClient()
    qc.setQueryData(['activity', 'a1'], { id: 'a1', value_check: null })
    const { result } = renderHook(() => useActivityValueCheck('a1'), { wrapper: wrapperFor(qc) })
    expect(result.current).toBeNull()
  })

  it('does not seed from a detail without the key (edit response)', () => {
    const qc = newClient()
    qc.setQueryData(['activity', 'a1'], { id: 'a1', title: 'Synthetic ride' })
    const { result } = renderHook(() => useActivityValueCheck('a1'), { wrapper: wrapperFor(qc) })
    expect(result.current).toBeUndefined()
  })

  it('a detail read just now is not read again', async () => {
    const qc = newClient()
    qc.setQueryData(['activity', 'a1'], { id: 'a1', value_check: check() })
    renderHook(() => useActivityValueCheck('a1'), { wrapper: wrapperFor(qc) })
    await advance(0)
    expect(server.fullCalls).toBe(0)
  })

  it('refetches on mount when the seeding detail is older than the freshness', async () => {
    const qc = newClient()
    qc.setQueryData(
      ['activity', 'a1'],
      { id: 'a1', value_check: check() },
      { updatedAt: Date.now() - DETAIL_SEED_FRESH_MS - 1 },
    )
    renderHook(() => useActivityValueCheck('a1'), { wrapper: wrapperFor(qc) })
    await advance(0)
    expect(server.fullCalls).toBe(1)
  })

  it('refetches on every later mount once it has been read', async () => {
    const qc = newClient()
    qc.setQueryData(['activity-value-check', 'a1'], check())
    renderHook(() => useActivityValueCheck('a1'), { wrapper: wrapperFor(qc) })
    await advance(0)
    expect(server.fullCalls).toBe(1)
  })

  it('a cold load waits for the detail and takes its value check', async () => {
    const qc = newClient()
    let answer: (v: unknown) => void = () => {}
    const detail = new Promise(resolve => {
      answer = resolve
    })
    const seeded = check({ distance: metric({ version: 6 }) })
    const { result } = renderHook(
      () => {
        useQuery({ queryKey: ['activity', 'a1'], queryFn: () => detail })
        return useActivityValueCheck('a1')
      },
      { wrapper: wrapperFor(qc) },
    )
    await advance(0)
    expect(server.fullCalls).toBe(0)
    answer({ id: 'a1', value_check: seeded })
    await advance(0)
    expect(result.current).toEqual(seeded)
    expect(server.fullCalls).toBe(0)
  })

  it('a cold load reads the value check when the detail does not carry it', async () => {
    const qc = newClient()
    const { result } = renderHook(
      () => {
        useQuery({ queryKey: ['activity', 'a1'], queryFn: () => Promise.resolve({ id: 'a1', title: 'Synthetic' }) })
        return useActivityValueCheck('a1')
      },
      { wrapper: wrapperFor(qc) },
    )
    await advance(0)
    expect(server.fullCalls).toBe(1)
    expect(result.current).toEqual(server.full)
  })

  it('an invalidation fetches even while the seed is current', async () => {
    const qc = newClient()
    qc.setQueryData(['activity', 'a1'], { id: 'a1', value_check: check() })
    renderHook(() => useActivityValueCheck('a1'), { wrapper: wrapperFor(qc) })
    await advance(0)
    await act(async () => {
      await qc.invalidateQueries({ queryKey: ['activity-value-check', 'a1'] })
    })
    await advance(0)
    expect(server.fullCalls).toBe(1)
  })
})

describe('useActivityValueCheck status polling', () => {
  it('does not poll without a pending state', async () => {
    const qc = newClient()
    renderHook(() => usePage('a1'), { wrapper: wrapperFor(qc) })
    await advance(30_000)
    expect(server.statusCalls).toBe(0)
  })

  it('polls every 3 s for a minute, then every 10 s, stops at 15 min and resumes on refresh', async () => {
    server.full = check({ distance: metric({ transition: pending() }) })
    const qc = newClient()
    const { result } = renderHook(() => usePage('a1'), { wrapper: wrapperFor(qc) })
    await advance(0)
    expect(server.fullCalls).toBe(1)
    expect(server.statusCalls).toBe(1)

    await advance(30_000)
    expect(server.statusCalls).toBe(11) // t = 0, 3, …, 30 s

    await advance(60_000) // t = 90 s
    const atNinety = server.statusCalls
    await advance(60_000) // t = 150 s: only 10 s steps
    expect(server.statusCalls - atNinety).toBe(6)

    await advance(STATUS_POLL_LIMIT_MS) // well past 15 min
    const atStop = server.statusCalls
    expect(result.current.polling.stopped).toBe(true)
    await advance(60_000)
    expect(server.statusCalls).toBe(atStop)
    // One full read only: the status never differed.
    expect(server.fullCalls).toBe(1)

    act(() => result.current.polling.refreshStatus())
    await advance(0)
    expect(result.current.polling.stopped).toBe(false)
    expect(server.statusCalls).toBeGreaterThan(atStop)
    const afterRefresh = server.statusCalls
    await advance(3_000)
    expect(server.statusCalls).toBe(afterRefresh + 1)
  })

  // Otherwise the page reads the detail again until the new training load is there.
  it('covers a queued recompute only as long as it polls', async () => {
    server.full = check({ recompute_pending: true })
    const qc = newClient()
    const { result } = renderHook(() => usePage('a1'), { wrapper: wrapperFor(qc) })
    expect(isRecomputePolled(qc, 'a1')).toBe(false)
    await advance(0)
    expect(isRecomputePolled(qc, 'a1')).toBe(true)
    await advance(STATUS_POLL_LIMIT_MS + 10_000)
    expect(result.current.polling.stopped).toBe(true)
    expect(isRecomputePolled(qc, 'a1')).toBe(false)
  })

  it('does not refetch the full read because the status cannot report the preliminary assessment', async () => {
    server.full = check({
      distance: metric({ transition: pending() }),
      elevation: metric({
        preliminary: {
          verdict: 'impossible',
          reason_code: 'elevation_gain_impossible',
          suggested: { source: 'recording' },
        },
      }),
    })
    const qc = newClient()
    renderHook(() => usePage('a1'), { wrapper: wrapperFor(qc) })
    await advance(30_000)
    expect(server.statusCalls).toBeGreaterThan(5)
    expect(server.fullCalls).toBe(1)
  })

  it('refetches the full value check once per status change', async () => {
    const before = check({ distance: metric({ transition: pending() }), recompute_pending: true })
    server.full = before
    const qc = newClient()
    // Without the settle hook: its edge would add the invalidation set's read.
    renderHook(() => useActivityValueCheck('a1'), { wrapper: wrapperFor(qc) })
    await advance(9_000)
    expect(server.fullCalls).toBe(1)
    const statusBefore = server.statusCalls

    // The transition finished; the derived recompute is still pending.
    const after = check({ distance: metric({ version: 2 }), recompute_pending: true })
    server.full = after
    await advance(3_000)
    expect(server.statusCalls).toBe(statusBefore + 1)
    expect(server.fullCalls).toBe(2)

    await advance(30_000)
    expect(server.statusCalls).toBeGreaterThan(statusBefore + 5)
    expect(server.fullCalls).toBe(2)
  })

  it('requests the full read once while the status keeps differing', async () => {
    server.full = check({ distance: metric({ transition: pending() }) })
    const qc = newClient()
    renderHook(() => usePage('a1'), { wrapper: wrapperFor(qc) })
    await advance(0)
    // The status moved on, but the full read lags behind (same answer).
    server.status = statusOf(check({ distance: metric({ version: 2, transition: pending() }) }))
    await advance(3_000)
    expect(server.fullCalls).toBe(2)
    await advance(12_000)
    expect(server.fullCalls).toBe(2)
  })

  it('polls for 15 s after a 202 without a pending state', async () => {
    const qc = newClient()
    const { result } = renderHook(
      () => {
        const page = usePage('a1')
        const decision = useValueDecision('a1', page.valueCheck)
        return { ...page, decision }
      },
      { wrapper: wrapperFor(qc) },
    )
    await advance(0)
    mocks.apiClient.mockImplementation((path: string, opts?: { method?: string }) =>
      opts?.method === 'PUT' ? Promise.resolve({ job_id: 'job-1', status: 'started' }) : routeApi(path),
    )
    act(() => result.current.decision.put('distance', { source: 'gps' }))
    await advance(0)
    const started = server.statusCalls
    expect(started).toBeGreaterThanOrEqual(1)
    await advance(12_000)
    expect(server.statusCalls).toBe(started + 4)
    await advance(30_000)
    expect(server.statusCalls).toBeLessThanOrEqual(started + 5)
  })

  it('keeps polling and fires no edge when a detail edit lands during a transition (C1)', async () => {
    server.full = check({ elevation: metric({ version: 3, transition: pending({ target_source: 'dem' }) }) })
    const qc = newClient()
    renderHook(() => usePage('a1'), { wrapper: wrapperFor(qc) })
    await advance(6_000)
    const fullBefore = server.fullCalls

    act(() => setActivityDetail(qc, 'a1', { id: 'a1', title: 'Synthetic tag edit' } as Activity))
    await advance(0)
    expect(server.fullCalls).toBe(fullBefore + 1)
    expect(qc.getQueryData(['activity', 'a1'])).toEqual({ id: 'a1', title: 'Synthetic tag edit' })

    const statusAfterEdit = server.statusCalls
    await advance(9_000)
    expect(server.statusCalls).toBeGreaterThanOrEqual(statusAfterEdit + 3)
    expect(invalidateAfterValueDecision).not.toHaveBeenCalled()
    expect(invalidateAfterSplit).not.toHaveBeenCalled()
    expect(invalidateAfterDerivedRecompute).not.toHaveBeenCalled()
  })
})

// ── useValueCheckSettle ─────────────────────────────────────────────────────

describe('useValueCheckSettle', () => {
  function renderSettle(initial: ValueCheck | null, id = 'a1') {
    const qc = newClient()
    const ctx = { groupId: 'g1', memberIds: ['a1', 's1'], parentId: null }
    const view = renderHook(
      (props: { id: string; vc: ValueCheck | null | undefined }) => useValueCheckSettle(props.id, props.vc, ctx),
      { wrapper: wrapperFor(qc), initialProps: { id, vc: initial } },
    )
    return { qc, ctx, ...view }
  }

  it('transition present → absent invalidates after the decision', () => {
    const { qc, ctx, rerender } = renderSettle(check({ distance: metric({ transition: pending() }) }))
    rerender({ id: 'a1', vc: check({ distance: metric({ version: 2 }) }) })
    expect(invalidateAfterValueDecision).toHaveBeenCalledTimes(1)
    expect(invalidateAfterValueDecision).toHaveBeenCalledWith(qc, 'a1', ctx)
  })

  it('pending → failed invalidates and shows the failure', () => {
    const { rerender } = renderSettle(check({ elevation: metric({ transition: pending({ target_source: 'dem' }) }) }))
    rerender({
      id: 'a1',
      vc: check({
        elevation: metric({
          transition: pending({ target_source: 'dem', state: 'failed', failed_code: 'coverage_partial' }),
        }),
      }),
    })
    expect(invalidateAfterValueDecision).toHaveBeenCalledTimes(1)
    expect(mocks.addToast).toHaveBeenCalledWith(
      expect.objectContaining({
        type: 'error',
        duration: 0,
        message: i18n.t('valueCheck.transitionFailure.coverage_partial'),
      }),
    )
  })

  it('split done false → true invalidates both parts', () => {
    const split = { split_at: '2026-01-02T10:30:00Z', new_activity_id: 'b2', done: false }
    const { qc, ctx, rerender } = renderSettle(
      check({ elevation: metric({ split_pending: true, transition: pending({ target_source: 'dem', split }) }) }),
    )
    rerender({
      id: 'a1',
      vc: check({
        elevation: metric({
          split_pending: true,
          transition: pending({ target_source: 'dem', split: { ...split, done: true } }),
        }),
      }),
    })
    expect(invalidateAfterSplit).toHaveBeenCalledWith(qc, 'a1', 'b2', ctx)
    expect(invalidateAfterValueDecision).not.toHaveBeenCalled()
  })

  it('split transition gone before done was seen still invalidates both parts', () => {
    const split = { split_at: '2026-01-02T10:30:00Z', new_activity_id: 'b2', done: false }
    const { qc, ctx, rerender } = renderSettle(
      check({ elevation: metric({ transition: pending({ target_source: 'dem', split }) }) }),
    )
    rerender({ id: 'a1', vc: check({ elevation: metric({ version: 2 }) }) })
    expect(invalidateAfterSplit).toHaveBeenCalledWith(qc, 'a1', 'b2', ctx)
    expect(invalidateAfterValueDecision).toHaveBeenCalledTimes(1)
  })

  it('splits followed by the caller: no toast and no invalidation for a split, other metrics still settle', () => {
    const qc = newClient()
    const split = { split_at: '2026-01-02T10:30:00Z', new_activity_id: 'b2', done: false }
    const view = renderHook(
      (props: { vc: ValueCheck }) => useValueCheckSettle('a1', props.vc, {}, { splitsFollowed: true }),
      {
        wrapper: wrapperFor(qc),
        initialProps: {
          vc: check({
            distance: metric({ transition: pending() }),
            elevation: metric({ split_pending: true, transition: pending({ target_source: 'dem', split }) }),
          }),
        },
      },
    )
    view.rerender({
      vc: check({
        distance: metric({ version: 2 }),
        elevation: metric({
          transition: pending({ target_source: 'dem', state: 'failed', failed_code: 'coverage_partial', split }),
        }),
      }),
    })
    expect(mocks.addToast).not.toHaveBeenCalled()
    expect(invalidateAfterSplit).not.toHaveBeenCalled()
    // The distance change still settles, once.
    expect(invalidateAfterValueDecision).toHaveBeenCalledTimes(1)
  })

  it('recompute_pending true → false invalidates the derived readers', () => {
    const { qc, rerender } = renderSettle(check({ recompute_pending: true }))
    rerender({ id: 'a1', vc: check({ recompute_pending: false }) })
    expect(invalidateAfterDerivedRecompute).toHaveBeenCalledWith(qc, 'a1')
    expect(invalidateAfterValueDecision).not.toHaveBeenCalled()
  })

  it('a version change without a transition invalidates after the decision', () => {
    const { rerender } = renderSettle(check())
    rerender({ id: 'a1', vc: check({ moving_time: metric({ version: 5 }) }) })
    expect(invalidateAfterValueDecision).toHaveBeenCalledTimes(1)
  })

  it('null snapshots produce no edge', () => {
    const { rerender } = renderSettle(null)
    rerender({ id: 'a1', vc: check({ recompute_pending: false, distance: metric({ version: 9 }) }) })
    rerender({ id: 'a1', vc: null })
    expect(invalidateAfterValueDecision).not.toHaveBeenCalled()
    expect(invalidateAfterDerivedRecompute).not.toHaveBeenCalled()
  })

  it('an activity switch produces no edge (M10)', () => {
    const { rerender } = renderSettle(check({ recompute_pending: true, distance: metric({ transition: pending() }) }))
    rerender({ id: 'a2', vc: check({ distance: metric({ version: 7 }) }) })
    expect(invalidateAfterValueDecision).not.toHaveBeenCalled()
    expect(invalidateAfterDerivedRecompute).not.toHaveBeenCalled()
  })

  it('a cached snapshot refetched on mount produces the edge (I10)', async () => {
    const qc = newClient()
    qc.setQueryData(['activity-value-check', 'a1'], check({ distance: metric({ transition: pending() }) }))
    server.full = check({ distance: metric({ version: 2 }) })
    renderHook(() => usePage('a1'), { wrapper: wrapperFor(qc) })
    await advance(0)
    expect(invalidateAfterValueDecision).toHaveBeenCalledTimes(1)
    // The mount refetch, then the one the edge's invalidation starts.
    expect(server.fullCalls).toBe(2)
  })
})

// ── useValueDecision ────────────────────────────────────────────────────────

describe('useValueDecision', () => {
  function renderDecision(vc: ValueCheck = check({ distance: metric({ version: 7 }) })) {
    const qc = newClient()
    const view = renderHook(() => useValueDecision('a1', vc, { groupId: 'g1' }), { wrapper: wrapperFor(qc) })
    return { qc, ...view }
  }

  it('sends the metric version as explicit If-Match and stores a 200 body', async () => {
    const body = check({ distance: metric({ version: 8, effective_source: 'gps' }) })
    let respond: (v: ValueCheck) => void = () => {}
    mocks.apiClient.mockReturnValueOnce(
      new Promise<ValueCheck>(resolve => {
        respond = resolve
      }),
    )
    const { qc, result } = renderDecision()
    act(() => result.current.put('distance', { source: 'gps' }))
    await advance(0)
    expect([...result.current.pendingMetrics]).toEqual(['distance'])
    respond(body)
    await advance(0)
    expect(mocks.apiClient).toHaveBeenCalledWith('/activities/a1/value-decisions/distance', {
      method: 'PUT',
      body: { source: 'gps' },
      headers: { 'If-Match': '7' },
    })
    expect(qc.getQueryData(['activity-value-check', 'a1'])).toEqual(body)
    expect(invalidateAfterValueDecision).toHaveBeenCalledWith(qc, 'a1', { groupId: 'g1' })
    expect(result.current.pendingMetrics.size).toBe(0)
  })

  it('tracks requests for two metrics in flight on their own, each with its own callback', async () => {
    const answers: Array<(v: ValueCheck) => void> = []
    mocks.apiClient.mockImplementation(
      () =>
        new Promise<ValueCheck>(resolve => {
          answers.push(resolve)
        }),
    )
    const { result } = renderDecision(check({ distance: metric({ version: 7 }), elevation: metric({ version: 4 }) }))
    const onDistance = vi.fn()
    const onElevation = vi.fn()
    act(() => result.current.put('distance', { source: 'gps' }, { onSuccess: onDistance }))
    act(() => result.current.put('elevation', { source: 'recording' }, { onSuccess: onElevation }))
    await advance(0)
    expect([...result.current.pendingMetrics].sort()).toEqual(['distance', 'elevation'])

    // The later request ends first: the earlier one stays in flight.
    answers[1](check({ elevation: metric({ version: 5 }) }))
    await advance(0)
    expect([...result.current.pendingMetrics]).toEqual(['distance'])
    expect(onElevation).toHaveBeenCalledTimes(1)
    expect(onDistance).not.toHaveBeenCalled()

    answers[0](check({ distance: metric({ version: 8 }) }))
    await advance(0)
    expect(result.current.pendingMetrics.size).toBe(0)
    expect(onDistance).toHaveBeenCalledTimes(1)
  })

  it('acknowledge and clear carry the version too', async () => {
    mocks.apiClient.mockResolvedValue(check())
    const { result } = renderDecision(check({ elevation: metric({ version: 3 }) }))
    act(() => result.current.acknowledge('elevation'))
    await advance(0)
    expect(mocks.apiClient).toHaveBeenLastCalledWith('/activities/a1/value-decisions/elevation/acknowledge', {
      method: 'POST',
      headers: { 'If-Match': '3' },
    })
    act(() => result.current.clear('elevation'))
    await advance(0)
    expect(mocks.apiClient).toHaveBeenLastCalledWith('/activities/a1/value-decisions/elevation', {
      method: 'DELETE',
      headers: { 'If-Match': '3' },
    })
  })

  it('202 expects a change, invalidates the value-check reads and tells the user', async () => {
    mocks.apiClient.mockResolvedValueOnce({ job_id: 'job-1', status: 'started' })
    const { qc, result } = renderDecision()
    act(() => result.current.put('distance', { source: 'gps' }))
    await advance(0)
    expect(invalidateValueCheck).toHaveBeenCalledWith(qc, 'a1')
    expect(invalidateAfterValueDecision).not.toHaveBeenCalled()
    expect(qc.getQueryData(['activity-value-check-expect', 'a1'])).toBeGreaterThan(Date.now())
    expect(mocks.addToast).toHaveBeenCalledWith(
      expect.objectContaining({
        type: 'info',
        title: i18n.t('valueCheck.notice.started', { metric: i18n.t('valueCheck.metric.distance') }),
      }),
    )
  })

  it('409 version conflict refetches and informs', async () => {
    mocks.apiClient.mockRejectedValueOnce(new ApiError(409, '', { code: 'value_decision_version_conflict' }))
    const { qc, result } = renderDecision()
    act(() => result.current.put('distance', { source: 'gps' }))
    await advance(0)
    expect(invalidateValueCheck).toHaveBeenCalledWith(qc, 'a1')
    expect(mocks.addToast).toHaveBeenCalledWith({ type: 'info', title: i18n.t('valueCheck.errors.versionConflict') })
  })

  it('409 split in progress refetches and informs', async () => {
    mocks.apiClient.mockRejectedValueOnce(new ApiError(409, '', { code: 'split_in_progress' }))
    const { qc, result } = renderDecision()
    act(() => result.current.put('elevation', { source: 'recording' }))
    await advance(0)
    expect(invalidateValueCheck).toHaveBeenCalledWith(qc, 'a1')
    expect(mocks.addToast).toHaveBeenCalledWith({ type: 'info', title: i18n.t('valueCheck.errors.splitInProgress') })
  })

  it('422 dem_unavailable shows the reason with the coverage', async () => {
    mocks.apiClient.mockRejectedValueOnce(
      new ApiError(422, '', { code: 'dem_unavailable', reason: 'coverage_partial', coverage_pct: 42.4 }),
    )
    const { result } = renderDecision()
    act(() => result.current.put('elevation', { source: 'dem' }))
    await advance(0)
    expect(mocks.addToast).toHaveBeenCalledWith({
      type: 'error',
      title: i18n.t('valueCheck.errors.demUnavailable'),
      message: i18n.t('valueCheck.demReason.coverage_partial', { pct: 42 }),
      duration: 0,
    })
  })

  it.each([
    ['no_original_file', 'valueCheck.errors.noOriginalFile'],
    ['value_source_unavailable', 'valueCheck.errors.sourceUnavailable'],
    ['value_check_not_applicable', 'valueCheck.errors.notApplicable'],
    ['something_else', 'valueCheck.errors.generic'],
  ])('422 %s shows %s', async (code, key) => {
    mocks.apiClient.mockRejectedValueOnce(new ApiError(422, '', { code }))
    const { result } = renderDecision()
    act(() => result.current.put('elevation', { source: 'recording' }))
    await advance(0)
    expect(mocks.addToast).toHaveBeenCalledWith({ type: 'error', title: i18n.t(key), duration: 0 })
  })

  it('other errors show the generic error', async () => {
    mocks.apiClient.mockRejectedValueOnce(new ApiError(500, 'boom'))
    const { result } = renderDecision()
    act(() => result.current.put('distance', { source: 'gps' }))
    await advance(0)
    expect(mocks.addToast).toHaveBeenCalledWith({
      type: 'error',
      title: i18n.t('valueCheck.errors.generic'),
      duration: 0,
    })
  })
})

// ── useValueJob / useDeviceRuleApply ────────────────────────────────────────

function job(overrides: Partial<ValueJob> = {}): ValueJob {
  return {
    id: 'job-1',
    job_type: 'value_check',
    status: 'running',
    progress_current: 0,
    progress_total: 10,
    error: null,
    ...overrides,
  }
}

describe('useValueJob', () => {
  it('polls every 2 s until the job is terminal', async () => {
    const answers = [job(), job(), job({ status: 'completed' })]
    let calls = 0
    mocks.apiClient.mockImplementation(() => Promise.resolve(answers[Math.min(calls++, answers.length - 1)]))
    const qc = newClient()
    const { result } = renderHook(() => useValueJob('job-1'), { wrapper: wrapperFor(qc) })
    await advance(0)
    await advance(4_000)
    expect(calls).toBe(3)
    expect(result.current.data?.status).toBe('completed')
    await advance(10_000)
    expect(calls).toBe(3)
  })

  it('does nothing without a job id', async () => {
    const qc = newClient()
    renderHook(() => useValueJob(null), { wrapper: wrapperFor(qc) })
    await advance(5_000)
    expect(mocks.apiClient).not.toHaveBeenCalled()
  })
})

describe('useDeviceRuleApply', () => {
  const counts = { auto: 2, device_rule: 3, hints: 1, new_hints: 0, removals: 0 }

  function stubApply(dryRunJob: string, applyJob: string) {
    mocks.apiClient.mockImplementation((path: string, opts?: { body?: { dry_run?: boolean } }) => {
      if (path === '/hardware/d1/value-rules/apply') {
        const jobId = opts?.body?.dry_run ? dryRunJob : applyJob
        return Promise.resolve({ job_id: jobId, activities: jobId ? 5 : 0 })
      }
      if (path.startsWith('/value-jobs/')) {
        const id = path.split('/').pop() as string
        return Promise.resolve(
          job({
            id,
            status: 'completed',
            value_check: { dry_run: id === dryRunJob, processed: 5, changed: 4, errors: 0, activities: counts },
          }),
        )
      }
      return Promise.reject(new Error(`unexpected request ${path}`))
    })
  }

  it('dry run → preview with the job counts → confirm → done with account-wide invalidation', async () => {
    stubApply('dry-1', 'apply-1')
    const qc = newClient()
    const invalidate = vi.spyOn(qc, 'invalidateQueries')
    const { result } = renderHook(() => useDeviceRuleApply('d1'), { wrapper: wrapperFor(qc) })
    await act(async () => {
      await result.current.start()
    })
    expect(result.current.phase).toBe('checking')
    await advance(0)
    expect(result.current.phase).toBe('preview')
    expect(result.current.counts).toEqual({
      dry_run: true,
      processed: 5,
      changed: 4,
      errors: 0,
      activities: counts,
    })
    // A dry run writes nothing.
    expect(invalidateAfterValueRun).not.toHaveBeenCalled()

    await act(async () => {
      await result.current.confirm()
    })
    expect(mocks.apiClient).toHaveBeenCalledWith('/hardware/d1/value-rules/apply', {
      method: 'POST',
      body: { dry_run: false },
    })
    await advance(0)
    expect(result.current.phase).toBe('done')
    expect(invalidate).toHaveBeenCalledWith({ queryKey: ['activities'] })
    expect(invalidate).toHaveBeenCalledWith({ queryKey: ['activities-infinite'] })
    expect(invalidate).toHaveBeenCalledWith({ queryKey: ['analytics'] })
    expect(invalidate).toHaveBeenCalledWith({ queryKey: ['gear'] })
    expect(invalidate).toHaveBeenCalledWith({ queryKey: ['activity'] })
    expect(invalidate).toHaveBeenCalledWith({ queryKey: ['activity-value-check'] })
    expect(invalidateAfterValueRun).toHaveBeenCalledTimes(1)
  })

  it('no activities → none', async () => {
    stubApply('', '')
    const qc = newClient()
    const { result } = renderHook(() => useDeviceRuleApply('d1'), { wrapper: wrapperFor(qc) })
    await act(async () => {
      await result.current.start()
    })
    expect(result.current.phase).toBe('none')
  })

  it('409 → busy with the running job id', async () => {
    mocks.apiClient.mockRejectedValueOnce(new ApiError(409, '', { code: 'already_running', job_id: 'other-1' }))
    const qc = newClient()
    const { result } = renderHook(() => useDeviceRuleApply('d1'), { wrapper: wrapperFor(qc) })
    await act(async () => {
      await result.current.start()
    })
    expect(result.current.phase).toBe('busy')
    expect(result.current.jobId).toBe('other-1')
  })
})

describe('useValueCheckRun', () => {
  const counts = (overrides: Partial<ValueCheckJobCounts> = {}): ValueCheckJobCounts => ({
    dry_run: true,
    processed: 8,
    changed: 3,
    errors: 0,
    activities: { auto: 2, device_rule: 1, hints: 4, new_hints: 1, removals: 0 },
    ...overrides,
  })

  /** Jobs answered by GET /value-jobs/{id}, one answer per poll (the last repeats). */
  let jobs: Record<string, ValueJob[]>
  let cancelAnswer: Record<string, ValueJob | ApiError>

  beforeEach(() => {
    jobs = {}
    cancelAnswer = {}
    mocks.apiClient.mockImplementation((path: string) => {
      const cancel = path.match(/^\/value-jobs\/([^/]+)\/cancel$/)
      if (cancel) {
        const answer = cancelAnswer[cancel[1]]
        return answer instanceof ApiError ? Promise.reject(answer) : Promise.resolve(answer)
      }
      if (path.startsWith('/value-jobs/')) {
        const list = jobs[path.slice('/value-jobs/'.length)] ?? []
        return Promise.resolve(list.length > 1 ? list.shift() : list[0])
      }
      return Promise.reject(new Error(`unexpected request ${path}`))
    })
  })

  function renderRun(start: (req: { dryRun: boolean; fromJob?: string }) => Promise<ValueJobAccepted>) {
    const qc = newClient()
    const hook = renderHook(() => useValueCheckRun(start, { confirmFromPreview: true }), { wrapper: wrapperFor(qc) })
    return { qc, ...hook }
  }

  it('confirms the completed preview with fromJob and shows progress meanwhile', async () => {
    const start = vi.fn(({ dryRun }: { dryRun: boolean }) =>
      Promise.resolve({ job_id: dryRun ? 'dry-1' : 'real-1', activities: 8 }),
    )
    jobs['dry-1'] = [
      job({ id: 'dry-1', progress_current: 3, progress_total: 8, dry_run: true }),
      job({
        id: 'dry-1',
        status: 'completed',
        progress_current: 8,
        progress_total: 8,
        dry_run: true,
        selection: { kind: 'filter', filter: { format: 'fit' } },
        value_check: counts(),
      }),
    ]
    jobs['real-1'] = [job({ id: 'real-1', status: 'completed', value_check: counts({ dry_run: false }) })]
    const { result } = renderRun(start)

    await act(async () => {
      await result.current.start()
    })
    expect(start).toHaveBeenCalledWith({ dryRun: true })
    expect(result.current.phase).toBe('checking')
    expect(result.current.progress).toEqual({ current: 0, total: 8 })
    await advance(0)
    expect(result.current.progress).toEqual({ current: 3, total: 8 })
    await advance(2_000)
    expect(result.current.phase).toBe('preview')
    expect(result.current.previewJobId).toBe('dry-1')
    expect(result.current.selection).toEqual({ kind: 'filter', filter: { format: 'fit' } })
    expect(invalidateAfterValueRun).not.toHaveBeenCalled()

    await act(async () => {
      await result.current.confirm()
    })
    expect(start).toHaveBeenLastCalledWith({ dryRun: false, fromJob: 'dry-1' })
    expect(result.current.phase).toBe('applying')
    await advance(0)
    expect(result.current.phase).toBe('done')
    expect(result.current.counts?.dry_run).toBe(false)
    expect(invalidateAfterValueRun).toHaveBeenCalledTimes(1)
  })

  it('cancelling the dry run: cancelling until the worker stops, then cancelled without invalidation', async () => {
    jobs['dry-1'] = [
      job({ id: 'dry-1', dry_run: true }),
      job({ id: 'dry-1', dry_run: true, cancel_requested: true }),
      job({ id: 'dry-1', status: 'cancelled', dry_run: true, value_check: counts({ processed: 2 }) }),
    ]
    cancelAnswer['dry-1'] = job({ id: 'dry-1', dry_run: true, cancel_requested: true })
    const { result } = renderRun(() => Promise.resolve({ job_id: 'dry-1', activities: 10 }))
    await act(async () => {
      await result.current.start()
    })
    await advance(0)

    let outcome: string | undefined
    await act(async () => {
      outcome = await result.current.cancel()
    })
    expect(outcome).toBe('requested')
    expect(mocks.apiClient).toHaveBeenCalledWith('/value-jobs/dry-1/cancel', { method: 'POST' })
    expect(result.current.phase).toBe('checking')
    expect(result.current.cancelRequested).toBe(true)

    await advance(2_000)
    await advance(2_000)
    expect(result.current.phase).toBe('cancelled')
    expect(result.current.dryRun).toBe(true)
    expect(invalidateAfterValueRun).not.toHaveBeenCalled()
  })

  it('cancelling the real run answered as cancelled ends it at once and invalidates', async () => {
    jobs['real-1'] = [job({ id: 'real-1' })]
    cancelAnswer['real-1'] = job({ id: 'real-1', status: 'cancelled', value_check: counts({ dry_run: false }) })
    const { result } = renderRun(() => Promise.resolve({ job_id: 'real-1', activities: 10 }))
    act(() => {
      result.current.attach(job({ id: 'real-1', dry_run: false, progress_total: 10 }))
    })
    expect(result.current.phase).toBe('applying')
    await act(async () => {
      await result.current.cancel()
    })
    await advance(0)
    expect(result.current.phase).toBe('cancelled')
    expect(result.current.dryRun).toBe(false)
    expect(result.current.counts?.processed).toBe(8)
    expect(invalidateAfterValueRun).toHaveBeenCalledTimes(1)
  })

  it('a real run that ends failed still invalidates: items written before it stopped changed', async () => {
    jobs['real-1'] = [job({ id: 'real-1', status: 'failed', dry_run: false, error: 'boom' })]
    const { result } = renderRun(() => Promise.resolve({ job_id: 'real-1', activities: 10 }))
    act(() => {
      result.current.attach(job({ id: 'real-1', dry_run: false, progress_total: 10 }))
    })
    expect(result.current.phase).toBe('applying')
    await advance(0)
    expect(result.current.phase).toBe('failed')
    expect(invalidateAfterValueRun).toHaveBeenCalledTimes(1)
  })

  it('a dry run that ends failed invalidates nothing', async () => {
    jobs['dry-1'] = [job({ id: 'dry-1', status: 'failed', dry_run: true, error: 'boom' })]
    const { result } = renderRun(() => Promise.resolve({ job_id: 'dry-1', activities: 10 }))
    act(() => {
      result.current.attach(job({ id: 'dry-1', dry_run: true, progress_total: 10 }))
    })
    await advance(0)
    expect(result.current.phase).toBe('failed')
    expect(invalidateAfterValueRun).not.toHaveBeenCalled()
  })

  it('a cancel of a job that already ended reports notRunning', async () => {
    jobs['real-1'] = [job({ id: 'real-1' })]
    cancelAnswer['real-1'] = new ApiError(409, '', { code: 'value_job_not_running', job_status: 'completed' })
    const { result } = renderRun(() => Promise.resolve({ job_id: 'real-1', activities: 10 }))
    act(() => {
      result.current.attach(job({ id: 'real-1', dry_run: false }))
    })
    let outcome: string | undefined
    await act(async () => {
      outcome = await result.current.cancel()
    })
    expect(outcome).toBe('notRunning')
    expect(result.current.cancelRequested).toBe(false)
  })

  it('409 → busy with the other job (origin, progress); idle again when it ends', async () => {
    jobs['other-1'] = [
      job({ id: 'other-1', origin: 'device_rule', dry_run: false, progress_current: 4, progress_total: 9 }),
      job({ id: 'other-1', status: 'completed', origin: 'device_rule', dry_run: false }),
    ]
    const { result } = renderRun(() =>
      Promise.reject(new ApiError(409, '', { code: 'already_running', job_id: 'other-1' })),
    )
    await act(async () => {
      await result.current.start()
    })
    expect(result.current.phase).toBe('busy')
    expect(result.current.jobId).toBe('other-1')
    await advance(0)
    expect(result.current.busyJob?.origin).toBe('device_rule')
    expect(result.current.progress).toEqual({ current: 4, total: 9 })
    await advance(2_000)
    expect(result.current.phase).toBe('idle')
    expect(invalidateAfterValueRun).not.toHaveBeenCalled()
  })

  it('a failed start keeps the problem code', async () => {
    const { result } = renderRun(() => Promise.reject(new ApiError(400, '', { code: 'invalid_value_check_selection' })))
    await act(async () => {
      await result.current.start()
    })
    expect(result.current.phase).toBe('failed')
    expect(result.current.errorCode).toBe('invalid_value_check_selection')
  })

  it('nothing selected → none', async () => {
    const { result } = renderRun(() => Promise.resolve({ job_id: '', activities: 0 }))
    await act(async () => {
      await result.current.start()
    })
    expect(result.current.phase).toBe('none')
  })
})
