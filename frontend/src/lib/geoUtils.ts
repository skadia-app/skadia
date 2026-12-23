import type { Tag } from '@/api/tags'
import { formatDistanceCompact } from '@/lib/units'
import type { UnitFormatOptions } from '@/lib/units'

export const EARTH_RADIUS_M = 6_371_000

// ── Haversine-Distanz in Metern ───────────────────────────────────────────
export function haversineM(lat1: number, lng1: number, lat2: number, lng2: number): number {
  const dLat = (lat2 - lat1) * (Math.PI / 180)
  const dLng = (lng2 - lng1) * (Math.PI / 180)
  const a =
    Math.sin(dLat / 2) ** 2 +
    Math.cos(lat1 * (Math.PI / 180)) * Math.cos(lat2 * (Math.PI / 180)) * Math.sin(dLng / 2) ** 2
  return EARTH_RADIUS_M * 2 * Math.atan2(Math.sqrt(a), Math.sqrt(1 - a))
}

/** Distance in metres from the start of a line to each of its [lng, lat] points. */
export function cumulativeDistancesM(coords: GeoJSON.Position[]): number[] {
  const out = new Array<number>(coords.length).fill(0)
  for (let i = 1; i < coords.length; i++) {
    out[i] = out[i - 1] + haversineM(coords[i - 1][1], coords[i - 1][0], coords[i][1], coords[i][0])
  }
  return out
}

export function findNearbyLocationTag(lat: number, lng: number, tags: Tag[], thresholdM: number): Tag | null {
  let nearest: Tag | null = null
  let nearestDist = Infinity
  for (const tag of tags) {
    if (tag.lat == null || tag.lng == null) continue
    const d = haversineM(lat, lng, tag.lat, tag.lng)
    if (d <= thresholdM && d < nearestDist) {
      nearest = tag
      nearestDist = d
    }
  }
  return nearest
}

// ── Geo shape helpers ─────────────────────────────────────────────────────

/** Approximate circle as a 64-vertex GeoJSON Polygon */
export function circlePolygon(center: [number, number], radiusM: number, steps = 64): GeoJSON.Feature<GeoJSON.Polygon> {
  const coords: [number, number][] = []
  const [lng, lat] = center
  for (let i = 0; i <= steps; i++) {
    const angle = (i / steps) * 2 * Math.PI
    const dx = radiusM * Math.cos(angle)
    const dy = radiusM * Math.sin(angle)
    const dlat = dy / 111320
    const dlng = dx / (111320 * Math.cos((lat * Math.PI) / 180))
    coords.push([lng + dlng, lat + dlat])
  }
  return {
    type: 'Feature',
    properties: {},
    geometry: { type: 'Polygon', coordinates: [coords] },
  }
}

/** Format metres as a display radius. */
export function formatRadius(m: number, unitOptions?: UnitFormatOptions): string {
  if (unitOptions) return formatDistanceCompact(m, unitOptions)
  if (m >= 1000) return `${(m / 1000).toFixed(1).replace('.0', '')} km`
  return `${m} m`
}

/** Clamp a point to within radiusM of center (0.95 shrink factor) */
export function clampToCircle(point: [number, number], center: [number, number], radiusM: number): [number, number] {
  const [plng, plat] = point
  const [clng, clat] = center
  const dx = (plng - clng) * 111320 * Math.cos((clat * Math.PI) / 180)
  const dy = (plat - clat) * 111320
  const dist = Math.sqrt(dx * dx + dy * dy)
  if (dist <= radiusM) return point
  const scale = (radiusM * 0.95) / dist
  return [clng + (dx * scale) / (111320 * Math.cos((clat * Math.PI) / 180)), clat + (dy * scale) / 111320]
}

/** Rough point-in-polygon (ray casting) */
export function pointInPolygon(pt: [number, number], ring: [number, number][]): boolean {
  let inside = false
  const [x, y] = pt
  for (let i = 0, j = ring.length - 1; i < ring.length; j = i++) {
    const [xi, yi] = ring[i]
    const [xj, yj] = ring[j]
    const intersect = yi > y !== yj > y && x < ((xj - xi) * (y - yi)) / (yj - yi) + xi
    if (intersect) inside = !inside
  }
  return inside
}

/**
 * Pick an appropriate fitBounds maxZoom cap based on the bounding-box diagonal.
 * Short routes (<500m) are allowed to zoom in tighter; very long tours (>50km)
 * get a lower cap so surrounding context remains visible.
 *
 * @param swLat  South-west corner latitude
 * @param swLng  South-west corner longitude
 * @param neLat  North-east corner latitude
 * @param neLng  North-east corner longitude
 */
export function pickMaxZoomForBounds(swLat: number, swLng: number, neLat: number, neLng: number): number {
  const diagM = haversineM(swLat, swLng, neLat, neLng)
  if (diagM < 500) return 17 // Walking-route — allow zooming in tighter
  if (diagM > 50_000) return 14 // Long tour — cap lower so full route fits
  return 15 // Mid-range: preserves existing behaviour
}

/** Centroid of a point array */
export function centroid(points: [number, number][]): [number, number] {
  const sum = points.reduce(([ax, ay], [x, y]) => [ax + x, ay + y], [0, 0])
  return [sum[0] / points.length, sum[1] / points.length]
}
