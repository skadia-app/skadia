import type { RouteElevationPoint, RouteSegment, RouteWaypoint } from '@/api/routes'
import { drawingLine } from '@/lib/catmull-rom'
import { cumulativeDistancesM, drawingBounds } from '@/lib/geoUtils'
import { segmentsInWaypointOrder } from './geometry'
import {
  distancesOnAxis,
  locateDistance,
  placeSegments,
  segmentCoordinates,
  vertexDistancesM,
  type PlacedSegment,
} from './routeAxis'

/** The line of a route with the distance of every point on the axis of its elevation chart. */
export interface RouteLine {
  coords: GeoJSON.Position[]
  distancesM: number[]
}

/**
 * Places the line under its elevation chart. Positions come from the distance
 * alone, so they are also right where the profile has no elevations. Null
 * without a profile, since there is no chart then.
 */
export function routeLineOf(
  segments: RouteSegment[],
  waypoints: RouteWaypoint[],
  profile: RouteElevationPoint[] | null,
): RouteLine | null {
  if (!profile?.length) return null
  const placed = placeSegments(segmentsInWaypointOrder(segments, waypoints))
  const endM = profile.at(-1)!.dist_m
  // A profile that came with a saved route can differ slightly in length, and it
  // can cover approaches that the lengths of old segments leave out.
  const lines = [placedLine(placed), wholeLine(placed)].filter(({ coords }) => coords.length > 1)
  if (lines.length === 0) return null
  const { coords, distancesM, lengthM } = lines.reduce((best, line) =>
    Math.abs(line.lengthM - endM) < Math.abs(best.lengthM - endM) ? line : best,
  )
  const scale = lengthM > 0 && endM > 0 ? endM / lengthM : 1
  return { coords: drawingLine(coords), distancesM: distancesM.map(distM => distM * scale) }
}

/** The line as the segments are placed on the axis. It has no place for approaches that their lengths leave out. */
function placedLine(placed: PlacedSegment[]): RouteLine & { lengthM: number } {
  const parts = placed.flatMap(place => {
    const { segment, startM, lineStartM, lineLengthM, coversApproaches, gpx } = place
    if (gpx) {
      // Scale both approaches together with the main line to keep the axis ascending.
      const line = segmentCoordinates(segment)
      return [{ line, distancesM: distancesOnAxis(line, startM, place.lengthM) }]
    }
    const from = coversApproaches ? (segment.approach_from ?? []) : []
    const to = coversApproaches ? (segment.approach_to ?? []) : []
    return [
      { line: from, distancesM: cumulativeDistancesM(from).map(distM => startM + distM) },
      { line: segment.geometry?.coordinates ?? [], distancesM: vertexDistancesM(place) },
      { line: to, distancesM: cumulativeDistancesM(to).map(distM => lineStartM + lineLengthM + distM) },
    ]
  })
  const last = placed.at(-1)
  return {
    coords: parts.flatMap(({ line }) => line),
    distancesM: parts.flatMap(({ distancesM }) => distancesM),
    lengthM: last ? last.startM + last.lengthM : 0,
  }
}

/** The line with all approaches, by its own length. */
function wholeLine(placed: PlacedSegment[]): RouteLine & { lengthM: number } {
  const coords = placed.flatMap(({ segment }) => segmentCoordinates(segment))
  const distancesM = cumulativeDistancesM(coords)
  return { coords, distancesM, lengthM: distancesM.at(-1) ?? 0 }
}

/** The place on the line at a distance from the start of the route. */
export function positionAtDistance({ coords, distancesM }: RouteLine, distM: number): [lng: number, lat: number] {
  const { index, t } = locateDistance(distancesM, distM)
  const [lng, lat] = coords[index]
  if (t === 0) return [lng, lat]
  const [nextLng, nextLat] = coords[index + 1]
  return [lng + (nextLng - lng) * t, lat + (nextLat - lat) * t]
}

/** Bounds of the line between two distances, or null when they are at the same place. */
export function boundsOfRange(
  line: RouteLine,
  startM: number,
  endM: number,
): [west: number, south: number, east: number, north: number] | null {
  const [fromM, toM] = [Math.min(startM, endM), Math.max(startM, endM)]
  const positions = [
    positionAtDistance(line, fromM),
    ...line.coords.filter((_, i) => line.distancesM[i] > fromM && line.distancesM[i] < toM),
    positionAtDistance(line, toM),
  ]
  const bounds = drawingBounds(positions)!
  // The map would zoom in as far as it can on a single point.
  return bounds[0] === bounds[2] && bounds[1] === bounds[3] ? null : bounds
}
