// Web Mercator positions in pixels of the world map at a zoom level.
import { TILE_SIZE, type TileCoordinate } from '@/lib/tileTemplate'

/** Longitude -> world pixel X at zoom z */
export function lngToWorldX(lng: number, z: number): number {
  return ((lng + 180) / 360) * TILE_SIZE * Math.pow(2, z)
}

/** Latitude -> world pixel Y at zoom z */
export function latToWorldY(lat: number, z: number): number {
  const r = (lat * Math.PI) / 180
  return ((1 - Math.log(Math.tan(r) + 1 / Math.cos(r)) / Math.PI) / 2) * TILE_SIZE * Math.pow(2, z)
}

/** The tile containing a position, wrapping world copies east/west but not north/south. */
export function tileAt([lng, lat]: [number, number], z: number): TileCoordinate {
  const count = 2 ** z
  const column = Math.floor(lngToWorldX(lng, z) / TILE_SIZE)
  const x = ((column % count) + count) % count
  const y = Math.min(count - 1, Math.max(0, Math.floor(latToWorldY(lat, z) / TILE_SIZE)))
  return { z, x, y }
}

/** World pixel X at zoom z -> longitude */
export function worldXToLng(x: number, z: number): number {
  return (x / (TILE_SIZE * 2 ** z)) * 360 - 180
}

/** World pixel Y at zoom z -> latitude */
export function worldYToLat(y: number, z: number): number {
  return (Math.atan(Math.sinh(Math.PI * (1 - (2 * y) / (TILE_SIZE * 2 ** z)))) * 180) / Math.PI
}
