import type { PlannedRoute, RouteSegment } from '@/api/routes'
import { cumulativeDistancesM } from '@/lib/geoUtils'
import { assignWaypointTypes, densifyLineString } from './geometry'
import { placeOnLine, splitAtWaypoints } from './waypointLegs'

function lineStringFromRouteGeometry(route: PlannedRoute): GeoJSON.LineString | null {
  if (!route.geometry_geojson) return null

  let parsed: unknown
  try {
    parsed = JSON.parse(route.geometry_geojson)
  } catch {
    return null
  }

  const geojson = parsed as { type?: string }
  if (geojson.type === 'LineString' && Array.isArray((parsed as GeoJSON.LineString).coordinates)) {
    return parsed as GeoJSON.LineString
  }
  if (geojson.type === 'Feature') {
    const feature = parsed as GeoJSON.Feature
    return feature.geometry?.type === 'LineString' ? feature.geometry : null
  }
  if (geojson.type === 'FeatureCollection') {
    const collection = parsed as GeoJSON.FeatureCollection
    const firstLine = collection.features.find(feature => feature.geometry?.type === 'LineString')
    return firstLine?.geometry as GeoJSON.LineString | null
  }
  return null
}

// Largest gap between two vertices when a leg has to end near a waypoint.
const LEG_VERTEX_STEP_M = 25

/**
 * Recover the segments when a saved route lacks segments or endpoint waypoints.
 * Imported routes can carry named waypoints between start and end. They split
 * the saved line without changing its course.
 */
export function routeWithGeometryFallback(route: PlannedRoute): PlannedRoute {
  if (route.waypoints.length >= 2 && route.segments.length > 0) return route

  const line = lineStringFromRouteGeometry(route)
  const coords = line?.coordinates ?? []
  if (coords.length < 2) return route

  // Old course imports stored waypoints in a format the API reads without ID and
  // position. They can neither end nor split a leg.
  const stored = new Set(route.waypoints.map(wp => wp.id || null))
  const readable = !stored.has(null) && stored.size === route.waypoints.length ? route.waypoints : []

  const start = coords[0]
  const end = coords[coords.length - 1]
  const startWaypoint = readable[0] ?? {
    id: `${route.id}-legacy-start`,
    latlng: [start[1], start[0]] as [number, number],
    type: 'start' as const,
  }
  // A single saved waypoint is the start, not the end as well.
  const endWaypoint = readable.slice(1).at(-1) ?? {
    id: `${route.id}-legacy-end`,
    latlng: [end[1], end[0]] as [number, number],
    type: 'end' as const,
  }
  const interior = readable.slice(1, -1)
  const lengthM = cumulativeDistancesM(coords).at(-1)!
  // Every waypoint needs a vertex of its own, even on a sparse line.
  const stepM = Math.min(LEG_VERTEX_STEP_M, lengthM / (interior.length + 2))
  const splitCoords = interior.length > 0 ? densifyLineString(line!, stepM).coordinates : coords
  const placement = placeOnLine(splitCoords, interior)
  if (!placement) return route

  const waypoints = assignWaypointTypes([startWaypoint, ...placement.waypoints, endWaypoint])
  const segment: RouteSegment = {
    from_waypoint: startWaypoint.id,
    to_waypoint: endWaypoint.id,
    mode: 'routed',
    geometry: { type: 'LineString', coordinates: splitCoords },
    control_points: [],
    smooth: false,
    distance_m: route.total_distance_m ?? lengthM,
    elevation_gain: route.total_elevation_gain ?? 0,
    elevation_loss: route.total_elevation_loss ?? 0,
    elevation_profile: route.elevation_profile ?? null,
  }
  const segments = interior.length > 0 ? splitAtWaypoints(segment, waypoints, placement.cuts) : [segment]
  return { ...route, waypoints, segments }
}

/**
 * Sample interior vertices by index and convert GeoJSON positions to [lat, lng].
 * A sample moves to the closest of the `preferred` vertices in its section of
 * the line, so the samples stay spread over the whole line.
 */
export function sampleViaPointsFromGeometry(
  line: GeoJSON.LineString,
  maxVia = 25,
  preferred: number[] = [],
): [number, number][] {
  const coords = line.coordinates
  const last = coords.length - 1
  const count = Math.min(last - 1, maxVia)
  if (count < 1) return []

  const step = last / (count + 1)
  const samples = Array.from({ length: count }, (_, i) => Math.round(step * (i + 1)))
  const closest = new Map<number, number>()
  for (const vertex of preferred) {
    const sample = Math.min(Math.max(Math.round(vertex / step), 1), count) - 1
    const distance = Math.abs(vertex - step * (sample + 1))
    if (distance >= (closest.get(sample) ?? Infinity)) continue
    closest.set(sample, distance)
    samples[sample] = vertex
  }
  return [...new Set(samples)].map(i => [coords[i][1], coords[i][0]])
}
