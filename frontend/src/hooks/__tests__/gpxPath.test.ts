import { describe, expect, it } from 'vitest'
import type { RouteSegment, RouteWaypoint } from '@/api/routes'
import { cumulativeDistancesM } from '@/lib/geoUtils'
import { makeFakeRoute } from '@/test-utils/routeFixtures'
import { routeLineOf } from '../routePlanner/routeLine'
import { hasUnresolvedLine } from '../routePlanner/legWork'
import { gpxPath } from '../routePlanner/gpxPath'
import { routeElevationProfile, routeMeasurements } from '../routePlanner/legElevations'
import { prepareGpxRouteSave, routePayload } from '../routePlanner/routePayload'
import { INITIAL_STATE } from '../routePlanner/state'

function mixed() {
  const waypoints: RouteWaypoint[] = [
    { id: 'a', type: 'start', latlng: [0, 0] },
    { id: 'b', type: 'via', latlng: [0, 3] },
    { id: 'c', type: 'end', latlng: [0, 4] },
  ]
  const base = { mode: 'routed' as const, smooth: false, control_points: [], elevation_gain: 0, elevation_loss: 0 }
  const distance = cumulativeDistancesM([
    [0, 0],
    [1, 0],
  ])[1]
  const regular: RouteSegment = {
    ...base,
    from_waypoint: 'a',
    to_waypoint: 'b',
    approach_from: [
      [0, 0],
      [1, 0, 9],
    ],
    approach_to: [
      [2, 0, 8],
      [3, 0],
    ],
    distance_m: distance,
    geometry: {
      type: 'LineString',
      coordinates: [
        [1, 0],
        [1, 0, 7],
        [2, 0],
      ],
    },
    elevation_profile: [
      { dist_m: 0, ele_m: 0 },
      { dist_m: distance * 3, ele_m: 10 },
    ],
    elevation_gain: 10,
  }
  const original: RouteSegment = {
    ...base,
    from_waypoint: 'b',
    to_waypoint: 'c',
    gpx_original: true,
    distance_m: distance,
    geometry: {
      type: 'LineString',
      coordinates: [
        [3, 0],
        [4, 0],
      ],
    },
    elevation_profile: [
      { dist_m: 0, ele_m: 20 },
      { dist_m: distance, ele_m: 20 },
    ],
  }
  return { ...INITIAL_STATE, waypoints, segments: [regular, original] }
}
const values = { name: 'Test', sport_type: 'hiking' }
describe('validated GPX planner paths', () => {
  it('keeps a regular draft with a missing or failed leg from being saved and discarded during a switch', () => {
    const state = mixed()
    delete state.segments[1].gpx_original
    expect(hasUnresolvedLine(state)).toBe(false)
    expect(hasUnresolvedLine({ ...state, segments: [state.segments[0]] })).toBe(true)
    expect(
      hasUnresolvedLine({
        ...state,
        failedLegs: { bc: { engine: 'badrouter', dismissed: true, status: 'timeout', pointIndices: [] } },
      }),
    ).toBe(true)
  })

  it('orders completed legs and compacts only consecutive 2D positions including approaches', () => {
    const state = mixed()
    const [regular, original] = state.segments
    state.segments.reverse()
    const { route } = prepareGpxRouteSave(state, values)
    expect(JSON.parse(route!.geometry_geojson).coordinates).toEqual([
      [0, 0],
      [1, 0],
      [2, 0],
      [3, 0],
      [4, 0],
    ])
    expect(route!.segments).toEqual([regular, original])
    expect(route!.elevation_profile).toEqual(routeElevationProfile(state))
    expect(route!.total_elevation_gain).toBe(20)
    expect(route!.total_elevation_loss).toBe(0)
    expect(route!.routing_engine).toBe('badrouter')
    expect(regular.geometry!.coordinates[1]).toEqual([1, 0, 7])
    const patch = routePayload({
      ...state,
      loadedRoute: makeFakeRoute({ segments: state.segments, waypoints: state.waypoints }),
    })
    expect(patch?.geometry_geojson).toBe(route!.geometry_geojson)
    expect(patch).toMatchObject({ gpx_edit_version: 1 })
    expect(patch).not.toHaveProperty('replace_gpx_original')
  })

  it('places approaches and the network on the same axis when the regular profile is slightly shorter', () => {
    const state = mixed()
    const [regular] = state.segments
    regular.elevation_profile![1].dist_m *= 0.99
    const profile = routeElevationProfile(state)
    const { distancesM } = routeLineOf(state.segments, state.waypoints, profile)!
    expect(distancesM[1]).toBeCloseTo(regular.distance_m * 0.99)
    expect(distancesM).toEqual([...distancesM].sort((a, b) => a - b))
  })

  it('keeps absent and all-null profiles distinct and never reuses a saved aggregate to fill gaps', () => {
    const state = mixed()
    const [regular, original] = state.segments
    regular.elevation_profile = []
    const savedProfile = { lines: state.segments.map(s => s.geometry), points: original.elevation_profile! }
    const joined = routeElevationProfile({ ...state, savedProfile })
    const { route } = prepareGpxRouteSave(state, values)
    expect(joined?.map(p => p.ele_m)).toEqual([null, null, 20, 20])
    expect(joined?.[1].dist_m).toBeCloseTo(regular.distance_m * 1.5)
    expect(route!.elevation_profile).toEqual(joined)
    expect(route!.total_elevation_gain).toBeUndefined()
    expect(route!.total_elevation_loss).toBeUndefined()
    expect(route!.segments[0].elevation_profile).toEqual([])
    regular.elevation_profile = [0, 1, 2, 3].map(n => ({ dist_m: n * regular.distance_m, ele_m: null }))
    expect(prepareGpxRouteSave(state, values).route!.elevation_profile?.map(p => p.ele_m)).toEqual([
      null,
      null,
      null,
      20,
      20,
    ])
  })

  it('refuses gaps, shifted endpoints, invalid originals and incomplete calculation even after dismissal', () => {
    const cases: ((s: ReturnType<typeof mixed>) => void)[] = [
      s => s.segments.pop(),
      s => s.segments.push(s.segments[1]),
      s => {
        s.waypoints[1].type = 'end'
      },
      s => {
        s.waypoints[2].id = 'a'
      },
      s => {
        s.segments[0].to_waypoint = 'c'
      },
      s => {
        s.waypoints[2].latlng[0] = 1
      },
      s => {
        delete s.segments[0].approach_from
      },
      s => {
        s.segments[0].approach_to![0][0] = 2.1
      },
      s => {
        s.segments[0].approach_from![1][0] = 0.9
      },
      s => {
        s.segments[0].geometry!.coordinates[1][1] = 86
      },
      s => {
        s.segments[1].geometry!.coordinates[0].push(7)
      },
      s => {
        s.segments[1].smooth = true
      },
      s => {
        s.segments[1].elevation_profile = []
      },
      s => {
        s.segments[1].elevation_profile![1].dist_m += 0.02
      },
      s => {
        s.segments[0].elevation_profile![1].dist_m = 2
      },
      s => {
        s.segments[0].elevation_profile![1].ele_m = NaN
      },
      s => {
        s.segments[0].elevation_profile![0].dist_m = 1
      },
      s => {
        s.segments[1].distance_m += 1
      },
      s => {
        s.segments[0].distance_m = Infinity
      },
      s => {
        s.pendingFill = Symbol()
      },
      s => {
        s.dirtyEngines = { ...s.dirtyEngines, badrouter: true }
      },
      s => {
        s.failedLegs = { ab: { engine: 'badrouter', dismissed: true, status: 'timeout', pointIndices: [] } }
      },
    ]
    for (const change of cases) {
      const state = mixed()
      change(state)
      expect(prepareGpxRouteSave(state, values).error, String(change)).toBeTruthy()
    }
  })

  it('keeps a missing height out of both totals after replacing the final original', () => {
    const state = mixed()
    const [regular, original] = state.segments
    const replacement = {
      ...original,
      gpx_original: false,
      elevation_profile: [
        { dist_m: 0, ele_m: 10 },
        { dist_m: original.distance_m, ele_m: null },
      ],
    }
    const edited = { ...state, segments: [regular, replacement] }
    const draft = { ...edited, gpxDraft: { name: values.name } }
    const { route } = prepareGpxRouteSave(draft, values)
    expect(route!.elevation_profile?.map(p => p.ele_m)).toEqual([0, 10, null])
    expect(route!.total_elevation_gain).toBeUndefined()
    expect(route!.total_elevation_loss).toBeUndefined()

    const loadedRoute = makeFakeRoute({ segments: state.segments, waypoints: state.waypoints })
    for (const plan of [draft, { ...edited, loadedRoute }]) {
      expect(routeMeasurements(plan)).toMatchObject({
        elevationProfile: route!.elevation_profile,
        totals: {
          distance_m: route!.total_distance_m,
          elevation_gain: 0,
          elevation_loss: 0,
          profileElevation: { gain: 10, loss: 0, partial: true },
        },
      })
    }
    const patch = routePayload({ ...edited, loadedRoute }, { replaceOriginal: true })
    expect(patch).toMatchObject({
      elevation_profile: route!.elevation_profile,
      total_elevation_gain: null,
      total_elevation_loss: null,
    })

    // An ordinary plan with the same legs retains the router totals.
    expect(routeMeasurements(edited).totals).toMatchObject({ elevation_gain: 10, elevation_loss: 0 })
    expect(routePayload(edited)).toMatchObject({ total_elevation_gain: 10, total_elevation_loss: 0 })
  })

  it('measures the entire replacement including approaches when no heights are available', () => {
    const { segments, waypoints } = mixed()
    const leg = { ...segments[0], elevation_profile: null }
    const draft = {
      ...INITIAL_STATE,
      gpxDraft: { name: values.name },
      segments: [leg],
      waypoints: [waypoints[0], { ...waypoints[1], type: 'end' as const }],
    }
    const { elevationProfile, totals } = routeMeasurements(draft)
    expect(elevationProfile?.map(p => p.ele_m)).toEqual([null, null, null])
    expect(totals.distance_m).toBeCloseTo(leg.distance_m * 3)
    expect(totals.profileElevation).toBeNull()
    const { route } = prepareGpxRouteSave(draft, values)
    expect(route!.elevation_profile).toEqual(elevationProfile)
    expect(route!.total_distance_m).toBe(totals.distance_m)
    expect(route!.total_elevation_gain).toBeUndefined()
    expect(route!.total_elevation_loss).toBeUndefined()
  })

  it('checks both point limits and measured distance after complete replacement', () => {
    const { waypoints, segments } = mixed()
    const leg = segments[0]
    const end = { ...waypoints[1], type: 'end' as const }
    delete leg.approach_from
    delete leg.approach_to
    leg.elevation_profile = null
    const points = Array.from({ length: 50_000 }, (_, i) => [(3 * i) / 49_999, 0])
    function path(coordinates: number[][]) {
      leg.geometry!.coordinates = coordinates
      return gpxPath([waypoints[0], end], [leg])
    }
    expect(path(points.flatMap(p => [p, p])).path?.elevation_profile).toHaveLength(3)
    expect(path([...points.flatMap(p => [p, p]), [3, 0]])).toEqual({ error: 'points' })
    expect(path([points[0], [0.00001, 0], ...points.slice(1)])).toEqual({ error: 'points' })
    expect(path([...Array.from({ length: 120 }, (_, i) => [90 * (i % 2), 0]), [3, 0]])).toEqual({ error: 'distanceM' })
    expect(
      path([
        [0, 0],
        [180, 0],
        [-180, 0],
        [3, 0],
      ]).path?.geometry_geojson,
    ).toBe(
      JSON.stringify({
        type: 'LineString',
        coordinates: [
          [0, 0],
          [-180, 0],
          [3, 0],
        ],
      }),
    )
  })
})
