import { densifyLineString } from '@/hooks/routePlanner/geometry'
import { lngNear, nearestPointOnPolyline, normalizeLng } from '@/lib/catmull-rom'
import { haversineM } from '@/lib/geoUtils'
import { measureCourse } from './measuredCourse'

/** The order of the map and of GeoJSON. */
type LngLat = [lng: number, lat: number]

/** How many points a line may be given. */
export const MAX_LINE_POINTS = 2000

/** Closer points count as one. */
const SAME_POINT_M = 0.01

/**
 * The server compares a segment with a ride, and with the map data, only at the
 * points of its line. Along a straight stretch they must therefore not be far apart.
 */
const SPACING_M = 5
const MAX_COORDS = 4000

export interface Position {
  lng: number
  lat: number
}

export interface DrawnPoint extends Position {
  /** Stays with the point wherever it moves in the line. A point placed later has a higher one. */
  readonly id: number
  /** From a freehand stroke, and not moved by hand since. */
  readonly freehand?: true
}

/** The placed points from start to finish. Functions that have nothing to do return the line they were given. */
export type DrawnLine = readonly DrawnPoint[]

export const isFull = (line: DrawnLine) => line.length >= MAX_LINE_POINTS

export function appendPoint(line: DrawnLine, id: number, at: Position): DrawnLine {
  return insertPoint(line, line.length, id, at)
}

export function insertPoint(line: DrawnLine, index: number, id: number, { lng, lat }: Position): DrawnLine {
  if (isFull(line)) return line
  return [...line.slice(0, index), { id, lng, lat }, ...line.slice(index)]
}

/** Adds the points of a freehand stroke at the end, as many as there is room for. */
export function appendStroke(line: DrawnLine, positions: readonly Position[], nextId: () => number): DrawnLine {
  const added = positions.slice(0, MAX_LINE_POINTS - line.length)
  if (added.length === 0) return line
  return [...line, ...added.map(({ lng, lat }): DrawnPoint => ({ id: nextId(), lng, lat, freehand: true }))]
}

/** What a line becomes when a stretch of it is drawn again. */
export interface Replacement {
  /** This many points at the beginning stay. */
  before: number
  /** The points from this one on stay. */
  after: number
  points: readonly Position[]
}

export function replaceStretch(
  line: DrawnLine,
  { before, after, points }: Replacement,
  nextId: () => number,
): DrawnLine {
  const added = points.map(({ lng, lat }): DrawnPoint => ({ id: nextId(), lng, lat, freehand: true }))
  return [...line.slice(0, before), ...added, ...line.slice(after)]
}

/** From then on, it counts as a placed point. */
export function movePoint(line: DrawnLine, id: number, { lng, lat }: Position): DrawnLine {
  const next = line.map(p => (p.id !== id || (p.lng === lng && p.lat === lat) ? p : { id, lng, lat }))
  return next.every((p, i) => p === line[i]) ? line : next
}

export function removePoint(line: DrawnLine, id: number): DrawnLine {
  return line.some(p => p.id === id) ? line.filter(p => p.id !== id) : line
}

export function reverseLine(line: DrawnLine): DrawnLine {
  return line.length < 2 ? line : [...line].reverse()
}

/** The straight lines from one placed point to the next. */
export interface DrawnPath {
  /** The placed points, next to each other on the map like `mapCoords`. */
  mapPoints: DrawnPoint[]
  /** For each placed point its position in `mapCoords`. Never decreases. */
  pointIndex: number[]
  /** For the map: only the ends of the straight lines. Longitudes continue across the 180th meridian. */
  mapCoords: LngLat[]
  /** For saving and measuring: also points on the straight lines. Longitudes between -180 and 180. */
  coords: LngLat[]
}

/** Fixed ends are outside the editable points, including their limit and undo history. */
export interface FixedEnds {
  from: LngLat
  to?: LngLat
  /** The line between them is the larger part of a course that returns to its start. */
  isLoop?: boolean
}

/** Whether a line returns to its start, also if a gap is left. Both in the same unit. */
export const isLoop = (gap: number, length: number) => gap <= 0.15 * length

const isSamePoint = (a: LngLat, b: LngLat) => haversineM(a[1], a[0], b[1], b[0]) < SAME_POINT_M

export function connectPoints(line: DrawnLine, fixed?: FixedEnds): DrawnPath {
  const ends: LngLat[] = fixed ? [fixed.from] : []
  const pointIndex = line.map(({ lng, lat }) => {
    const at: LngLat = [normalizeLng(lng), lat]
    const last = ends.at(-1)
    if (!last || !isSamePoint(last, at)) ends.push(at)
    return ends.length - 1
  })
  if (fixed?.to) {
    // The fixed end stays exact, also with a placed point on it.
    if (ends.length > 1 && isSamePoint(ends[ends.length - 1], fixed.to)) ends.pop()
    ends.push(fixed.to)
  }
  const { mapCoords, lengthM } = measureCourse(ends)
  return {
    mapPoints: line.map((p, i) => ({ ...p, lng: lngNear(p.lng, mapCoords[pointIndex[i]][0]) })),
    pointIndex,
    mapCoords,
    // Without a placed point, `joinPiece` compares the two fixed ends with the course.
    coords: line.length ? closelySpaced(ends, lengthM) : ends,
  }
}

/** What changes while a point is dragged, and what does not. */
export interface MovingPoint {
  point: DrawnPoint
  /** The line up to the point before it and from the point after it on, like `mapCoords`. Empty at an open end. */
  rest: [before: LngLat[], after: LngLat[]]
}

export function aroundPoint(
  { mapPoints, pointIndex, mapCoords }: DrawnPath,
  id: number,
  fixed?: FixedEnds,
): MovingPoint | null {
  const i = mapPoints.findIndex(p => p.id === id)
  if (i < 0) return null
  const before = i > 0 ? pointIndex[i - 1] : fixed ? 0 : -1
  const after = i < mapPoints.length - 1 ? pointIndex[i + 1] : mapCoords.length - (fixed?.to ? 1 : 0)
  return { point: mapPoints[i], rest: [mapCoords.slice(0, before + 1), mapCoords.slice(after)] }
}

function closelySpaced(coordinates: LngLat[], lengthM: number): LngLat[] {
  const step = Math.max(SPACING_M, lengthM / (MAX_COORDS - coordinates.length))
  return densifyLineString({ type: 'LineString', coordinates }, step).coordinates as LngLat[]
}

/**
 * How many degrees to add to the longitudes of `mapCoords` and `mapPoints` for
 * the copy of the line near `lng`. A map repeats the world, and its own
 * longitudes start again at the 180th meridian.
 */
export function shiftToCopyNear({ mapCoords }: Pick<DrawnPath, 'mapCoords'>, lng: number): number {
  let [west, east] = [Infinity, -Infinity]
  for (const [at] of mapCoords) {
    west = Math.min(west, at)
    east = Math.max(east, at)
  }
  if (west > east) return 0
  const middle = (west + east) / 2
  return lngNear(middle, lng) - middle
}

/** Position on the screen. */
export type ScreenPoint = [x: number, y: number]

/** Whether clicks or whole strokes continue the line. */
export type DrawTool = 'points' | 'freehand'

interface ShownPoints {
  path: Pick<DrawnPath, 'mapPoints' | 'mapCoords'>
  fixed?: FixedEnds
  selectedId?: number
  tool: DrawTool
}

/**
 * The points that the map shows, which are also the only ones that can be taken hold of. Points of a stroke that lie
 * close together are only a line: nobody could tell them apart, and dragging the map there would pull one out of it.
 */
export function shownPoints(
  { path: { mapPoints, mapCoords }, fixed, selectedId, tool }: ShownPoints,
  toScreen: (at: Position) => ScreenPoint,
  spacing: number,
): DrawnPoint[] {
  if (mapPoints.every(p => !p.freehand)) return mapPoints
  const last = mapPoints.length - 1
  const isOpenEnd = (i: number) => (i === 0 && !fixed) || (i === last && !fixed?.to)
  const isAlwaysShown = (p: DrawnPoint, i: number) => !p.freehand || p.id === selectedId || isOpenEnd(i)
  if (tool === 'freehand') return mapPoints.filter(isAlwaysShown)

  const screen = mapPoints.map(toScreen)
  const fixedEnd = ([lng, lat]: LngLat) => toScreen({ lng, lat })
  const before = fixed && fixedEnd(mapCoords[0])
  const after = fixed?.to && fixedEnd(mapCoords[mapCoords.length - 1])
  const isApart = (a: ScreenPoint, b: ScreenPoint | undefined) => !b || Math.hypot(a[0] - b[0], a[1] - b[1]) >= spacing
  return mapPoints.filter(
    (p, i) =>
      isAlwaysShown(p, i) ||
      (isApart(screen[i], i === 0 ? before : screen[i - 1]) && isApart(screen[i], i === last ? after : screen[i + 1])),
  )
}

/**
 * The placed point at a position on the screen: the nearest one within `radius`,
 * and of points at the same distance the one placed later.
 */
export function pointAtPosition(
  points: readonly DrawnPoint[],
  toScreen: (at: Position) => ScreenPoint,
  at: ScreenPoint,
  radius: number,
): DrawnPoint | null {
  let best: { point: DrawnPoint; distance: number } | null = null
  for (const point of points) {
    const [x, y] = toScreen(point)
    const distance = Math.hypot(x - at[0], y - at[1])
    if (distance > radius) continue
    // Two points at the same place can differ by rounding.
    const difference = best ? distance - best.distance : -Infinity
    if (!best || difference < -0.01 || (difference < 0.01 && point.id > best.point.id)) best = { point, distance }
  }
  return best?.point ?? null
}

/** Where a new point would go into the line for a position on the screen, or null farther away than `radius`. */
export function insertionAtPosition(
  { mapCoords, pointIndex }: DrawnPath,
  toScreen: (at: Position) => ScreenPoint,
  at: ScreenPoint,
  radius: number,
): { index: number; screen: ScreenPoint } | null {
  if (mapCoords.length < 2) return null
  const { insertAfter, point } = nearestPointOnPolyline(
    at,
    mapCoords.map(([lng, lat]) => toScreen({ lng, lat })),
  )
  if (Math.hypot(point[0] - at[0], point[1] - at[1]) > radius) return null
  return { index: pointIndex.filter(i => i <= insertAfter).length, screen: point }
}
