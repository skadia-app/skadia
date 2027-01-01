import { locateDistance } from '@/hooks/routePlanner/routeAxis'
import { lngNear, normalizeLng } from '@/lib/catmull-rom'
import { cumulativeDistancesM, EARTH_RADIUS_M, haversineM } from '@/lib/geoUtils'
import { unwrapSegmentLine } from '@/lib/segmentCourse'
import type { ScreenPoint } from './drawnLine'
import { linePasses } from './linePasses'

export type CoursePoint = [lng: number, lat: number]
export type CourseRange = [startM: number, endM: number]
export type Mark = 'start' | 'end'

/** Only mapCoords can leave the interval [-180, 180]. Never cut the display copy. */
export function measureCourse(coords: CoursePoint[]) {
  const distancesM = cumulativeDistancesM(coords)
  return { coords, distancesM, mapCoords: unwrapSegmentLine(coords), lengthM: distancesM.at(-1) ?? 0 }
}
export type MeasuredCourse = ReturnType<typeof measureCourse>

function cutAt({ coords, distancesM }: MeasuredCourse, metres: number) {
  const { index, t } = locateDistance(distancesM, metres)
  if (t === 0) return { index, point: coords[index], between: false }
  const [x, y] = coords[index]
  const [u, v] = coords[index + 1]
  const point: CoursePoint = [normalizeLng(x + (lngNear(u, x) - x) * t), y + (v - y) * t]
  return { index, point, between: true }
}

export function pointAtMetres(line: MeasuredCourse, metres: number) {
  return cutAt(line, metres).point
}

export function courseSlice(line: MeasuredCourse, [start, end]: CourseRange): CoursePoint[] {
  const a = cutAt(line, start)
  const b = cutAt(line, end)
  // Keep repeated vertices at the end, including stops in a recorded track.
  const stop = end === line.lengthM ? line.coords.length : b.index + 1
  const result = line.coords.slice(a.index + Number(a.between), stop)
  if (a.between) result.unshift(a.point)
  if (b.between) result.push(b.point)
  return result
}

export function moveMark([start, end]: CourseRange, mark: Mark, to: number, lengthM: number): CourseRange {
  return mark === 'start' ? [Math.max(0, Math.min(end, to)), end] : [start, Math.min(lengthM, Math.max(start, to))]
}

const METRES_PER_DEGREE = (Math.PI * EARTH_RADIUS_M) / 180

/** Project onto an edge in a local metric plane, also across the date line. */
export function projectOnEdge([x, y]: CoursePoint, [u, v]: CoursePoint, [lng, lat]: CoursePoint) {
  const scale = METRES_PER_DEGREE * Math.cos((lat * Math.PI) / 180)
  const dx = (lngNear(u, x) - x) * scale
  const dy = (v - y) * METRES_PER_DEGREE
  const px = (lngNear(lng, x) - x) * scale
  const py = (lat - y) * METRES_PER_DEGREE
  const square = dx * dx + dy * dy
  const t = square ? Math.min(1, Math.max(0, (px * dx + py * dy) / square)) : 0
  return { t, offsetM: Math.hypot(px - t * dx, py - t * dy) }
}

function edgeMetres(distances: number[], i: number, t: number) {
  if (t === 1) return distances[i + 1]
  return distances[i] + t * (distances[i + 1] - distances[i])
}

/** Each pass of the line through the hit circle competes at its closest screen point. */
export function tappedMetres(
  { mapCoords, distancesM }: MeasuredCourse,
  previousM: number,
  project: (point: CoursePoint) => ScreenPoint,
  tap: ScreenPoint,
  radius: number,
) {
  let nearest: number | null = null
  for (const { closest } of linePasses(mapCoords.map(project), tap, radius)) {
    const at = edgeMetres(distancesM, closest.edge, closest.t)
    if (nearest === null || Math.abs(at - previousM) < Math.abs(nearest - previousM)) nearest = at
  }
  return nearest
}

const TRAVEL_COST = 0.15

/**
 * Follow the current pass. Search only within reach along the line, allowing
 * for bends. A small miss on this pass beats a large detour to another one.
 */
export function followMark(line: MeasuredCourse, previousM: number, target: CoursePoint) {
  const [x, y] = pointAtMetres(line, previousM)
  const distance = haversineM(y, x, target[1], target[0])
  // Even a perfect hit farther away costs more than staying put.
  const reach = distance / TRAVEL_COST
  const { coords, distancesM } = line
  const first = locateDistance(distancesM, previousM - reach).index
  let best = previousM
  let score = distance
  for (let i = first; i + 1 < coords.length && distancesM[i] <= previousM + reach; i++) {
    const { t, offsetM } = projectOnEdge(coords[i], coords[i + 1], target)
    const at = edgeMetres(distancesM, i, t)
    const travel = Math.abs(at - previousM)
    if (travel > reach) continue
    const cost = offsetM + travel * TRAVEL_COST
    if (cost < score) {
      best = at
      score = cost
    }
  }
  return best
}
