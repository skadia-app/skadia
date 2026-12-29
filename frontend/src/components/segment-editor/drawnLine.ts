import {
  lngNear,
  MAX_LINE_POINTS,
  nearestPointOnPolyline,
  normalizeLng,
  type LatLng,
  smoothLine,
  type SmoothLine,
} from '@/lib/catmull-rom'

/** The order of the map and of GeoJSON. `catmull-rom.ts` uses the opposite one; only `smoothDrawnLine` converts. */
type LngLat = [lng: number, lat: number]

export interface Position {
  lng: number
  lat: number
}

export interface DrawnPoint extends Position {
  /** Stays with the point wherever it moves in the line. A point placed later has a higher one. */
  readonly id: number
  readonly corner: boolean
}

/** The placed points from start to finish. Functions that have nothing to do return the line they were given. */
export type DrawnLine = readonly DrawnPoint[]

export const isFull = (line: DrawnLine) => line.length >= MAX_LINE_POINTS

export function appendPoint(line: DrawnLine, id: number, at: Position): DrawnLine {
  return insertPoint(line, line.length, id, at)
}

export function insertPoint(line: DrawnLine, index: number, id: number, { lng, lat }: Position): DrawnLine {
  if (isFull(line)) return line
  return [...line.slice(0, index), { id, lng, lat, corner: false }, ...line.slice(index)]
}

export function movePoint(line: DrawnLine, id: number, { lng, lat }: Position): DrawnLine {
  return updatePoint(line, id, p => (p.lng === lng && p.lat === lat ? p : { ...p, lng, lat }))
}

export function setCorner(line: DrawnLine, id: number, corner: boolean): DrawnLine {
  return updatePoint(line, id, p => (p.corner === corner ? p : { ...p, corner }))
}

function updatePoint(line: DrawnLine, id: number, update: (point: DrawnPoint) => DrawnPoint): DrawnLine {
  const next = line.map(p => (p.id === id ? update(p) : p))
  return next.every((p, i) => p === line[i]) ? line : next
}

export function removePoint(line: DrawnLine, id: number): DrawnLine {
  return line.some(p => p.id === id) ? line.filter(p => p.id !== id) : line
}

export function reverseLine(line: DrawnLine): DrawnLine {
  return line.length < 2 ? line : [...line].reverse()
}

export interface SmoothDrawnLine extends Pick<SmoothLine, 'pointIndex'> {
  /** The placed points, next to each other on the map like `mapCoords`. */
  mapPoints: DrawnPoint[]
  /** For the map: longitudes continue across the 180th meridian. */
  mapCoords: LngLat[]
  /** For saving and measuring: longitudes between -180 and 180. */
  coords: LngLat[]
}

/** Fixed ends are outside the editable points, including their limit and undo history. */
export interface FixedEnds {
  from: LngLat
  to?: LngLat
}

export function smoothDrawnLine(line: DrawnLine, fixed?: FixedEnds): SmoothDrawnLine {
  const anchors = line.map(p => ({ latLng: [p.lat, p.lng] as LatLng, corner: p.corner }))
  const corner = ([lng, lat]: LngLat) => ({ latLng: [lat, lng] as LatLng, corner: true })
  if (fixed) anchors.unshift(corner(fixed.from))
  if (fixed?.to) anchors.push(corner(fixed.to))
  const smooth = smoothLine(anchors)
  const pointIndex = smooth.pointIndex.slice(fixed ? 1 : 0, line.length + Number(!!fixed))
  const mapCoords: LngLat[] = smooth.line.map(([lat, lng]) => [lng, lat])
  const coords: LngLat[] = mapCoords.map(([lng, lat]) => [normalizeLng(lng), lat])
  // A straight replacement needs just the two cuts. Smoothing may merge
  // points less than a centimetre apart or shift a longitude by a full turn.
  if (fixed?.to) {
    if (!line.length || coords.length === 1) {
      coords.splice(0, coords.length, fixed.from, fixed.to)
      mapCoords.splice(0, mapCoords.length, fixed.from, [lngNear(fixed.to[0], fixed.from[0]), fixed.to[1]])
    } else {
      coords[coords.length - 1] = fixed.to
      mapCoords[mapCoords.length - 1] = [lngNear(fixed.to[0], mapCoords.at(-1)![0]), fixed.to[1]]
    }
  }
  return {
    pointIndex,
    mapPoints: line.map((p, i) => ({ ...p, lng: lngNear(p.lng, mapCoords[pointIndex[i]][0]) })),
    mapCoords,
    coords,
  }
}

/**
 * How many degrees to add to the longitudes of `mapCoords` and `mapPoints` for
 * the copy of the line near `lng`. A map repeats the world, and its own
 * longitudes start again at the 180th meridian.
 */
export function shiftToCopyNear({ mapCoords }: Pick<SmoothDrawnLine, 'mapCoords'>, lng: number): number {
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
  { mapCoords, pointIndex }: SmoothDrawnLine,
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
