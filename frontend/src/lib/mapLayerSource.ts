// Turns a raster map layer into the source a map draws, and tells whether two
// versions of a layer draw the same source.
import type { RasterSourceSpecification } from 'maplibre-gl'
import type { MapLayer } from '@/api/mapLayers'
import { AREA_FIELDS, layerArea } from '@/lib/mapLayerArea'
import { getLayerTileBaseUrl } from '@/lib/mapRequestTransform'
import { hasTileZoomRange, lowestTileZoom, mapTileAddresses, TILE_SIZE } from '@/lib/tileTemplate'

/**
 * Id of a map layer among the sources and layers of a map. A vector overlay
 * starts the ids of its parts with it. The scope keeps the
 * maps of the instance and of the user apart, and both from the ids of Skadia's
 * own map layers.
 */
export function mapLayerId(layer: Pick<MapLayer, 'scope' | 'key'>): string {
  return `${layer.scope}-${layer.key}`
}

/** Whether the map offers a choice of times for this overlay. */
export function hasOverlayTimes(layer: MapLayer): boolean {
  return layer.source_kind === 'radar_composite' || layer.time_mode === 'wms'
}

/** Edge length of the tile images of a layer in pixels. */
export function layerTileSize(layer: Pick<MapLayer, 'tile_size'>): number {
  return layer.tile_size ?? TILE_SIZE
}

/**
 * Where the browser loads the tiles of a raster layer: from the server of the
 * layer, or from Skadia when that loads them. Undefined for other layers.
 */
export function layerTileTemplate(
  layer: Pick<MapLayer, 'id' | 'scope' | 'url_template' | 'proxy_through_backend' | 'tile_version'>,
): string | undefined {
  if (!layer.proxy_through_backend) return layer.url_template
  const version = encodeURIComponent(layer.tile_version ?? '')
  return `${getLayerTileBaseUrl(layer)}/{z}/{x}/{y}?tv=${version}`
}

/** Raster source of a layer with `source_kind: 'raster_tiles'`. `time` is null for the current state. */
export function buildRasterSource(layer: MapLayer, time: string | null = null): RasterSourceSpecification | null {
  const template = layerTileTemplate(layer)!
  if (!hasTileZoomRange(template, layer.min_zoom, layer.max_zoom)) return null
  const { tiles, scheme } = mapTileAddresses(template, layerTileSize(layer), time)
  const bounds = layerArea(layer)
  const minzoom = lowestTileZoom(template, layer.min_zoom)
  return {
    type: 'raster',
    tiles,
    ...(scheme !== 'xyz' && { scheme }),
    tileSize: layerTileSize(layer),
    ...(bounds && { bounds }),
    attribution: layer.attribution ?? '',
    ...((layer.min_zoom != null || minzoom > 0) && { minzoom }),
    ...(layer.max_zoom != null && { maxzoom: layer.max_zoom }),
  }
}

/** The layer fields that end up in the map style, per kind of source. */
const SOURCE_FIELDS: Record<string, readonly (keyof MapLayer)[] | undefined> = {
  raster_tiles: [
    'id',
    'url_template',
    'proxy_through_backend',
    'tile_version',
    'attribution',
    'min_zoom',
    'max_zoom',
    'tile_size',
    ...AREA_FIELDS,
  ],
  radar_composite: ['attribution'],
  vector_style: ['style_url'],
  protomaps_offline: ['attribution'],
} satisfies Record<MapLayer['source_kind'], readonly (keyof MapLayer)[]>

/**
 * Identifies what a layer draws: it changes exactly when an open map has to
 * load the source again. Name, order, opacity and timestamps are not part of
 * it. A missing field and null are the same. A newer server may send a kind
 * this version does not know; such a layer is not drawn.
 */
export function renderFingerprint(layer: MapLayer): string {
  const fields = SOURCE_FIELDS[layer.source_kind] ?? []
  return JSON.stringify([layer.source_kind, ...fields.map(field => layer[field] ?? null)])
}
