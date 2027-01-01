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
  hasLine,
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
  const line = placedLine(placed)
  const whole = wholeLine(placed)
  const { useWhole, scale } = axisOf(line.coords.length > 1 ? line.lengthM : Infinity, whole.lengthM, profile)
  const { coords, distancesM } = useWhole ? whole : line
  if (coords.length < 2) return null
  return { coords: drawingLine(coords), distancesM: distancesM.map(distM => distM * scale) }
}

/** The parts of the route that have a line. A leg without one keeps the parts on both sides apart. */
export function routePartsOf(
  segments: RouteSegment[],
  waypoints: RouteWaypoint[],
  profile: RouteElevationPoint[] | null,
): RouteLine[] {
  const placed = placeSegments(segmentsInWaypointOrder(segments, waypoints))
  const whole = (profile?.at(-1)?.dist_m ?? 0) > 0 ? wholeLine(placed) : null
  const { useWhole, scale } = axisOf(placedLengthM(placed), whole?.lengthM ?? 0, profile)
  const parts: RouteLine[] = []
  let first = 0 // point of the whole line
  let end: string | null = null // waypoint
  for (const place of placed) {
    const { segment } = place
    const coords = segmentCoordinates(segment)
    const distancesM = useWhole && whole ? whole.distancesM.slice(first, first + coords.length) : pointDistancesM(place)
    first += coords.length
    if (!hasLine(segment)) {
      end = null
      continue
    }
    if (end !== segment.from_waypoint) parts.push({ coords: [], distancesM: [] })
    const part = parts.at(-1)!
    for (let i = 0; i < coords.length; i++) {
      part.coords.push(coords[i])
      part.distancesM.push(distancesM[i] * scale)
    }
    end = segment.to_waypoint
  }
  return parts.filter(({ coords }) => coords.length > 1)
}

/**
 * Which line fits the chart, and how much its axis differs. A profile that came
 * with a saved route can differ slightly in length, and it can cover approaches
 * that the lengths of old segments leave out.
 */
function axisOf(placedM: number, wholeM: number, profile: RouteElevationPoint[] | null) {
  const endM = profile?.at(-1)?.dist_m ?? 0
  const useWhole = endM > 0 && Math.abs(wholeM - endM) < Math.abs(placedM - endM)
  const lengthM = useWhole ? wholeM : placedM
  return { useWhole, scale: lengthM > 0 && endM > 0 ? endM / lengthM : 1 }
}

/** Distances of the points of `segmentCoordinates`. Approaches that the axis leaves out lie at its ends. */
function pointDistancesM(place: PlacedSegment): number[] {
  const { segment, startM, lengthM, lineStartM, lineLengthM, coversApproaches, gpx } = place
  if (gpx) return distancesOnAxis(segmentCoordinates(segment), startM, lengthM)
  const from = segment.approach_from ?? []
  const to = segment.approach_to ?? []
  const lineEndM = lineStartM + lineLengthM
  const before = coversApproaches ? cumulativeDistancesM(from).map(distM => startM + distM) : from.map(() => lineStartM)
  const after = coversApproaches ? cumulativeDistancesM(to).map(distM => lineEndM + distM) : to.map(() => lineEndM)
  return [...before.slice(0, -1), ...vertexDistancesM(place), ...after.slice(1)]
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
  return {
    coords: parts.flatMap(({ line }) => line),
    distancesM: parts.flatMap(({ distancesM }) => distancesM),
    lengthM: placedLengthM(placed),
  }
}

function placedLengthM(placed: PlacedSegment[]): number {
  const last = placed.at(-1)
  return last ? last.startM + last.lengthM : 0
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
