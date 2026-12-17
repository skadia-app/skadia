import { describe, it, expect, beforeEach, vi } from 'vitest'
import { renderHook, waitFor, act } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import {
  ToastProvider,
  useRoutePlanner,
  clearMigrationCache,
  getElevationAtVerticesChunkedMock,
  addToastMock,
  computeInternalRouteMock,
  makeTestRoute,
} from './useRoutePlanner.test-support'

// ── Reading the current state in actions ─────────────────────────────────────
//
// React runs a state updater at call time only while no other update of the
// component is queued. Actions that start a calculation must therefore not read
// the route from inside a state updater: called in the same batch as another
// update, the updater runs during the next render and the action sees nothing.

describe('useRoutePlanner reads the current state in actions', () => {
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
    computeInternalRouteMock.mockResolvedValue(
      okRoute([
        [11.0, 47.0],
        [11.1, 47.1],
      ]),
    )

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

  function readyProfile(result: { current: ReturnType<typeof useRoutePlanner> }) {
    const profile = result.current.profile
    if (profile.status !== 'ready') throw new Error('profile not ready')
    return profile
  }

  it.each(['recalculate', 'profile', 'engine'])(
    'keeps a new segment pending after %s with just one waypoint',
    async mode => {
      const { result } = await renderReady()
      if (mode === 'engine') {
        await act(async () => {
          await result.current.setRoutingEngine('brouter')
        })
      }
      await act(async () => {
        await result.current.addWaypoint([40, 10])
      })
      let finish!: () => void
      computeInternalRouteMock.mockReturnValueOnce(
        new Promise(resolve => {
          finish = () =>
            resolve(
              okRoute([
                [10, 40],
                [11, 41],
              ]),
            )
        }),
      )
      await act(async () => {
        const current = readyProfile(result)
        if (mode === 'recalculate') void current.recalculate()
        if (mode === 'profile') void current.setAndRecalculate({ profile: 'hiking' })
        if (mode === 'engine') void result.current.setRoutingEngine('badrouter')
        await result.current.addWaypoint([41, 11])
      })
      expect(computeInternalRouteMock).toHaveBeenCalledTimes(1)
      expect(result.current.isCalculating).toBe(true)
      expect(result.current.canSave).toBe(false)
      await act(async () => {
        finish()
      })
      expect(result.current.isCalculating).toBe(false)
    },
  )

  it('recalculate recomputes every segment of a loaded route', async () => {
    const route = makeTestRoute()
    const { result } = await renderReady()
    act(() => {
      result.current.loadRoute(route)
    })

    await act(async () => {
      await readyProfile(result).recalculate()
    })

    expect(computeInternalRouteMock).toHaveBeenCalledTimes(1)
    expect(computeInternalRouteMock).toHaveBeenCalledWith(
      route.waypoints[0].latlng,
      route.waypoints[1].latlng,
      expect.objectContaining({ profile: 'hiking' }),
    )
    expect(result.current.isCalculating).toBe(false)
  })

  it('recalculate in the same batch as loading a route computes the loaded route', async () => {
    const route = makeTestRoute()
    const { result } = await renderReady()
    const profile = readyProfile(result)

    await act(async () => {
      result.current.loadRoute(route)
      await profile.recalculate()
    })

    expect(computeInternalRouteMock).toHaveBeenCalledTimes(1)
    expect(computeInternalRouteMock).toHaveBeenCalledWith(
      route.waypoints[0].latlng,
      route.waypoints[1].latlng,
      expect.objectContaining({ profile: 'hiking' }),
    )
    expect(result.current.isCalculating).toBe(false)
  })

  it('keeps an existing line when recalculating it fails', async () => {
    const route = makeTestRoute()
    const { result } = await renderReady()
    act(() => {
      result.current.loadRoute(route)
    })
    const before = result.current.segments[0]

    computeInternalRouteMock.mockResolvedValue({ status: 'no_route', error: 'x' })
    await act(async () => {
      await readyProfile(result).recalculate()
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

  it('setAndRecalculate in the same batch as loading a route computes the loaded route', async () => {
    const route = makeTestRoute()
    const { result } = await renderReady()
    const profile = readyProfile(result)

    await act(async () => {
      result.current.loadRoute(route)
      await profile.setAndRecalculate({ profile: 'mtb', uphill_cost: 4 } as any)
    })

    expect(computeInternalRouteMock).toHaveBeenCalledTimes(1)
    expect(computeInternalRouteMock).toHaveBeenCalledWith(
      route.waypoints[0].latlng,
      route.waypoints[1].latlng,
      expect.objectContaining({ profile: 'mtb' }),
    )
  })

  it('toggleOffroad back to routed in the same batch as loading a route computes the segment', async () => {
    const route = makeTestRoute({
      segments: [
        {
          from_waypoint: 'wp1',
          to_waypoint: 'wp2',
          mode: 'offroad',
          geometry: {
            type: 'LineString',
            coordinates: [
              [11.0, 47.0],
              [11.1, 47.1],
            ],
          },
          control_points: [
            [47.0, 11.0],
            [47.1, 11.1],
          ],
          smooth: false,
          distance_m: 14000,
          elevation_gain: 0,
          elevation_loss: 0,
        },
      ],
    })
    const { result } = await renderReady()

    await act(async () => {
      result.current.loadRoute(route)
      result.current.toggleOffroad({ from: 'wp1', to: 'wp2' })
    })

    await waitFor(() => {
      expect(computeInternalRouteMock).toHaveBeenCalledTimes(1)
    })
    await waitFor(() => {
      expect(result.current.isCalculating).toBe(false)
    })
    expect(result.current.segments[0].mode).toBe('routed')
  })

  it('routes waypoints set before the profile defaults arrive once they arrive', async () => {
    let resolveMount!: (v: any) => void
    const { getProfileDefaults: fetchProfileDefaults } = await import('@/api/routes')
    vi.mocked(fetchProfileDefaults).mockImplementationOnce(
      () =>
        new Promise<any>(r => {
          resolveMount = r
        }),
    )

    const { result } = renderHook(() => useRoutePlanner(), { wrapper })
    await waitFor(() => {
      expect(vi.mocked(fetchProfileDefaults)).toHaveBeenCalled()
    })
    expect(result.current.profile.status).toBe('loading')

    await act(async () => {
      await result.current.addWaypoint([47.0, 11.0])
    })
    await act(async () => {
      await result.current.addWaypoint([47.1, 11.1])
    })
    expect(computeInternalRouteMock).not.toHaveBeenCalled()

    await act(async () => {
      resolveMount({ profile: 'hiking', uphill_cost: 7 })
    })

    await waitFor(() => {
      expect(computeInternalRouteMock).toHaveBeenCalledTimes(1)
    })
    await waitFor(() => {
      expect(result.current.segments).toHaveLength(1)
      expect(result.current.isCalculating).toBe(false)
    })
  })

  it('discards late profile defaults when the same draft object is reloaded with new segments', async () => {
    const { result } = await renderReady()
    const { getProfileDefaults: fetchDefaults } = await import('@/api/routes')
    const { getProfileDefaults, cacheServerDefaults } = await import('@/lib/routingProfiles')
    const response = { ...(await fetchDefaults('mtb')), profile: 'mtb' }
    let finish!: () => void
    vi.mocked(fetchDefaults).mockReturnValueOnce(
      new Promise(resolve => {
        finish = () => resolve(response)
      }),
    )
    vi.mocked(getProfileDefaults)
      .mockReturnValueOnce(null)
      .mockImplementation(profile => ({ profile }))
    const draft = makeTestRoute({ profile: 'mtb' })
    const newSegments = makeTestRoute().segments

    await act(async () => {
      result.current.loadRouteDraft(draft)
      draft.profile = 'road'
      draft.segments = newSegments
      result.current.loadRouteDraft(draft)
      finish()
    })

    expect(cacheServerDefaults).toHaveBeenCalledWith('mtb', response)
    expect(readyProfile(result).name).toBe('road')
    expect(result.current.segments).toBe(newSegments)
    expect(result.current.editingRouteId).toBeNull()
    expect(result.current.routeSchemaVersion).toBeNull()
    expect(computeInternalRouteMock).not.toHaveBeenCalled()
  })

  it('keeps saved geometry on engine switches until the target profile changes', async () => {
    const routes = await import('@/api/routes')
    const route = makeTestRoute({ route_schema_version: 1, routing_engine: 'badrouter' })
    route.segments[0].elevation_profile = [{ dist_m: 0, ele_m: 100 }]
    const { result } = await renderReady()
    const compute = vi.spyOn(routes, 'computeRoute').mockResolvedValue({
      type: 'FeatureCollection',
      features: [{ type: 'Feature', geometry: route.segments[0].geometry!, properties: { 'track-length': 450 } }],
    })
    try {
      await act(async () => {
        result.current.loadRoute(route)
        await result.current.setRoutingEngine('brouter')
        await result.current.setRoutingEngine('badrouter')
        await result.current.setBrouterProfile('cycling')
      })
      expect(result.current.segments).toBe(route.segments)
      expect(compute).not.toHaveBeenCalled()
      expect(computeInternalRouteMock).not.toHaveBeenCalled()

      await act(async () => {
        await result.current.setRoutingEngine('brouter')
      })
      expect(compute).toHaveBeenCalledExactlyOnceWith(
        route.waypoints.map(w => w.latlng),
        'cycling',
      )
      expect(result.current.totals.distance_m).toBe(450)
    } finally {
      compute.mockRestore()
    }
  })
})
