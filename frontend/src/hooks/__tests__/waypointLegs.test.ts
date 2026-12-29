import { describe, it, expect } from 'vitest'
import type { RouteSegment, RouteWaypoint } from '@/api/routes'
import { combinedCoordinates, segmentTotals } from '../routePlanner/geometry'
import { joinProfiles, placeSegments } from '../routePlanner/routeAxis'
import { routeWithGeometryFallback, sampleViaPointsFromGeometry } from '../routePlanner/legacyGeometry'
import { cumulativeDistancesM } from '@/lib/geoUtils'
import { joinLegs, placeOnLine, placeOnRecalculatedLine, splitAtWaypoints } from '../routePlanner/waypointLegs'
import { makeTestRoute, makeWpList } from './useRoutePlanner.test-support'

const via = (id: string, lat: number, lng = 11): RouteWaypoint => ({
  id,
  latlng: [lat, lng],
  type: 'via',
  poi_name: id,
})
const straight = Array.from({ length: 11 }, (_, i) => [11, 47 + i * 0.001])
// Six vertices out, the same way back.
const outAndBack = [...straight.slice(0, 6), ...straight.slice(0, 5).reverse()]

describe('placeOnLine', () => {
  it('keeps the travel order on an out-and-back route', () => {
    const waypoints = [via('out', 47.002), via('turn', 47.005), via('back', 47.002)]
    expect(placeOnLine(outAndBack, waypoints)).toEqual({ waypoints, cuts: [2, 5, 8] })
  })

  it('sorts waypoints that are not listed in travel order', () => {
    const [late, early] = [via('late', 47.008), via('early', 47.002)]
    expect(placeOnLine(straight, [late, early])).toEqual({ waypoints: [early, late], cuts: [2, 8] })
  })

  it('gives waypoints at the same place and at the ends their own vertices', () => {
    const waypoints = [via('at-start', 47), via('a', 47.004), via('b', 47.004), via('at-end', 47.01)]
    const placement = placeOnLine(straight, waypoints)!
    expect(placement.waypoints).toEqual(waypoints)
    expect(placement.cuts[0]).toBe(1)
    expect(placement.cuts[2]).toBe(placement.cuts[1] + 1)
    expect(placement.cuts[3]).toBe(9)
  })

  it('accepts a waypoint beside the line', () => {
    expect(placeOnLine(straight, [via('summit', 47.006, 11.003)])?.cuts).toEqual([6])
  })

  it('reports a line with too few vertices', () => {
    expect(placeOnLine(straight.slice(0, 3), [via('a', 47.001), via('b', 47.001)])).toBeNull()
  })
})

describe('placeOnRecalculatedLine', () => {
  it('uses the earlier progress where the route passes a place twice', () => {
    const waypoints = [via('hut', 47.002)]
    expect(placeOnRecalculatedLine(outAndBack, waypoints, [0.2])).toEqual([2])
    expect(placeOnRecalculatedLine(outAndBack, waypoints, [0.8])).toEqual([8])
  })
})

describe('splitAtWaypoints', () => {
  const waypoints = makeWpList('start', 'a', 'b', 'end')
  const elevations = [500, 520, 540, 530, 510, 515, 560, 600, 590, 580, 570]
  const cumulative = cumulativeDistancesM(straight)
  const segment: RouteSegment = {
    from_waypoint: 'start',
    to_waypoint: 'end',
    mode: 'routed',
    geometry: { type: 'LineString', coordinates: straight },
    control_points: [],
    smooth: true,
    distance_m: cumulative[10],
    total_distance_m: cumulative[10],
    elevation_gain: 100,
    elevation_loss: 50,
    approach_from: [
      [11, 47],
      [11, 47],
    ],
    approach_to: [
      [11, 47.01],
      [11, 47.01],
    ],
    sub_segments: [
      { from_idx: 0, to_idx: 4, from_dist_m: 0, to_dist_m: cumulative[4], highway: 'track', surface: 'gravel' },
      {
        from_idx: 4,
        to_idx: 10,
        from_dist_m: cumulative[4],
        to_dist_m: cumulative[10],
        highway: 'path',
        surface: 'ground',
      },
    ],
    elevation_profile: elevations.map((ele_m, i) => ({ dist_m: cumulative[i], ele_m })),
  }
  const legs = splitAtWaypoints(segment, waypoints, [3, 7])

  it('connects neighbouring waypoints and preserves line, profile and totals', () => {
    expect(legs.map(leg => [leg.from_waypoint, leg.to_waypoint])).toEqual([
      ['start', 'a'],
      ['a', 'b'],
      ['b', 'end'],
    ])
    expect(combinedCoordinates(legs)).toEqual([...straight.slice(0, 4), ...straight.slice(3, 8), ...straight.slice(7)])
    const profile = joinProfiles(placeSegments(legs))!
    expect(profile.map(p => p.ele_m)).toEqual(elevations)
    for (const [i, point] of profile.entries()) expect(point.dist_m).toBeCloseTo(cumulative[i], 6)

    const totals = segmentTotals(legs)
    expect(totals.distance_m).toBeCloseTo(cumulative[10], 6)
    expect(totals.elevation_gain).toBeCloseTo(100, 6)
    expect(totals.elevation_loss).toBeCloseTo(50, 6)
    // Raw climbs per leg are 40, 90 and 0 m. They share the smoothed total of 100 m.
    expect(legs.map(leg => Math.round(leg.elevation_gain))).toEqual([31, 69, 0])
  })

  it('moves way details to the leg they belong to', () => {
    expect(legs.map(leg => leg.sub_segments!.map(sub => [sub.highway, sub.from_idx, sub.to_idx]))).toEqual([
      [['track', 0, 3]],
      [
        ['track', 0, 1],
        ['path', 1, 4],
      ],
      [['path', 0, 3]],
    ])
    expect(legs[1].sub_segments![0].from_dist_m).toBe(0)
    expect(legs[1].sub_segments![1].from_dist_m).toBeCloseTo(cumulative[4] - cumulative[3], 6)
    expect(legs[1].sub_segments![1].to_dist_m).toBeCloseTo(legs[1].distance_m, 6)
  })

  it('leaves the approaches on the outer legs', () => {
    expect(legs.map(leg => [leg.approach_from != null, leg.approach_to != null])).toEqual([
      [true, false],
      [false, false],
      [false, true],
    ])
  })

  it('is undone by joining the legs again', () => {
    const joined = joinLegs(joinLegs(legs[0], legs[1])!, legs[2])!
    expect([joined.from_waypoint, joined.to_waypoint]).toEqual(['start', 'end'])
    expect(joined.geometry!.coordinates).toEqual(straight)
    expect(joined.elevation_profile!.map(p => p.ele_m)).toEqual(elevations)
    for (const [i, point] of joined.elevation_profile!.entries()) expect(point.dist_m).toBeCloseTo(cumulative[i], 6)
    expect(joined.distance_m).toBeCloseTo(segment.distance_m, 6)
    expect(joined.total_distance_m).toBeCloseTo(segment.total_distance_m!, 6)
    expect(joined.elevation_gain).toBeCloseTo(100, 6)
    expect([joined.approach_from, joined.approach_to]).toEqual([segment.approach_from, segment.approach_to])
    // The cuts split both ways once more, without a gap.
    expect(joined.sub_segments!.map(sub => [sub.highway, sub.from_idx, sub.to_idx])).toEqual([
      ['track', 0, 3],
      ['track', 3, 4],
      ['path', 4, 7],
      ['path', 7, 10],
    ])
    expect(joined.sub_segments!.at(-1)!.to_dist_m).toBeCloseTo(cumulative[10], 6)
  })

  it('keeps the gaps at the ends of a route saved without the parts of its first and last way', () => {
    const older = [
      { from_idx: 2, to_idx: 8, from_dist_m: 0, to_dist_m: cumulative[6], highway: 'path', surface: 'ground' },
    ]
    const [first, second, third] = splitAtWaypoints({ ...segment, sub_segments: older }, waypoints, [3, 7])
    const ranges = (leg: RouteSegment) => leg.sub_segments!.map(sub => [sub.from_idx, sub.to_idx])
    expect([first, second, third].map(ranges)).toEqual([[[2, 3]], [[0, 4]], [[0, 1]]])
    expect(ranges(joinLegs(joinLegs(first, second)!, third)!)).toEqual([
      [2, 3],
      [3, 7],
      [7, 8],
    ])
  })

  it('ends the legs at their waypoints also where the profile has few samples or none', () => {
    const profile = [0, 2, 6, 10].map((vertex, i) => ({ dist_m: cumulative[vertex], ele_m: [500, 520, null, 580][i] }))
    const sparse = splitAtWaypoints({ ...segment, elevation_profile: profile }, waypoints, [1, 7])

    const lengths = placeSegments(sparse).map(({ lengthM }) => lengthM)
    for (const [i, lengthM] of lengths.entries()) expect(lengthM).toBeCloseTo(cumulative[[1, 6, 3][i]], 6)
    expect(joinProfiles(placeSegments(sparse))!.map(p => p.ele_m && Math.round(p.ele_m))).toEqual([
      500,
      510,
      520,
      null,
      null,
      580,
    ])
  })

  it('keeps a step in the elevations at a cut', () => {
    const step = [500, 520, 560, 570].map((ele_m, i) => ({ dist_m: cumulative[[0, 5, 5, 10][i]], ele_m }))
    const legsAtStep = splitAtWaypoints({ ...segment, elevation_profile: step }, makeWpList('start', 'a', 'end'), [5])
    expect(joinProfiles(placeSegments(legsAtStep))!.map(p => p.ele_m)).toEqual([500, 520, 560, 570])
  })

  it('keeps a gap that begins with the last sample', () => {
    const profile = [500, 520, 560, null].map((ele_m, i) => ({ dist_m: cumulative[[0, 5, 10, 10][i]], ele_m }))
    const legs = splitAtWaypoints({ ...segment, elevation_profile: profile }, makeWpList('start', 'a', 'end'), [5])
    expect(joinProfiles(placeSegments(legs))!.map(p => p.ele_m)).toEqual([500, 520, 560, null])
  })

  it('shares the climb by distance without elevation data', () => {
    const flat = splitAtWaypoints({ ...segment, elevation_profile: null }, waypoints, [5, 6])
    expect(flat.map(leg => Math.round(leg.elevation_gain))).toEqual([50, 10, 40])
    expect(flat.every(leg => leg.elevation_profile === null)).toBe(true)
  })

  it('splits an original GPX leg strictly by vertex index even below 1 m and rejoins with nulls intact', () => {
    const denseCoords = [
      [11, 47],
      [11.000002, 47], // ~0.15 m
      [11.000004, 47], // ~0.15 m
      [11.001, 47],
    ]
    const denseCum = cumulativeDistancesM(denseCoords)
    const denseProfile = [null, 500, null, 0].map((ele_m, i) => ({ dist_m: denseCum[i], ele_m }))
    const original: RouteSegment = {
      from_waypoint: 'start',
      to_waypoint: 'end',
      mode: 'routed',
      gpx_original: true,
      geometry: { type: 'LineString', coordinates: denseCoords },
      control_points: [],
      smooth: false,
      distance_m: denseCum.at(-1)!,
      total_distance_m: denseCum.at(-1)!,
      elevation_gain: 0,
      elevation_loss: 0,
      elevation_profile: denseProfile,
    }
    const splitWps: RouteWaypoint[] = [
      { id: 'start', latlng: [47, 11], type: 'start' },
      { id: 'mid', latlng: [47, 11.000002], type: 'via' },
      { id: 'end', latlng: [47, 11.001], type: 'end' },
    ]
    const [left, right] = splitAtWaypoints(original, splitWps, [1])
    expect(left.gpx_original).toBe(true)
    expect(right.gpx_original).toBe(true)
    expect(left.geometry!.coordinates).toEqual(denseCoords.slice(0, 2))
    expect(right.geometry!.coordinates).toEqual(denseCoords.slice(1))
    expect(left.elevation_profile).toEqual([
      { dist_m: 0, ele_m: null },
      { dist_m: denseCum[1], ele_m: 500 },
    ])
    expect(right.elevation_profile![0]).toEqual({ dist_m: 0, ele_m: 500 })
    expect(right.elevation_profile!.map(p => p.ele_m)).toEqual([500, null, 0])
    expect(right.elevation_profile!.at(-1)!.dist_m).toBeCloseTo(denseCum[3] - denseCum[1], 6)

    const rejoined = joinLegs(left, right)!
    expect(rejoined).not.toBeNull()
    expect(rejoined.gpx_original).toBe(true)
    expect(rejoined.geometry!.coordinates).toEqual(denseCoords)
    expect(rejoined.elevation_profile!.map(p => p.ele_m)).toEqual([null, 500, null, 0])
    for (const [i, p] of rejoined.elevation_profile!.entries()) expect(p.dist_m).toBeCloseTo(denseCum[i], 6)

    // Never merge an original with a calculated leg or mark a mixed leg as original.
    expect(joinLegs(left, { ...right, gpx_original: undefined })).toBeNull()
    expect(joinLegs({ ...left, gpx_original: undefined }, right)).toBeNull()
    // Mismatched elevation at shared vertex prevents lossless original join.
    expect(
      joinLegs(left, {
        ...right,
        elevation_profile: right.elevation_profile!.map((p, i) => (i === 0 ? { ...p, ele_m: 501 } : p)),
      }),
    ).toBeNull()
  })
})

describe('joinLegs', () => {
  // As the API delivers it: without empty lists.
  const leg = (from: number, to: number, overrides: Partial<RouteSegment> = {}) =>
    ({
      from_waypoint: `w${from}`,
      to_waypoint: `w${to}`,
      mode: 'routed',
      geometry: { type: 'LineString', coordinates: straight.slice(from, to + 1) },
      distance_m: (to - from) * 100,
      ...overrides,
    }) as RouteSegment

  it('keeps the length of the legs when one has no elevations', () => {
    const first = leg(0, 4, {
      total_distance_m: 900,
      elevation_profile: [0, 700].map(dist_m => ({ dist_m, ele_m: 1 })),
    })
    const second = leg(4, 10, { elevation_profile: null })
    expect(segmentTotals([joinLegs(first, second)!]).distance_m).toBeCloseTo(
      segmentTotals([first, second]).distance_m,
      6,
    )
  })

  it('joins legs without elevations or way details', () => {
    expect(joinLegs(leg(0, 4), leg(4, 10))).toMatchObject({
      distance_m: 1000,
      elevation_profile: null,
      sub_segments: [],
    })
  })

  it.each([
    ['an offroad leg', {}, { mode: 'offroad' }],
    ['no line', {}, { geometry: undefined }],
    ['a gap between them', {}, { geometry: { type: 'LineString', coordinates: straight.slice(5) } }],
    ['a way to the waypoint', { approach_to: [straight[4], [11.001, 47.004]] }, {}],
    ['a way from the waypoint', {}, { approach_from: [[11.001, 47.004], straight[4]] }],
  ] as [string, Partial<RouteSegment>, Partial<RouteSegment>][])('leaves legs apart with %s', (_, first, second) => {
    expect(joinLegs(leg(0, 4, first), leg(4, 10, second))).toBeNull()
  })
})

describe('routeWithGeometryFallback', () => {
  it('uses the end of the line when only the start was saved', () => {
    const route = routeWithGeometryFallback(
      makeTestRoute({
        waypoints: [{ id: 's', latlng: [47, 11], type: 'start' }],
        segments: [],
        geometry_geojson: JSON.stringify({ type: 'LineString', coordinates: straight }),
      }),
    )
    expect(route.waypoints.map(wp => wp.type)).toEqual(['start', 'end'])
    expect(route.waypoints[1].latlng).toEqual([47.01, 11])
    expect(new Set(route.waypoints.map(wp => wp.id)).size).toBe(2)
  })

  it('takes the ends from the line when the waypoints were stored without ID and position', () => {
    const unreadable = Array.from({ length: 4 }, () => ({
      id: '',
      latlng: [0, 0] as [number, number],
      type: 'via' as const,
    }))
    const route = routeWithGeometryFallback(
      makeTestRoute({
        waypoints: unreadable,
        segments: [],
        geometry_geojson: JSON.stringify({ type: 'LineString', coordinates: straight }),
      }),
    )
    expect(route.waypoints.map(wp => wp.latlng)).toEqual([
      [47, 11],
      [47.01, 11],
    ])
    expect(new Set(route.waypoints.map(wp => wp.id)).size).toBe(2)
    expect(route.segments.map(seg => seg.geometry?.coordinates)).toEqual([straight])
  })

  it('splits a line of two vertices without changing its course', () => {
    const route = routeWithGeometryFallback(
      makeTestRoute({
        waypoints: [
          { id: 's', latlng: [47, 11], type: 'start' },
          via('a', 47.0025),
          via('b', 47.0075),
          { id: 'e', latlng: [47.01, 11], type: 'end' },
        ],
        segments: [],
        geometry_geojson: JSON.stringify({ type: 'LineString', coordinates: [straight[0], straight[10]] }),
        total_distance_m: 1000,
      }),
    )
    expect(route.waypoints.map(wp => wp.type)).toEqual(['start', 'via', 'via', 'end'])
    expect(route.segments.map(seg => Math.round(seg.distance_m / 50) * 50)).toEqual([250, 500, 250])
    expect(combinedCoordinates(route.segments).every(([lng]) => lng === 11)).toBe(true)
  })
})

describe('sampleViaPointsFromGeometry with preferred vertices', () => {
  const long = { type: 'LineString' as const, coordinates: Array.from({ length: 1001 }, (_, i) => [11, i / 1000]) }
  const sampled = (preferred: number[]) =>
    sampleViaPointsFromGeometry(long, 25, preferred).map(([lat]) => Math.round(lat * 1000))

  it('moves the samples to them, in line order', () => {
    const vertices = sampled([3, 650])
    expect(vertices).toHaveLength(25)
    expect(vertices).toEqual(expect.arrayContaining([3, 650]))
    expect(vertices).toEqual([...vertices].sort((a, b) => a - b))
  })

  it.each([1, 15, 24, 25, 26, 140])('covers the whole line with %i of them close together', count => {
    const vertices = [0, ...sampled(Array.from({ length: count }, (_, i) => i + 1)), 1000]
    const gaps = vertices.slice(1).map((vertex, i) => vertex - vertices[i])
    // Evenly spread samples are 38 or 39 vertices apart.
    expect(Math.max(...gaps)).toBeLessThanOrEqual(2 * 39)
  })
})
