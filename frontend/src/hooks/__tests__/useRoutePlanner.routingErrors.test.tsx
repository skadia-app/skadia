import { describe, it, expect, beforeEach, vi } from 'vitest'
import { renderHook, waitFor, act } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import {
  ToastProvider,
  useRoutePlanner,
  routingFailureOf,
  clearMigrationCache,
  getElevationAtVerticesChunkedMock,
  addToastMock,
  computeInternalRouteMock,
  makeTestRoute,
} from './useRoutePlanner.test-support'
import type { RouteCalculationError } from '../useRoutePlanner'

// ── Routing failures: top-level status of both routing endpoints ─────────────

describe('routingFailureOf', () => {
  const line = {
    type: 'FeatureCollection',
    features: [
      {
        type: 'Feature',
        geometry: {
          type: 'LineString',
          coordinates: [
            [11.0, 47.0],
            [11.1, 47.1],
          ],
        },
        properties: {},
      },
    ],
  }

  it('returns null for a route with a line', () => {
    expect(routingFailureOf(line)).toBeNull()
  })

  it.each(['no_route', 'brouter_unavailable', 'timeout', 'error'] as const)('reads top-level status %s', status => {
    expect(routingFailureOf({ status, error: 'diagnostic text' })).toEqual({ status, pointIndices: [] })
  })

  it('reads no_data with the request indices of the points without data', () => {
    expect(routingFailureOf({ status: 'no_data', error: 'x', waypoints: [0, 2] })).toEqual({
      status: 'no_data',
      pointIndices: [0, 2],
    })
  })

  it('drops indices that are not non-negative integers', () => {
    expect(routingFailureOf({ status: 'no_data', waypoints: [1, -1, 1.5, '2', null] })).toEqual({
      status: 'no_data',
      pointIndices: [1],
    })
  })

  it('ignores waypoints on other statuses', () => {
    expect(routingFailureOf({ status: 'no_route', waypoints: [0] })).toEqual({ status: 'no_route', pointIndices: [] })
  })

  it('treats an unknown status as error', () => {
    expect(routingFailureOf({ status: 'something_new' })).toEqual({ status: 'error', pointIndices: [] })
  })

  it('reads a status on the first feature', () => {
    expect(routingFailureOf({ type: 'FeatureCollection', features: [{ properties: { status: 'no_route' } }] })).toEqual(
      { status: 'no_route', pointIndices: [] },
    )
  })

  it('treats an answer without a usable line as error', () => {
    expect(routingFailureOf({ type: 'FeatureCollection', features: [] })).toEqual({ status: 'error', pointIndices: [] })
    expect(routingFailureOf({})).toEqual({ status: 'error', pointIndices: [] })
    expect(routingFailureOf(null)).toEqual({ status: 'error', pointIndices: [] })
    expect(
      routingFailureOf({
        type: 'FeatureCollection',
        features: [{ type: 'Feature', geometry: { type: 'LineString', coordinates: [[11, 47]] }, properties: {} }],
      }),
    ).toEqual({ status: 'error', pointIndices: [] })
  })
})

describe('useRoutePlanner routing failures', () => {
  let qc: QueryClient

  const okRoute = (coords: number[][]) => ({
    type: 'FeatureCollection',
    features: [
      {
        type: 'Feature',
        geometry: { type: 'LineString', coordinates: coords },
        properties: { distance_m: 1000, ascent_m: 10, descent_m: 5 },
      },
    ],
  })

  beforeEach(async () => {
    qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    addToastMock.mockClear()
    localStorage.removeItem('skadia-routing-profile')
    clearMigrationCache()
    getElevationAtVerticesChunkedMock.mockResolvedValue([])
    computeInternalRouteMock.mockReset()

    const { getProfileDefaults, cacheServerDefaults } = await import('@/lib/routingProfiles')
    vi.mocked(getProfileDefaults).mockReturnValue({ profile: 'hiking', uphill_cost: 7 } as any)
    vi.mocked(cacheServerDefaults).mockReset()

    const { getProfileDefaults: fetchProfileDefaults } = await import('@/api/routes')
    vi.mocked(fetchProfileDefaults).mockResolvedValue({ profile: 'hiking', uphill_cost: 7 } as any)
  })

  const wrapper = ({ children }: { children: React.ReactNode }) => (
    <ToastProvider>
      <QueryClientProvider client={qc}>{children}</QueryClientProvider>
    </ToastProvider>
  )

  async function renderReady() {
    const hook = renderHook(() => useRoutePlanner(), { wrapper })
    await waitFor(() => {
      expect(hook.result.current.profile.status).toBe('ready')
    })
    return hook
  }

  async function addTwoWaypoints(result: { current: ReturnType<typeof useRoutePlanner> }) {
    await act(async () => {
      await result.current.addWaypoint([47.0, 11.0])
    })
    await act(async () => {
      await result.current.addWaypoint([47.1, 11.1])
    })
    await waitFor(() => {
      expect(result.current.isCalculating).toBe(false)
      expect(result.current.calculationError).not.toBeNull()
    })
  }

  it.each(['no_route', 'timeout', 'error'] as const)(
    'built-in router: top-level %s stores no segment and reports the failed segment',
    async status => {
      computeInternalRouteMock.mockResolvedValue({ status, error: 'diagnostic text' })
      const { result } = await renderReady()
      await addTwoWaypoints(result)

      const [a, b] = result.current.waypoints
      expect(result.current.segments).toHaveLength(0)
      expect(result.current.calculationError).toEqual<RouteCalculationError>({
        kind: 'routing',
        status,
        engine: 'badrouter',
        source: 'segment',
        fromWaypointId: a.id,
        toWaypointId: b.id,
        noDataWaypointIds: [],
        noDataPoints: [],
        segments: [{ fromWaypointId: a.id, toWaypointId: b.id, noDataWaypointIds: [], noDataPoints: [] }],
      })
    },
  )

  it('built-in router: no_data names the waypoints without routing data', async () => {
    computeInternalRouteMock.mockResolvedValue({ status: 'no_data', error: 'x', waypoints: [1] })
    const { result } = await renderReady()
    await addTwoWaypoints(result)

    const [, b] = result.current.waypoints
    expect(result.current.segments).toHaveLength(0)
    expect(result.current.calculationError).toMatchObject({
      kind: 'routing',
      status: 'no_data',
      noDataWaypointIds: [b.id],
      noDataPoints: [[47.1, 11.1]],
    })
  })

  describe('several segments without routing data', () => {
    // A → B and C → D find no data (at B and at C, far apart); B → C routes.
    async function recalculateWithTwoGaps() {
      const { result } = await renderReady()
      computeInternalRouteMock.mockResolvedValue(
        okRoute([
          [11.0, 47.0],
          [11.1, 47.1],
        ]),
      )
      for (const point of [
        [47.0, 11.0],
        [47.1, 11.1],
        [-30.0, 150.0],
        [-30.1, 150.1],
      ] as [number, number][]) {
        await act(async () => {
          await result.current.addWaypoint(point)
        })
      }
      await waitFor(() => {
        expect(result.current.segments).toHaveLength(3)
        expect(result.current.isCalculating).toBe(false)
      })
      const waypoints = result.current.waypoints

      computeInternalRouteMock.mockReset()
      computeInternalRouteMock.mockImplementation(async (from: [number, number]) => {
        if (from[0] === 47.0) return { status: 'no_data', error: 'x', waypoints: [1] }
        if (from[0] === -30.0) return { status: 'no_data', error: 'x', waypoints: [0] }
        return okRoute([
          [11.1, 47.1],
          [150.0, -30.0],
        ])
      })
      const profile = result.current.profile
      if (profile.status !== 'ready') throw new Error('profile not ready')
      await act(async () => {
        await profile.recalculate()
      })
      return { result, waypoints }
    }

    it('names the places of every failed segment of one calculation', async () => {
      const { result, waypoints } = await recalculateWithTwoGaps()
      const [, b, c, d] = waypoints

      const error = result.current.calculationError
      expect(error).toMatchObject({
        kind: 'routing',
        status: 'no_data',
        // The latest failed segment names the error, the points are all of them.
        fromWaypointId: c.id,
        toWaypointId: d.id,
        noDataWaypointIds: [b.id, c.id],
        noDataPoints: [
          [47.1, 11.1],
          [-30.0, 150.0],
        ],
      })
      expect(error?.kind === 'routing' ? error.segments : []).toHaveLength(2)
    })

    it('drops the places of a segment whose waypoint was removed', async () => {
      const { result, waypoints } = await recalculateWithTwoGaps()
      const [a, , c, d] = waypoints

      act(() => {
        result.current.removeWaypoint(a.id)
      })

      expect(result.current.calculationError).toMatchObject({
        status: 'no_data',
        fromWaypointId: c.id,
        toWaypointId: d.id,
        noDataPoints: [[-30.0, 150.0]],
      })
    })
  })

  it('built-in router: a thrown request reports a general error', async () => {
    computeInternalRouteMock.mockRejectedValue(new Error('HTTP 500'))
    const { result } = await renderReady()
    await addTwoWaypoints(result)

    expect(result.current.segments).toHaveLength(0)
    expect(result.current.calculationError).toMatchObject({ kind: 'routing', status: 'error', source: 'segment' })
  })

  it.each([
    [{ status: 'brouter_unavailable', error: 'x' }, 'brouter_unavailable', []],
    [{ status: 'no_route', error: 'x' }, 'no_route', []],
    [{ status: 'no_data', error: 'x', waypoints: [0, 1] }, 'no_data', [0, 1]],
  ] as const)('BRouter: top-level %j is a failure', async (answer, status, noDataIdx) => {
    const routesMod = await import('@/api/routes')
    const computeRouteSpy = vi.spyOn(routesMod, 'computeRoute').mockResolvedValue(answer as any)
    try {
      const { result } = await renderReady()
      await act(async () => {
        await result.current.setRoutingEngine('brouter')
      })
      await addTwoWaypoints(result)

      expect(computeRouteSpy).toHaveBeenCalledWith(
        [
          [47.0, 11.0],
          [47.1, 11.1],
        ],
        expect.any(String),
      )
      const wps = result.current.waypoints
      expect(result.current.segments).toHaveLength(0)
      expect(result.current.calculationError).toMatchObject({
        kind: 'routing',
        status,
        engine: 'brouter',
        source: 'segment',
        noDataWaypointIds: noDataIdx.map(i => wps[i].id),
        noDataPoints: noDataIdx.map(i => wps[i].latlng),
      })
    } finally {
      computeRouteSpy.mockRestore()
    }
  })

  it('removes the old line when a moved waypoint cannot be routed and keeps the failure while computing the next', async () => {
    const { result } = await renderReady()
    computeInternalRouteMock.mockResolvedValue(
      okRoute([
        [11.0, 47.0],
        [11.1, 47.1],
      ]),
    )
    await act(async () => {
      await result.current.addWaypoint([47.0, 11.0])
    })
    await act(async () => {
      await result.current.addWaypoint([47.1, 11.1])
    })
    await act(async () => {
      await result.current.addWaypoint([47.2, 11.2])
    })
    await waitFor(() => {
      expect(result.current.segments).toHaveLength(2)
    })
    const [a, b, c] = result.current.waypoints
    const before = result.current.segments

    // Moving the middle waypoint: the first segment fails, the second succeeds.
    computeInternalRouteMock.mockReset()
    computeInternalRouteMock.mockResolvedValueOnce({ status: 'no_route', error: 'x' }).mockResolvedValueOnce(
      okRoute([
        [11.15, 47.15],
        [11.2, 47.2],
      ]),
    )
    await act(async () => {
      await result.current.moveWaypoint(b.id, [47.15, 11.15])
    })
    await waitFor(() => {
      expect(computeInternalRouteMock).toHaveBeenCalledTimes(2)
      expect(result.current.isCalculating).toBe(false)
    })

    expect(result.current.calculationError).toMatchObject({
      status: 'no_route',
      fromWaypointId: a.id,
      toWaypointId: b.id,
    })
    // The old line ended at the old position of b: it is removed, not kept
    // and not replaced by an empty segment. The panel offers offroad for it.
    expect(before[0].from_waypoint).toBe(a.id)
    expect(result.current.segments).toHaveLength(1)
    expect(result.current.segments).not.toContain(before[0])
    expect(result.current.segments[0].from_waypoint).toBe(b.id)
    expect(result.current.segments[0].to_waypoint).toBe(c.id)
  })

  it('removes the old line when a moved waypoint hits a transport error', async () => {
    const { result } = await renderReady()
    computeInternalRouteMock.mockResolvedValue(
      okRoute([
        [11.0, 47.0],
        [11.1, 47.1],
      ]),
    )
    await act(async () => {
      await result.current.addWaypoint([47.0, 11.0])
    })
    await act(async () => {
      await result.current.addWaypoint([47.1, 11.1])
    })
    await waitFor(() => {
      expect(result.current.segments).toHaveLength(1)
      expect(result.current.isCalculating).toBe(false)
    })
    const [, b] = result.current.waypoints

    computeInternalRouteMock.mockReset()
    computeInternalRouteMock.mockRejectedValue(new Error('HTTP 500'))
    await act(async () => {
      await result.current.moveWaypoint(b.id, [47.15, 11.15])
    })
    await waitFor(() => {
      expect(result.current.calculationError).toMatchObject({ kind: 'routing', status: 'error', source: 'segment' })
    })
    expect(result.current.segments).toHaveLength(0)
  })

  it('keeps an existing line when recomputing it for a new profile fails', async () => {
    const route = makeTestRoute()
    const { result } = await renderReady()
    act(() => {
      result.current.loadRoute(route)
    })
    expect(result.current.segments).toHaveLength(1)
    const before = result.current.segments[0]

    computeInternalRouteMock.mockResolvedValue({ status: 'no_route', error: 'x' })
    const profile = result.current.profile
    if (profile.status !== 'ready') throw new Error('profile not ready')
    await act(async () => {
      await profile.setAndRecalculate({ profile: 'mtb', uphill_cost: 4 } as any)
    })
    expect(computeInternalRouteMock).toHaveBeenCalledTimes(1)

    // The waypoints did not move: the old line still ends on them.
    expect(result.current.calculationError).toMatchObject({ kind: 'routing', status: 'no_route' })
    expect(result.current.segments).toHaveLength(1)
    expect(result.current.segments[0]).toMatchObject({
      from_waypoint: before.from_waypoint,
      to_waypoint: before.to_waypoint,
      geometry: before.geometry,
    })
  })

  it('makeSegmentOffroad draws the failed segment offroad and clears the failure', async () => {
    computeInternalRouteMock.mockResolvedValue({ status: 'no_route', error: 'x' })
    const { result } = await renderReady()
    await addTwoWaypoints(result)
    const [a, b] = result.current.waypoints

    act(() => {
      result.current.makeSegmentOffroad({ from: a.id, to: b.id })
    })

    expect(result.current.calculationError).toBeNull()
    expect(result.current.segments).toHaveLength(1)
    expect(result.current.segments[0]).toMatchObject({
      from_waypoint: a.id,
      to_waypoint: b.id,
      mode: 'offroad',
      control_points: [a.latlng, b.latlng],
    })
    expect(result.current.segments[0].geometry?.coordinates.length).toBeGreaterThanOrEqual(2)
    expect(result.current.segments[0].distance_m).toBeGreaterThan(0)
  })

  it('makeSegmentOffroad ignores waypoints that are not neighbours', async () => {
    computeInternalRouteMock.mockResolvedValue({ status: 'no_route', error: 'x' })
    const { result } = await renderReady()
    await addTwoWaypoints(result)
    const [a, b] = result.current.waypoints

    act(() => {
      result.current.makeSegmentOffroad({ from: b.id, to: a.id })
    })
    expect(result.current.segments).toHaveLength(0)
    expect(result.current.calculationError).not.toBeNull()
  })

  it('removing a waypoint of the failed segment clears the failure', async () => {
    computeInternalRouteMock.mockResolvedValue({ status: 'no_route', error: 'x' })
    const { result } = await renderReady()
    await addTwoWaypoints(result)

    act(() => {
      result.current.removeWaypoint(result.current.waypoints[1].id)
    })
    expect(result.current.calculationError).toBeNull()
  })

  describe('lazy fill of a saved line', () => {
    const coords = [
      [12.0, 49.0, 500],
      [12.02, 49.01, 530],
      [12.04, 49.0, 510],
    ]
    const legacyRoute = () =>
      makeTestRoute({
        id: 'legacy-geojson-route',
        waypoints: [],
        segments: [],
        geometry_geojson: JSON.stringify({ type: 'LineString', coordinates: coords }),
        total_distance_m: 4321,
        route_schema_version: 1,
      })

    async function loadLegacy() {
      const hook = await renderReady()
      act(() => {
        hook.result.current.loadRoute(legacyRoute())
      })
      await waitFor(() => {
        expect(hook.result.current.lazyFillInProgress).toBe(false)
      })
      return hook
    }

    it.each(['no_route', 'timeout', 'error'] as const)('keeps the saved line and reports %s', async status => {
      computeInternalRouteMock.mockResolvedValueOnce({ status, error: 'x' })
      const { result } = await loadLegacy()

      const [a, b] = result.current.waypoints
      expect(result.current.segments).toHaveLength(1)
      expect(result.current.segments[0].geometry?.coordinates).toEqual(coords)
      expect(result.current.lazyFillPendingSave).toBe(false)
      expect(result.current.calculationError).toEqual<RouteCalculationError>({
        kind: 'routing',
        status,
        engine: 'badrouter',
        source: 'saved_route',
        fromWaypointId: a.id,
        toWaypointId: b.id,
        noDataWaypointIds: [],
        noDataPoints: [],
        segments: [{ fromWaypointId: a.id, toWaypointId: b.id, noDataWaypointIds: [], noDataPoints: [] }],
      })
    })

    it('maps no_data indices over from, sampled vias and to', async () => {
      // Request: from = 0, the one sampled via = 1, to = 2.
      computeInternalRouteMock.mockResolvedValueOnce({ status: 'no_data', error: 'x', waypoints: [1, 2] })
      const { result } = await loadLegacy()

      const [, b] = result.current.waypoints
      expect(result.current.segments[0].geometry?.coordinates).toEqual(coords)
      expect(result.current.calculationError).toMatchObject({
        status: 'no_data',
        source: 'saved_route',
        noDataWaypointIds: [b.id],
        noDataPoints: [
          [49.01, 12.02],
          [49.0, 12.04],
        ],
      })
    })

    it('reports a thrown request as a general error', async () => {
      computeInternalRouteMock.mockRejectedValueOnce(new Error('HTTP 502'))
      const { result } = await loadLegacy()

      expect(result.current.segments[0].geometry?.coordinates).toEqual(coords)
      expect(result.current.calculationError).toMatchObject({ status: 'error', source: 'saved_route' })
    })
  })
})
