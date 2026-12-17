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
  makeProfileSeg,
  makeWpList,
  makeTestRoute,
} from './useRoutePlanner.test-support'
import type { PlannedRoute } from '@/api/routes'

describe('useRoutePlanner saving without an initial profile', () => {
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

  it('forceMigrateAndSave saves a loaded pre-T0 route with schema version 1', async () => {
    const { getProfileDefaults } = await import('@/lib/routingProfiles')
    vi.mocked(getProfileDefaults).mockReturnValue({ profile: 'hiking', uphill_cost: 7 } as any)
    const { updateRoute } = await import('@/api/routes')

    const { result } = renderHook(() => useRoutePlanner(), { wrapper })
    await waitFor(() => {
      expect(result.current.profile.status).toBe('ready')
    })

    const route: PlannedRoute = {
      id: 'route-pre-t0',
      name: 'Alte Route',
      profile: 'hiking',
      sport_type: 'hiking',
      waypoints: [
        { id: 'a', latlng: [47, 11] as [number, number], type: 'start' as const },
        { id: 'b', latlng: [47.1, 11.1] as [number, number], type: 'end' as const },
      ],
      segments: [
        {
          from_waypoint: 'a',
          to_waypoint: 'b',
          mode: 'routed' as const,
          geometry: {
            type: 'LineString' as const,
            coordinates: [
              [11, 47],
              [11.1, 47.1],
            ],
          },
          control_points: [],
          smooth: true,
          distance_m: 100,
          elevation_gain: 10,
          elevation_loss: 0,
          elevation_profile: [
            { dist_m: 0, ele_m: 100 },
            { dist_m: 100, ele_m: 110 },
          ],
        },
      ],
      elevation_profile: [
        { dist_m: 0, ele_m: 100 },
        { dist_m: 100, ele_m: 110 },
      ],
      time_override: false,
      auto_tag: false,
      route_schema_version: 0,
      photos: [],
      tags: [],
      created_at: '2026-04-27T00:00:00Z',
      updated_at: '2026-04-27T00:00:00Z',
    }

    act(() => {
      result.current.loadRoute(route)
    })
    expect(result.current.routeSchemaVersion).toBe(0)

    await act(async () => {
      await result.current.forceMigrateAndSave()
    })

    expect(updateRoute).toHaveBeenCalledWith(
      'route-pre-t0',
      expect.objectContaining({
        route_schema_version: 1,
      }),
    )
    await waitFor(() => {
      expect(result.current.routeSchemaVersion).toBe(1)
    })
  })
})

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

  it.each(['clear', 'new draft'])('ignores a late create response after %s', async action => {
    const { result } = await renderReady()
    const { createRoute } = await import('@/api/routes')
    const draft = makeTestRoute()
    let finish!: () => void
    vi.mocked(createRoute).mockImplementationOnce(
      () =>
        new Promise(resolve => {
          finish = () => resolve({ ...draft, id: 'created', version: 1 })
        }),
    )
    let saving!: Promise<PlannedRoute>
    await act(async () => {
      result.current.loadRouteDraft(draft)
      saving = readyProfile(result).saveRouteAsync({})
    })
    act(() => {
      if (action === 'clear') result.current.clear()
      else result.current.loadRouteDraft(makeTestRoute({ id: 'next' }))
    })
    await act(async () => {
      finish()
      await saving
    })
    expect(result.current.editingRouteId).toBeNull()
    expect(result.current.editingRouteVersion).toBeNull()
  })

  it('abandons a forced migration when the same object is loaded again', async () => {
    const { result } = await renderReady()
    const { updateRoute } = await import('@/api/routes')
    vi.mocked(updateRoute).mockClear()
    const route = makeTestRoute({ segments: [makeProfileSeg('wp1', 'wp2', 200)] })
    const finish: (() => void)[] = []
    const sample = () =>
      new Promise(resolve => {
        finish.push(() =>
          resolve([
            { dist_m: 0, ele_m: 42 },
            { dist_m: 200, ele_m: 55 },
          ]),
        )
      })
    getElevationAtVerticesChunkedMock
      .mockImplementationOnce(sample)
      .mockImplementationOnce(sample)
      .mockImplementationOnce(sample)
    let forced!: Promise<PlannedRoute | null>
    act(() => {
      result.current.loadRoute(route)
      forced = result.current.forceMigrateAndSave()
      result.current.loadRoute(route)
    })
    expect(finish).toHaveLength(3)
    await act(async () => {
      finish[0]()
      finish[1]()
      expect(await forced).toBeNull()
    })
    expect(updateRoute).not.toHaveBeenCalled()
    expect(result.current.lazyFillInProgress).toBe(true)
    await act(async () => finish[2]())
    expect(result.current.lazyFillInProgress).toBe(false)
    expect(result.current.segments[0].elevation_profile?.[1].ele_m).toBe(55)
  })

  it('keeps the save hint when a line is rebuilt while the original is being saved', async () => {
    const { result } = await renderReady()
    const { updateRoute } = await import('@/api/routes')
    const route = makeTestRoute()
    let finishSave!: () => void
    let finishLine!: () => void
    vi.mocked(updateRoute).mockImplementationOnce(
      () =>
        new Promise(resolve => {
          finishSave = () => resolve(route)
        }),
    )
    computeInternalRouteMock.mockReturnValueOnce(
      new Promise(resolve => {
        finishLine = () =>
          resolve(
            okRoute([
              [10, 40],
              [11, 41],
            ]),
          )
      }),
    )
    let saving!: Promise<PlannedRoute>
    await act(async () => {
      result.current.loadRoute({ ...route, segments: [], geometry_geojson: JSON.stringify(route.segments[0].geometry) })
      saving = readyProfile(result).saveRouteAsync({})
    })
    await act(async () => finishLine())
    expect(result.current.lazyFillPendingSave).toBe(true)
    await act(async () => {
      finishSave()
      await saving
    })
    expect(result.current.lazyFillPendingSave).toBe(true)
    await act(async () => {
      await readyProfile(result).saveRouteAsync({})
    })
    expect(result.current.lazyFillPendingSave).toBe(false)
  })

  it('keeps a reloaded line pending when an earlier save of the same route finishes', async () => {
    const { result } = await renderReady()
    const { updateRoute } = await import('@/api/routes')
    const route = makeTestRoute()
    let finishSave!: () => void
    let finishLine!: () => void
    vi.mocked(updateRoute).mockImplementationOnce(
      () =>
        new Promise(resolve => {
          finishSave = () => resolve(route)
        }),
    )
    const coords = [
      [10, 40],
      [11, 41],
    ]
    computeInternalRouteMock.mockReturnValueOnce(
      new Promise(resolve => {
        finishLine = () => resolve(okRoute(coords))
      }),
    )

    let saving!: Promise<PlannedRoute>
    await act(async () => {
      result.current.loadRoute(route)
      saving = readyProfile(result).saveRouteAsync({})
    })
    act(() => {
      result.current.loadRoute({ ...route, segments: [], geometry_geojson: JSON.stringify(route.segments[0].geometry) })
    })
    await act(async () => {
      finishSave()
      await saving
    })
    expect(result.current.lazyFillInProgress).toBe(true)
    await act(async () => finishLine())
    expect(result.current.lazyFillInProgress).toBe(false)
    expect(result.current.segments[0].geometry?.coordinates).toEqual(coords)
    expect(result.current.lazyFillPendingSave).toBe(true)
  })

  it.each(['migration', 'saved line'])('keeps the newer load pending after a late %s result', async source => {
    const { result } = await renderReady()
    const first = makeTestRoute({ id: 'first', segments: [makeProfileSeg('wp1', 'wp2', 100)] })
    const second = makeTestRoute({ id: 'second', segments: [makeProfileSeg('wp1', 'wp2', 200)] })
    let finishFirst!: () => void
    let finishSecond!: () => void
    if (source === 'saved line') {
      first.geometry_geojson = JSON.stringify(first.segments[0].geometry)
      first.segments = []
      computeInternalRouteMock.mockReturnValueOnce(
        new Promise(resolve => {
          finishFirst = () =>
            resolve(
              okRoute([
                [10, 40],
                [11, 41],
              ]),
            )
        }),
      )
    } else {
      getElevationAtVerticesChunkedMock.mockReturnValueOnce(
        new Promise(resolve => {
          finishFirst = () => resolve([])
        }),
      )
    }
    const profile = [
      { dist_m: 0, ele_m: 42 },
      { dist_m: 200, ele_m: 55 },
    ]
    getElevationAtVerticesChunkedMock.mockReturnValueOnce(
      new Promise(resolve => {
        finishSecond = () => resolve(profile)
      }),
    )

    act(() => {
      result.current.loadRoute(first)
      result.current.loadRoute(second)
    })
    expect(result.current.lazyFillInProgress).toBe(true)
    await act(async () => finishFirst())
    expect(result.current.editingRouteId).toBe(second.id)
    expect(result.current.segments).toBe(second.segments)
    expect(result.current.lazyFillInProgress).toBe(true)

    await act(async () => finishSecond())
    expect(result.current.lazyFillInProgress).toBe(false)
    expect(result.current.segments[0].elevation_profile).toEqual(profile)
  })

  it('orders geometry for saving and drops duplicate junctions only in the stats index', async () => {
    const { updateRoute } = await import('@/api/routes')
    vi.mocked(updateRoute).mockClear()
    const first = makeProfileSeg('a', 'b', 100, [{ dist_m: 0, ele_m: 1 }])
    const second = makeProfileSeg('b', 'c', 200, [{ dist_m: 0, ele_m: 2 }])
    const [a, b, c] = [
      [10, 40],
      [11, 41],
      [12, 42],
    ]
    first.geometry = { type: 'LineString', coordinates: [a, b] }
    second.geometry = { type: 'LineString', coordinates: [b, c] }
    first.total_distance_m = 120
    const route = makeTestRoute({
      route_schema_version: 1,
      waypoints: makeWpList('a', 'b', 'c'),
      segments: [second, first],
      enrichment: { enrichment_version: 1, forest_pct: 0.5 },
    })
    const { result } = await renderReady()
    await act(async () => {
      result.current.loadRoute(route)
      await readyProfile(result).saveRouteAsync({})
    })

    expect(result.current.routeStats?.coordinates).toEqual([a, b, c])
    const payload = vi.mocked(updateRoute).mock.calls[0][1]
    expect(JSON.parse(payload.geometry_geojson!)).toEqual({ type: 'LineString', coordinates: [a, b, b, c] })
    expect(payload.total_distance_m).toBe(320)
    expect(payload.enrichment).toMatchObject({ enrichment_version: 1, forest_pct: 0.5 })
    expect(payload.enrichment).not.toHaveProperty('coordinates')
    expect(route.segments).toEqual([second, first])
  })

  it('saving in the same batch as loading a route saves the loaded route', async () => {
    const { updateRoute } = await import('@/api/routes')
    vi.mocked(updateRoute).mockClear()
    const route = makeTestRoute()
    const { result } = await renderReady()
    const profile = readyProfile(result)

    await act(async () => {
      result.current.loadRoute(route)
      await profile.saveRouteAsync({})
    })

    expect(updateRoute).toHaveBeenCalledTimes(1)
    expect(updateRoute).toHaveBeenCalledWith(
      route.id,
      expect.objectContaining({
        waypoints: route.waypoints,
        segments: route.segments,
        total_distance_m: 12000,
        total_elevation_gain: 200,
      }),
    )
  })

  it('forceMigrateAndSave in the same batch as loading a route migrates and saves the loaded route', async () => {
    const { updateRoute } = await import('@/api/routes')
    vi.mocked(updateRoute).mockClear()
    const route = makeTestRoute({ route_schema_version: 0 })
    const { result } = await renderReady()

    await act(async () => {
      result.current.loadRoute(route)
      await result.current.forceMigrateAndSave()
    })

    expect(updateRoute).toHaveBeenCalledTimes(1)
    const payload = vi.mocked(updateRoute).mock.calls[0][1]
    expect(payload.route_schema_version).toBe(1)
    expect(payload.waypoints).toEqual(route.waypoints)
    expect(payload.segments).toHaveLength(1)
    expect(payload.segments?.[0].elevation_profile?.length ?? 0).toBeGreaterThanOrEqual(2)
  })

  it('applies the elevation migration of a pre-T0 route also when it comes from the session cache', async () => {
    const route = makeTestRoute()
    const { result } = await renderReady()

    act(() => {
      result.current.loadRoute(route)
    })
    await waitFor(() => {
      expect(result.current.lazyFillInProgress).toBe(false)
    })
    expect(result.current.segments[0].elevation_profile?.length ?? 0).toBeGreaterThanOrEqual(2)

    // Loading it again takes the migration from the session cache, so the
    // result arrives before React renders the load.
    act(() => {
      result.current.loadRoute(makeTestRoute({ id: 'other-route' }))
    })
    await waitFor(() => {
      expect(result.current.lazyFillInProgress).toBe(false)
    })
    // Outside act: React renders in a later task, as in the browser.
    result.current.loadRoute(route)
    await waitFor(() => {
      expect(result.current.editingRouteId).toBe(route.id)
      expect(result.current.lazyFillInProgress).toBe(false)
    })
    expect(result.current.segments[0].elevation_profile?.length ?? 0).toBeGreaterThanOrEqual(2)
  })
})
