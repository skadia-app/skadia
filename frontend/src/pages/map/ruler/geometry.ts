import { lngNear, normalizeLng } from '@/lib/catmull-rom'
import { EARTH_RADIUS_M, haversineM } from '@/lib/geoUtils'
import { MAX_LATITUDE, MAX_LONGITUDE } from '@/lib/mapLayerArea'
import type { Point, Problem } from './types'

const RAD = Math.PI / 180

export function samePoint(a: Point, b: Point): boolean {
  return a.lat === b.lat && (a.lng === b.lng || (Math.abs(a.lng) === 180 && a.lng === -b.lng))
}

function antipodal(a: Point, b: Point) {
  return a.lat === -b.lat && Math.abs(a.lng - b.lng) === 180
}

export function distance(a: Point, b: Point): number {
  const delta = lngNear(b.lng, a.lng) - a.lng
  const metres = haversineM(a.lat, 0, b.lat, delta)
  // Near a half turn the haversine can round to (or beyond) one.
  if (metres < (EARTH_RADIUS_M * Math.PI) / 2) return metres
  return Math.PI * EARTH_RADIUS_M - haversineM(a.lat, 0, -b.lat, 180 - Math.abs(delta))
}

// Components of the initial tangent, scaled by the sine of the central angle.
// Use the small difference from the nearer of the start and its antipode.
function tangent(a: Point, b: Point) {
  const delta = lngNear(b.lng, a.lng) - a.lng
  const far = Math.abs(delta) > 90
  const angle = (far ? Math.sign(delta) * (180 - Math.abs(delta)) : delta) * RAD
  const cosB = Math.cos(b.lat * RAD)
  const correction = 2 * Math.sin(a.lat * RAD) * cosB * Math.sin(angle / 2) ** 2
  return {
    east: cosB * Math.sin(angle),
    north: far ? Math.sin((b.lat + a.lat) * RAD) - correction : Math.sin((b.lat - a.lat) * RAD) + correction,
  }
}

export function bearing(a: Point, b: Point): number | null {
  if (samePoint(a, b) || antipodal(a, b)) return null
  const { east, north } = tangent(a, b)
  return (Math.round(Math.atan2(east, north) / RAD) + 360) % 360
}

export function interpolate(a: Point, b: Point, fraction: number): Point {
  if (fraction <= 0 || samePoint(a, b)) return a
  if (fraction >= 1) return b
  const { east, north } = tangent(a, b)
  const angle = (fraction * distance(a, b)) / EARTH_RADIUS_M
  const along = Math.cos(angle)
  const scale = Math.sin(angle) / Math.hypot(east, north)
  const cosA = Math.cos(a.lat * RAD)
  const sinA = Math.sin(a.lat * RAD)
  // Rotate from the start toward the tangent in a frame with longitude zero at a.
  const x = along * cosA - scale * north * sinA
  const y = scale * east
  const z = along * sinA + scale * north * cosA
  return { lat: Math.atan2(z, Math.hypot(x, y)) / RAD, lng: normalizeLng(a.lng + Math.atan2(y, x) / RAD) }
}

export function arc(a: Point, b: Point): Point[] {
  const steps = Math.ceil(distance(a, b) / 5000)
  const points = [a]
  for (let i = 1; i < steps; i++) points.push(interpolate(a, b, i / steps))
  points.push(b)
  return points
}

function segmentProblem(a: Point, b: Point): Problem | null {
  if (samePoint(a, b)) return 'duplicate'
  if (antipodal(a, b)) return 'antipodal'
  const { east, north } = tangent(a, b)
  // A latitude extremum is on the short arc only if both ends head towards it.
  if (north * tangent(b, a).north > 0) {
    // At the boundary, even a rise smaller than one floating-point step is outside.
    if (Math.abs(a.lat) === MAX_LATITUDE || Math.abs(b.lat) === MAX_LATITUDE) return 'outside'
    const cosExtreme = (Math.cos(a.lat * RAD) * Math.abs(east)) / Math.hypot(east, north)
    if (cosExtreme < Math.cos(MAX_LATITUDE * RAD)) return 'outside'
  }
  return null
}

export function hasThreePoints(points: Point[]) {
  return points.length >= 3 && points.some(p => !samePoint(p, points[0]) && !samePoint(p, points[1]))
}

/** A closed measurement stores the start once. Check its implicit return leg too. */
export function validateLine(points: Point[], closed: boolean): Problem | null {
  for (const [i, point] of points.entries()) {
    if (
      !point ||
      !Number.isFinite(point.lat) ||
      !Number.isFinite(point.lng) ||
      Math.abs(point.lat) > MAX_LATITUDE ||
      Math.abs(point.lng) > MAX_LONGITUDE
    )
      return 'outside'
    if (i === 0) continue
    const problem = segmentProblem(points[i - 1], point)
    if (problem) return problem
  }
  if (!closed) return null
  return hasThreePoints(points) ? segmentProblem(points[points.length - 1], points[0]) : 'tooFew'
}
