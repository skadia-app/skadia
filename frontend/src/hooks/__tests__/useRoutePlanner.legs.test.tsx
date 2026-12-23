import { describe, it, expect, beforeEach, vi } from 'vitest'
import { act, renderHook, waitFor } from '@testing-library/react'
import type { Capabilities } from '@/api/routes'
import {
  computeInternalRouteMock,
  createCurrentStateFixture,
  makeSegment,
  makeTestRoute,
  makeWpList,
  okRoute,
  useRoutePlanner,
} from './useRoutePlanner.test-support'

type LatLng = [number, number]
type Planner = { current: ReturnType<typeof useRoutePlanner> }

interface Request {
  from: LatLng
  to: LatLng
  /** The profile, of the built-in router or of BRouter. */
  profile: string
  signal?: AbortSignal
  succeed: (wayDetails?: object) => Promise<void>
  fail: (status?: string) => Promise<void>
}

const lngLat = ([lat, lng]: LatLng) => [lng, lat]

/** Routers whose requests the test answers one by one, in any order. */
async function holdRequests() {
  const requests: Request[] = []
  const hold = (from: LatLng, to: LatLng, profile: string, signal?: AbortSignal) =>
    new Promise<never>(resolve => {
      const answer = (value: unknown) => act(async () => resolve(value as never))
      requests.push({
        from,
        to,
        profile,
        signal,
        succeed: (wayDetails = {}) => {
          const route = okRoute([lngLat(from), lngLat(to)])
          Object.assign(route.features[0].properties, wayDetails)
          return answer(route)
        },
        fail: (status = 'timeout') => answer({ status }),
      })
    })
  computeInternalRouteMock.mockImplementation((from, to, config, _via, signal) =>
    hold(from, to, config.profile, signal),
  )
  const routes = await import('@/api/routes')
  const brouter = vi
    .spyOn(routes, 'computeRoute')
    .mockImplementation(([from, to], profile, signal) => hold(from, to, `brouter:${profile}`, signal))
  brouter.mockClear()
  return requests
}

/** A saved route through a, b, c, … with a straight line for every leg but `gaps`. */
function savedRoute(ids: string[], gaps: string[] = []) {
  const waypoints = makeWpList(...ids)
  const segments = waypoints.slice(1).flatMap((to, i) => {
    const from = waypoints[i]
    const coordinates = [lngLat(from.latlng), lngLat(to.latlng)]
    return gaps.includes(`${from.id}-${to.id}`) ? [] : [makeSegment(from.id, to.id, 1000, coordinates)]
  })
  return makeTestRoute({ waypoints, segments, route_schema_version: 1 })
}

const legs = (planner: Planner) => planner.current.segments.map(seg => `${seg.from_waypoint}-${seg.to_waypoint}`)
const ends = (planner: Planner) => planner.current.segments.map(seg => seg.geometry!.coordinates.at(-1))
const failedLegs = ({ current: { calculationError: error } }: Planner) =>
  error?.kind === 'routing' ? error.segments.map(seg => `${seg.fromWaypointId}-${seg.toWaypointId}`) : []

describe('useRoutePlanner keeps every line in step with its waypoints', () => {
  const { reset, renderReady, wrapper } = createCurrentStateFixture()

  beforeEach(async () => {
    await reset()
  })

  async function renderWith(route: ReturnType<typeof savedRoute>) {
    const { result } = await renderReady()
    const requests = await holdRequests()
    act(() => result.current.loadRoute(route))
    return { result, requests }
  }

  async function mockCapabilities(badrouter: boolean) {
    const { getCapabilities } = await import('@/api/routes')
    const all = await getCapabilities()
    const capabilities = {
      ...all,
      badrouter,
      features: { ...all.features, badrouter: { configured: true, available: badrouter } },
    } as Capabilities
    return { getCapabilities: vi.mocked(getCapabilities), capabilities }
  }

  it('ends at the last place of a waypoint when the answers arrive in reverse order', async () => {
    const { result, requests } = await renderWith(savedRoute(['a', 'b']))
    await act(async () => result.current.moveWaypoint('b', [47.2, 11.2]))
    await act(async () => result.current.moveWaypoint('b', [47.3, 11.3]))
    expect(requests.map(request => request.to)).toEqual([
      [47.2, 11.2],
      [47.3, 11.3],
    ])
    await requests[1].succeed()
    await requests[0].succeed()

    expect(ends(result)).toEqual([[11.3, 47.3]])
    expect(requests[0].signal?.aborted).toBe(true)
    expect(result.current.isCalculating).toBe(false)
  })

  it('has no line after clearing the route during a calculation', async () => {
    const { result, requests } = await renderWith(savedRoute(['a', 'b']))
    await act(async () => result.current.moveWaypoint('b', [47.2, 11.2]))
    await act(async () => result.current.clear())
    await requests[0].succeed()

    expect(result.current).toMatchObject({ waypoints: [], segments: [], isCalculating: false })
  })

  it('keeps no line to an old place when a later calculation replaces the one after the move and fails', async () => {
    const { result, requests } = await renderWith(savedRoute(['a', 'b']))
    await act(async () => result.current.moveWaypoint('b', [47.2, 11.2]))
    await act(async () => void result.current.profile.setAndRecalculate({ profile: 'mtb' }))
    expect(requests.map(request => request.profile)).toEqual(['hiking', 'mtb'])

    await requests[1].fail()

    expect(result.current.segments).toEqual([])
    expect(failedLegs(result)).toEqual(['a-b'])
  })

  it('stays busy until all parallel requests are answered', async () => {
    const { result } = await renderReady()
    const requests = await holdRequests()
    for (const lat of [47, 47.1, 47.2]) {
      await act(async () => void result.current.addWaypoint([lat, 11]))
    }
    await requests[0].succeed()
    expect(result.current).toMatchObject({ isCalculating: true, canSave: false })
    await requests[1].succeed()
    expect(result.current).toMatchObject({ isCalculating: false, canSave: true })
    expect(result.current.segments).toHaveLength(2)
  })

  it('calculates all failed legs again', async () => {
    const { result, requests } = await renderWith(savedRoute(['a', 'b', 'c', 'd']))
    await act(async () => void result.current.profile.setAndRecalculate({ profile: 'mtb' }))
    for (let i = 0; i < 3; i++) await requests[i].fail('timeout')
    expect(failedLegs(result)).toEqual(['a-b', 'b-c', 'c-d'])
    // The waypoints did not move, so the old lines still fit.
    expect(legs(result)).toEqual(['a-b', 'b-c', 'c-d'])

    await act(() => result.current.retryFailedLegs())
    expect(result.current).toMatchObject({ calculationError: null, isCalculating: true })
    for (let i = 3; i < 6; i++) await requests[i].succeed()

    expect(requests).toHaveLength(6)
    expect(requests.slice(3).map(request => request.from)).toEqual(requests.slice(0, 3).map(request => request.from))
    expect(result.current).toMatchObject({ calculationError: null, isCalculating: false })
  })

  it('forgets failed legs when the notice is closed', async () => {
    const { result, requests } = await renderWith(savedRoute(['a', 'b']))
    await act(async () => result.current.moveWaypoint('b', [47.2, 11.2]))
    await requests[0].fail()
    act(() => result.current.clearError())
    await act(() => result.current.retryFailedLegs())
    expect(result.current.calculationError).toBeNull()
    expect(requests).toHaveLength(1)
  })

  it('uses BRouter for waypoints set before it is known that the built-in router is missing', async () => {
    const { getCapabilities, capabilities } = await mockCapabilities(false)
    let arrive!: () => void
    getCapabilities.mockReturnValueOnce(
      new Promise(resolve => {
        arrive = () => resolve(capabilities)
      }),
    )
    const requests = await holdRequests()
    const { result } = renderHook(() => useRoutePlanner(), { wrapper })
    await act(async () => void result.current.addWaypoint([47, 11]))
    await act(async () => void result.current.addWaypoint([47.1, 11.1]))
    expect(result.current.isCalculating).toBe(true)
    expect(requests).toHaveLength(0)

    await act(async () => arrive())
    await waitFor(() => expect(requests).toHaveLength(1))
    await requests[0].succeed()

    expect(requests[0].profile).toMatch(/^brouter:/)
    expect(result.current.segments).toHaveLength(1)
  })

  it('reports a missing router of a loaded route and asks for the routers again on retry', async () => {
    const { getCapabilities, capabilities } = await mockCapabilities(false)
    getCapabilities.mockResolvedValueOnce(capabilities)
    const { result, requests } = await renderWith({ ...savedRoute(['a', 'b']), routing_engine: 'badrouter' })
    await act(async () => result.current.moveWaypoint('b', [47.2, 11.2]))

    expect(requests).toHaveLength(0)
    expect(result.current.calculationError).toMatchObject({ kind: 'routing', status: 'unavailable' })
    expect(result.current).toMatchObject({ segments: [], isCalculating: false })

    // The router has come back.
    await act(() => result.current.retryFailedLegs())
    await waitFor(() => expect(requests).toHaveLength(1))
    await requests[0].succeed()
    expect(ends(result)).toEqual([[11.2, 47.2]])
  })

  it('calculates although it cannot be found out which routers exist', async () => {
    const { getCapabilities } = await mockCapabilities(true)
    getCapabilities.mockRejectedValueOnce(new Error('unavailable'))
    const requests = await holdRequests()
    const { result } = renderHook(() => useRoutePlanner(), { wrapper })
    await act(async () => void result.current.addWaypoint([47, 11]))
    await act(async () => void result.current.addWaypoint([47.1, 11.1]))
    await waitFor(() => expect(requests).toHaveLength(1))
    await requests[0].succeed()
    expect(result.current.segments).toHaveLength(1)
  })

  it('reports a router that the server no longer has', async () => {
    const { result } = await renderReady()
    computeInternalRouteMock.mockRejectedValue({ status: 503, json: { code: 'feature_unavailable' } })
    await act(async () => result.current.loadRoute(savedRoute(['a', 'b'])))
    await act(async () => result.current.moveWaypoint('b', [47.2, 11.2]))
    expect(result.current.calculationError).toMatchObject({ status: 'unavailable' })
  })

  it('plans a new route with BRouter after a route of the missing router', async () => {
    const { getCapabilities, capabilities } = await mockCapabilities(false)
    getCapabilities.mockResolvedValueOnce(capabilities)
    const { result } = await renderWith({ ...savedRoute(['a', 'b']), routing_engine: 'badrouter' })
    expect(result.current.routingEngine).toBe('badrouter')
    act(() => result.current.clear())
    expect(result.current.routingEngine).toBe('brouter')
  })

  it('takes all lines from the new router when it is changed during a calculation', async () => {
    const { result, requests } = await renderWith(savedRoute(['a', 'b', 'c']))
    await act(async () => void result.current.profile.setAndRecalculate({ profile: 'mtb' }))
    await act(async () => void result.current.setRoutingEngine('brouter'))
    expect(result.current.segments).toEqual([])

    const [first, second, ...brouter] = requests
    expect(brouter.every(request => request.profile.startsWith('brouter:'))).toBe(true)
    await first.succeed()
    await second.succeed()
    expect(result.current.segments).toEqual([])

    await brouter[0].succeed()
    await brouter[1].fail('no_route')
    expect(legs(result)).toEqual(['a-b'])
    expect(failedLegs(result)).toEqual(['b-c'])
    expect(result.current.calculationError).toMatchObject({ status: 'no_route', engine: 'brouter' })
  })

  it('calculates again when switching to a router whose last calculation has failed', async () => {
    const { result, requests } = await renderWith(savedRoute(['a', 'b']))
    await act(async () => void result.current.profile.setAndRecalculate({ profile: 'mtb' }))
    await requests[0].fail()
    await act(async () => void result.current.setRoutingEngine('brouter'))
    await requests[1].succeed()
    await act(async () => void result.current.setRoutingEngine('badrouter'))
    expect(requests.map(request => request.profile)).toEqual(['mtb', expect.stringMatching(/^brouter:/), 'mtb'])
  })

  it('calculates the gap after removing a waypoint', async () => {
    const { result, requests } = await renderWith(savedRoute(['a', 'b', 'c', 'd']))
    await act(async () => result.current.removeWaypoint('b'))
    expect(requests.map(({ from, to }) => [from, to])).toEqual([
      [
        [47, 11],
        [47.2, 11.2],
      ],
    ])
    await requests[0].succeed()
    expect(legs(result)).toEqual(['a-c', 'c-d'])

    // At the end of the route, only the leg goes.
    await act(async () => result.current.removeWaypoint('d'))
    expect(legs(result)).toEqual(['a-c'])
    expect(requests).toHaveLength(1)
  })

  it('keeps the line at an imported place while another leg is calculated', async () => {
    const route = savedRoute(['a', 'b', 'c', 'd', 'e'])
    route.waypoints[1] = { ...route.waypoints[1], poi_name: 'Test spring' }
    const { result, requests } = await renderWith(route)
    await act(async () => result.current.moveWaypoint('e', [47.5, 11.5]))
    await act(async () => result.current.removeWaypoint('b'))
    expect(legs(result)).toEqual(['a-c', 'c-d', 'd-e'])
    expect(result.current.segments[0].geometry?.coordinates).toHaveLength(3)

    await requests[0].succeed()
    expect(requests).toHaveLength(1)
    expect(result.current.isCalculating).toBe(false)
  })

  it('calculates only new pairs after reordering', async () => {
    const { result, requests } = await renderWith(savedRoute(['a', 'b', 'c', 'd']))
    const kept = result.current.segments[0]
    const [a, b, c, d] = result.current.waypoints
    await act(async () => result.current.reorderWaypoints([c, a, b, d]))

    expect(result.current.waypoints.map(wp => wp.type)).toEqual(['start', 'via', 'via', 'end'])
    expect(result.current.segments).toEqual([kept])
    expect(result.current.segments[0]).toBe(kept)
    for (const request of [...requests]) await request.succeed()
    expect(requests.map(({ from, to }) => [from, to])).toEqual([
      [c.latlng, a.latlng],
      [b.latlng, d.latlng],
    ])
    expect(legs(result)).toEqual(['c-a', 'a-b', 'b-d'])
  })

  it('keeps drawn and pending legs whose waypoints stay neighbours after reordering', async () => {
    const route = savedRoute(['a', 'b', 'c', 'd'])
    route.segments[0] = { ...route.segments[0], mode: 'offroad', control_points: [] }
    const { result, requests } = await renderWith(route)
    const drawn = result.current.segments[0]
    await act(async () => result.current.moveWaypoint('d', [47.4, 11.4]))
    const [a, b, c, d] = result.current.waypoints
    await act(async () => result.current.reorderWaypoints([c, d, a, b]))

    expect(result.current.segments).toEqual([expect.objectContaining({ from_waypoint: 'c' }), drawn])
    expect(requests.map(({ from, to }) => [from, to])).toEqual([
      [c.latlng, d.latlng],
      [d.latlng, a.latlng],
    ])
    await requests[0].succeed()
    await requests[1].succeed()
    expect(legs(result)).toEqual(['c-d', 'd-a', 'a-b'])
  })

  it.each(['reordering', 'removing a waypoint'])(
    'shows way details after %s only when they cover the whole route',
    async action => {
      const route = savedRoute(['a', 'b', 'c', 'd'])
      const { result, requests } = await renderWith({
        ...route,
        enrichment: { enrichment_version: 1, forest_pct: 0.5 },
      })
      expect(result.current.routeStats?.forest_pct).toBe(0.5)
      const [a, b, c, d] = result.current.waypoints
      await act(async () => {
        if (action === 'reordering') result.current.reorderWaypoints([c, a, b, d])
        else result.current.removeWaypoint('b')
      })
      await requests[0].succeed({ forest_pct: 1 })
      expect(result.current.routeStats).toBeNull()

      await act(async () => void result.current.profile.setAndRecalculate({ profile: 'mtb' }))
      for (let i = 1; i < requests.length; i++) await requests[i].succeed({ forest_pct: 1 })
      expect(result.current.routeStats?.forest_pct).toBe(1)
    },
  )

  it('does not take an answer from before the same route was loaded again', async () => {
    const route = savedRoute(['a', 'b'])
    const { result, requests } = await renderWith(route)
    await act(async () => result.current.moveWaypoint('b', [47.2, 11.2]))
    await act(async () => result.current.loadRoute(route))
    await requests[0].succeed()

    expect(ends(result)).toEqual([[11.1, 47.1]])
    expect(result.current.isCalculating).toBe(false)
  })

  it('drops the error of a saved line when its leg has been calculated', async () => {
    const { result } = await renderReady()
    const requests = await holdRequests()
    const { segments: _, ...route } = savedRoute(['a', 'b'])
    const line = { type: 'LineString', coordinates: route.waypoints.map(wp => lngLat(wp.latlng)) }
    const legacy = { ...route, segments: [], geometry_geojson: JSON.stringify(line) }

    act(() => result.current.loadRoute(legacy))
    await requests[0].fail()
    expect(result.current.calculationError).toMatchObject({ source: 'saved_route' })
    await act(async () => result.current.moveWaypoint('b', [47.2, 11.2]))
    await requests[1].succeed()
    expect(result.current.calculationError).toBeNull()

    // The saved line is no longer of interest once its leg is being calculated.
    act(() => result.current.loadRoute(legacy))
    await act(async () => result.current.moveWaypoint('b', [47.3, 11.3]))
    await requests[2].fail()
    await requests[3].succeed()
    expect(result.current.calculationError).toBeNull()
    expect(ends(result)).toEqual([[11.3, 47.3]])
  })

  it('does not count a leg with a dismissed failure as calculated', async () => {
    const { result, requests } = await renderWith(savedRoute(['a', 'b', 'c']))
    await act(async () => void result.current.profile.setAndRecalculate({ profile: 'mtb' }))
    await requests[0].fail()
    await requests[1].succeed()
    act(() => result.current.clearError())
    await act(async () => result.current.moveWaypoint('c', [47.3, 11.3]))
    await requests[2].succeed()

    await act(async () => void result.current.setRoutingEngine('brouter'))
    await act(async () => void result.current.setRoutingEngine('badrouter'))
    // The leg a-b still has the line of the old profile.
    const badrouter = requests.filter(request => request.profile === 'mtb')
    expect(badrouter.at(-2)).toMatchObject({ from: [47, 11] })
    expect(badrouter).toHaveLength(5)
  })

  it('does not fill a saved gap on its own', async () => {
    const { result, requests } = await renderWith(savedRoute(['a', 'b', 'c', 'd'], ['a-b']))
    await act(async () => result.current.moveWaypoint('d', [47.4, 11.4]))
    await requests[0].succeed()
    expect(legs(result)).toEqual(['b-c', 'c-d'])
    expect(requests).toHaveLength(1)
    expect(result.current.isCalculating).toBe(false)
  })

  it('never sends more than two requests at a time', async () => {
    const { result } = await renderReady()
    let open = 0
    let most = 0
    computeInternalRouteMock.mockImplementation(async (from, to, _config, _via, signal: AbortSignal) => {
      most = Math.max(most, ++open)
      await new Promise<void>(resolve => {
        const close = () => {
          clearTimeout(timer)
          signal.removeEventListener('abort', close)
          open--
          resolve()
        }
        const timer = setTimeout(close, 5)
        signal.addEventListener('abort', close)
      })
      return okRoute([lngLat(from), lngLat(to)])
    })
    act(() => result.current.loadRoute(savedRoute(['a', 'b', 'c', 'd', 'e', 'f'])))
    for (let i = 0; i < 10; i++) {
      await act(async () => {
        if (i % 2) result.current.moveWaypoint('c', [47.2 + i / 1000, 11.2])
        else void result.current.profile.setAndRecalculate({ profile: 'hiking', uphill_cost: i + 20 })
      })
    }
    await waitFor(() => expect(result.current.isCalculating).toBe(false))
    expect(most).toBe(2)
    expect(ends(result)[1]).toEqual([11.2, 47.209])
  })

  it('cancels its requests when the planner is left', async () => {
    const { result, unmount } = await renderReady()
    const requests = await holdRequests()
    act(() => result.current.loadRoute(savedRoute(['a', 'b', 'c', 'd'])))
    await act(async () => void result.current.profile.setAndRecalculate({ profile: 'mtb' }))
    unmount()
    expect(requests.map(request => request.signal?.aborted)).toEqual([true, true])
    await requests[0].fail()
    expect(requests).toHaveLength(2)
  })
})
