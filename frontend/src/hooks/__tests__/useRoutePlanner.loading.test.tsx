import { describe, it, expect, beforeEach } from 'vitest'
import { renderHook, waitFor, act } from '@testing-library/react'
import {
  useRoutePlanner,
  createPlannerFixture,
  computeInternalRouteMock,
  getElevationAtVerticesChunkedMock,
  makeTestRoute,
  makeProfileSeg,
  makeWpList,
} from './useRoutePlanner.test-support'
import { makeFakeSuggestion } from '@/test-utils/routeFixtures'

describe('useRoutePlanner loading', () => {
  const { reset, wrapper } = createPlannerFixture()

  beforeEach(async () => {
    await reset()
  })

  it('uses the confirmed sport profile for both routers on an original GPX without an engine', () => {
    const { result } = renderHook(() => useRoutePlanner(), { wrapper })
    const segment = { ...makeProfileSeg('a', 'b', 15000), gpx_original: true }
    act(() =>
      result.current.loadRoute(
        makeTestRoute({
          routing_engine: null,
          profile: 'road',
          sport_type: 'cycling',
          waypoints: makeWpList('a', 'b'),
          segments: [segment],
        }),
      ),
    )
    expect(result.current.profile.name).toBe('road')
    expect(result.current.brouterProfile).toBe('fastbike')
  })

  it('samples missing elevations along the approaches too', async () => {
    getElevationAtVerticesChunkedMock.mockClear()
    const { result } = renderHook(() => useRoutePlanner(), { wrapper })
    const segment = makeProfileSeg('a', 'b', 15000)
    segment.approach_from = [
      [10.9, 47],
      [11, 47],
    ]
    act(() => result.current.loadRouteDraft(makeTestRoute({ waypoints: makeWpList('a', 'b'), segments: [segment] })))

    await waitFor(() => expect(getElevationAtVerticesChunkedMock).toHaveBeenCalled())
    expect(getElevationAtVerticesChunkedMock.mock.lastCall![0].coordinates).toEqual([
      [10.9, 47],
      [11, 47],
      [11.1, 47.1],
    ])
  })

  it('puts segments stored in another order into travel order', async () => {
    const { result } = renderHook(() => useRoutePlanner(), { wrapper })
    const second = makeProfileSeg('b', 'c', 500, [
      { dist_m: 0, ele_m: 20 },
      { dist_m: 500, ele_m: 30 },
    ])
    const first = makeProfileSeg('a', 'b', 1000, [
      { dist_m: 0, ele_m: 10 },
      { dist_m: 1000, ele_m: 20 },
    ])
    act(() =>
      result.current.loadRoute(
        makeTestRoute({ route_schema_version: 1, waypoints: makeWpList('a', 'b', 'c'), segments: [second, first] }),
      ),
    )
    expect(result.current.segments).toEqual([first, second])
  })

  it('loadSuggestion setzt 2 Waypoints + 1 Segment mit voller Geometrie', async () => {
    const { result } = renderHook(() => useRoutePlanner(), { wrapper })

    await waitFor(() => {
      expect(result.current.capabilities).not.toBeNull()
    })

    const fakeSuggestion = makeFakeSuggestion({
      geojson: {
        type: 'FeatureCollection',
        features: [
          {
            type: 'Feature',
            geometry: {
              type: 'LineString',
              coordinates: [
                [12.0, 49.0, 500],
                [12.01, 49.01, 510],
                [12.02, 49.0, 505],
                [12.0, 49.0, 500],
              ],
            },
            properties: {},
          },
        ],
      },
    })

    act(() => {
      result.current.loadSuggestion(fakeSuggestion)
    })

    expect(result.current.waypoints).toHaveLength(2)
    expect(result.current.waypoints[0].latlng[0]).toBeCloseTo(49.0)
    expect(result.current.waypoints[0].latlng[1]).toBeCloseTo(12.0)
    expect(result.current.waypoints[1].latlng[0]).toBeCloseTo(49.0)
    expect(result.current.waypoints[1].latlng[1]).toBeCloseTo(12.0)

    expect(result.current.segments).toHaveLength(1)
    expect(result.current.segments[0].distance_m).toBe(11700)
    expect(result.current.segments[0].elevation_gain).toBe(208)
    expect(result.current.segments[0].elevation_loss).toBe(208)
    expect(result.current.segments[0].geometry?.coordinates).toHaveLength(4)
  })

  it('loadRouteDraft uebernimmt volle Segment-Geometrie ohne gespeicherte Route zu binden', async () => {
    const { result } = renderHook(() => useRoutePlanner(), { wrapper })

    await waitFor(() => {
      expect(result.current.capabilities).not.toBeNull()
    })

    const coords = [
      [12.0, 49.0, 500],
      [12.01, 49.01, 510],
      [12.02, 49.0, 505],
      [12.0, 49.0, 500],
    ]
    const draft = makeTestRoute({
      id: 'activity-draft',
      waypoints: [
        { id: 'start', latlng: [49.0, 12.0], type: 'start' },
        { id: 'end', latlng: [49.0, 12.0], type: 'end' },
      ],
      segments: [
        {
          from_waypoint: 'start',
          to_waypoint: 'end',
          mode: 'routed',
          geometry: { type: 'LineString', coordinates: coords },
          control_points: [],
          smooth: false,
          distance_m: 1234,
          elevation_gain: 56,
          elevation_loss: 34,
        },
      ],
      total_distance_m: 1234,
      total_elevation_gain: 56,
      total_elevation_loss: 34,
    })

    act(() => {
      result.current.loadRouteDraft(draft)
    })

    expect(result.current.editingRouteId).toBeNull()
    expect(result.current.waypoints).toHaveLength(2)
    expect(result.current.segments).toHaveLength(1)
    expect(result.current.segments[0].geometry?.coordinates).toEqual(coords)
    expect(result.current.totals.distance_m).toBe(1234)
  })

  it('loadRoute rekonstruiert alte GeoJSON-only Routen fuer den Planer', async () => {
    computeInternalRouteMock.mockResolvedValueOnce({
      type: 'FeatureCollection',
      features: [
        {
          type: 'Feature',
          geometry: {
            type: 'LineString',
            coordinates: [
              [12.0, 49.0, 500],
              [12.02, 49.01, 530],
              [12.04, 49.0, 510],
            ],
          },
          properties: {
            distance_m: 4321,
            ascent_m: 123,
            descent_m: 45,
            forest_pct: 0.4,
            protected_pct: 0.1,
            sac_ranges: { T2: [{ from: 0, to: 2 }] },
            segments: [{ from_idx: 0, to_idx: 2, highway: 'track', surface: 'gravel' }],
            elevation_profile: [
              { dist_m: 0, ele_m: 500 },
              { dist_m: 4321, ele_m: 510 },
            ],
          },
        },
      ],
    })

    const { result } = renderHook(() => useRoutePlanner(), { wrapper })

    await waitFor(() => {
      expect(result.current.capabilities).not.toBeNull()
    })

    const coords = [
      [12.0, 49.0, 500],
      [12.02, 49.01, 530],
      [12.04, 49.0, 510],
    ]
    const legacyRoute = makeTestRoute({
      id: 'legacy-geojson-route',
      waypoints: [],
      segments: [],
      geometry_geojson: JSON.stringify({ type: 'LineString', coordinates: coords }),
      total_distance_m: 4321,
      total_elevation_gain: 123,
      total_elevation_loss: 45,
      route_schema_version: 1,
    })

    act(() => {
      result.current.loadRoute(legacyRoute)
    })

    expect(result.current.editingRouteId).toBe('legacy-geojson-route')
    expect(result.current.waypoints).toHaveLength(2)
    expect(result.current.waypoints[0].type).toBe('start')
    expect(result.current.waypoints[0].latlng).toEqual([49.0, 12.0])
    expect(result.current.waypoints[1].type).toBe('end')
    expect(result.current.waypoints[1].latlng).toEqual([49.0, 12.04])
    expect(result.current.segments).toHaveLength(1)
    expect(result.current.segments[0]).toMatchObject({
      mode: 'routed',
      distance_m: 4321,
      elevation_gain: 123,
      elevation_loss: 45,
    })
    expect(result.current.segments[0].geometry?.coordinates).toEqual(coords)

    await waitFor(() => {
      expect(result.current.routeStats?.forest_pct).toBe(0.4)
    })
    expect(computeInternalRouteMock).toHaveBeenCalledWith(
      [49.0, 12.0],
      [49.0, 12.04],
      expect.objectContaining({ profile: 'hiking' }),
      [[49.01, 12.02]],
    )
    expect(result.current.segments[0].sub_segments).toEqual([
      { from_idx: 0, to_idx: 2, highway: 'track', surface: 'gravel' },
    ])
    expect(result.current.routeStats?.sac_ranges).toEqual({ T2: [{ from: 0, to: 2 }] })
    expect(result.current.lazyFillPendingSave).toBe(true)
  })

  it('loadSuggestion setzt scalePin auf null zurück (I3-Invariant)', async () => {
    const { result } = renderHook(() => useRoutePlanner(), { wrapper })
    await waitFor(() => {
      expect(result.current.capabilities).not.toBeNull()
    })

    act(() => {
      result.current.togglePin('sac')
    })
    expect(result.current.scalePin).toBe('sac')

    act(() => {
      result.current.loadSuggestion(makeFakeSuggestion())
    })
    expect(result.current.scalePin).toBeNull()
  })

  it('loadRoute (cache-hit) setzt scalePin auf null zurück', async () => {
    const { result } = renderHook(() => useRoutePlanner(), { wrapper })
    await waitFor(() => {
      expect(result.current.capabilities).not.toBeNull()
    })

    act(() => {
      result.current.togglePin('vf')
    })
    expect(result.current.scalePin).toBe('vf')

    act(() => {
      result.current.loadRoute({
        id: 'route-cache-hit',
        profile: 'hiking',
        sport_type: 'hiking',
        waypoints: [],
        segments: [],
        total_distance_m: 0,
        total_elevation_gain: 0,
        total_elevation_loss: 0,
        name: 'Cache-Hit Route',
        created_at: '',
        updated_at: '',
      } as any)
    })
    expect(result.current.scalePin).toBeNull()
  })

  it('loadRoute (cache-miss) setzt scalePin auf null zurück', async () => {
    const { result } = renderHook(() => useRoutePlanner(), { wrapper })

    act(() => {
      result.current.togglePin('sac')
    })
    expect(result.current.scalePin).toBe('sac')

    act(() => {
      result.current.loadRoute({
        id: 'route-cache-miss',
        profile: 'hiking',
        sport_type: 'hiking',
        waypoints: [],
        segments: [],
        total_distance_m: 0,
        total_elevation_gain: 0,
        total_elevation_loss: 0,
        name: 'Cache-Miss Route',
        created_at: '',
        updated_at: '',
      } as any)
    })
    expect(result.current.scalePin).toBeNull()
  })
})
