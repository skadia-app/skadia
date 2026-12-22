import { describe, it, expect, beforeEach, vi } from 'vitest'
import { act, waitFor } from '@testing-library/react'
import type { PlannedRoute, RouteWaypoint } from '@/api/routes'
import {
  computeInternalRouteMock,
  createCurrentStateFixture,
  makeTestRoute,
  readyProfile,
} from './useRoutePlanner.test-support'

// About 111 m between neighbouring vertices.
const line = Array.from({ length: 11 }, (_, i) => [11, 47 + i * 0.001])

const marker = (id: string, lat: number, name: string, lng = 11): RouteWaypoint => ({
  id,
  latlng: [lat, lng],
  type: 'via',
  poi_name: name,
  poi_type: 'water',
})

function importedRoute(markers: RouteWaypoint[], overrides: Partial<PlannedRoute> = {}): PlannedRoute {
  return makeTestRoute({
    id: 'imported',
    waypoints: [
      { id: 'start', latlng: [47, 11], type: 'start' },
      ...markers,
      { id: 'end', latlng: [47.01, 11], type: 'end' },
    ],
    segments: [],
    geometry_geojson: JSON.stringify({ type: 'LineString', coordinates: line }),
    total_distance_m: 1112,
    total_elevation_gain: 100,
    total_elevation_loss: 40,
    ...overrides,
  })
}

describe('useRoutePlanner with waypoints of an imported route', () => {
  const { reset, renderReady } = createCurrentStateFixture()

  beforeEach(reset)

  it('keeps the named waypoints when the route is opened and saved', async () => {
    computeInternalRouteMock.mockResolvedValue({ status: 'no_route' })
    const { updateRoute } = await import('@/api/routes')
    vi.mocked(updateRoute).mockClear()
    const { result } = await renderReady()
    const route = importedRoute([marker('spring', 47.003, 'Test spring'), marker('hut', 47.007, 'Test hut')])

    act(() => result.current.loadRoute(route))
    await waitFor(() => expect(result.current.lazyFillInProgress).toBe(false))
    await act(async () => {
      await readyProfile(result).saveRouteAsync({})
    })

    const payload = vi.mocked(updateRoute).mock.calls[0][1]
    expect(payload.waypoints).toEqual(route.waypoints)
  })

  it('connects all waypoints along the saved line before routing answers', async () => {
    computeInternalRouteMock.mockReturnValue(new Promise(() => {}))
    const { result } = await renderReady()

    act(() =>
      result.current.loadRoute(
        importedRoute([marker('spring', 47.003, 'Test spring'), marker('hut', 47.007, 'Test hut')]),
      ),
    )

    expect(result.current.segments.map(seg => [seg.from_waypoint, seg.to_waypoint])).toEqual([
      ['start', 'spring'],
      ['spring', 'hut'],
      ['hut', 'end'],
    ])
    expect(result.current.segments.map(seg => Math.round(seg.distance_m))).toEqual([334, 445, 334])
    expect(result.current.totals.distance_m).toBeCloseTo(1112)
    expect(result.current.totals.elevation_gain).toBeCloseTo(100)
    expect(result.current.totals.elevation_loss).toBeCloseTo(40)
  })

  it('asks once for the whole line and splits the answer at the waypoints', async () => {
    const routed = line.map(([lng, lat], i) => [lng, lat, 500 + i * 10])
    computeInternalRouteMock.mockResolvedValue({
      type: 'FeatureCollection',
      features: [
        {
          type: 'Feature',
          geometry: { type: 'LineString', coordinates: routed },
          properties: {
            distance_m: 1112,
            total_distance_m: 1112,
            ascent_m: 100,
            descent_m: 0,
            forest_pct: 0.5,
            forest_ranges: [{ from: 2, to: 7 }],
            segments: [{ from_idx: 0, to_idx: 10, highway: 'track', surface: 'gravel' }],
            elevation_profile: routed.map((c, i) => ({ dist_m: i * 111.2, ele_m: c[2] })),
          },
        },
      ],
    })
    const { result } = await renderReady()
    const route = importedRoute([marker('spring', 47.003, 'Test spring', 11.0005), marker('hut', 47.007, 'Test hut')])

    act(() => result.current.loadRoute(route))
    await waitFor(() => expect(result.current.lazyFillInProgress).toBe(false))

    expect(computeInternalRouteMock).toHaveBeenCalledTimes(1)
    const requestedVias = computeInternalRouteMock.mock.calls[0][3] as [number, number][]
    expect(requestedVias.length).toBeLessThanOrEqual(25)
    // The point on the line, not the waypoint beside it.
    expect(requestedVias.some(([lat, lng]) => Math.abs(lat - 47.003) < 1e-9 && lng === 11)).toBe(true)

    expect(result.current.waypoints).toEqual(route.waypoints)
    expect(result.current.segments.map(seg => seg.geometry?.coordinates.length)).toEqual([4, 5, 4])
    expect(result.current.segments.map(seg => seg.sub_segments?.[0]?.to_idx)).toEqual([3, 4, 3])
    expect(result.current.segments.map(seg => Math.round(seg.elevation_gain))).toEqual([30, 40, 30])
    expect(result.current.elevationProfile).toHaveLength(11)
    // Ranges index the joined line, which the split leaves unchanged.
    expect(result.current.routeStats?.forest_ranges).toEqual([{ from: 2, to: 7 }])
  })

  it('keeps more waypoints than the router accepts as via points', async () => {
    const { result } = await renderReady()
    const cues = Array.from({ length: 140 }, (_, i) => marker(`cue-${i}`, 47 + ((i + 1) * 0.01) / 141, `Turn ${i}`))
    const route = importedRoute(cues)

    act(() => result.current.loadRoute(route))
    await waitFor(() => expect(result.current.lazyFillInProgress).toBe(false))

    expect(computeInternalRouteMock.mock.calls[0][3]).toHaveLength(25)
    expect(result.current.waypoints).toEqual(route.waypoints)
    expect(result.current.segments).toHaveLength(141)
  })
})
