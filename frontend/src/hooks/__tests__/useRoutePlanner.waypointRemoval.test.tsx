import { describe, it, expect, beforeEach, vi } from 'vitest'
import { act, waitFor } from '@testing-library/react'
import {
  computeInternalRouteMock,
  createCurrentStateFixture,
  getElevationAtVerticesChunkedMock,
  makeProfileSeg,
  makeStats,
  makeTestRoute,
  makeWpList,
  okRoute,
} from './useRoutePlanner.test-support'

const profile = [
  { dist_m: 0, ele_m: 500 },
  { dist_m: 1000, ele_m: 510 },
]

const importedRoute = () => {
  const waypoints = makeWpList('a', 'b', 'c', 'd')
  waypoints[1] = { ...waypoints[1], poi_name: 'Test spring', poi_type: 'water' }
  return makeTestRoute({
    waypoints,
    segments: waypoints.slice(1).map((to, i) => {
      const from = waypoints[i]
      const coordinates = [from, to].map(({ latlng: [lat, lng] }) => [lng, lat])
      return { ...makeProfileSeg(from.id, to.id, 1000, profile), geometry: { type: 'LineString', coordinates } }
    }),
    enrichment: { enrichment_version: 1, ...makeStats({ forest_pct: 0.4 }) },
    route_schema_version: 1,
  })
}

describe('useRoutePlanner removing a waypoint named by an imported course', () => {
  const { reset, renderReady } = createCurrentStateFixture()

  beforeEach(reset)

  const legs = (result: Awaited<ReturnType<typeof renderReady>>['result']) =>
    result.current.segments.map(seg => `${seg.from_waypoint}-${seg.to_waypoint}`)

  it('keeps the course, its elevations and its stats', async () => {
    const { result } = await renderReady()
    act(() => result.current.loadRoute(importedRoute()))
    const { elevationProfile, routeStats, totals } = result.current

    act(() => result.current.removeWaypoint('b'))

    expect(result.current.waypoints.map(wp => wp.id)).toEqual(['a', 'c', 'd'])
    expect(legs(result)).toEqual(['a-c', 'c-d'])
    expect(result.current).toMatchObject({ elevationProfile, routeStats, totals })
    expect(result.current.canSave).toBe(true)
    expect(computeInternalRouteMock).not.toHaveBeenCalled()
  })

  it('keeps the course for a marker that has only a type', async () => {
    const { result } = await renderReady()
    const route = importedRoute()
    delete route.waypoints[1].poi_name
    act(() => result.current.loadRoute(route))

    act(() => result.current.removeWaypoint('b'))

    expect(legs(result)).toEqual(['a-c', 'c-d'])
  })

  it('no longer shows a routing failure at the removed waypoint', async () => {
    computeInternalRouteMock.mockResolvedValue({ status: 'no_data', waypoints: [0] })
    const { result } = await renderReady()
    act(() => result.current.loadRoute(importedRoute()))
    await act(async () => result.current.profile.setAndRecalculate({ profile: 'mtb' }))
    const failed = () => {
      const error = result.current.calculationError
      return error?.kind === 'routing' ? error.segments.map(seg => `${seg.fromWaypointId}-${seg.toWaypointId}`) : null
    }
    expect(failed()).toEqual(['a-b', 'b-c', 'c-d'])

    act(() => result.current.removeWaypoint('b'))

    expect(legs(result)).toEqual(['a-c', 'c-d'])
    expect(failed()).toEqual(['c-d'])
  })

  it('does not join the segments around a place picked in the planner', async () => {
    const { result } = await renderReady()
    const route = importedRoute()
    route.waypoints[1].poi_id = 7
    act(() => result.current.loadRoute(route))

    act(() => result.current.removeWaypoint('b'))

    expect(legs(result)).toEqual(['c-d'])
  })

  it('does not join segments that are being calculated', async () => {
    computeInternalRouteMock.mockImplementation(() => new Promise(() => {}))
    const { result } = await renderReady()
    act(() => result.current.loadRoute(importedRoute()))
    await act(async () => result.current.moveWaypoint('a', [46.9, 10.9]))

    act(() => result.current.removeWaypoint('b'))

    expect(legs(result)).toEqual(['c-d'])
  })

  it('adds missing elevations to the edited segments, not to those of the saved route', async () => {
    const { result } = await renderReady()
    act(() => result.current.loadRoute({ ...importedRoute(), route_schema_version: 0 }))
    await waitFor(() => expect(result.current.lazyFillInProgress).toBe(false))
    act(() => result.current.removeWaypoint('b'))

    await act(async () => {
      await result.current.forceMigrateAndSave()
    })

    expect(result.current.profile.saveError).toBeNull()
    expect(legs(result)).toEqual(['a-c', 'c-d'])
  })

  it('keeps edits made while missing elevations are being added', async () => {
    const { updateRoute } = await import('@/api/routes')
    vi.mocked(updateRoute).mockClear()
    const { result } = await renderReady()
    const route = importedRoute()
    route.segments = route.segments.map(seg => ({ ...seg, elevation_profile: undefined }))
    act(() => result.current.loadRoute(route))
    await waitFor(() => expect(result.current.lazyFillInProgress).toBe(false))
    let finish!: () => void
    getElevationAtVerticesChunkedMock.mockImplementationOnce(
      (line: GeoJSON.LineString) =>
        new Promise(resolve => {
          finish = () => resolve(line.coordinates.map((_, i) => ({ dist_m: i * 1000, ele_m: 500 + i })))
        }),
    )
    let forced!: Promise<unknown>
    act(() => {
      forced = result.current.forceMigrateAndSave()
      result.current.removeWaypoint('b')
    })

    await act(async () => {
      finish()
      await forced
    })

    expect(legs(result)).toEqual(['a-c', 'c-d'])
    expect(result.current.segments[1].elevation_profile).toHaveLength(2)
    const payload = vi.mocked(updateRoute).mock.calls[0][1]
    expect(payload.waypoints?.map(wp => wp.id)).toEqual(['a', 'c', 'd'])
    expect(payload.segments).toEqual(result.current.segments)
  })

  it.each([
    [
      'route',
      okRoute([
        [11, 47],
        [11.1, 47.1],
      ]),
    ],
    ['failure', { status: 'no_data', waypoints: [0] }],
  ])('ignores a late %s for a segment of the removed waypoint', async (_, answer) => {
    const finish: (() => void)[] = []
    computeInternalRouteMock.mockImplementation(() => new Promise(resolve => finish.push(() => resolve(answer))))
    const { result } = await renderReady()
    act(() => result.current.loadRoute(importedRoute()))
    await act(async () => result.current.moveWaypoint('b', [47.2, 11.2]))
    expect(finish).toHaveLength(2)
    await act(async () => result.current.removeWaypoint('b'))

    // Only the gap that the waypoint leaves behind is still calculated.
    await act(async () => {
      finish[0]()
      finish[1]()
    })

    expect(legs(result)).toEqual(['c-d'])
    expect(result.current).toMatchObject({ isCalculating: true, calculationError: null })
    expect(computeInternalRouteMock).toHaveBeenCalledTimes(3)
  })
})
