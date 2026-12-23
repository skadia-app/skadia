import { describe, it, expect, beforeEach, vi } from 'vitest'
import { renderHook, waitFor, act } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import {
  ToastProvider,
  useRoutePlanner,
  getElevationAtVerticesChunkedMock,
  addToastMock,
  computeInternalRouteMock,
  createCurrentStateFixture,
  makeSegment,
  makeTestRoute,
  makeWpList,
} from './useRoutePlanner.test-support'
import type { RouteSegment, PlannedRoute, RouteWaypoint } from '@/api/routes'
import { cumulativeDistancesM } from '@/lib/geoUtils'

const samples = (line: GeoJSON.LineString, ele_m = 700) =>
  cumulativeDistancesM(line.coordinates).map(dist_m => ({ dist_m, ele_m }))

describe('useRoutePlanner keeps the elevation profile in step with the line', () => {
  const { reset, renderReady } = createCurrentStateFixture()

  beforeEach(async () => {
    await reset()
    getElevationAtVerticesChunkedMock.mockReset()
    getElevationAtVerticesChunkedMock.mockImplementation(async (line: GeoJSON.LineString) => samples(line))
  })

  const coordinates = (i: number) => [
    [11 + i / 10, 47 + i / 10],
    [11.1 + i / 10, 47.1 + i / 10],
  ]
  const LEG_M = cumulativeDistancesM(coordinates(0)).at(-1)!

  /** A saved route of `legCount` legs, each with elevations unless `elevations` is false. */
  function savedRoute(legCount: number, elevations = true): PlannedRoute {
    const waypoints = makeWpList(...['a', 'b', 'c', 'd'].slice(0, legCount + 1))
    const segments = waypoints.slice(1).map((to, i) => {
      const segment = makeSegment(waypoints[i].id, to.id, LEG_M, coordinates(i))
      return elevations ? { ...segment, elevation_profile: samples(segment.geometry!, 500 + i) } : segment
    })
    return makeTestRoute({ route_schema_version: 1, waypoints, segments })
  }

  it('shortens the saved profile together with the route', async () => {
    const { updateRoute } = await import('@/api/routes')
    vi.mocked(updateRoute).mockClear()
    const { result } = await renderReady()
    const route = savedRoute(2)
    route.elevation_profile = Array.from({ length: 50 }, (_, i) => ({ dist_m: (2 * LEG_M * i) / 49, ele_m: 500 }))
    act(() => result.current.loadRoute(route))

    await act(async () => result.current.removeWaypoint('c'))
    const profile = result.current.elevationProfile!
    expect(profile.at(-1)!.dist_m).toBeCloseTo(result.current.totals.distance_m, 3)
    expect(profile.at(-1)!.dist_m).toBeCloseTo(LEG_M, -2)

    await act(async () => result.current.profile.saveRoute())
    expect(vi.mocked(updateRoute).mock.lastCall![1].elevation_profile).toEqual(profile)
  })

  it('loads the missing elevations of a draft', async () => {
    const { result } = await renderReady()
    await act(async () => result.current.loadRouteDraft(savedRoute(2, false)))

    expect(result.current.segments.map(seg => seg.elevation_profile?.length)).toEqual([2, 2])
    expect(result.current.elevationProfile!.map(p => p.ele_m)).toEqual([700, 700, 700])
    expect(result.current.editingRouteId).toBeNull()
  })

  it('loads the elevations of a calculated leg that comes without, and asks only once', async () => {
    const { result } = await renderReady()
    act(() => result.current.loadRoute(savedRoute(2)))
    await act(async () => result.current.moveWaypoint('c', [47.2, 11.2]))

    expect(getElevationAtVerticesChunkedMock).toHaveBeenCalledOnce()
    expect(result.current.segments[1].elevation_profile!.map(p => p.ele_m)).toEqual([700, 700])

    getElevationAtVerticesChunkedMock.mockResolvedValue([])
    await act(async () => result.current.moveWaypoint('c', [47.21, 11.2]))
    expect(getElevationAtVerticesChunkedMock).toHaveBeenCalledTimes(2)
    expect(result.current.elevationProfile!.map(p => p.ele_m)).toEqual([500, 500, null, null])
    expect(result.current.isCalculating).toBe(false)
  })

  it('shows the saved profile only while no line has changed', async () => {
    getElevationAtVerticesChunkedMock.mockResolvedValue([])
    const { result } = await renderReady()
    const route = savedRoute(3, false)
    const saved = [0, 1, 2, 3].map(i => ({ dist_m: i * LEG_M, ele_m: 100 * i }))
    await act(async () => result.current.loadRoute({ ...route, elevation_profile: saved }))
    expect(result.current.lazyFillInProgress).toBe(false)
    expect(result.current.elevationProfile).toEqual(saved)

    await act(async () => result.current.removeWaypoint('d'))
    expect(result.current.elevationProfile).toBeNull()
  })

  it('still loads the elevations of the old line when a new calculation fails', async () => {
    let finish!: () => void
    getElevationAtVerticesChunkedMock.mockImplementationOnce(() => new Promise(() => {}))
    const { result } = await renderReady()
    act(() => result.current.loadRoute(savedRoute(1)))
    await act(async () => result.current.moveWaypoint('b', [47.1, 11.1]))
    expect(result.current.segments[0].elevation_profile).toBeUndefined()

    computeInternalRouteMock.mockImplementationOnce(
      () => new Promise(resolve => (finish = () => resolve({ status: 'timeout' }))),
    )
    await act(async () => result.current.profile.setAndRecalculate({ profile: 'mtb' }))
    await act(async () => finish())

    expect(result.current.segments[0].elevation_profile).toHaveLength(2)
    expect(result.current.calculationError).toMatchObject({ status: 'timeout' })
  })

  it('drops the longer profile of a shortened route when a remaining leg has no elevations', async () => {
    getElevationAtVerticesChunkedMock.mockResolvedValue([])
    const { updateRoute } = await import('@/api/routes')
    vi.mocked(updateRoute).mockClear()
    const { result } = await renderReady()
    const route = savedRoute(3)
    route.segments[1] = { ...route.segments[1], elevation_profile: undefined }
    route.elevation_profile = [0, 1, 2, 3].map(i => ({ dist_m: i * LEG_M, ele_m: 100 * i }))
    await act(async () => result.current.loadRoute(route))
    expect(result.current.elevationProfile).toEqual(route.elevation_profile)

    await act(async () => result.current.removeWaypoint('d'))
    const profile = result.current.elevationProfile!
    expect(profile.at(-1)!.dist_m).toBeCloseTo(result.current.totals.distance_m, 3)

    await act(async () => result.current.profile.saveRoute())
    expect(vi.mocked(updateRoute).mock.lastCall![1].elevation_profile).toEqual(profile)
  })

  it.each<[string, (i: number) => object, number[] | null]>([
    ['runs far past the line', (i: number) => ({ dist_m: i * 2 * LEG_M, ele_m: 100 }), null],
    ['uses the old format', (i: number) => ({ fraction: i / 2, elevation: 100 * i }), [0, 100, 200]],
  ])('handles a saved profile that %s', async (_, point, expected) => {
    getElevationAtVerticesChunkedMock.mockResolvedValue([])
    const { result } = await renderReady()
    const elevation_profile = [0, 1, 2].map(point) as unknown as PlannedRoute['elevation_profile']
    await act(async () => result.current.loadRoute({ ...savedRoute(2, false), elevation_profile }))
    expect(result.current.elevationProfile?.map(p => p.ele_m) ?? null).toEqual(expected)
  })

  it('keeps the saved profile where the elevation service knows no height', async () => {
    getElevationAtVerticesChunkedMock.mockImplementation(async (line: GeoJSON.LineString) =>
      samples(line).map(p => ({ ...p, ele_m: null })),
    )
    const { result } = await renderReady()
    const saved = [0, 1, 2].map(i => ({ dist_m: i * LEG_M, ele_m: 100 * i }))
    // Opened again, the route comes with new objects and its elevations from the session cache.
    for (let i = 0; i < 2; i++) {
      await act(async () => result.current.loadRoute({ ...savedRoute(2, false), elevation_profile: saved }))
      expect(result.current.elevationProfile).toEqual(saved)
    }

    await act(async () => result.current.loadRoute({ ...savedRoute(2, false), id: 'other' }))
    expect(result.current.elevationProfile).toBeNull()
  })

  it('opens a draft without a message when its elevations cannot be loaded', async () => {
    getElevationAtVerticesChunkedMock.mockRejectedValue(new Error('unavailable'))
    addToastMock.mockClear()
    const { result } = await renderReady()
    await act(async () => result.current.loadRouteDraft(savedRoute(2, false)))
    expect(result.current.lazyFillInProgress).toBe(false)
    expect(addToastMock).not.toHaveBeenCalled()

    await act(async () => result.current.loadRoute(savedRoute(2, false)))
    expect(addToastMock).toHaveBeenCalledOnce()
  })

  it('still gets its elevations when the route is saved before they are loaded', async () => {
    let finish!: () => void
    getElevationAtVerticesChunkedMock.mockImplementationOnce(
      (line: GeoJSON.LineString) => new Promise(resolve => (finish = () => resolve(samples(line)))),
    )
    const { result } = await renderReady()
    act(() => result.current.loadRoute(savedRoute(1, false)))
    await act(async () => result.current.profile.saveRoute())
    await act(async () => finish())
    expect(result.current.segments[0].elevation_profile!.map(p => p.ele_m)).toEqual([700, 700])
    expect(result.current.lazyFillInProgress).toBe(false)
  })

  it('does not take heights the router has dropped as unusable for elevations', async () => {
    const line = coordinates(0).map(place => [...place, 0])
    computeInternalRouteMock.mockResolvedValueOnce({
      type: 'FeatureCollection',
      features: [{ type: 'Feature', properties: {}, geometry: { type: 'LineString', coordinates: line } }],
    })
    const { result } = await renderReady()
    act(() => result.current.loadRoute(savedRoute(1)))
    await act(async () => result.current.moveWaypoint('b', [47.11, 11.1]))
    expect(result.current.segments[0].elevation_profile!.map(p => p.ele_m)).toEqual([700, 700])
  })

  it('calculates lines before it loads elevations, with two requests at a time', async () => {
    const started: string[] = []
    const signals: AbortSignal[] = []
    getElevationAtVerticesChunkedMock.mockImplementation((line: GeoJSON.LineString, _toast, signal: AbortSignal) => {
      started.push(`elevation ${line.coordinates[0][0].toFixed(1)}`)
      signals.push(signal)
      return new Promise(() => {})
    })
    const { result } = await renderReady()
    act(() => result.current.loadRoute(savedRoute(3)))
    act(() => {
      result.current.makeSegmentOffroad({ from: 'b', to: 'c' })
      result.current.makeSegmentOffroad({ from: 'c', to: 'd' })
    })
    // The first leg has to wait for one of the others.
    act(() => result.current.makeSegmentOffroad({ from: 'a', to: 'b' }))
    expect(started).toEqual(['elevation 11.1', 'elevation 11.2'])

    computeInternalRouteMock.mockImplementation(() => {
      started.push('route')
      return new Promise(() => {})
    })
    // The free place goes to the line, although the first leg comes earlier on the route.
    act(() => result.current.putSegmentOnWays({ from: 'c', to: 'd' }))
    expect(signals.map(signal => signal.aborted)).toEqual([false, true])
    expect(started).toEqual(['elevation 11.1', 'elevation 11.2', 'route'])
  })

  it('does not keep the elevations of a drawing that has changed when it cannot be put on ways', async () => {
    const { result } = await renderReady()
    act(() => result.current.loadRoute(savedRoute(1)))
    await act(async () => result.current.makeSegmentOffroad({ from: 'a', to: 'b' }))
    getElevationAtVerticesChunkedMock.mockImplementationOnce(() => new Promise(() => {}))
    act(() => result.current.insertControlPoint({ from: 'a', to: 'b' }, 0, [47.02, 11.08]))
    expect(result.current.segments[0].elevation_profile![0].ele_m).toBe(700)

    getElevationAtVerticesChunkedMock.mockImplementation(async (line: GeoJSON.LineString) => samples(line, 300))
    computeInternalRouteMock.mockResolvedValueOnce({ status: 'timeout' })
    await act(async () => result.current.putSegmentOnWays({ from: 'a', to: 'b' }))
    expect(new Set(result.current.segments[0].elevation_profile!.map(p => p.ele_m))).toEqual(new Set([300]))
  })

  it('ignores late elevations for a previously loaded route', async () => {
    const finish: (() => void)[] = []
    getElevationAtVerticesChunkedMock.mockImplementation(
      (line: GeoJSON.LineString) =>
        new Promise(resolve => {
          const ele_m = finish.length === 0 ? 999 : 100
          finish.push(() => resolve(samples(line, ele_m)))
        }),
    )
    const { result } = await renderReady()
    act(() => result.current.loadRoute({ ...savedRoute(1, false), id: 'r1' }))
    act(() => result.current.loadRoute({ ...savedRoute(1, false), id: 'r2' }))
    await act(async () => finish[1]())
    await act(async () => finish[0]())

    expect(result.current.editingRouteId).toBe('r2')
    expect(result.current.elevationProfile!.map(p => p.ele_m)).toEqual([100, 100])
  })

  it.each(['moves a waypoint', 'loads another route'])(
    'updates only what is still there when the user %s while elevations are being updated',
    async action => {
      const { updateRoute } = await import('@/api/routes')
      vi.mocked(updateRoute).mockClear()
      getElevationAtVerticesChunkedMock.mockResolvedValueOnce([])
      const { result } = await renderReady()
      await act(async () => result.current.loadRoute(savedRoute(2, false)))
      let finish!: () => void
      getElevationAtVerticesChunkedMock.mockImplementationOnce(
        (line: GeoJSON.LineString) => new Promise(resolve => (finish = () => resolve(samples(line, 300)))),
      )
      let updated!: Promise<unknown>
      act(() => {
        updated = result.current.forceMigrateAndSave()
      })
      await act(async () => {
        if (action === 'moves a waypoint') result.current.moveWaypoint('c', [47.3, 11.3])
        else result.current.loadRoute({ ...savedRoute(1), id: 'other' })
      })
      await act(async () => {
        finish()
        await updated
      })

      if (action === 'loads another route') {
        expect(result.current.editingRouteId).toBe('other')
        expect(updateRoute).not.toHaveBeenCalled()
        return
      }
      expect(result.current.waypoints[2].latlng).toEqual([47.3, 11.3])
      expect(result.current.segments.map(seg => seg.elevation_profile?.[0].ele_m)).toEqual([300, 700])
      expect(vi.mocked(updateRoute).mock.lastCall![1].segments).toEqual(result.current.segments)
    },
  )
})

// ── Lazy-fill geometry-inclusive distance axis ────────────────────────────
//
// Legacy elevation profiles use the whole geometry, including approaches,
// rather than the approach-exclusive distance axis emitted by retrackUnified.
// The fallback is best-effort when per-segment profile_dist_m is unavailable.
// This test preserves that distinction so distance-axis changes are explicit.

describe('useRoutePlanner lazy-fill distance axis', () => {
  let qc: QueryClient

  beforeEach(async () => {
    qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    addToastMock.mockClear()
    localStorage.removeItem('skadia-routing-profile')
    sessionStorage.removeItem('skadia.lazy_fill_notice_shown')
    computeInternalRouteMock.mockReset()
  })

  const wrapper = ({ children }: { children: React.ReactNode }) => (
    <ToastProvider>
      <QueryClientProvider client={qc}>{children}</QueryClientProvider>
    </ToastProvider>
  )

  it('TestLazyFill_DistanceAxis_GeometryInclusive_KnownDriftFromBackend', async () => {
    // Legacy route migration fills per-segment profiles from coordinate elevations.
    // buildCombinedProfileFromSegments then produces the effective profile.
    //
    // For a route with a 2-segment geometry:
    //   Segment 1: coords [11.0,47.0,500], [11.05,47.05,510], [11.1,47.1,520] (3 pts)
    //   Segment 2: coords [11.1,47.1,520], [11.15,47.15,530]                  (2 pts)
    //
    // After migration: seg1 gets elevation_profile with 3 points (dist_m from Z),
    //   seg2 gets elevation_profile with 2 points.
    // buildCombinedProfileFromSegments: junction-dedup → 3 + 2 - 1 = 4 points total.
    //
    // Switching to an approach-exclusive axis would require updating the
    // expected point count and dist_m values together.

    const seg1Coords = [
      [11.0, 47.0, 500],
      [11.05, 47.05, 510],
      [11.1, 47.1, 520],
    ]
    const seg2Coords = [
      [11.1, 47.1, 520],
      [11.15, 47.15, 530],
    ]

    const wp1: RouteWaypoint = { id: 'w1', latlng: [47.0, 11.0], type: 'start' }
    const wp2: RouteWaypoint = { id: 'w2', latlng: [47.1, 11.1], type: 'via' }
    const wp3: RouteWaypoint = { id: 'w3', latlng: [47.15, 11.15], type: 'end' }

    const seg1: RouteSegment = {
      from_waypoint: 'w1',
      to_waypoint: 'w2',
      mode: 'routed',
      geometry: { type: 'LineString', coordinates: seg1Coords },
      control_points: [],
      smooth: true,
      distance_m: 8000,
      elevation_gain: 20,
      elevation_loss: 0,
    }
    const seg2: RouteSegment = {
      from_waypoint: 'w2',
      to_waypoint: 'w3',
      mode: 'routed',
      geometry: { type: 'LineString', coordinates: seg2Coords },
      control_points: [],
      smooth: true,
      distance_m: 5000,
      elevation_gain: 10,
      elevation_loss: 0,
    }

    const route: PlannedRoute = {
      id: 'geom-inclusive-test',
      name: 'Geometry Inclusive Test',
      sport_type: 'hiking',
      profile: 'hiking',
      waypoints: [wp1, wp2, wp3],
      segments: [seg1, seg2],
      time_override: false,
      auto_tag: false,
      photos: [],
      tags: [],
      created_at: '2026-01-01T00:00:00Z',
      updated_at: '2026-01-01T00:00:00Z',
      elevation_profile: null,
      enrichment: null,
    }

    const { result } = renderHook(() => useRoutePlanner(), { wrapper })

    act(() => {
      result.current.loadRoute(route)
    })

    await waitFor(() => {
      expect(result.current.lazyFillInProgress).toBe(false)
    })

    const profile = result.current.elevationProfile
    expect(profile).not.toBeNull()
    // Coordinate elevations fill both segments → combined profile has
    // seg1 (3 pts) + seg2 (2 pts) - 1 junction dedup = 4 points.
    expect(profile!.length).toBe(4)

    // dist_m[0] must be 0
    expect(profile![0].dist_m).toBe(0)

    // dist_m values must be monotonically non-decreasing
    for (let i = 1; i < profile!.length; i++) {
      expect(profile![i].dist_m).toBeGreaterThanOrEqual(profile![i - 1].dist_m)
    }

    // Ele values match the inline-Z (500, 510, 520, 530)
    expect(profile![0].ele_m).toBe(500)
    expect(profile![1].ele_m).toBe(510)
    expect(profile![2].ele_m).toBe(520)
    expect(profile![3].ele_m).toBe(530)

    // Last dist_m > 0 (non-trivial distance axis)
    expect(profile![profile!.length - 1].dist_m).toBeGreaterThan(0)
  })
})
