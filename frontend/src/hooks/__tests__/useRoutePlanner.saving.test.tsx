import { describe, it, expect, beforeEach, vi } from 'vitest'
import { renderHook, waitFor, act } from '@testing-library/react'
import {
  useRoutePlanner,
  createCurrentStateFixture,
  okRoute,
  createPlannerFixture,
  getElevationAtVerticesChunkedMock,
  computeInternalRouteMock,
  addToastMock,
  makeProfileSeg,
  makeWpList,
  makeTestRoute,
} from './useRoutePlanner.test-support'
import type { PlannedRoute } from '@/api/routes'

describe('useRoutePlanner saving without an initial profile', () => {
  const { reset, wrapper } = createPlannerFixture()

  beforeEach(async () => {
    await reset()
  })

  it('forceMigrateAndSave saves a loaded pre-T0 route with schema version 1', async () => {
    const { updateRoute } = await import('@/api/routes')

    const { result } = renderHook(() => useRoutePlanner(), { wrapper })
    await waitFor(() => {
      expect(result.current.capabilities).not.toBeNull()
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
  const { reset, renderReady } = createCurrentStateFixture()

  beforeEach(reset)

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
      saving = result.current.profile.saveRouteAsync({})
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
  })

  it('cannot be saved while elevations are still to come', async () => {
    const { result } = await renderReady()
    const elevations: ((profile: unknown) => void)[] = []
    getElevationAtVerticesChunkedMock.mockImplementation(() => new Promise(resolve => elevations.push(resolve)))
    const profile = [
      { dist_m: 0, ele_m: 42 },
      { dist_m: 200, ele_m: 55 },
    ]
    const route = makeTestRoute({ segments: [makeProfileSeg('wp1', 'wp2', 200)] })
    act(() => result.current.loadRoute(route))
    expect(result.current.canSave).toBe(false)
    await act(async () => elevations[0](profile))
    expect(result.current.canSave).toBe(true)

    act(() => result.current.makeSegmentOffroad({ from: 'wp1', to: 'wp2' }))
    expect(result.current).toMatchObject({ isCalculating: false, canSave: false })
    await act(async () => elevations[1](profile))
    expect(result.current.canSave).toBe(true)
  })

  it.each(['arrives', 'fails'])('updates the elevations of an old route once the open leg %s', async outcome => {
    const { result } = await renderReady()
    const { updateRoute } = await import('@/api/routes')
    vi.mocked(updateRoute).mockClear()
    let answer!: (route: unknown) => void
    computeInternalRouteMock.mockReturnValueOnce(
      new Promise(resolve => {
        answer = resolve
      }),
    )
    await act(async () => result.current.loadRoute(makeTestRoute({ route_schema_version: 0 })))
    act(() => result.current.addWaypoint([47.2, 11.2]))
    let forced!: Promise<PlannedRoute | null>
    await act(async () => {
      forced = result.current.forceMigrateAndSave()
    })
    expect(updateRoute).not.toHaveBeenCalled()

    const line = okRoute([
      [11.1, 47.1],
      [11.2, 47.2],
    ])
    await act(async () => answer(outcome === 'arrives' ? line : { status: 'timeout' }))
    await act(async () => void (await forced))
    if (outcome === 'fails') {
      expect(updateRoute).not.toHaveBeenCalled()
      return
    }
    expect(updateRoute).toHaveBeenCalledTimes(1)
    const [, payload] = vi.mocked(updateRoute).mock.calls[0]
    expect(payload.segments).toHaveLength(2)
    expect(payload.segments![1].geometry?.coordinates).toEqual(line.features[0].geometry.coordinates)
  })

  it('does not save a gap when a leg fails while the elevations of an old route load', async () => {
    const { result } = await renderReady()
    const { updateRoute } = await import('@/api/routes')
    vi.mocked(updateRoute).mockClear()
    const elevations: (() => void)[] = []
    getElevationAtVerticesChunkedMock.mockImplementation(
      () => new Promise(resolve => elevations.push(() => resolve([{ dist_m: 0, ele_m: 42 }]))),
    )
    const route = makeTestRoute({ route_schema_version: 0, segments: [makeProfileSeg('wp1', 'wp2', 200)] })
    computeInternalRouteMock.mockResolvedValueOnce({ status: 'timeout' })
    let forced!: Promise<PlannedRoute | null>
    await act(async () => {
      result.current.loadRoute(route)
      result.current.addWaypoint([47.2, 11.2])
      forced = result.current.forceMigrateAndSave()
    })
    expect(result.current.calculationError).not.toBeNull()
    await act(async () => {
      for (const arrive of elevations) arrive()
      expect(await forced).toBeNull()
    })
    expect(updateRoute).not.toHaveBeenCalled()
    expect(result.current.routeSchemaVersion).toBe(0)
    expect(addToastMock).toHaveBeenCalledWith(
      expect.objectContaining({ type: 'error', message: 'Ein Abschnitt der Route konnte nicht berechnet werden.' }),
    )
  })

  it('does not save a gap when a leg that had failed before loses its line', async () => {
    const { result } = await renderReady()
    const { updateRoute } = await import('@/api/routes')
    vi.mocked(updateRoute).mockClear()
    const elevations: (() => void)[] = []
    getElevationAtVerticesChunkedMock.mockImplementation(
      () => new Promise(resolve => elevations.push(() => resolve([{ dist_m: 0, ele_m: 42 }]))),
    )
    const wps = makeWpList('wp1', 'wp2', 'wp3')
    const segments = [makeProfileSeg('wp1', 'wp2', 200), makeProfileSeg('wp2', 'wp3', 200)]
    computeInternalRouteMock.mockResolvedValue({ status: 'timeout' })
    await act(async () =>
      result.current.loadRoute(makeTestRoute({ waypoints: wps, segments, route_schema_version: 0 })),
    )
    await act(async () => void result.current.profile.setAndRecalculate({ profile: 'mtb' }))
    expect(result.current.calculationError).not.toBeNull()
    expect(result.current.segments).toHaveLength(2)

    let forced!: Promise<PlannedRoute | null>
    await act(async () => {
      forced = result.current.forceMigrateAndSave()
      result.current.moveWaypoint('wp3', [47.4, 11.4])
    })
    expect(result.current.segments).toHaveLength(1)
    await act(async () => {
      for (const arrive of elevations) arrive()
      expect(await forced).toBeNull()
    })
    expect(updateRoute).not.toHaveBeenCalled()
  })

  it('updates the elevations of an old route with a leg that had failed before', async () => {
    const { result } = await renderReady()
    const { updateRoute } = await import('@/api/routes')
    vi.mocked(updateRoute).mockClear()
    computeInternalRouteMock.mockResolvedValueOnce({ status: 'timeout' })
    await act(async () => {
      result.current.loadRoute(makeTestRoute({ route_schema_version: 0 }))
      result.current.addWaypoint([47.2, 11.2])
    })
    expect(result.current.calculationError).not.toBeNull()
    await act(async () => void (await result.current.forceMigrateAndSave()))
    expect(updateRoute).toHaveBeenCalledTimes(1)
  })

  it('updates a new route that is saved again before it exists', async () => {
    const { result } = await renderReady()
    const { createRoute, updateRoute } = await import('@/api/routes')
    vi.mocked(createRoute).mockClear()
    vi.mocked(updateRoute).mockClear()
    const draft = makeTestRoute()
    let finish!: () => void
    vi.mocked(createRoute).mockImplementationOnce(
      () =>
        new Promise(resolve => {
          finish = () => resolve({ ...draft, id: 'created', version: 1 })
        }),
    )
    let saving!: Promise<PlannedRoute[]>
    await act(async () => {
      result.current.loadRouteDraft(draft)
      saving = Promise.all([result.current.profile.saveRouteAsync({}), result.current.profile.saveRouteAsync({})])
    })
    expect(createRoute).toHaveBeenCalledTimes(1)
    await act(async () => {
      finish()
      await saving
    })
    expect(createRoute).toHaveBeenCalledTimes(1)
    expect(updateRoute).toHaveBeenCalledTimes(1)
    expect(updateRoute).toHaveBeenCalledWith('created', expect.anything())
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
      saving = result.current.profile.saveRouteAsync({})
    })
    await act(async () => finishLine())
    expect(result.current.lazyFillPendingSave).toBe(true)
    await act(async () => {
      finishSave()
      await saving
    })
    expect(result.current.lazyFillPendingSave).toBe(true)
    await act(async () => {
      await result.current.profile.saveRouteAsync({})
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
      saving = result.current.profile.saveRouteAsync({})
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
      await result.current.profile.saveRouteAsync({})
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
    const profile = result.current.profile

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

describe('conflict actions belong to the editing session that offered them', () => {
  const { reset, wrapper } = createCurrentStateFixture()
  beforeEach(reset)

  it.each(['pause', 'reopen', 'edit', 'current'])('checks the route and version before reload: %s', async action => {
    const { updateRoute } = await import('@/api/routes')
    const { getCachedETag, storeETagForPath, clearETagCache } = await import('@/api/client')
    const { result, rerender } = renderHook((paused: boolean) => useRoutePlanner(paused), {
      wrapper,
      initialProps: false,
    })
    await waitFor(() => expect(result.current.capabilities).not.toBeNull())
    const route = makeTestRoute({ version: 1 })
    const path = `/routes/${route.id}`
    storeETagForPath(path, '"1"')
    try {
      act(() => result.current.loadRoute(route))
      const conflict = { status: 412, serverETag: '"2"', json: { ...route, version: 2 } }
      vi.mocked(updateRoute).mockRejectedValueOnce(conflict)
      await act(async () => {
        await expect(result.current.profile.saveRouteAsync({})).rejects.toBe(conflict)
      })
      const reload = addToastMock.mock.calls.at(-1)![0].action.onClick
      if (action === 'pause') rerender(true)
      if (action === 'reopen') act(() => result.current.loadRoute(route))
      if (action === 'edit') act(() => result.current.addWaypoint([47.3, 11.3]))
      const { editSession, revision } = result.current
      await act(async () => reload())
      if (action === 'current') {
        expect(getCachedETag(path)).toBe('"2"')
        expect(result.current.loadedRoute?.version).toBe(2)
        return
      }
      expect(getCachedETag(path)).toBe('"1"')
      expect(result.current).toMatchObject({ editSession, revision, loadedRoute: { version: 1 } })
      if (action === 'pause') {
        rerender(false)
        act(() => reload())
        expect(getCachedETag(path)).toBe('"1"')
        expect(result.current.editSession).toBe(editSession)
      }
    } finally {
      clearETagCache()
    }
  })
})
