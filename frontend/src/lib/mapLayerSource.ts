// Turns a raster map layer into the source a map draws, and tells whether two
// versions of a layer draw the same source.
import type { RasterSourceSpecification } from 'maplibre-gl'
import type { MapLayer } from '@/api/mapLayers'
import { expandSwitch } from '@/lib/tileTemplate'

/** Raster source of a layer with `source_kind: 'raster_tiles'`. */
export function buildRasterSource(layer: MapLayer): RasterSourceSpecification {
  return {
    type: 'raster',
    tiles: expandSwitch(layer.url_template!),
    tileSize: 256,
    attribution: layer.attribution ?? '',
    ...(layer.min_zoom != null && { minzoom: layer.min_zoom }),
    ...(layer.max_zoom != null && { maxzoom: layer.max_zoom }),
  }
}

/** Every layer field that ends up in the map source. */
const SOURCE_FIELDS = ['source_kind', 'url_template', 'style_url', 'attribution', 'min_zoom', 'max_zoom'] as const

/**
 * Identifies what a layer draws: it changes exactly when an open map has to
 * load the source again. Name, order, opacity and timestamps are not part of
 * it. A missing field and null are the same.
 */
export function renderFingerprint(layer: MapLayer): string {
  return JSON.stringify(SOURCE_FIELDS.map(field => layer[field] ?? null))
}
