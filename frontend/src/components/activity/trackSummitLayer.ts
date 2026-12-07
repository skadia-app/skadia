import type * as maplibregl from '@/lib/maplibre'
import { normaliseSummitProperties, TRACK_SUMMIT_ICON_IMAGE_EXPRESSION } from '@/lib/summitMarkers'
import { type SummitLabelColors, summitLabelLayout } from '@/lib/summitLabels'
import type { HighlightedPoi } from './highlightedPois'

type Expr = maplibregl.ExpressionSpecification

interface TrackSummitLayerMap {
  getLayer(id: string): unknown
  addLayer(layer: maplibregl.SymbolLayerSpecification, beforeId?: string): unknown
}

/**
 * True once the map's current style has finished parsing, so sources and
 * layers can be added. Unlike `isStyleLoaded()` it does not wait for tiles
 * and sources, which keeps working during pan/zoom; while a style set with
 * `setStyle` is still loading it is false (`addSource` would throw).
 */
export function mapStyleReady(map: { style?: { _loaded?: boolean } | null }): boolean {
  return map.style?._loaded === true
}

export interface TrackSummitLayerOptions {
  id: string
  source: string
  textField: Expr
  colors: SummitLabelColors
  visible: boolean
}

/**
 * Adds the summit/pass symbol layer of an activity track (activity map and
 * multisport map): full slate markers that grow when `active` and fade when
 * `dimmed`, with labels following the shared summit label rules. No-op when
 * the layer already exists.
 */
export function addTrackSummitLayer(map: TrackSummitLayerMap, o: TrackSummitLayerOptions): void {
  if (map.getLayer(o.id)) return
  const emphasis: Expr = ['case', ['boolean', ['get', 'dimmed'], false], 0.25, 0.9]
  map.addLayer({
    id: o.id,
    type: 'symbol',
    source: o.source,
    layout: {
      'icon-image': TRACK_SUMMIT_ICON_IMAGE_EXPRESSION,
      'icon-size': ['case', ['boolean', ['get', 'active'], false], 1.2, 0.6],
      'icon-allow-overlap': true,
      'icon-ignore-placement': true,
      visibility: o.visible ? 'visible' : 'none',
      ...summitLabelLayout(o.textField, [
        'case',
        ['boolean', ['get', 'active'], false],
        ['literal', [0, 1.5]],
        ['literal', [0, 0.85]],
      ]),
    },
    paint: {
      'icon-opacity': emphasis,
      'text-opacity': emphasis,
      ...o.colors,
      'text-halo-width': 1,
    },
  })
}

export interface TrackSummitFeatureFlags {
  label: string
  active: boolean
  dimmed: boolean
}

/** GeoJSON feature for a summit/pass POI on a track summit layer. */
export function trackSummitFeature<P extends HighlightedPoi>(poi: P, flags: TrackSummitFeatureFlags) {
  return {
    type: 'Feature' as const,
    geometry: { type: 'Point' as const, coordinates: [poi.lng, poi.lat] },
    properties: {
      ...poi,
      ...normaliseSummitProperties({ name: poi.name, eleM: poi.eleM, category: poi.category }),
      ...flags,
    },
  }
}

export function escapeHtml(value: string): string {
  return value
    .replaceAll('&', '&amp;')
    .replaceAll('<', '&lt;')
    .replaceAll('>', '&gt;')
    .replaceAll('"', '&quot;')
    .replaceAll("'", '&#39;')
}

export interface PoiPopupFormatters {
  formatElevation: (meters: number) => string
  formatDistanceCompact: (meters: number) => string
}

/** Popup HTML for a clicked track POI: name, kind, elevation and distance from the track. */
export function trackPoiPopupHtml(props: Record<string, unknown>, fmt: PoiPopupFormatters): string {
  const name = escapeHtml(String(props.name || props.label || 'POI'))
  const label = escapeHtml(String(props.label || 'POI'))
  const ele = props.eleM != null ? ` · ${escapeHtml(fmt.formatElevation(Number(props.eleM)))}` : ''
  const dist = props.distM != null ? ` · ${escapeHtml(fmt.formatDistanceCompact(Number(props.distM)))}` : ''
  return `<span style="font-size:12px;font-weight:600">${name}</span><br><span style="font-size:11px;color:#6b7280">${label}${ele}${dist}</span>`
}
