import { readFileSync } from 'node:fs'
import { describe, expect, it } from 'vitest'
import type { PlannedRoute, RouteSegment } from '@/api/routes'
import { needsMigration } from '@/hooks/migrateRoute'
import {
  buildCombinedProfileFromSegments,
  buildSegmentFromFeature,
  segmentsInWaypointOrder,
  segmentTotals,
} from '@/hooks/routePlanner/geometry'
import { routeWithGeometryFallback } from '@/hooks/routePlanner/legacyGeometry'
import { splitAtWaypoints } from '@/hooks/routePlanner/waypointLegs'
import { cumulativeDistancesM } from '@/lib/geoUtils'

// The server saves a route planned in the chat without the planner. The same
// files hold what it saved (TestSavedRouteLegs).
interface SavedCase {
  points: [number, number][]
  service: { features: GeoJSON.Feature<GeoJSON.LineString>[] }
  saved: PlannedRoute
}

function readCase(name: string): SavedCase {
  return JSON.parse(
    readFileSync(`../services/api/internal/agent/tools/testdata/planned_route/${name}.json`, 'utf8'),
  ) as SavedCase
}

// The answer with a profile made of the heights of the line, as the planner has it.
// It takes a missing descent for zero, the chat works it out.
function asPlannerGetsIt({ service, saved }: SavedCase): GeoJSON.Feature<GeoJSON.LineString> {
  const [feature] = service.features
  const { coordinates } = feature.geometry
  const alongM = cumulativeDistancesM(coordinates)
  return {
    ...feature,
    properties: {
      elevation_profile: coordinates.map(([, , ele_m], i) => ({ dist_m: alongM[i], ele_m })),
      descent_m: saved.total_elevation_loss,
      ...feature.properties,
    },
  }
}

function expectSameNumbers(actual: unknown, expected: unknown, path = 'segment') {
  if (typeof expected === 'number') {
    expect(actual, path).toBeCloseTo(expected, 6)
  } else if (expected && typeof expected === 'object') {
    expect(Object.keys(actual as object).sort(), path).toEqual(Object.keys(expected).sort())
    for (const [key, value] of Object.entries(expected)) {
      expectSameNumbers((actual as Record<string, unknown>)[key], value, `${path}.${key}`)
    }
  } else {
    expect(actual, path).toEqual(expected)
  }
}

// What the server leaves out because it is empty or the default.
function withoutDefaults(segment: RouteSegment): Partial<RouteSegment> {
  const { control_points, elevation_profile, ...rest } = segment
  expect(control_points ?? []).toEqual([])
  const known = Object.fromEntries(Object.entries(rest).filter(([, value]) => value !== undefined))
  return elevation_profile ? { ...known, elevation_profile } : known
}

describe.each(['open', 'loop'])('a route saved from the chat (%s)', name => {
  const { points, service, saved } = readCase(name)
  const line = service.features[0].geometry.coordinates

  it('has the legs the planner makes of the same answer', () => {
    const cuts = points.slice(1, -1).map(([lng, lat]) => line.findIndex(([x, y]) => x === lng && y === lat))
    const answer = asPlannerGetsIt({ points, service, saved })
    const whole = buildSegmentFromFeature(saved.waypoints[0], saved.waypoints.at(-1)!, answer)
    const legs = splitAtWaypoints(whole, saved.waypoints, cuts)
    expect(legs).toHaveLength(points.length - 1)
    // The server saves the line without heights.
    const flat = legs.map(leg => ({
      ...leg,
      geometry: { type: 'LineString' as const, coordinates: leg.geometry!.coordinates.map(c => c.slice(0, 2)) },
    }))
    expectSameNumbers(saved.segments.map(withoutDefaults), flat.map(withoutDefaults))
  })

  it('opens in the planner with the same way, stops and totals', () => {
    const opened = routeWithGeometryFallback(saved)
    expect(opened).toBe(saved)
    // Nothing is left to be looked up, which could change the length.
    expect(needsMigration(opened)).toBe(false)
    expect(opened.waypoints.map(w => [w.latlng[1], w.latlng[0]])).toEqual(points)
    const legs = segmentsInWaypointOrder(opened.segments, opened.waypoints)
    const totals = segmentTotals(legs)
    expect(totals.distance_m).toBeCloseTo(saved.total_distance_m!, 6)
    expect(totals.elevation_gain).toBeCloseTo(saved.total_elevation_gain!, 6)
    expect(totals.elevation_loss).toBeCloseTo(saved.total_elevation_loss!, 6)
    const joined = legs.flatMap((leg, i) => leg.geometry!.coordinates.slice(i === 0 ? 0 : 1))
    expect(joined).toEqual(line.map(c => c.slice(0, 2)))
    expect((JSON.parse(saved.geometry_geojson!) as GeoJSON.LineString).coordinates).toEqual(joined)
    const profile = buildCombinedProfileFromSegments(legs, opened.waypoints)
    expect(profile!.at(-1)!.dist_m).toBeCloseTo(saved.total_distance_m!, 6)
    expect(saved.elevation_profile!.at(-1)!.dist_m).toBeCloseTo(saved.total_distance_m!, 6)
  })
})
