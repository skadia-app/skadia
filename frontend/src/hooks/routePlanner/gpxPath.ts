import type { RouteElevationPoint, RouteSegment, RouteWaypoint } from '@/api/routes'
import { cumulativeDistancesM } from '@/lib/geoUtils'
import { gpxPosition, invalidDistanceIndex, samePlace } from '@/lib/gpx/lines'
import { type GpxPosition, limits } from '@/lib/gpx/preview'
import { appendCoordinates, assignWaypointTypes, gpxMeasurements, segmentsInWaypointOrder } from './geometry'
import { isGpxOriginal } from './routeAxis'

const MAX_RAW_POINTS = 100_000
const AXIS_TOLERANCE_M = 0.01

export type GpxPathError = 'line' | 'profile' | 'points' | 'distanceM'

function latLng(point: number[]) {
  if (point.length !== 2) return null
  const result = gpxPosition(point[1], point[0])
  return typeof result === 'string' ? null : result
}

// Only calculated legs can carry a third coordinate. It is never a file elevation.
function legPosition(coord: GeoJSON.Position, original: boolean) {
  if (coord.length !== 2 && (original || coord.length !== 3 || !Number.isFinite(coord[2]))) return null
  const point = gpxPosition(coord[0], coord[1])
  return typeof point === 'string' ? null : point
}

function appendPart(line: GpxPosition[], part: GeoJSON.Position[], original: boolean) {
  for (const [i, coord] of part.entries()) {
    const point = legPosition(coord, original)
    if (!point) return false
    const last = line.at(-1)
    if (last && samePlace(last, point)) {
      if (original) return false
      continue
    }
    // A nonempty approach must share its endpoint with the main line.
    if (last && i === 0) return false
    line.push(point)
  }
  return true
}

function legLine(segment: RouteSegment, from: RouteWaypoint, to: RouteWaypoint): GpxPosition[] | null {
  const { geometry, approach_from, approach_to } = segment
  if (geometry?.type !== 'LineString' || !geometry.coordinates.length) return null
  const start = latLng(from.latlng)
  const end = latLng(to.latlng)
  if (!start || !end || !validLeg(segment, from, to)) return null
  const line: GpxPosition[] = []
  for (const part of [approach_from ?? [], geometry.coordinates, approach_to ?? []]) {
    if (!appendPart(line, part, isGpxOriginal(segment))) return null
  }
  return line.length >= 2 && samePlace(start, line[0]) && samePlace(end, line.at(-1)!) ? line : null
}

function validProfile(profile: RouteElevationPoint[]) {
  return (
    profile[0]?.dist_m === 0 &&
    profile.every(
      ({ dist_m, ele_m }, i) =>
        Number.isFinite(dist_m) && (!i || dist_m > profile[i - 1].dist_m) && (ele_m === null || Number.isFinite(ele_m)),
    )
  )
}

function matchesAxis(s: RouteSegment, axis: number[]) {
  const profile = s.elevation_profile ?? []
  if (profile.length && !validProfile(profile)) return false
  const length = axis.at(-1)!
  if (!isGpxOriginal(s)) {
    const end = profile.at(-1)?.dist_m ?? length
    return end > 0 && Math.abs(end - length) <= length * 0.02 + 50
  }
  return (
    s.mode === 'routed' &&
    !s.smooth &&
    !s.control_points?.length &&
    !s.approach_from?.length &&
    !s.approach_to?.length &&
    !s.sub_segments?.length &&
    !s.elevation_estimated &&
    Math.abs(s.distance_m - length) <= AXIS_TOLERANCE_M &&
    (s.total_distance_m == null || Math.abs(s.total_distance_m - length) <= AXIS_TOLERANCE_M) &&
    profile.length === axis.length &&
    profile.every((p, i) => Math.abs(p.dist_m - axis[i]) <= AXIS_TOLERANCE_M)
  )
}

function validLeg(s: RouteSegment, from: RouteWaypoint, to: RouteWaypoint) {
  return (
    s.from_waypoint === from.id &&
    s.to_waypoint === to.id &&
    (s.mode === 'routed' || s.mode === 'offroad') &&
    [s.distance_m, s.total_distance_m ?? 0, s.elevation_gain, s.elevation_loss].every(
      n => Number.isFinite(n) && n >= 0,
    ) &&
    (s.control_points ?? []).every(latLng)
  )
}

function validWaypoints(waypoints: RouteWaypoint[], legs: number) {
  if (!legs || legs + 1 !== waypoints.length) return false
  const ids = new Set(waypoints.map(w => w.id))
  return (
    ids.size === waypoints.length &&
    assignWaypointTypes(waypoints).every((w, i) => w.id.trim() && w.type === waypoints[i].type)
  )
}

function rawPointCount(s: RouteSegment) {
  return (s.geometry?.coordinates.length ?? 0) + (s.approach_from?.length ?? 0) + (s.approach_to?.length ?? 0)
}

function checkLine(waypoints: RouteWaypoint[], segments: RouteSegment[]): GeoJSON.Position[] | GpxPathError {
  if (!validWaypoints(waypoints, segments.length)) return 'line'
  if (segments.reduce((n, segment) => n + rawPointCount(segment), 0) > MAX_RAW_POINTS) return 'points'

  const coordinates: GeoJSON.Position[] = []
  let measured = 0
  for (const [i, s] of segments.entries()) {
    const line = legLine(s, waypoints[i], waypoints[i + 1])
    if (!line) return 'line'
    appendCoordinates(coordinates, line)
    if (coordinates.length > limits.points) return 'points'
    const axis = cumulativeDistancesM(line)
    measured += axis.at(-1)!
    if (invalidDistanceIndex(axis) !== -1 || measured > limits.distanceM) return 'distanceM'
    if (!matchesAxis(s, axis)) return 'profile'
  }
  return coordinates
}

/** The first GPX save still checks the full path after a complete replacement. */
export function gpxPath(waypoints: RouteWaypoint[], parts: RouteSegment[]) {
  const segments = segmentsInWaypointOrder(parts, waypoints)
  const coordinates = checkLine(waypoints, segments)
  if (typeof coordinates === 'string') return { error: coordinates }
  const { elevationProfile: profile, totals } = gpxMeasurements(segments)
  if (!validProfile(profile)) return { error: 'profile' as const }
  const distance = totals.distance_m
  if (distance > limits.distanceM) return { error: 'distanceM' as const }

  const incomplete = totals.profileElevation === null || totals.profileElevation?.partial
  if (!Number.isFinite(totals.elevation_gain + totals.elevation_loss)) return { error: 'profile' as const }
  return {
    path: {
      waypoints,
      segments,
      geometry_geojson: JSON.stringify({ type: 'LineString', coordinates }),
      elevation_profile: profile,
      total_distance_m: distance,
      total_elevation_gain: incomplete ? undefined : totals.elevation_gain,
      total_elevation_loss: incomplete ? undefined : totals.elevation_loss,
    },
  }
}
