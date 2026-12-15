import type { PlannedRoute } from '@/api/routes'
import { assignWaypointTypes, haversineDistanceM } from './geometry'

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

function distanceForCoordinates(coords: GeoJSON.Position[]): number {
  let dist = 0
  for (let i = 1; i < coords.length; i++) {
    dist += haversineDistanceM(coords[i - 1], coords[i])
  }
  return dist
}

/** Recover a single segment when a saved route lacks segments or endpoint waypoints. */
export function routeWithGeometryFallback(route: PlannedRoute): PlannedRoute {
  if (route.waypoints.length >= 2 && route.segments.length > 0) return route

  const line = lineStringFromRouteGeometry(route)
  const coords = line?.coordinates ?? []
  if (coords.length < 2) return route

  const start = coords[0]
  const end = coords[coords.length - 1]
  const startWaypoint = route.waypoints[0] ?? {
    id: `${route.id}-legacy-start`,
    latlng: [start[1], start[0]] as [number, number],
    type: 'start' as const,
  }
  const endWaypoint = route.waypoints[route.waypoints.length - 1] ?? {
    id: `${route.id}-legacy-end`,
    latlng: [end[1], end[0]] as [number, number],
    type: 'end' as const,
  }
  const waypoints = assignWaypointTypes([startWaypoint, endWaypoint])
  const distanceM = route.total_distance_m ?? distanceForCoordinates(coords)

  return {
    ...route,
    waypoints,
    segments: [
      {
        from_waypoint: waypoints[0].id,
        to_waypoint: waypoints[1].id,
        mode: 'routed',
        geometry: { type: 'LineString', coordinates: coords },
        control_points: [],
        smooth: false,
        distance_m: distanceM,
        elevation_gain: route.total_elevation_gain ?? 0,
        elevation_loss: route.total_elevation_loss ?? 0,
        elevation_profile: route.elevation_profile ?? null,
      },
    ],
  }
}

/** Sample interior vertices by index and convert GeoJSON positions to [lat, lng]. */
export function sampleViaPointsFromGeometry(line: GeoJSON.LineString, maxVia = 25): [number, number][] {
  const coords = line.coordinates
  if (coords.length <= 2) return []

  const interiorStart = 1
  const interiorEnd = coords.length - 2
  const interiorCount = interiorEnd - interiorStart + 1
  const out: [number, number][] = []

  if (interiorCount <= maxVia) {
    for (let i = interiorStart; i <= interiorEnd; i++) {
      out.push([coords[i][1], coords[i][0]])
    }
    return out
  }

  const used = new Set<number>()
  for (let slot = 1; slot <= maxVia; slot++) {
    const idx = Math.round(((coords.length - 1) * slot) / (maxVia + 1))
    if (idx <= 0 || idx >= coords.length - 1 || used.has(idx)) continue
    used.add(idx)
    out.push([coords[idx][1], coords[idx][0]])
  }
  return out
}
