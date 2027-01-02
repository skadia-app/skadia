import type { PrivacyZone } from '@/api/privacy'
import { circlePolygon } from '@/lib/geoUtils'
import { measureArea } from '@/pages/map/ruler/area'

type Point = [number, number]
type ZoneShape = Pick<PrivacyZone, 'zone_type' | 'polygon' | 'lat' | 'lng' | 'radius_m'>

/** The stored outline of a polygon zone, null for a circle or an unreadable outline. */
function storedPolygon({ zone_type, polygon }: ZoneShape): GeoJSON.Polygon | null {
  if (zone_type !== 'polygon' || !polygon) return null
  try {
    const parsed = JSON.parse(polygon) as GeoJSON.Polygon
    return parsed.coordinates[0]?.length ? parsed : null
  } catch {
    return null
  }
}

/** The server protects a circle as a polygon with this many corners, slightly inside the true circle. */
export const PRIVACY_CIRCLE_CORNERS = 32

/** The corners of the area a circle protects, without repeating the first one. */
export function privacyCircleCorners(center: Point, radiusM: number): Point[] {
  return circlePolygon(center, radiusM, PRIVACY_CIRCLE_CORNERS).geometry.coordinates[0]!.slice(0, -1) as Point[]
}

/** The area a zone covers. The point of a polygon zone can lie elsewhere and does not count. */
export function privacyZoneShape(zone: ZoneShape): GeoJSON.Polygon {
  return storedPolygon(zone) ?? circlePolygon([zone.lng, zone.lat], zone.radius_m, PRIVACY_CIRCLE_CORNERS).geometry
}

/** The corners of a stored polygon zone without the repeated first one. */
export function privacyZoneCorners(zone: ZoneShape): Point[] {
  return (storedPolygon(zone)?.coordinates[0]?.slice(0, -1) ?? []) as Point[]
}

/** True when the outline crosses itself. The map and the server fill such areas differently. */
export function crossesItself(corners: readonly Point[]): boolean {
  const path = corners.map(([lng, lat]) => ({ lng, lat }))
  return path.length > 0 && measureArea([...path, path[0]!]).reason === 'crossing'
}
