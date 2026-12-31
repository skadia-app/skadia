// The area a map layer covers, and the tiles in it.
import type { MapLayer } from '@/api/mapLayers'
import { clampTileZoom, TILE_SIZE, type TileCoordinate } from '@/lib/tileTemplate'
import { latToWorldY, lngToWorldX } from '@/lib/webMercator'

/** West, south, east and north in degrees, as the map library takes them. */
export type MapArea = [west: number, south: number, east: number, north: number]

export const AREA_FIELDS = ['bounds_west', 'bounds_south', 'bounds_east', 'bounds_north'] as const
export type AreaField = (typeof AREA_FIELDS)[number]

/** Largest longitude and latitude of an area; the Web Mercator map ends there. */
export const MAX_LONGITUDE = 180
export const MAX_LATITUDE = 85.0511

/** The area of a layer, or null when it has none and may have tiles everywhere. */
export function layerArea(layer: Pick<MapLayer, AreaField>): MapArea | null {
  const { bounds_west: west, bounds_south: south, bounds_east: east, bounds_north: north } = layer
  return west == null || south == null || east == null || north == null ? null : [west, south, east, north]
}

/** An area as the fields of a layer. */
export function areaFields([west, south, east, north]: MapArea): Record<AreaField, number> {
  return { bounds_west: west, bounds_south: south, bounds_east: east, bounds_north: north }
}

/** Whether two areas have a part in common. */
export const areasOverlap = (a: MapArea, b: MapArea): boolean =>
  a[0] < b[2] && b[0] < a[2] && a[1] < b[3] && b[1] < a[3]

/** Whether a place is in an area. The map can show the world several times, so its longitudes may be beyond 180. */
export const isInArea = ([west, south, east, north]: MapArea, lng: number, lat: number): boolean =>
  south <= lat && lat <= north && (((lng - west) % 360) + 360) % 360 <= east - west

export type AreaProblem = 'incomplete' | 'invalid'

/** Reads the four fields of a form, in the order of AREA_FIELDS. All empty means no area. */
export function parseArea(sides: readonly string[]): { area: MapArea | null; problem: AreaProblem | null } {
  const empty = sides.filter(side => side.trim() === '').length
  if (empty === sides.length) return { area: null, problem: null }
  if (empty > 0) return { area: null, problem: 'incomplete' }
  const [west, south, east, north] = sides.map(Number)
  const valid =
    -MAX_LONGITUDE <= west &&
    west < east &&
    east <= MAX_LONGITUDE &&
    -MAX_LATITUDE <= south &&
    south < north &&
    north <= MAX_LATITUDE
  return valid ? { area: [west, south, east, north], problem: null } : { area: null, problem: 'invalid' }
}

/** First and last tile column and row at a zoom level. */
export interface TileRange {
  left: number
  right: number
  top: number
  bottom: number
}

/**
 * The tiles that cover an area, or all tiles without one. The map library loads
 * the same ones, apart from rounding when a side lies exactly on a tile edge.
 */
export function tilesInArea(area: MapArea | null, z: number): TileRange {
  const last = 2 ** z - 1
  if (area === null) return { left: 0, right: last, top: 0, bottom: last }
  const [west, south, east, north] = area
  const index = (tile: number) => Math.min(last, Math.max(0, tile))
  return {
    left: index(Math.floor(lngToWorldX(west, z) / TILE_SIZE)),
    right: index(Math.ceil(lngToWorldX(east, z) / TILE_SIZE) - 1),
    top: index(Math.floor(latToWorldY(north, z) / TILE_SIZE)),
    bottom: index(Math.ceil(latToWorldY(south, z) / TILE_SIZE) - 1),
  }
}

/**
 * The tile in the middle of an area, at the first zoom whose tiles are not
 * wider than the area, as far as the zoom limits of the layer allow.
 */
export function tileInMiddle(
  [west, south, east, north]: MapArea,
  template: string,
  minZoom: number | null | undefined,
  maxZoom: number | null | undefined,
): TileCoordinate | null {
  const z = clampTileZoom(Math.ceil(Math.log2(360 / (east - west))), template, minZoom, maxZoom)
  if (z === null) return null
  const middle = (a: number, b: number) => Math.floor((a + b) / 2 / TILE_SIZE)
  return {
    z,
    // Rounding can end in the column behind the last one.
    x: Math.min(middle(lngToWorldX(west, z), lngToWorldX(east, z)), 2 ** z - 1),
    y: middle(latToWorldY(north, z), latToWorldY(south, z)),
  }
}
