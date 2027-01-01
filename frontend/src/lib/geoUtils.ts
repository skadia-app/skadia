import type { MapArea } from '@/lib/mapLayerArea'
import type { Tag } from '@/api/tags'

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
export function cumulativeDistancesM(coords: GeoJSON.Position[], startM = 0): number[] {
  const out = new Array<number>(coords.length).fill(startM)
  for (let i = 1; i < coords.length; i++) {
    out[i] = out[i - 1] + haversineM(coords[i - 1][1], coords[i - 1][0], coords[i][1], coords[i][0])
  }
  return out
}

// A suggestion may come from further away. The merge question interrupts a move and has to stay
// small, or a tag could not be placed near another one.
export const LOCATION_TAG_SUGGESTION_RADIUS_M = 200
export const LOCATION_TAG_MERGE_RADIUS_M = 60

// Allow for floating-point roundoff when converting degrees to metres at the inclusive boundary.
const RADIUS_TOLERANCE_M = Number.EPSILON * EARTH_RADIUS_M

export function findNearbyLocationTags(
  lat: number,
  lng: number,
  tags: readonly Tag[],
  radiusM: number,
  excludeId?: string,
) {
  const nearby: { tag: Tag; distanceM: number }[] = []
  for (const tag of tags) {
    if (tag.id === excludeId || tag.lat == null || tag.lng == null) continue
    const distanceM = haversineM(lat, lng, tag.lat, tag.lng)
    if (distanceM <= radiusM + RADIUS_TOLERANCE_M) nearby.push({ tag, distanceM })
  }
  return nearby.sort(
    (a, b) => a.distanceM - b.distanceM || a.tag.name.localeCompare(b.tag.name) || a.tag.id.localeCompare(b.tag.id),
  )
}

// ── Geo shape helpers ─────────────────────────────────────────────────────

/** Degrees that cover a distance in metres at a latitude. Stays finite at the poles. */
function degreesForMeters(meters: number, lat: number): { lng: number; lat: number } {
  return { lng: meters / (111320 * Math.max(Math.cos((lat * Math.PI) / 180), 0.01)), lat: meters / 111320 }
}

/** Approximate circle as a 64-vertex GeoJSON Polygon */
export function circlePolygon(center: [number, number], radiusM: number, steps = 64): GeoJSON.Feature<GeoJSON.Polygon> {
  const coords: [number, number][] = []
  const [lng, lat] = center
  const radius = degreesForMeters(radiusM, lat)
  for (let i = 0; i < steps; i++) {
    const angle = (i / steps) * 2 * Math.PI
    coords.push([lng + radius.lng * Math.cos(angle), lat + radius.lat * Math.sin(angle)])
  }
  coords.push(coords[0])
  return {
    type: 'Feature',
    properties: {},
    geometry: { type: 'Polygon', coordinates: [coords] },
  }
}

/** Square whose sides are `halfSideM` metres away from its center. */
export function squarePolygon([lng, lat]: [number, number], halfSideM: number): GeoJSON.Polygon {
  const d = degreesForMeters(halfSideM, lat)
  return {
    type: 'Polygon',
    coordinates: [
      [
        [lng - d.lng, lat - d.lat],
        [lng + d.lng, lat - d.lat],
        [lng + d.lng, lat + d.lat],
        [lng - d.lng, lat + d.lat],
        [lng - d.lng, lat - d.lat],
      ],
    ],
  }
}

/** Clamp a point to within radiusM of center (0.95 shrink factor) */
export function clampToCircle(point: [number, number], center: [number, number], radiusM: number): [number, number] {
  const [plng, plat] = point
  const [clng, clat] = center
  const meter = degreesForMeters(1, clat)
  const dist = Math.hypot((plng - clng) / meter.lng, (plat - clat) / meter.lat)
  if (dist <= radiusM) return point
  const scale = (radiusM * 0.95) / dist
  return [clng + (plng - clng) * scale, clat + (plat - clat) * scale]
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

export function drawingBounds(points: GeoJSON.Position[]): MapArea | null {
  if (!points.length) return null
  let west = Infinity,
    south = Infinity,
    east = -Infinity,
    north = -Infinity
  for (const [lng, lat] of points) {
    west = Math.min(west, lng)
    east = Math.max(east, lng)
    south = Math.min(south, lat)
    north = Math.max(north, lat)
  }
  return [west, south, east, north]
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

/** Points of a ring without the last one, which repeats the first. */
function ringPoints(ring: GeoJSON.Position[] = []): GeoJSON.Position[] {
  const first = ring[0]
  const last = ring[ring.length - 1]
  const closed = ring.length > 1 && first[0] === last[0] && first[1] === last[1]
  return closed ? ring.slice(0, -1) : ring
}

/**
 * Center of a point or an area: the mean of its corners. Holes do not count.
 * Null for a geometry of another type or without points.
 */
export function geometryCenter(geometry: GeoJSON.Geometry | null | undefined): [number, number] | null {
  let corners: GeoJSON.Position[] = []
  if (geometry?.type === 'Point') corners = [geometry.coordinates]
  else if (geometry?.type === 'Polygon') corners = ringPoints(geometry.coordinates[0])
  else if (geometry?.type === 'MultiPolygon') corners = geometry.coordinates.flatMap(([outer]) => ringPoints(outer))
  return corners.length > 0 ? centroid(corners.map(([lng, lat]) => [lng, lat])) : null
}
