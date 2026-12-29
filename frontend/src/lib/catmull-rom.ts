/**
 * Catmull-Rom spline interpolation and polyline geometry utilities.
 *
 * Extracted from OffroadEditor.tsx for reuse in useRoutePlanner and useRouteEditor.
 */

import { EARTH_RADIUS_M, haversineM } from '@/lib/geoUtils'

// ── Catmull-Rom Spline ──────────────────────────────────────────────────────

/**
 * Compute a dense Catmull-Rom spline through the given control points.
 * Returns approximately `samplesPerSegment` interpolated points per span.
 * Phantom points are added at both ends to ensure the spline passes through
 * the first and last control point.
 *
 * Points are [lat, lng] pairs (internal convention).
 */
export function catmullRom(points: [number, number][], samplesPerSegment = 20): [number, number][] {
  if (points.length < 2) return [...points]

  if (points.length === 2) {
    // Straight line — no curve needed
    const [[lat, lng], [endLat, endLng]] = points
    const delta = lngNear(endLng, lng) - lng
    const result = [points[0]]
    for (let s = 1; s < samplesPerSegment; s++) {
      const t = s / samplesPerSegment
      result.push([lat + (endLat - lat) * t, normalizeLng(lng + delta * t)])
    }
    result.push(points[1])
    return result
  }

  // Reflect the ends only after putting all neighbours in the same world copy.
  let near = points[0][1]
  const pts = points.map(([lat, lng]): LatLng => {
    near = lngNear(lng, near)
    return [lat, near]
  })
  pts.unshift(mirrored(pts[1], pts[0]))
  pts.push(mirrored(pts.at(-2)!, pts.at(-1)!))

  const result = [points[0]]
  const alpha = 0.5 // tension

  for (let i = 1; i < pts.length - 2; i++) {
    const p0 = pts[i - 1]
    const p1 = pts[i]
    const p2 = pts[i + 1]
    const p3 = pts[i + 2]

    for (let s = 1; s < samplesPerSegment; s++) {
      const t = s / samplesPerSegment
      const t2 = t * t
      const t3 = t2 * t

      const x =
        alpha *
        (2 * p1[0] +
          (-p0[0] + p2[0]) * t +
          (2 * p0[0] - 5 * p1[0] + 4 * p2[0] - p3[0]) * t2 +
          (-p0[0] + 3 * p1[0] - 3 * p2[0] + p3[0]) * t3)
      const y =
        alpha *
        (2 * p1[1] +
          (-p0[1] + p2[1]) * t +
          (2 * p0[1] - 5 * p1[1] + 4 * p2[1] - p3[1]) * t2 +
          (-p0[1] + 3 * p1[1] - 3 * p2[1] + p3[1]) * t3)

      result.push([x, normalizeLng(y)])
    }
    // Preserve the exact input vertex, including its original spelling of ±180.
    result.push(points[i])
  }

  return result
}

// ── Smooth line through placed points ───────────────────────────────────────

export type LatLng = [lat: number, lng: number]

export interface LinePoint {
  latLng: LatLng
  /** The line bends here instead of running round. */
  corner?: boolean
}

export interface SmoothLine {
  line: LatLng[]
  /** For each given point its position in `line`. Never decreases. */
  pointIndex: number[]
}

/** How many points a line may be given. */
export const MAX_LINE_POINTS = 500

/** A smooth line has fewer points than this, however long it is. */
const MAX_SMOOTH_LINE_POINTS = 4000
const SMOOTH_LINE_SPACING_M = 5
/** Closer points count as one. */
const SAME_POINT_M = 0.01
/** Straight pieces used to measure the length of one span. */
const MEASURE_STEPS = 16
const M_PER_DEGREE = (EARTH_RADIUS_M * Math.PI) / 180

/** Metres east and north of a common origin. */
type PlanePoint = [x: number, y: number]

/**
 * Runs a line through up to `MAX_LINE_POINTS` points, round at every point that
 * is not a corner. Unlike `catmullRom` it is centripetal and works in metres, so
 * it neither overshoots at uneven distances nor bends differently in the north.
 * It has a point about every 5 m, on long lines at larger distances.
 *
 * Longitudes continue across the 180th meridian (181 instead of -179), so that
 * neighbouring points stay neighbours. `normalizeLng` brings them back.
 */
export function smoothLine(points: readonly LinePoint[]): SmoothLine {
  if (points.length === 0) return { line: [], pointIndex: [] }

  const { placed, sourceIndex } = mergeRepeated(points)
  const meanLat = placed.reduce((sum, p) => sum + p.latLng[0], 0) / placed.length
  const [lat0, lng0] = placed[0].latLng
  const mPerLng = M_PER_DEGREE * Math.cos((meanLat * Math.PI) / 180)
  const plane = placed.map((p): PlanePoint => [(p.latLng[1] - lng0) * mPerLng, (p.latLng[0] - lat0) * M_PER_DEGREE])

  const spans = plane.slice(1).map((end, i) => {
    const start = plane[i]
    // The line ends at a corner, so the span next to it does not see beyond it.
    const before = i > 0 && !placed[i].corner ? plane[i - 1] : mirrored(end, start)
    const after = i + 2 < plane.length && !placed[i + 1].corner ? plane[i + 2] : mirrored(start, end)
    return centripetalSpan(before, start, end, after)
  })
  const lengths = spans.map(spanLengthM)
  const total = lengths.reduce((sum, length) => sum + length, 0)
  // Every span may need one point more than its share because of rounding up.
  const spacing = Math.max(SMOOTH_LINE_SPACING_M, total / (MAX_SMOOTH_LINE_POINTS - 2 - spans.length))

  const line: LatLng[] = [placed[0].latLng]
  const placedIndex = [0]
  spans.forEach((at, i) => {
    const steps = Math.max(1, Math.ceil(lengths[i] / spacing))
    for (let s = 1; s < steps; s++) {
      const [x, y] = at(s / steps)
      line.push([lat0 + y / M_PER_DEGREE, lng0 + x / mPerLng])
    }
    line.push(placed[i + 1].latLng)
    placedIndex.push(line.length - 1)
  })
  return { line, pointIndex: sourceIndex.map(i => placedIndex[i]) }
}

/** Longitude between -180 and 180. */
export function normalizeLng(lng: number): number {
  return lng >= -180 && lng <= 180 ? lng : ((((lng + 180) % 360) + 360) % 360) - 180
}

/** The same meridian as `lng`, at most half a turn of the globe away from `near`. */
export function lngNear(lng: number, near: number): number {
  return lng + 360 * Math.round((near - lng) / 360)
}

/** Display a line in a continuous world copy without changing its stored coordinates. */
export function drawingLine<T extends GeoJSON.Position>(points: readonly T[], near = points[0]?.[0]): T[] {
  return points.map(point => {
    near = lngNear(point[0], near)
    if (near === point[0]) return point
    const copy = [...point] as T
    copy[0] = near
    return copy
  })
}

/** Drops repeated points, which have no direction, and makes the longitudes continuous. */
function mergeRepeated(points: readonly LinePoint[]): { placed: Required<LinePoint>[]; sourceIndex: number[] } {
  const placed: Required<LinePoint>[] = []
  const sourceIndex: number[] = []
  for (const { latLng, corner = false } of points) {
    const previous = placed.at(-1)
    const [lat] = latLng
    const lng = previous ? lngNear(latLng[1], previous.latLng[1]) : latLng[1]
    if (previous && haversineM(previous.latLng[0], previous.latLng[1], lat, lng) < SAME_POINT_M) {
      previous.corner ||= corner
    } else {
      placed.push({ latLng: [lat, lng], corner })
    }
    sourceIndex.push(placed.length - 1)
  }
  return { placed, sourceIndex }
}

function mirrored(point: PlanePoint, at: PlanePoint): PlanePoint {
  return [2 * at[0] - point[0], 2 * at[1] - point[1]]
}

function planeDistance(a: PlanePoint, b: PlanePoint): number {
  return Math.hypot(b[0] - a[0], b[1] - a[1])
}

/** The curve from `p1` to `p2` for a position between 0 and 1. Neighbouring points must differ. */
function centripetalSpan(p0: PlanePoint, p1: PlanePoint, p2: PlanePoint, p3: PlanePoint): (t: number) => PlanePoint {
  // Knots at the square root of the distance keep the curve free of loops.
  const t1 = Math.sqrt(planeDistance(p0, p1))
  const t2 = t1 + Math.sqrt(planeDistance(p1, p2))
  const t3 = t2 + Math.sqrt(planeDistance(p2, p3))
  const between = (a: PlanePoint, b: PlanePoint, from: number, to: number, t: number): PlanePoint => {
    const share = (t - from) / (to - from)
    return [a[0] + (b[0] - a[0]) * share, a[1] + (b[1] - a[1]) * share]
  }
  return position => {
    const t = t1 + (t2 - t1) * position
    const a1 = between(p0, p1, 0, t1, t)
    const a2 = between(p1, p2, t1, t2, t)
    const a3 = between(p2, p3, t2, t3, t)
    return between(between(a1, a2, 0, t2, t), between(a2, a3, t1, t3, t), t1, t2, t)
  }
}

function spanLengthM(at: (t: number) => PlanePoint): number {
  let length = 0
  let previous = at(0)
  for (let s = 1; s <= MEASURE_STEPS; s++) {
    const next = at(s / MEASURE_STEPS)
    length += planeDistance(previous, next)
    previous = next
  }
  return length
}

// ── Nearest point on polyline ───────────────────────────────────────────────

export interface NearestPointResult {
  /** Index of the segment start point (insert after this index). */
  insertAfter: number
  /** Parametric position along the segment [0, 1]. */
  t: number
  /** The projected point on the segment. */
  point: [number, number]
}

/**
 * Find the nearest point on a polyline to a target point.
 * Works in flat coordinate space (suitable for small-scale map interactions).
 */
export function nearestPointOnPolyline(target: [number, number], points: [number, number][]): NearestPointResult {
  let bestDist = Infinity
  let bestIdx = 0
  let bestT = 0

  for (let i = 0; i < points.length - 1; i++) {
    const ax = points[i][0],
      ay = points[i][1]
    const bx = points[i + 1][0],
      by = points[i + 1][1]
    const dx = bx - ax,
      dy = by - ay
    const lenSq = dx * dx + dy * dy
    let t = lenSq === 0 ? 0 : ((target[0] - ax) * dx + (target[1] - ay) * dy) / lenSq
    t = Math.max(0, Math.min(1, t))
    const px = ax + t * dx - target[0]
    const py = ay + t * dy - target[1]
    const dist = px * px + py * py
    if (dist < bestDist) {
      bestDist = dist
      bestIdx = i
      bestT = t
    }
  }

  // Compute the actual projected point
  const a = points[bestIdx]
  const b = points[Math.min(bestIdx + 1, points.length - 1)]
  const projectedPoint: [number, number] = [a[0] + bestT * (b[0] - a[0]), a[1] + bestT * (b[1] - a[1])]

  return { insertAfter: bestIdx, t: bestT, point: projectedPoint }
}

// ── Polyline distance (Haversine) ───────────────────────────────────────────

/**
 * Total Haversine distance along a polyline.
 * Points are [lat, lng] pairs.
 */
export function polylineDistanceM(points: [number, number][]): number {
  let total = 0
  for (let i = 1; i < points.length; i++) {
    total += haversineM(points[i - 1][0], points[i - 1][1], points[i][0], points[i][1])
  }
  return total
}
