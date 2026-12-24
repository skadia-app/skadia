import { describe, it, expect, beforeEach, vi } from 'vitest'
import { act } from '@testing-library/react'
import type { RouteSegment } from '@/api/routes'
import { cumulativeDistancesM } from '@/lib/geoUtils'
import {
  computeInternalRouteMock,
  createCurrentStateFixture,
  getElevationAtVerticesChunkedMock,
  makeSegment,
  makeTestRoute,
  makeWpList,
  okRoute,
} from './useRoutePlanner.test-support'

type LatLng = [number, number]

const PLACES = makeWpList('a', 'b', 'c', 'd')
const lngLat = ([lat, lng]: LatLng) => [lng, lat]
const between = (i: number): LatLng => [47.05 + i * 0.1, 11.08 + i * 0.1]
const key = (from: string, to: string) => ({ from, to })

/** The leg from the place at `i` to the next one, drawn through a point beside the straight line. */
function drawn(i: number, points?: LatLng[]): RouteSegment {
  const [from, to] = [PLACES[i], PLACES[i + 1]]
  const controlPoints = points ?? [from.latlng, between(i), to.latlng]
  return {
    ...makeSegment(from.id, to.id, 20000, controlPoints.map(lngLat)),
    mode: 'offroad',
    control_points: controlPoints,
    elevation_gain: 40,
    elevation_loss: 30,
    elevation_estimated: true,
    elevation_profile: [
      { dist_m: 0, ele_m: 500 },
      { dist_m: 20000, ele_m: 510 },
    ],
  }
}

function routed(i: number): RouteSegment {
  const [from, to] = [PLACES[i], PLACES[i + 1]]
  return {
    ...makeSegment(from.id, to.id, 5000, [lngLat(from.latlng), lngLat(to.latlng)]),
    total_distance_m: 5400,
    elevation_gain: 700,
    elevation_loss: 600,
    approach_from: [lngLat(from.latlng), [from.latlng[1] + 0.001, from.latlng[0]]],
    sub_segments: [{ from_idx: 0, to_idx: 1, highway: 'track', surface: 'gravel' }] as RouteSegment['sub_segments'],
    elevation_profile: [
      { dist_m: 0, ele_m: 900 },
      { dist_m: 5400, ele_m: 950 },
    ],
  }
}

/** The answer of a router: a straight way. */
function wayBetween(from: LatLng, to: LatLng, details: object = {}) {
  const answer = okRoute([lngLat(from), lngLat(to)])
  const distance_m = cumulativeDistancesM([lngLat(from), lngLat(to)])[1]
  Object.assign(answer.features[0].properties, { distance_m, ...details })
  return answer
}

const routeOf = (...segments: RouteSegment[]) =>
  makeTestRoute({
    waypoints: PLACES.slice(0, segments.length + 1),
    segments,
    route_schema_version: 1,
    enrichment: { enrichment_version: 1, forest_pct: 0.5 },
  })

describe('useRoutePlanner keeps drawn legs', () => {
  const { reset, renderReady } = createCurrentStateFixture()

  beforeEach(async () => {
    await reset()
    getElevationAtVerticesChunkedMock.mockReset()
    getElevationAtVerticesChunkedMock.mockImplementation(async (line: GeoJSON.LineString) => {
      const lengthM = cumulativeDistancesM(line.coordinates).at(-1)!
      return [500, 530, 510].map((ele_m, i) => ({ dist_m: (lengthM * i) / 2, ele_m }))
    })
    computeInternalRouteMock.mockImplementation(async (from: LatLng, to: LatLng) => wayBetween(from, to))
  })

  async function renderWith(...segments: RouteSegment[]) {
    const { result } = await renderReady()
    await act(async () => result.current.loadRoute(routeOf(...segments)))
    return result
  }

  describe('drawing a leg', () => {
    it('leaves nothing of the replaced way', async () => {
      const result = await renderWith(routed(0))
      expect(result.current.routeStats?.forest_pct).toBe(0.5)
      await act(async () => result.current.makeSegmentOffroad(key('a', 'b')))

      const [segment] = result.current.segments
      expect(segment).toMatchObject({ mode: 'offroad', smooth: true, elevation_gain: 30, elevation_loss: 20 })
      expect(segment.control_points).toEqual([PLACES[0].latlng, PLACES[1].latlng])
      expect(segment).toMatchObject({ sub_segments: [] })
      expect(segment.total_distance_m).toBeUndefined()
      expect(segment.approach_from).toBeUndefined()
      expect(segment.distance_m).toBeGreaterThan(13000)
      expect(result.current.totals.distance_m).toBeCloseTo(segment.distance_m, 1)
      expect(result.current.elevationProfile!.at(-1)!.dist_m).toBeCloseTo(segment.distance_m, 1)
      expect(result.current.routeStats).toBeNull()
    })

    it('draws to the new place right after a move, without elevations when they cannot be loaded', async () => {
      const result = await renderWith(routed(0))
      computeInternalRouteMock.mockReturnValue(new Promise(() => {}))
      getElevationAtVerticesChunkedMock.mockRejectedValue(new Error('unavailable'))
      await act(async () => result.current.moveWaypoint('b', [47.2, 11.2]))
      await act(async () => result.current.makeSegmentOffroad(key('a', 'b')))

      const [segment] = result.current.segments
      expect(segment.mode).toBe('offroad')
      expect(segment.geometry!.coordinates.at(-1)).toEqual([11.2, 47.2])
      expect(segment.elevation_profile).toBeNull()
      expect(result.current.totals).toMatchObject({ elevation_gain: 0, elevation_loss: 0 })
      expect(result.current.isCalculating).toBe(false)
    })

    it('counts only the way details of the calculated legs', async () => {
      const result = await renderWith(routed(0), routed(1))
      computeInternalRouteMock.mockImplementation(async (from: LatLng, to: LatLng) =>
        wayBetween(from, to, { forest_pct: 1, forest_ranges: [{ from: 0, to: 1 }] }),
      )
      await act(async () => result.current.profile.setAndRecalculate({ profile: 'mtb' }))
      expect(result.current.routeStats?.forest_ranges).toHaveLength(2)

      await act(async () => result.current.makeSegmentOffroad(key('a', 'b')))
      expect(result.current.routeStats?.forest_ranges).toHaveLength(1)
      expect(result.current.routeStats!.forest_pct).toBeCloseTo(0.5, 2)
    })
  })

  it.each([
    ['at its start', 'b', 1],
    ['at its end', 'c', 1],
  ])('follows a moved waypoint %s and keeps its shape', async (_, moved, i) => {
    const result = await renderWith(routed(0), drawn(1), routed(2))
    const to: LatLng = [47.19, 11.17]
    await act(async () => result.current.moveWaypoint(moved, to))

    const segment = result.current.segments[i]
    expect(segment).toMatchObject({ mode: 'offroad', smooth: true })
    expect(segment.control_points).toEqual(
      moved === 'b' ? [to, between(1), PLACES[2].latlng] : [PLACES[1].latlng, between(1), to],
    )
    const coordinates = segment.geometry!.coordinates
    expect(coordinates.at(moved === 'b' ? 0 : -1)).toEqual([expect.closeTo(11.17, 8), expect.closeTo(47.19, 8)])
    // Only the way on the other side of the waypoint is calculated.
    expect(computeInternalRouteMock).toHaveBeenCalledOnce()
    const { totals, segments } = result.current
    const lengths = segments.map(leg => leg.total_distance_m ?? leg.distance_m)
    expect(totals.distance_m).toBeCloseTo(lengths[0] + lengths[1] + lengths[2], 0)
  })

  it('keeps a control point that did not lie on its waypoint', async () => {
    const beside: LatLng = [47.01, 11.01]
    const result = await renderWith(drawn(0, [beside, PLACES[1].latlng]))
    await act(async () => result.current.moveWaypoint('a', [47.02, 11]))
    expect(result.current.segments[0].control_points).toEqual([[47.02, 11], beside, PLACES[1].latlng])
  })

  it('draws straight between the waypoints when there are too few control points', async () => {
    const result = await renderWith(drawn(0, []))
    await act(async () => result.current.moveWaypoint('a', [47.02, 11]))
    expect(result.current.segments[0].control_points).toEqual([[47.02, 11], PLACES[1].latlng])

    await act(async () => result.current.removeControlPoint(key('a', 'b'), 0))
    expect(result.current.segments[0].control_points).toEqual([[47.02, 11], PLACES[1].latlng])
  })

  it.each(['profile', 'engine', 'router profile'])('stays when the %s changes', async change => {
    const brouter = vi
      .spyOn(await import('@/api/routes'), 'computeRoute')
      .mockImplementation(async ([from, to]) => wayBetween(from, to) as never)
    const result = await renderWith(routed(0), drawn(1))
    const kept = result.current.segments[1]
    // A saved route is calculated by another router only when its settings have changed.
    await act(async () => result.current.profile.setAndRecalculate({ profile: 'mtb' }))
    computeInternalRouteMock.mockClear()
    brouter.mockClear()

    if (change === 'profile') await act(async () => result.current.profile.setAndRecalculate({ profile: 'gravel' }))
    if (change !== 'profile') {
      await act(async () => result.current.setBrouterProfile('trekking'))
      await act(async () => result.current.setRoutingEngine('brouter'))
    }
    if (change === 'router profile') await act(async () => result.current.setBrouterProfile('fastbike'))

    const calls = change === 'profile' ? computeInternalRouteMock.mock.calls : brouter.mock.calls
    expect(calls).toHaveLength(change === 'router profile' ? 2 : 1)
    expect(result.current.segments).toHaveLength(2)
    expect(result.current.segments[1]).toBe(kept)
    expect(result.current).toMatchObject({ isCalculating: false, calculationError: null })
  })

  it('stays when the order of the waypoints changes around it', async () => {
    const result = await renderWith(routed(0), drawn(1), routed(2))
    const kept = result.current.segments[1]
    const [a, b, c, d] = result.current.waypoints
    await act(async () => result.current.reorderWaypoints([d, b, c, a]))
    expect(result.current.segments[1]).toBe(kept)
    expect(result.current.segments).toHaveLength(3)
  })

  it.each([
    [true, true],
    [true, false],
  ])('becomes one with the next drawing without the waypoint between them (smooth: %s, %s)', async (first, second) => {
    const result = await renderWith({ ...drawn(0), smooth: first }, { ...drawn(1), smooth: second })
    await act(async () => result.current.removeWaypoint('b'))

    expect(computeInternalRouteMock).not.toHaveBeenCalled()
    expect(result.current.segments).toHaveLength(1)
    const [segment] = result.current.segments
    expect(segment).toMatchObject({ from_waypoint: 'a', to_waypoint: 'c', mode: 'offroad', smooth: first && second })
    expect(segment.control_points).toEqual([PLACES[0].latlng, between(0), between(1), PLACES[2].latlng])
    expect(segment.elevation_profile).toHaveLength(3)
    expect(result.current.totals.distance_m).toBeCloseTo(segment.distance_m, 1)
  })

  it('gets its missing ends back before it is joined with the next drawing', async () => {
    const [a, b, c] = PLACES.map(waypoint => waypoint.latlng)
    const result = await renderWith(drawn(0, []), drawn(1, [between(1), c]))
    expect(result.current.segments.map(segment => segment.control_points)).toEqual([
      [a, b],
      [b, between(1), c],
    ])
    await act(async () => result.current.removeWaypoint('b'))
    expect(result.current.segments[0].control_points).toEqual([a, between(1), c])
  })

  it('stays when a place of an imported route beside it is removed', async () => {
    const route = routeOf(drawn(0), routed(1), routed(2))
    route.waypoints = route.waypoints.map(w => (w.id === 'b' ? { ...w, poi_name: 'Spring' } : w))
    const { result } = await renderReady()
    await act(async () => result.current.loadRoute(route))
    await act(async () => result.current.removeWaypoint('b'))
    // The place joins a drawing and a way, so there is no line to keep.
    expect(computeInternalRouteMock).toHaveBeenCalledOnce()
    expect(result.current.segments.map(segment => segment.mode)).toEqual(['routed', 'routed'])
  })

  describe('and the way details of a saved route behind it', () => {
    /** A saved route with details for the first and the last of three ways, the second one replaced by a drawing. */
    async function renderWithDetails() {
      const route = routeOf(routed(0), drawn(1), routed(2))
      const vertices = route.segments.map(segment => segment.geometry!.coordinates.length)
      const last = vertices[0] + vertices[1] - 2
      route.enrichment = {
        enrichment_version: 1,
        forest_pct: 0.4,
        forest_ranges: [
          { from: 0, to: 1 },
          { from: last, to: last + 1 },
        ],
        sac_ranges: { T2: [{ from: last, to: last + 1 }] },
      }
      const { result } = await renderReady()
      await act(async () => result.current.loadRoute(route))
      return result
    }

    // A smooth line starts and ends beside its waypoints by a rounding error.
    const rounded = (line: number[][]) => line.map(place => place.map(degrees => Number(degrees.toFixed(8))))
    const placesOf = (result: Awaited<ReturnType<typeof renderWithDetails>>) => {
      const { coordinates, forest_ranges, sac_ranges } = result.current.routeStats!
      return [...forest_ranges!, ...sac_ranges!.T2].map(({ from, to }) => rounded(coordinates.slice(from, to + 1)))
    }
    const lines = [routed(0), routed(2), routed(2)].map(segment => segment.geometry!.coordinates)

    it.each<[string, (planner: Awaited<ReturnType<typeof renderWithDetails>>['current']) => void]>([
      ['is reshaped', planner => planner.updateControlPoint(key('b', 'c'), 1, [47.17, 11.12])],
      ['gets more points', planner => planner.insertControlPoint(key('b', 'c'), 1, [47.17, 11.19])],
    ])('keep their place when the drawing %s', async (_, change) => {
      const result = await renderWithDetails()
      expect(placesOf(result)).toEqual(lines)
      const { distance_m } = result.current.segments[1]
      const before = result.current.segments.reduce((sum, segment) => sum + segment.distance_m, 0)

      getElevationAtVerticesChunkedMock.mockImplementationOnce(() => new Promise(() => {}))
      act(() => change(result.current))
      expect(placesOf(result)).toEqual(lines)

      // The elevations come with a denser line.
      await act(async () => change(result.current))
      expect(result.current.segments[1].geometry!.coordinates.length).toBeGreaterThan(500)
      expect(placesOf(result)).toEqual(lines)
      const after = before - distance_m + result.current.segments[1].distance_m
      expect(result.current.routeStats!.forest_pct).toBeCloseTo((0.4 * before) / after, 6)
    })

    it('keep their place when a way before them is calculated again', async () => {
      const result = await renderWithDetails()
      computeInternalRouteMock.mockImplementation(async (from: LatLng, to: LatLng) => {
        const answer = wayBetween(from, to)
        answer.features[0].geometry.coordinates.splice(1, 0, [11.04, 47.02], [11.06, 47.03])
        return answer
      })
      await act(async () => result.current.moveWaypoint('a', [47.01, 11.01]))
      const { coordinates, forest_ranges } = result.current.routeStats!
      expect(forest_ranges!.map(({ from, to }) => coordinates.slice(from, to + 1))).toEqual([lines[1]])
    })

    it('leave out a new way in the middle of a range', async () => {
      const route = routeOf(routed(0), drawn(1), routed(2))
      const vertices = route.segments.reduce((sum, { geometry }) => sum + geometry!.coordinates.length, 0)
      route.enrichment = { enrichment_version: 1, forest_ranges: [{ from: 0, to: vertices - 3 }] }
      const { result } = await renderReady()
      await act(async () => result.current.loadRoute(route))
      await act(async () => result.current.putSegmentOnWays(key('b', 'c')))
      const { coordinates, forest_ranges } = result.current.routeStats!
      expect(forest_ranges!.map(({ from, to }) => rounded(coordinates.slice(from, to + 1)))).toEqual([
        lines[0],
        lines[1],
      ])
    })

    it('keep their place when two drawings are joined', async () => {
      const route = routeOf(drawn(0), drawn(1), routed(2))
      route.enrichment = { enrichment_version: 1, forest_ranges: [{ from: 4, to: 5 }] }
      const { result } = await renderReady()
      await act(async () => result.current.loadRoute(route))
      await act(async () => result.current.removeWaypoint('b'))
      const { coordinates, forest_ranges } = result.current.routeStats!
      expect(rounded(coordinates.slice(forest_ranges![0].from, forest_ranges![0].to + 1))).toEqual(lines[1])
    })
  })

  it('is replaced by a way when the waypoint next to a calculated leg goes', async () => {
    const result = await renderWith(drawn(0), routed(1))
    await act(async () => result.current.removeWaypoint('b'))
    expect(computeInternalRouteMock).toHaveBeenCalledOnce()
    expect(result.current.segments).toMatchObject([{ from_waypoint: 'a', to_waypoint: 'c', mode: 'routed' }])
  })

  describe('while it is replaced by a way', () => {
    async function startReplacing(...segments: RouteSegment[]) {
      const result = await renderWith(...segments)
      const answers: ((value: unknown) => Promise<void>)[] = []
      computeInternalRouteMock.mockImplementation(
        () => new Promise(resolve => answers.push(value => act(async () => resolve(value)))),
      )
      await act(async () => result.current.putSegmentOnWays(key('a', 'b')))
      return { result, answers }
    }

    it('stays until the way is there', async () => {
      const { result, answers } = await startReplacing(drawn(0))
      expect(result.current.segments[0]).toMatchObject({ mode: 'offroad', elevation_gain: 40 })
      expect(result.current).toMatchObject({ isCalculating: true, canSave: false })
      await answers[0](wayBetween(PLACES[0].latlng, PLACES[1].latlng))
      expect(result.current.segments[0]).toMatchObject({ mode: 'routed', control_points: [] })
    })

    it('stays with its shape when there is no way, and can be edited and tried again', async () => {
      const { result, answers } = await startReplacing(drawn(0))
      const drawing = result.current.segments[0]
      await answers[0]({ status: 'no_route' })
      expect(result.current.segments[0]).toBe(drawing)
      expect(result.current.calculationError).toMatchObject({ status: 'no_route' })

      await act(() => result.current.retryFailedLegs())
      await answers[1]({ status: 'no_route' })
      await act(async () => result.current.updateControlPoint(key('a', 'b'), 1, [47.06, 11.02]))
      expect(result.current.segments[0].control_points).toEqual([PLACES[0].latlng, [47.06, 11.02], PLACES[1].latlng])
      expect(result.current).toMatchObject({ calculationError: null, isCalculating: false })
    })

    it('stays with its shape when the user wants it drawn, during the calculation and after a failure', async () => {
      const { result, answers } = await startReplacing(drawn(0))
      const drawing = result.current.segments[0]
      await act(async () => result.current.makeSegmentOffroad(key('a', 'b')))
      expect(result.current).toMatchObject({ isCalculating: false, segments: [drawing] })

      await act(async () => result.current.putSegmentOnWays(key('a', 'b')))
      await answers[1]({ status: 'no_route' })
      await act(async () => result.current.makeSegmentOffroad(key('a', 'b')))
      expect(result.current).toMatchObject({ calculationError: null, segments: [drawing] })
    })

    it('does not start again when the user asks for the way twice', async () => {
      const { result, answers } = await startReplacing(drawn(0))
      await act(async () => result.current.putSegmentOnWays(key('a', 'b')))
      expect(answers).toHaveLength(1)
      await answers[0](wayBetween(PLACES[0].latlng, PLACES[1].latlng))
      await act(async () => result.current.putSegmentOnWays(key('a', 'b')))
      expect(answers).toHaveLength(1)
      expect(result.current.segments[0].mode).toBe('routed')
    })

    it('is tried with another router alone when the ways of the saved route are unchanged', async () => {
      const brouter = vi
        .spyOn(await import('@/api/routes'), 'computeRoute')
        .mockImplementation(async ([from, to]) => wayBetween(from, to) as never)
      brouter.mockClear()
      const { result, answers } = await startReplacing(drawn(0), routed(1))
      const way = result.current.segments[1]
      await answers[0]({ status: 'no_route' })
      await act(async () => result.current.setRoutingEngine('brouter'))
      expect(brouter).toHaveBeenCalledOnce()
      expect(result.current.segments[0].mode).toBe('routed')
      expect(result.current.segments[1]).toBe(way)
    })

    it('leaves nothing to calculate for a router whose last way was replaced by a drawing', async () => {
      const brouter = vi.spyOn(await import('@/api/routes'), 'computeRoute')
      brouter.mockClear()
      const { result } = await startReplacing(drawn(0), routed(1))
      await act(async () => result.current.profile.setAndRecalculate({ profile: 'mtb' }))
      await act(async () => result.current.makeSegmentOffroad(key('a', 'b')))
      await act(async () => result.current.makeSegmentOffroad(key('b', 'c')))
      computeInternalRouteMock.mockClear()
      await act(async () => result.current.setRoutingEngine('brouter'))
      await act(async () => result.current.setRoutingEngine('badrouter'))
      expect(brouter).not.toHaveBeenCalled()
      expect(computeInternalRouteMock).not.toHaveBeenCalled()
    })

    it('follows its waypoint, and the way leads to the new place', async () => {
      const { result, answers } = await startReplacing(drawn(0))
      const to: LatLng = [47.12, 11.12]
      await act(async () => result.current.moveWaypoint('b', to))
      expect(result.current.segments[0].control_points).toEqual([PLACES[0].latlng, between(0), to])
      expect(computeInternalRouteMock.mock.lastCall!.slice(0, 2)).toEqual([PLACES[0].latlng, to])

      await answers[1]({ status: 'no_route' })
      const [segment] = result.current.segments
      expect(segment.mode).toBe('offroad')
      // The elevations of the moved line are loaded when it stays.
      expect(segment.elevation_profile!.map(p => p.ele_m)).toEqual([500, 530, 510])
    })

    it('is tried again from the new place after a failure, but joined with the next drawing as it is', async () => {
      const { result, answers } = await startReplacing(drawn(0), drawn(1))
      await answers[0]({ status: 'no_route' })
      await act(async () => result.current.moveWaypoint('b', [47.12, 11.12]))
      expect(answers).toHaveLength(2)
      await answers[1]({ status: 'no_route' })
      expect(result.current.segments.map(segment => segment.mode)).toEqual(['offroad', 'offroad'])

      await act(async () => result.current.removeWaypoint('b'))
      expect(result.current.segments.map(segment => segment.mode)).toEqual(['offroad'])
      expect(answers).toHaveLength(2)
    })

    it('is named after a gap in the notice, which offers to draw the first leg', async () => {
      const { result, answers } = await startReplacing(drawn(0), routed(1))
      await answers[0]({ status: 'timeout' })
      await act(async () => result.current.moveWaypoint('c', [47.22, 11.22]))
      await answers[1]({ status: 'no_route' })
      expect(result.current.calculationError).toMatchObject({ status: 'no_route', fromWaypointId: 'b' })
      await act(async () => result.current.makeSegmentOffroad(key('b', 'c')))
      expect(result.current.calculationError).toMatchObject({ status: 'timeout', fromWaypointId: 'a' })
    })

    it('is calculated with changed settings, but no longer after its failure was closed', async () => {
      const { result, answers } = await startReplacing(drawn(0))
      await act(async () => result.current.profile.setAndRecalculate({ profile: 'mtb' }))
      expect(answers).toHaveLength(2)
      await answers[1]({ status: 'no_route' })
      await act(async () => result.current.profile.setAndRecalculate({ profile: 'gravel' }))
      expect(answers).toHaveLength(3)
      await answers[2]({ status: 'no_route' })
      act(() => result.current.clearError())
      await act(async () => result.current.profile.setAndRecalculate({ profile: 'mtb' }))
      expect(answers).toHaveLength(3)
      expect(result.current).toMatchObject({ calculationError: null, isCalculating: false })
      expect(result.current.segments[0].mode).toBe('offroad')
    })
  })
})
