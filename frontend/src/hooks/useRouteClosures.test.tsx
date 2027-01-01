import { focusManager, QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, renderHook } from '@testing-library/react'
import type { ReactNode } from 'react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { ApiError } from '@/api/client'
import { fetchGeoNoticeStatus, findRouteClosures, type RouteClosures } from '@/api/geoNotices'
import { makeRouteClosure, makeRouteClosures } from '@/test-utils/closureFixtures'
import { useRouteClosures } from './useRouteClosures'

let enabled = true
vi.mock('@/api/geoNotices', () => ({ fetchGeoNoticeStatus: vi.fn(), findRouteClosures: vi.fn() }))
vi.mock('@/hooks/useSystemLayerVisibility', () => ({
  useSystemLayerVisibility: () => ({ isLoading: false, visibility: () => ({ enabled }) }),
}))

const line = (...lats: number[]) => {
  const coords = lats.map(lat => [11, lat])
  return { coords, distancesM: coords.map((_, i) => i * 1000) }
}
const first = { parts: [line(47, 47.01)], editSession: Symbol('first') }
const longer = { ...first, parts: [line(47, 47.01, 47.02)] }
const hiking = { routing_engine: 'badrouter' as const, profile: 'hiking', sport_type: '' }

const status = (tile_state: string, more = {}) => ({
  server_time: '2030-01-10T12:00:00Z',
  tile_state,
  sources: [{ last_success: '2030-01-10T10:00:00Z', stale: false, ...more }] as never,
})
const found = (id: number, more: Partial<RouteClosures> = {}) => makeRouteClosures([makeRouteClosure({ id })], more)

function renderChecks() {
  const client = new QueryClient()
  type Props = Partial<Parameters<typeof useRouteClosures>[0]>
  const hook = renderHook(
    (props: Props) => useRouteClosures({ ...first, use: hiking, isCalculating: false, ...props }),
    {
      initialProps: {},
      wrapper: ({ children }: { children: ReactNode }) => (
        <QueryClientProvider client={client}>{children}</QueryClientProvider>
      ),
    },
  )
  return {
    ...hook,
    ids: () => hook.result.current.closures.map(({ closure }) => closure.id),
    newStatus: () => act(() => client.invalidateQueries({ queryKey: ['geo-notices', 'status'] })),
  }
}
/** Lets the time pass, and then the renders and answers that follow from it. */
async function wait(ms: number) {
  await act(() => vi.advanceTimersByTimeAsync(ms))
  for (let i = 0; i < 4; i++) await act(() => vi.advanceTimersByTimeAsync(1))
}
const requests = () => vi.mocked(findRouteClosures).mock.calls

/** Answers the next request when the returned functions are called. */
function hold() {
  let succeed!: (answer: RouteClosures) => void
  let fail!: (error: Error) => void
  vi.mocked(findRouteClosures).mockImplementationOnce(
    () =>
      new Promise((resolve, reject) => {
        succeed = resolve
        fail = reject
      }),
  )
  return {
    succeed: (answer: RouteClosures) => {
      succeed(answer)
      return wait(0)
    },
    fail: (error: Error) => {
      fail(error)
      return wait(0)
    },
  }
}

beforeEach(() => {
  vi.useFakeTimers({ now: Date.parse('2030-01-10T12:00:00Z') })
  enabled = true
  vi.mocked(findRouteClosures).mockReset().mockResolvedValue(found(1))
  vi.mocked(fetchGeoNoticeStatus).mockReset().mockResolvedValue(status('a'))
})
afterEach(() => {
  focusManager.setFocused(undefined)
  vi.useRealTimers()
})

it('checks a line once it rests and is calculated', async () => {
  const { rerender, ids, result } = renderChecks()
  await wait(300)
  rerender({ ...longer, isCalculating: true })
  await wait(5000)
  expect(requests()).toHaveLength(0)
  rerender(longer)
  await wait(500)
  expect(requests()).toHaveLength(1)
  expect(requests()[0][0]).toEqual({
    lines: [
      [
        [11, 47],
        [11, 47.01],
        [11, 47.02],
      ],
    ],
    ...hiking,
  })
  expect(ids()).toEqual([1])
  expect(result.current).toMatchObject({ checked: true, checking: false, failed: false, neverLoaded: false })

  // Elevations that come later leave the line as it is.
  rerender({ ...longer, parts: [{ ...longer.parts[0], distancesM: [0, 1001, 2002] }] })
  await wait(5000)
  expect(requests()).toHaveLength(1)
})

it('keeps the last result of the route until the next one, and ignores a late answer', async () => {
  const { rerender, ids, result } = renderChecks()
  await wait(500)
  const late = hold()
  rerender(longer)
  await wait(500)
  expect(ids()).toEqual([1])
  expect(result.current.checking).toBe(true)

  const newest = hold()
  rerender({ use: { ...hiking, profile: 'mtb' } })
  await wait(500)
  expect(requests()[1][1]!.aborted).toBe(true)
  expect(requests()[2][0]).toMatchObject({ profile: 'mtb' })
  await newest.succeed(found(3))
  await late.succeed(found(2))
  expect(ids()).toEqual([3])
})

it('drops the result at once for another route and for none', async () => {
  const { rerender, ids } = renderChecks()
  await wait(500)
  expect(ids()).toEqual([1])
  rerender({ editSession: Symbol('second') })
  expect(ids()).toEqual([])
  await wait(500)
  expect(ids()).toEqual([1])
  rerender({ parts: [] })
  expect(ids()).toEqual([])
  expect(requests()).toHaveLength(2)
})

it('says that a check failed instead of showing the older result, and tries again', async () => {
  const { rerender, ids, result } = renderChecks()
  await wait(500)
  vi.mocked(findRouteClosures).mockRejectedValueOnce(new ApiError(503, 'slow'))
  rerender(longer)
  await wait(500)
  expect(ids()).toEqual([])
  expect(result.current).toMatchObject({ failed: true, checked: false })
  await wait(30_000)
  expect(requests()).toHaveLength(2)

  // The next change does not bring back the result from before the failure.
  const next = hold()
  rerender({ ...first, use: { ...hiking, profile: 'mtb' } })
  await wait(500)
  expect(ids()).toEqual([])
  await next.fail(new Error('offline'))
  act(() => result.current.retry!())
  await wait(0)
  expect(ids()).toEqual([1])
  expect(result.current.failed).toBe(false)
})

it.each([400, 413])('offers no other try for a route the server refuses with %s', async code => {
  vi.mocked(findRouteClosures).mockRejectedValue(new ApiError(code, 'too long'))
  const { result } = renderChecks()
  await wait(500)
  expect(result.current).toMatchObject({ failed: true, retry: null })
})

it('checks again for newer notices, once for each state', async () => {
  const { ids, result, newStatus } = renderChecks()
  await wait(500)
  await wait(60_000)
  expect(requests()).toHaveLength(1)

  vi.mocked(fetchGeoNoticeStatus).mockResolvedValue(status('b'))
  vi.mocked(findRouteClosures).mockResolvedValue(found(2, { tile_state: 'b' }))
  await newStatus()
  await wait(0)
  expect(ids()).toEqual([2])
  expect(requests()).toHaveLength(2)

  // Another process may still answer with the notices from before.
  vi.mocked(fetchGeoNoticeStatus).mockResolvedValue(status('c'))
  await newStatus()
  await wait(0)
  await newStatus()
  await wait(0)
  expect(requests()).toHaveLength(3)
  expect(result.current.failed).toBe(false)
})

it('tells how current the notices are, also without the regular status', async () => {
  vi.mocked(fetchGeoNoticeStatus).mockRejectedValue(new Error('down'))
  vi.mocked(findRouteClosures).mockResolvedValue(found(1, { stale: true }))
  const old = renderChecks()
  await wait(500)
  expect(old.result.current).toMatchObject({ staleSince: '2030-01-10T10:00:00Z', neverLoaded: false })
  expect(old.ids()).toEqual([1])
  old.unmount()

  vi.mocked(findRouteClosures).mockResolvedValue(makeRouteClosures([], { last_success: null }))
  const never = renderChecks()
  await wait(500)
  expect(never.result.current).toMatchObject({ staleSince: null, neverLoaded: true })
})

it('takes over from the status that the notices became old', async () => {
  const { result, newStatus } = renderChecks()
  await wait(1000)
  expect(result.current.staleSince).toBeNull()
  vi.mocked(fetchGeoNoticeStatus).mockResolvedValue(status('a', { stale: true }))
  await newStatus()
  await wait(0)
  expect(result.current.staleSince).toBe('2030-01-10T10:00:00Z')
  expect(requests()).toHaveLength(1)
})

it('shows a closure when it comes within the next days, without another request', async () => {
  vi.mocked(findRouteClosures).mockResolvedValue(
    makeRouteClosures([makeRouteClosure({ from: '2030-01-24T13:00:00Z' })]),
  )
  const { ids } = renderChecks()
  await wait(500)
  expect(ids()).toEqual([])
  await wait(61 * 60_000)
  expect(ids()).toEqual([1])
  expect(requests()).toHaveLength(1)
})

it('asks for nothing when the closures are switched off for all', async () => {
  enabled = false
  const { result } = renderChecks()
  await wait(5000)
  expect(findRouteClosures).not.toHaveBeenCalled()
  expect(fetchGeoNoticeStatus).not.toHaveBeenCalled()
  expect(result.current).toMatchObject({ closures: [], checked: false, checking: false, neverLoaded: false })
})
