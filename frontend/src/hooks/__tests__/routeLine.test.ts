import { describe, expect, it } from 'vitest'
import type { RouteElevationPoint, RouteSegment } from '@/api/routes'
import { cumulativeDistancesM } from '@/lib/geoUtils'
import { buildCombinedProfileFromSegments } from '../routePlanner/geometry'
import { boundsOfRange, positionAtDistance, routeLineOf, routePartsOf } from '../routePlanner/routeLine'
import { makeSegment, makeWpList } from './useRoutePlanner.test-support'

// One degree of latitude along a meridian.
const [, DEGREE_M] = cumulativeDistancesM([
  [11, 0],
  [11, 1],
])
const line = (...metres: number[]) => metres.map(m => [11, m / DEGREE_M])
const flat = (...metres: number[]): RouteElevationPoint[] => metres.map(dist_m => ({ dist_m, ele_m: 500 }))
const leg = (from: string, to: string, metres: number[], changes: Partial<RouteSegment> = {}) => ({
  ...makeSegment(from, to, metres.at(-1)! - metres[0], line(...metres)),
  ...changes,
})
const metresAt = (route: NonNullable<ReturnType<typeof routeLineOf>>, distM: number) =>
  positionAtDistance(route, distM)[1] * DEGREE_M

describe('routeLineOf', () => {
  it('keeps the short crossing for GPX hover and bounds without changing the saved points', () => {
    const coords = [
      [179, 0],
      [-179, 0],
    ]
    const length = cumulativeDistancesM(coords)[1]
    const segment = leg('a', 'b', [0, length], {
      gpx_original: true,
      geometry: { type: 'LineString', coordinates: coords },
    })
    const route = routeLineOf([segment], makeWpList('a', 'b'), flat(0, length))!
    expect(positionAtDistance(route, length / 2)).toEqual([180, 0])
    expect(boundsOfRange(route, 0, length)).toEqual([179, 0, 181, 0])
    expect(coords[1][0]).toBe(-179)
  })

  it('has no line without elevations or without a way', () => {
    const segments = [leg('a', 'b', [0, 1000])]
    expect(routeLineOf(segments, makeWpList('a', 'b'), null)).toBeNull()
    expect(routeLineOf(segments, makeWpList('a', 'b'), [])).toBeNull()
    expect(routeLineOf([], [], flat(0, 1000))).toBeNull()
  })

  it('finds places between the points of the line, no matter where the profile has samples', () => {
    const route = routeLineOf([leg('a', 'b', [0, 100, 1000])], makeWpList('a', 'b'), flat(0, 700, 1000))!
    for (const distM of [0, 50, 100, 640, 1000]) expect(metresAt(route, distM)).toBeCloseTo(distM, 3)
    expect(metresAt(route, -20)).toBe(0)
    expect(metresAt(route, 1200)).toBeCloseTo(1000, 3)
  })

  it('follows the order of the waypoints', () => {
    const segments = [leg('b', 'c', [1000, 3000]), leg('a', 'b', [0, 1000])]
    const route = routeLineOf(segments, makeWpList('a', 'b', 'c'), flat(0, 3000))!
    expect(metresAt(route, 400)).toBeCloseTo(400, 3)
    expect(metresAt(route, 2100)).toBeCloseTo(2100, 3)
  })

  it('runs over the approaches, or leaves them out when the lengths do', () => {
    const approaches = { approach_from: line(0, 500), approach_to: line(1500, 1700) }
    const withApproaches = leg('a', 'b', [500, 1500], { ...approaches, total_distance_m: 1700 })
    const covered = routeLineOf([withApproaches], makeWpList('a', 'b'), flat(0, 1700))!
    for (const distM of [0, 200, 500, 900, 1600, 1700]) expect(metresAt(covered, distM)).toBeCloseTo(distM, 3)

    const onlyWay = leg('a', 'b', [500, 1500], { ...approaches, total_distance_m: 1000 })
    const uncovered = routeLineOf([onlyWay], makeWpList('a', 'b'), flat(0, 1000))!
    for (const distM of [0, 200, 1000]) expect(metresAt(uncovered, distM)).toBeCloseTo(500 + distM, 3)
  })

  it('runs over approaches that only the saved profile covers', () => {
    const old = leg('a', 'b', [500, 1500], { approach_from: line(0, 500) })
    const route = routeLineOf([old], makeWpList('a', 'b'), flat(0, 500, 1500))!
    for (const distM of [0, 250, 500, 1000, 1500]) expect(metresAt(route, distM)).toBeCloseTo(distM, 3)

    const withNext = routeLineOf([old, leg('b', 'c', [1500, 2500])], makeWpList('a', 'b', 'c'), flat(0, 2500))!
    for (const distM of [0, 500, 2000, 2500]) expect(metresAt(withNext, distM)).toBeCloseTo(distM, 3)
  })

  it('is not stretched by a last leg without a length', () => {
    const segments = [
      leg('a', 'b', [0, 1000], { elevation_profile: flat(0, 1000) }),
      leg('b', 'c', [1000, 2000]),
      leg('c', 'd', [2000, 2000]),
    ]
    const places = makeWpList('a', 'b', 'c', 'd')
    const profile = buildCombinedProfileFromSegments(segments, places)!
    expect(profile.at(-1)).toEqual({ dist_m: expect.closeTo(2000, 3), ele_m: null })
    const route = routeLineOf(segments, places, profile)!
    for (const distM of [500, 1000, 1500, 2000]) expect(metresAt(route, distM)).toBeCloseTo(distM, 3)
  })

  it('spreads a saved profile of a slightly different length over the whole line', () => {
    const route = routeLineOf([leg('a', 'b', [0, 1000])], makeWpList('a', 'b'), flat(0, 980))!
    expect(metresAt(route, 490)).toBeCloseTo(500, 3)
    expect(metresAt(route, 980)).toBeCloseTo(1000, 3)
  })
})

describe('boundsOfRange', () => {
  const corner = leg('a', 'b', [0, 1000], {
    geometry: { type: 'LineString', coordinates: [...line(0, 500), [11.001, 500 / DEGREE_M]] },
    distance_m: 500 + 0.001 * DEGREE_M,
  })
  const route = routeLineOf([corner], makeWpList('a', 'b'), flat(0, corner.distance_m))!

  it('covers the line between both distances, in either order', () => {
    const bounds = boundsOfRange(route, 200, corner.distance_m)!
    expect(bounds[0]).toBeCloseTo(11, 9)
    expect(bounds[1] * DEGREE_M).toBeCloseTo(200, 3)
    expect(bounds[2]).toBeCloseTo(11.001, 9)
    expect(bounds[3] * DEGREE_M).toBeCloseTo(500, 3)
    expect(boundsOfRange(route, corner.distance_m, 200)).toEqual(bounds)
  })

  it('has none for a single place', () => {
    expect(boundsOfRange(route, 300, 300)).toBeNull()
  })
})

describe('routePartsOf', () => {
  const metres = (part: { coords: GeoJSON.Position[] }) => part.coords.map(([, lat]) => Math.round(lat * DEGREE_M))
  const rounded = (part: { distancesM: number[] }) => part.distancesM.map(Math.round)

  it('joins the legs in the order of the waypoints and measures like the chart', () => {
    const segments = [leg('b', 'c', [1000, 3000]), leg('a', 'b', [0, 1000])]
    const [part, ...others] = routePartsOf(segments, makeWpList('a', 'b', 'c'), flat(0, 3060))
    expect(others).toEqual([])
    expect(metres(part)).toEqual([0, 1000, 1000, 3000])
    expect(rounded(part)).toEqual([0, 1020, 1020, 3060])
  })

  it('never joins what a missing leg keeps apart', () => {
    const segments = [leg('a', 'b', [0, 1000]), leg('c', 'd', [2000, 3000])]
    const parts = routePartsOf(segments, makeWpList('a', 'b', 'c', 'd'), null)
    expect(parts.map(metres)).toEqual([
      [0, 1000],
      [2000, 3000],
    ])
    expect(parts.map(rounded)).toEqual([
      [0, 1000],
      [1000, 2000],
    ])
    const withoutLine = leg('b', 'c', [1000, 2000], { geometry: null as never })
    expect(routePartsOf([segments[0], withoutLine, segments[1]], makeWpList('a', 'b', 'c', 'd'), null)).toHaveLength(2)
  })

  it('contains the approaches, also when the axis leaves them out', () => {
    const approaches = { approach_from: line(0, 500), approach_to: line(1500, 1700) }
    const covered = leg('a', 'b', [500, 1500], { ...approaches, total_distance_m: 1700 })
    const [whole] = routePartsOf([covered], makeWpList('a', 'b'), null)
    expect(metres(whole)).toEqual([0, 500, 1500, 1700])
    expect(rounded(whole)).toEqual([0, 500, 1500, 1700])
    const [onlyWay] = routePartsOf([{ ...covered, total_distance_m: 1000 }], makeWpList('a', 'b'), flat(0, 1000))
    expect(metres(onlyWay)).toEqual([0, 500, 1500, 1700])
    expect(rounded(onlyWay)).toEqual([0, 0, 1000, 1000])
  })

  it('uses the placed axis with a missing, empty or zero-length profile', () => {
    const approaches = { approach_from: line(0, 500), approach_to: line(1500, 1700) }
    const segments = [leg('a', 'b', [500, 1500], { ...approaches, total_distance_m: 1000 })]
    const waypoints = makeWpList('a', 'b')
    const withoutProfile = routePartsOf(segments, waypoints, null)
    expect(rounded(withoutProfile[0])).toEqual([0, 0, 1000, 1000])
    expect(routePartsOf(segments, waypoints, [])).toEqual(withoutProfile)
    expect(routePartsOf(segments, waypoints, flat(0, 0))).toEqual(withoutProfile)
  })

  it('has none without a line', () => {
    expect(routePartsOf([], makeWpList('a'), null)).toEqual([])
  })
})
