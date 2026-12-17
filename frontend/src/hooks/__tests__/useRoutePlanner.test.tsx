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

// ── P6 null-initial-state + profile lifecycle tests ───────────────────────────
// Migrated from the flat hooks/useRoutePlanner.test.tsx (P6 block).

describe('useRoutePlanner (P6 null-initial-state)', () => {
  let qc: QueryClient

  beforeEach(async () => {
    qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    addToastMock.mockClear()
    localStorage.removeItem('skadia-routing-profile')

    const { getProfileDefaults, cacheServerDefaults } = await import('@/lib/routingProfiles')
    vi.mocked(getProfileDefaults).mockReturnValue(null)
    vi.mocked(cacheServerDefaults).mockReset()

    const { getProfileDefaults: fetchProfileDefaults } = await import('@/api/routes')
    // Loading a route can leave a one-shot mount response unconsumed.
    vi.mocked(fetchProfileDefaults).mockReset()
    vi.mocked(fetchProfileDefaults).mockResolvedValue({
      profile: 'hiking',
      uphill_cost: 7,
    } as any)
  })

  const wrapper = ({ children }: { children: React.ReactNode }) => (
    <ToastProvider>
      <QueryClientProvider client={qc}>{children}</QueryClientProvider>
    </ToastProvider>
  )

  it('starts with profile.status === loading before server fetch', () => {
    const { result } = renderHook(() => useRoutePlanner(), { wrapper })
    expect(result.current.profile.status).toBe('loading')
  })

  it('populates profile to ready after server fetch resolves', async () => {
    const { getProfileDefaults } = await import('@/lib/routingProfiles')
    const hikingProfile = { profile: 'hiking', uphill_cost: 7 } as any
    vi.mocked(getProfileDefaults).mockReturnValue(hikingProfile)

    const { result } = renderHook(() => useRoutePlanner(), { wrapper })
    await waitFor(() => {
      expect(result.current.profile.status).toBe('ready')
    })
    if (result.current.profile.status === 'ready') {
      expect(result.current.profile.name).toBe('hiking')
    }
  })

  it('shows error toast when mount-fetch fails; profile.status stays loading', async () => {
    const { getProfileDefaults: fetchProfileDefaults } = await import('@/api/routes')
    vi.mocked(fetchProfileDefaults).mockRejectedValueOnce(new Error('network'))

    const { result } = renderHook(() => useRoutePlanner(), { wrapper })

    await waitFor(() => {
      expect(addToastMock).toHaveBeenCalledWith(
        expect.objectContaining({
          type: 'error',
          title: expect.stringContaining('Profil-Defaults'),
        }),
      )
    })
    expect(result.current.profile.status).toBe('loading')
  })

  it('addWaypoint before mount-fetch resolves does not crash (profile still loading)', async () => {
    let resolveMount: (v: any) => void
    const mountPromise = new Promise<any>(r => {
      resolveMount = r
    })
    const { getProfileDefaults: fetchProfileDefaults } = await import('@/api/routes')
    vi.mocked(fetchProfileDefaults).mockImplementationOnce(() => mountPromise)

    const { result } = renderHook(() => useRoutePlanner(), { wrapper })
    expect(result.current.profile.status).toBe('loading')

    await act(async () => {
      await result.current.addWaypoint([47.0, 11.0])
    })

    expect(result.current.waypoints.length).toBeGreaterThan(0)

    await act(async () => {
      resolveMount({ profile: 'hiking', uphill_cost: 7 })
      await new Promise(r => setTimeout(r, 0))
    })
  })

  it('Profilwechsel behaelt geladene Route sichtbar waehrend Neuberechnung laeuft', async () => {
    const { getProfileDefaults } = await import('@/lib/routingProfiles')
    vi.mocked(getProfileDefaults).mockReturnValue({ profile: 'hiking', uphill_cost: 7 } as any)

    let resolveRoute!: (value: GeoJSON.FeatureCollection) => void
    computeInternalRouteMock.mockImplementationOnce(
      () =>
        new Promise(resolve => {
          resolveRoute = resolve
        }),
    )

    const route = makeTestRoute()
    const { result } = renderHook(() => useRoutePlanner(), { wrapper })

    await waitFor(() => {
      expect(result.current.profile.status).toBe('ready')
    })

    act(() => {
      result.current.loadRoute(route)
    })
    expect(result.current.segments).toHaveLength(1)

    const readyProfile = result.current.profile
    if (readyProfile.status !== 'ready') {
      throw new Error('profile defaults not ready')
    }
    await act(async () => {
      void readyProfile.setAndRecalculate({ profile: 'mtb', uphill_cost: 4 } as any)
    })

    expect(result.current.isCalculating).toBe(true)
    expect(result.current.segments).toHaveLength(1)
    expect(result.current.segments[0].geometry?.coordinates).toEqual(route.segments[0].geometry?.coordinates)

    await act(async () => {
      resolveRoute({
        type: 'FeatureCollection',
        features: [
          {
            type: 'Feature',
            geometry: {
              type: 'LineString',
              coordinates: [
                [11, 47, 500],
                [11.2, 47.2, 520],
              ],
            },
            properties: { distance_m: 5000, ascent_m: 100, descent_m: 20 },
          },
        ],
      })
    })

    await waitFor(() => {
      expect(result.current.isCalculating).toBe(false)
    })
    expect(result.current.segments).toHaveLength(1)
    expect(result.current.segments[0].distance_m).toBe(5000)
  })

  it('mount-fetch does not overwrite profileConfig set by loadRoute', async () => {
    let resolveMountFetch!: (v: any) => void
    const mountFetchPromise = new Promise<any>(r => {
      resolveMountFetch = r
    })

    const { getProfileDefaults: fetchProfileDefaults } = await import('@/api/routes')
    vi.mocked(fetchProfileDefaults).mockReturnValueOnce(mountFetchPromise)

    const mtbProfileConfig = { profile: 'mtb', uphill_cost: 5 } as any
    const { getProfileDefaults } = await import('@/lib/routingProfiles')
    vi.mocked(getProfileDefaults).mockImplementation((name: string) => {
      if (name === 'mtb') return mtbProfileConfig
      return null
    })

    const { result } = renderHook(() => useRoutePlanner(), { wrapper })
    expect(result.current.profile.status).toBe('loading')

    act(() => {
      result.current.loadRoute({
        id: 'route-1',
        profile: 'mtb',
        sport_type: 'mountain_biking',
        waypoints: [],
        segments: [],
        total_distance_m: 0,
        total_elevation_gain: 0,
        total_elevation_loss: 0,
        name: 'Test Route',
        created_at: '',
        updated_at: '',
      } as any)
    })

    expect(result.current.profile.status).toBe('ready')
    if (result.current.profile.status === 'ready') {
      expect(result.current.profile.name).toBe('mtb')
    }

    await act(async () => {
      resolveMountFetch({ profile: 'hiking', uphill_cost: 7 })
      await new Promise(r => setTimeout(r, 0))
    })

    expect(result.current.profile.status).toBe('ready')
    if (result.current.profile.status === 'ready') {
      expect(result.current.profile.name).toBe('mtb')
    }
  })

  it('skips profile-defaults hydration, suppresses error toast, and keeps BRouter planning/saving operational when badrouter is unavailable', async () => {
    const routesMod = await import('@/api/routes')
    const { getCapabilities, getProfileDefaults: fetchProfileDefaults } = routesMod
    vi.mocked(fetchProfileDefaults).mockClear()
    const computeRouteSpy = vi.spyOn(routesMod, 'computeRoute').mockResolvedValue({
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
          properties: { distance_m: 1200, elevation_gain: 50, elevation_loss: 20 },
        },
      ],
    } as any)
    const createRouteSpy = vi.spyOn(routesMod, 'createRoute').mockResolvedValue({
      id: 'brouter-saved-1',
      name: 'BRouter Route',
      profile: 'hiking',
      sport_type: 'hiking',
      waypoints: [],
      segments: [],
      routing_engine: 'brouter',
      created_at: '',
      updated_at: '',
    } as any)
    vi.mocked(getCapabilities).mockResolvedValueOnce({
      routing: true,
      brouter: true,
      badrouter: false,
      offline_map: false,
      surface_enrichment: false,
      dem_correction: false,
      isochrone: false,
      route_suggestion: false,
      ml_service: false,
      import_path_enabled: false,
      features: {
        routing: { configured: true, available: true },
        brouter: { configured: true, available: true },
        badrouter: { configured: true, available: false, reason: 'missing_artifacts' },
        route_suggestion: { configured: true, available: false, reason: 'missing_artifacts' },
      },
    } as any)

    try {
      const { result } = renderHook(() => useRoutePlanner(), { wrapper })

      await waitFor(() => {
        expect(result.current.routingEngine).toBe('brouter')
        expect(result.current.profile.status).toBe('ready')
      })

      // BRouter waypoint planning + saving must work without BadRouter profile defaults.
      await act(async () => {
        result.current.addWaypoint([47.0, 11.0])
        result.current.addWaypoint([47.1, 11.1])
      })
      await waitFor(() => {
        expect(computeRouteSpy).toHaveBeenCalled()
        expect(result.current.segments).toHaveLength(1)
      })

      const readyProfile = result.current.profile
      expect(readyProfile.status).toBe('ready')
      if (readyProfile.status === 'ready') {
        await act(async () => {
          await readyProfile.saveRouteAsync({ name: 'BRouter Route' })
        })
      }
      expect(createRouteSpy).toHaveBeenCalledWith(
        expect.objectContaining({
          name: 'BRouter Route',
          routing_engine: 'brouter',
        }),
      )

      // Also verify loadRoute and loadRouteDraft preserve loaded profile name and skip BadRouter fetch.
      act(() => {
        result.current.loadRoute({
          id: 'route-core-1',
          profile: 'mtb',
          sport_type: 'mountain_biking',
          waypoints: [],
          segments: [],
          total_distance_m: 0,
          total_elevation_gain: 0,
          total_elevation_loss: 0,
          name: 'Core Route',
          created_at: '',
          updated_at: '',
        } as any)
      })
      expect(result.current.profile.status).toBe('ready')
      if (result.current.profile.status === 'ready') {
        expect(result.current.profile.name).toBe('mtb')
      }

      act(() => {
        result.current.loadRouteDraft({
          id: 'route-core-2',
          profile: 'road',
          sport_type: 'cycling',
          waypoints: [],
          segments: [],
          total_distance_m: 0,
          total_elevation_gain: 0,
          total_elevation_loss: 0,
          name: 'Core Draft Route',
          created_at: '',
          updated_at: '',
        } as any)
      })
      if (result.current.profile.status === 'ready') {
        expect(result.current.profile.name).toBe('road')
      }

      expect(fetchProfileDefaults).not.toHaveBeenCalled()
      expect(addToastMock).not.toHaveBeenCalled()
    } finally {
      computeRouteSpy.mockRestore()
      createRouteSpy.mockRestore()
    }
  })

  it('does not overwrite loaded route profile or trigger recalculateAll when badrouter transitions false -> true', async () => {
    const { getCapabilities, getProfileDefaults: fetchProfileDefaults } = await import('@/api/routes')
    localStorage.setItem('skadia-routing-profile', 'hiking')
    vi.mocked(fetchProfileDefaults).mockClear()
    computeInternalRouteMock.mockClear()
    vi.mocked(getCapabilities)
      .mockResolvedValueOnce({
        routing: true,
        brouter: true,
        badrouter: false,
        features: {
          routing: { configured: true, available: true },
          brouter: { configured: true, available: true },
          badrouter: { configured: true, available: false, reason: 'missing_artifacts' },
        },
      } as any)
      .mockResolvedValueOnce({
        routing: true,
        brouter: true,
        badrouter: true,
        features: {
          routing: { configured: true, available: true },
          brouter: { configured: true, available: true },
          badrouter: { configured: true, available: true },
        },
      } as any)

    const { result } = renderHook(() => useRoutePlanner(), { wrapper })

    await waitFor(() => {
      expect(result.current.routingEngine).toBe('brouter')
    })

    act(() => {
      result.current.loadRoute({
        id: 'route-mtb-saved',
        profile: 'mtb',
        sport_type: 'mountain_biking',
        routing_engine: 'badrouter',
        waypoints: [
          { id: 'w1', latlng: [47.0, 11.0], type: 'start' },
          { id: 'w2', latlng: [47.1, 11.1], type: 'end' },
        ],
        segments: [
          {
            from_waypoint: 'w1',
            to_waypoint: 'w2',
            mode: 'routed',
            geometry: {
              type: 'LineString',
              coordinates: [
                [11.0, 47.0],
                [11.1, 47.1],
              ],
            },
            control_points: [],
            smooth: true,
            distance_m: 1500,
            elevation_gain: 80,
            elevation_loss: 20,
          },
        ],
        total_distance_m: 1500,
        total_elevation_gain: 80,
        total_elevation_loss: 20,
        name: 'Saved MTB Route',
        created_at: '',
        updated_at: '',
      } as any)
    })

    // Simulate capabilities refetch transitioning badrouter false -> true
    await act(async () => {
      await qc.invalidateQueries({ queryKey: ['capabilities'] })
    })

    await waitFor(() => {
      expect(getCapabilities).toHaveBeenCalledTimes(2)
    })

    expect(result.current.profile.status).toBe('ready')
    if (result.current.profile.status === 'ready') {
      expect(result.current.profile.name).toBe('mtb')
    }
    expect(fetchProfileDefaults).not.toHaveBeenCalled()
    expect(computeInternalRouteMock).not.toHaveBeenCalled()
  })

  it('treats 503 feature_unavailable from profile-defaults gracefully without error toast or clearing stored profile', async () => {
    const { ApiError } = await import('@/api/client')
    const { getProfileDefaults: fetchProfileDefaults } = await import('@/api/routes')
    localStorage.setItem('skadia-routing-profile', 'mtb')
    vi.mocked(fetchProfileDefaults).mockClear()
    const unavailableErr = new ApiError(503, '{"code":"feature_unavailable"}', {
      status: 503,
      code: 'feature_unavailable',
      detail: 'feature badrouter is unavailable: missing_artifacts',
    })
    vi.mocked(fetchProfileDefaults).mockRejectedValueOnce(unavailableErr).mockRejectedValueOnce(unavailableErr)

    try {
      const { result } = renderHook(() => useRoutePlanner(), { wrapper })

      await waitFor(() => {
        expect(fetchProfileDefaults).toHaveBeenCalledWith('mtb')
        expect(result.current.profile.status).toBe('ready')
      })

      act(() => {
        result.current.loadRoute({
          id: 'route-503-race',
          profile: 'hiking',
          sport_type: 'hiking',
          waypoints: [],
          segments: [],
          total_distance_m: 0,
          total_elevation_gain: 0,
          total_elevation_loss: 0,
          name: 'Race Route',
          created_at: '',
          updated_at: '',
        } as any)
      })

      await waitFor(() => {
        expect(fetchProfileDefaults).toHaveBeenCalledWith('hiking')
      })

      expect(addToastMock).not.toHaveBeenCalled()
      expect(localStorage.getItem('skadia-routing-profile')).toBe('mtb')
    } finally {
      localStorage.removeItem('skadia-routing-profile')
      vi.mocked(fetchProfileDefaults).mockResolvedValue({
        profile: 'hiking',
        uphill_cost: 7,
      } as any)
    }
  })
})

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
