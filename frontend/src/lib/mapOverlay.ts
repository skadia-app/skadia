// Puts the overlays of the main map on the map: one image layer for a raster
// map, several layers for an external vector style.
import type { LayerSpecification, Map as MapLibreMap, SourceSpecification } from 'maplibre-gl'
import type { MapLayer } from '@/api/mapLayers'
import { buildRasterSource, hasOverlayTimes, mapLayerId } from '@/lib/mapLayerSource'
import { opacityPercentToFloat } from '@/lib/mapStyles'
import { scaleOpacity } from '@/lib/overlayOpacity'
import type { TimeStep } from '@/lib/wmsTime'
import { MAX_RADAR_ZOOM, RADAR_BOUNDS } from './radar/projection'
import { radarTemplate } from './radar/protocol'
import { shownZoomLevel, TILE_SIZE } from '@/lib/tileTemplate'

/** The kinds of layers an overlay can have, with the values that make them transparent. */
export const OPACITY_PROPERTIES = {
  fill: ['fill-opacity'],
  line: ['line-opacity'],
  circle: ['circle-opacity', 'circle-stroke-opacity'],
  raster: ['raster-opacity'],
} as const

export type OverlayLayerSpecification = Extract<LayerSpecification, { type: keyof typeof OPACITY_PROPERTIES }>

/** Sources and layers of an overlay. Their ids are unique on the map. */
export interface MapOverlay {
  /** The observation bound into all tile addresses of this current state, if known. */
  current?: TimeStep
  sources: Record<string, SourceSpecification>
  /** In drawing order, with the opacity the style gives them. */
  layers: OverlayLayerSpecification[]
}

/** What the user has set for an overlay. */
interface OverlayView {
  /** In percent. */
  opacity: number
  visible: boolean
}

/**
 * The ids of an overlay start with this when it has several sources or layers,
 * shows a time or is a second one of the current state.
 */
export const overlayPrefix = (id: string): string => `${id}:`

/**
 * The overlay of a raster map for a time or the current state, null when it has
 * no zoom level to show. Two times can be on the map together, and so can two
 * of the current state when one is the `second`.
 */
export function rasterOverlay(
  layer: MapLayer,
  time: string | null,
  second = false,
  current?: TimeStep,
): MapOverlay | null {
  const own = mapLayerId(layer)
  const id = time === null && !second ? own : `${overlayPrefix(own)}${time ?? 'current'}`
  const key = time ?? current?.value ?? null
  const radar = layer.source_kind === 'radar_composite'
  const source: SourceSpecification | null = radar
    ? (key && {
        type: 'raster',
        tiles: [radarTemplate(key)],
        bounds: RADAR_BOUNDS,
        tileSize: TILE_SIZE,
        maxzoom: MAX_RADAR_ZOOM,
        attribution: layer.attribution,
      }) ||
      null
    : buildRasterSource(layer, key)
  if (!source) return null
  // One time replaces the other at once.
  const paint = hasOverlayTimes(layer) && {
    paint: {
      ...(radar && { 'raster-resampling': 'nearest' as const }),
      'raster-fade-duration': 0,
      'raster-opacity-transition': { duration: 0 },
    },
  }
  return { current, sources: { [id]: source }, layers: [{ id, type: 'raster', source: id, ...paint }] }
}

/** The opacity of a layer at `percent`, as paint properties. */
function opacityPaint({ type, paint }: OverlayLayerSpecification, percent: number): [string, unknown][] {
  const own: Record<string, unknown> = { ...paint }
  return OPACITY_PROPERTIES[type].map(name => [name, scaleOpacity(own[name], opacityPercentToFloat(percent))])
}

const visibility = (visible: boolean) => (visible ? 'visible' : 'none')

/** The layers of the map that belong to the overlay `id`, in drawing order. */
export const layersOfOverlay = (map: MapLibreMap, id: string): string[] =>
  map.getLayersOrder().filter(layer => layer === id || layer.startsWith(overlayPrefix(id)))

/** Whether a layer, or the tiles it draws, start at a higher zoom than the one of the map. */
function startsCloser(map: MapLibreMap, id: string): boolean {
  const { minzoom = 0, source } = map.getLayer(id)!
  if (map.getZoom() < minzoom) return true
  const tiles = map.getSource(source)
  return (
    tiles?.tileSize !== undefined &&
    shownZoomLevel(map.getZoom(), tiles.tileSize, tiles.roundZoom ?? false) < (tiles.minzoom ?? 0)
  )
}

/**
 * True when what `ids` stand for, layers of the map or overlays, is switched on
 * and shows nothing until the map is closer.
 */
export function isTooFarOut(map: MapLibreMap, ids: string[]): boolean {
  const layers = ids
    .flatMap(id => layersOfOverlay(map, id))
    .filter(id => map.getLayoutProperty(id, 'visibility') !== 'none')
  return layers.length > 0 && layers.every(id => startsCloser(map, id))
}

/** The layers the map has taken. It refuses those with an error in their style. */
const drawnLayers = (map: MapLibreMap, overlay: MapOverlay) => overlay.layers.filter(({ id }) => map.getLayer(id))

/** False after a new base map has removed the overlay. */
export const isOnMap = (map: MapLibreMap, overlay: MapOverlay): boolean =>
  Object.keys(overlay.sources).some(id => map.getSource(id))

export function removeOverlay(map: MapLibreMap, overlay: MapOverlay): void {
  for (const { id } of drawnLayers(map, overlay)) map.removeLayer(id)
  for (const id of Object.keys(overlay.sources)) if (map.getSource(id)) map.removeSource(id)
}

/** Adds an overlay below the layer `before` or on top. Returns how many of its layers the map refused. */
export function addOverlay(
  map: MapLibreMap,
  overlay: MapOverlay,
  { opacity, visible }: OverlayView,
  before?: string,
): number {
  for (const [id, source] of Object.entries(overlay.sources)) if (!map.getSource(id)) map.addSource(id, source)
  for (const layer of overlay.layers) {
    if (map.getLayer(layer.id) || !map.getSource(layer.source)) continue
    const drawn = {
      ...layer,
      layout: { ...layer.layout, visibility: visibility(visible) },
      paint: { ...layer.paint, ...Object.fromEntries(opacityPaint(layer, opacity)) },
    }
    map.addLayer(drawn as OverlayLayerSpecification, before)
  }
  return overlay.layers.length - drawnLayers(map, overlay).length
}

/** Whether the map has everything of an overlay that it can show at the moment. */
export const isOverlayLoaded = (map: MapLibreMap, overlay: MapOverlay): boolean =>
  Object.keys(overlay.sources).every(id => !map.getSource(id) || map.isSourceLoaded(id))

export function setOverlayOpacity(map: MapLibreMap, overlay: MapOverlay, percent: number): void {
  for (const layer of drawnLayers(map, overlay)) {
    for (const [name, value] of opacityPaint(layer, percent)) {
      // Checked with the layer when it was added.
      map.setPaintProperty(layer.id, name as never, value as never, { validate: false })
    }
  }
}

export function setOverlayVisible(map: MapLibreMap, overlay: MapOverlay, visible: boolean): void {
  for (const { id } of drawnLayers(map, overlay)) map.setLayoutProperty(id, 'visibility', visibility(visible))
}
