import { describe, expect, it } from 'vitest'
import type { RouteSegment } from '@/api/routes'
import { buildProfile, buildSubSegmentRanges } from '@/components/route-planner/RouteProfileChart'
import { cumulativeDistancesM } from '@/lib/geoUtils'
import { buildProfileToCoordMap } from '../profileToCoordMap'
import { segmentsInWaypointOrder, segmentTotals } from '../routePlanner/geometry'
import { joinProfiles, placeSegments, segmentLengthM } from '../routePlanner/routeAxis'
import { makeWpList } from './useRoutePlanner.test-support'

// One degree of latitude along a meridian.
const DEGREE_M = cumulativeDistancesM([
  [11, 0],
  [11, 1],
])[1]
const point = (metres: number) => [11, metres / DEGREE_M]
const line = (...metres: number[]) => metres.map(point)
const flat = (...metres: number[]) => metres.map(dist_m => ({ dist_m, ele_m: 100 + dist_m / 100 }))

/** 500 m approach, 1000 m way and 500 m drawn line. */
function approachWayDrawn(): RouteSegment[] {
  const shared = { control_points: [], smooth: true, elevation_gain: 0, elevation_loss: 0 }
  return [
    {
      ...shared,
      from_waypoint: 'a',
      to_waypoint: 'b',
      mode: 'routed',
      approach_from: line(0, 500),
      geometry: { type: 'LineString', coordinates: line(500, 1000, 1500) },
      distance_m: 1000,
      total_distance_m: 1500,
      sub_segments: [
        { from_idx: 0, to_idx: 2, from_dist_m: 0, to_dist_m: 1000, highway: 'track', surface: 'gravel' },
      ] as RouteSegment['sub_segments'],
      elevation_profile: flat(0, 500, 1000, 1500),
    },
    {
      ...shared,
      from_waypoint: 'b',
      to_waypoint: 'c',
      mode: 'offroad',
      geometry: { type: 'LineString', coordinates: line(1500, 2000) },
      distance_m: 500,
      elevation_profile: flat(0, 500),
    },
  ]
}

describe('distance axis of a route', () => {
  it('gives totals, profile, chart and map the same positions after an approach', () => {
    const segments = approachWayDrawn()
    const profile = joinProfiles(placeSegments(segments))!

    expect(segmentTotals(segments).distance_m).toBe(2000)
    expect(profile.map(p => p.dist_m)).toEqual([0, 500, 1000, 1500, 2000])

    const offroad = buildProfile(profile, segments).filter(p => p.isOffroad)
    expect(offroad.map(p => p.distanceKm)).toEqual([1.5, 2])
    expect(buildSubSegmentRanges(segments)).toMatchObject([
      { startDistM: expect.closeTo(500, 3), endDistM: expect.closeTo(1500, 3), highway: 'track' },
      { startDistM: 1500, endDistM: 2000, highway: 'offroad' },
    ])

    const mapped = buildProfileToCoordMap(segments, makeWpList('a', 'b', 'c'))!
    expect(mapped.profile).toEqual(profile)
    expect(mapped.map.map(i => mapped.coords[i])).toEqual(line(0, 500, 1000, 1500, 2000))
  })

  it('does not count approaches that the profile leaves out', () => {
    const [routed, drawn] = approachWayDrawn()
    routed.elevation_profile = flat(0, 500, 1000)

    const placed = placeSegments([routed, drawn])

    expect(placed.map(p => [p.startM, p.lineStartM])).toEqual([
      [0, 0],
      [1000, 1000],
    ])
    const mapped = buildProfileToCoordMap([routed, drawn], makeWpList('a', 'b', 'c'))!
    expect(mapped.map.map(i => mapped.coords[i])).toEqual(line(500, 1000, 1500, 2000))
  })

  it('finds the map position by distance on a line with fewer points than the profile', () => {
    const [, drawn] = approachWayDrawn()
    drawn.geometry = { type: 'LineString', coordinates: line(0, 100, 1000) }
    drawn.distance_m = 1000
    drawn.elevation_profile = flat(0, 100, 200, 300, 400, 500, 600, 700, 800, 900, 1000)

    expect(buildProfileToCoordMap([drawn], makeWpList('b', 'c'))!.map).toEqual([0, 1, 1, 1, 1, 1, 2, 2, 2, 2, 2])
  })

  it('places way details where they lie on the line, after a partial first way', () => {
    const [routed] = approachWayDrawn()
    // The router counts these distances from the first junction, at 500 m of the line.
    routed.sub_segments = [
      { from_idx: 1, to_idx: 2, from_dist_m: 0, to_dist_m: 500, highway: 'path', surface: 'ground' },
    ] as RouteSegment['sub_segments']

    expect(buildSubSegmentRanges([routed])).toMatchObject([
      { startDistM: expect.closeTo(1000, 3), endDistM: expect.closeTo(1500, 3), highway: 'path' },
    ])
  })

  it('leaves a gap as long as the segment, including its approaches, when it has no profile', () => {
    const [routed, drawn] = approachWayDrawn()
    routed.elevation_profile = null
    const segments = [routed, drawn]

    const profile = joinProfiles(placeSegments(segments))
    expect(profile).toEqual([
      { dist_m: 0, ele_m: null },
      { dist_m: 750, ele_m: null },
      { dist_m: 1500, ele_m: 100 },
      { dist_m: 2000, ele_m: 105 },
    ])
    const mapped = buildProfileToCoordMap(segments, makeWpList('a', 'b', 'c'))!
    expect(mapped.profile).toEqual(profile)
    expect(mapped.map).toHaveLength(4)
    expect(mapped.coords[mapped.map[0]]).toEqual(point(0))
    expect(mapped.coords[mapped.map[2]]).toEqual(point(1500))
  })

  it('does not connect the elevations across the part of a segment that has none', () => {
    const [routed, drawn] = approachWayDrawn()
    routed.elevation_profile = flat(0, 500)

    expect(joinProfiles(placeSegments([routed, drawn]))).toEqual([
      ...flat(0, 500),
      { dist_m: 1000, ele_m: null },
      { dist_m: 1500, ele_m: 100 },
      { dist_m: 2000, ele_m: 105 },
    ])
    routed.elevation_profile = null
    expect(joinProfiles(placeSegments([drawn, routed]))).toEqual([
      ...flat(0, 500),
      { dist_m: 1250, ele_m: null },
      { dist_m: 2000, ele_m: null },
    ])
  })

  it.each([
    ['its own profile', { elevation_profile: flat(0, 1490) }, 1490],
    ['the total without a profile', { elevation_profile: null }, 1500],
    ['the total when elevations are missing at the end', { elevation_profile: flat(0, 500) }, 1500],
    ['the routed line when the total ends early too', { elevation_profile: flat(0, 500), total_distance_m: 500 }, 1000],
    ['the total for a single sample', { elevation_profile: flat(0) }, 1500],
    [
      'its own profile when the recorded distance exceeds the line',
      { elevation_profile: flat(0, 1000), distance_m: 1100, total_distance_m: undefined },
      1000,
    ],
    ['the routed line without a total', { elevation_profile: null, total_distance_m: undefined }, 1000],
  ])('takes the length of a segment from %s', (_, changes, expected) => {
    expect(segmentLengthM({ ...approachWayDrawn()[0], ...changes })).toBe(expected)
  })

  it.each([
    [10000, 9000],
    [40, 5],
  ])('does not take a line of %i m for one of %i m when elevations end there', (lineM, profileEndM) => {
    const [, drawn] = approachWayDrawn()
    drawn.geometry = { type: 'LineString', coordinates: line(0, lineM) }
    drawn.distance_m = lineM
    drawn.elevation_profile = flat(0, profileEndM)

    expect(segmentLengthM(drawn)).toBe(lineM)
  })

  it('keeps the stored order when a waypoint ID is used twice', () => {
    const [there, back] = approachWayDrawn()
    back.to_waypoint = 'a'

    expect(segmentsInWaypointOrder([there, back], makeWpList('a', 'b', 'a'))).toEqual([there, back])
  })
})
