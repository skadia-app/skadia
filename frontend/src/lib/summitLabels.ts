// Summit label rules: own summit names only where the base map has none.
//
// A map labels its summit markers when
//   1. the resolved base is not the offline vector map and does not write
//      summit names itself (`labels_peaks = false`), or it is the offline map
//      and the main map overlay shows all summits (rule 3: from z12, where the
//      overlay draws all summits, the offline map's own peaks are then hidden
//      and our markers take over), or
//   2. the marker is visited and the zoom is below 12 (raster maps label peaks
//      only from about z12) — on every base map.
import { namedFlavor } from '@protomaps/basemaps'
import type * as maplibregl from 'maplibre-gl'
import type { MapLayer } from '@/api/mapLayers'
import { FEET_PER_METER, type UnitFormatOptions } from '@/lib/units'

/** Below this zoom visited summits are labelled on every base map. */
export const VISITED_LABEL_MAX_ZOOM = 12

/**
 * The main map overlay draws unvisited summits from this zoom. Below it the
 * offline map keeps its own peaks even while they are hidden above it.
 */
export const SUMMIT_UNVISITED_MIN_ZOOM = 12

export type SummitLabelBase = Pick<MapLayer, 'source_kind' | 'labels_peaks' | 'key' | 'is_system'>

/** 'all' labels every marker; 'visited-low-zoom' only visited ones below z12. */
export type SummitLabelMode = 'all' | 'visited-low-zoom'

export interface OfflinePeakContext {
  /** The main map summit overlay is switched on. */
  overlayVisible: boolean
  /** The overlay shows only visited summits. */
  onlyVisited: boolean
}

/**
 * Rule 3: the offline style's own peaks are hidden only on the main map, when
 * the summit overlay shows all summits on the offline base.
 */
export function shouldHideOfflinePeaks(base: SummitLabelBase | null, ctx: OfflinePeakContext): boolean {
  return base?.source_kind === 'protomaps_offline' && ctx.overlayVisible && !ctx.onlyVisited
}

/**
 * Label mode for one map. `hidesOfflinePeaks` is true only on the main map
 * while it hides the offline peaks (see shouldHideOfflinePeaks); every other
 * map passes false. An unresolved base labels only visited summits at low
 * zoom, so names never appear twice while the base is loading.
 */
export function summitLabelMode(base: SummitLabelBase | null, hidesOfflinePeaks: boolean): SummitLabelMode {
  if (!base) return 'visited-low-zoom'
  if (base.source_kind === 'protomaps_offline') return hidesOfflinePeaks ? 'all' : 'visited-low-zoom'
  return base.labels_peaks === true ? 'visited-low-zoom' : 'all'
}

/** Plain decision behind the text-field expression (tests and documentation). */
export function shouldLabelSummit(mode: SummitLabelMode, visited: boolean, zoom: number): boolean {
  return mode === 'all' || (visited && zoom < VISITED_LABEL_MAX_ZOOM)
}

type Expr = maplibregl.ExpressionSpecification

const EMPTY_LABEL: Expr = ['format', '', {}]

/**
 * Name and, on a second line, the elevation in the user's unit system and
 * locale. The second line is left out when the elevation is unknown.
 */
export function summitLabelText(units: UnitFormatOptions): Expr {
  const ele: Expr = ['to-number', ['get', 'ele']]
  const value: Expr = units.units === 'imperial' ? ['*', ele, FEET_PER_METER] : ele
  // Round before formatting: number-format ignores a literal 0 for
  // 'max-fraction-digits', so rounding here keeps whole metres / feet.
  const eleText: Expr = [
    'concat',
    ['number-format', ['round', value], { locale: units.locale }],
    units.units === 'imperial' ? ' ft' : ' m',
  ]
  const name: Expr = ['coalesce', ['get', 'name'], '']
  return [
    'case',
    ['==', ['typeof', ['get', 'ele']], 'number'],
    ['case', ['==', name, ''], ['format', eleText, {}], ['format', name, {}, '\n', {}, eleText, { 'font-scale': 0.9 }]],
    ['format', name, {}],
  ]
}

/** text-field expression for the given label mode. */
export function summitTextField(mode: SummitLabelMode, units: UnitFormatOptions): Expr {
  const label = summitLabelText(units)
  if (mode === 'all') return label
  return [
    'step',
    ['zoom'],
    ['case', ['==', ['get', 'visited'], true], label, EMPTY_LABEL],
    VISITED_LABEL_MAX_ZOOM,
    EMPTY_LABEL,
  ]
}

/**
 * Text layout shared by all summit symbol layers. `textOffset` is in ems and
 * places the label below the icon (depends on the icon size of the map).
 */
export function summitLabelLayout(
  textField: Expr,
  textOffset: [number, number] | Expr,
): Pick<
  maplibregl.SymbolLayerSpecification['layout'] & object,
  'text-field' | 'text-font' | 'text-size' | 'text-anchor' | 'text-offset' | 'text-optional'
> {
  return {
    'text-field': textField,
    'text-font': ['Noto Sans Regular'],
    'text-size': 11,
    'text-anchor': 'top',
    'text-offset': textOffset,
    'text-optional': true,
  }
}

/** Offset in ems that puts a label just below an icon of `iconPx` CSS pixels. */
export function summitLabelOffset(iconPx: number): [number, number] {
  return [0, Math.round(((iconPx / 2 + 2) / 11) * 100) / 100]
}

export interface SummitLabelColors {
  'text-color': string
  'text-halo-color': string
}

/**
 * Label colours keyed on the resolved base, not the UI theme: the offline map
 * uses the colours of its own peak labels in the active flavor, the system
 * `dark` base gets light text, everything else dark text on a white halo.
 */
export function summitLabelColors(base: SummitLabelBase | null, flavor?: 'light' | 'dark'): SummitLabelColors {
  if (base?.source_kind === 'protomaps_offline') {
    const f = namedFlavor(flavor === 'dark' ? 'dark' : 'light')
    return { 'text-color': f.pois?.green ?? '#374151', 'text-halo-color': f.earth }
  }
  if (base?.is_system && base.key === 'dark') {
    return { 'text-color': '#e5e7eb', 'text-halo-color': '#111827' }
  }
  return { 'text-color': '#374151', 'text-halo-color': '#ffffff' }
}

type LabelStyleMap = Pick<maplibregl.Map, 'getLayer' | 'setLayoutProperty' | 'setPaintProperty'>

/** Updates text-field and label colours of an existing summit layer. */
export function applySummitLabelStyle(
  map: LabelStyleMap,
  layerId: string,
  textField: Expr,
  colors: SummitLabelColors,
): void {
  if (!map.getLayer(layerId)) return
  map.setLayoutProperty(layerId, 'text-field', textField)
  map.setPaintProperty(layerId, 'text-color', colors['text-color'])
  map.setPaintProperty(layerId, 'text-halo-color', colors['text-halo-color'])
}

// ── Offline peaks (rule 3) ────────────────────────────────────────────────────

export const OFFLINE_POIS_LAYER_ID = 'pois'

export interface OfflinePoisFilters {
  original: maplibregl.FilterSpecification | null
  hidden: maplibregl.FilterSpecification
}

/**
 * Original and peak-free filter of the offline style's `pois` layer, built
 * from the freshly built style object (never read back from the live map, so
 * re-applying cannot stack filters). Null when the style has no such layer.
 * The peaks are hidden only from SUMMIT_UNVISITED_MIN_ZOOM, where the overlay
 * draws all summits; below it the offline map keeps its own peaks.
 */
export function offlinePoisFilters(style: maplibregl.StyleSpecification | string | null): OfflinePoisFilters | null {
  if (!style || typeof style === 'string') return null
  const layer = style.layers.find(l => l.id === OFFLINE_POIS_LAYER_ID)
  if (!layer || !('filter' in layer)) return null
  const original = (layer.filter as maplibregl.FilterSpecification | undefined) ?? null
  const noPeakFromOverlayZoom: Expr = [
    'any',
    ['<', ['zoom'], SUMMIT_UNVISITED_MIN_ZOOM],
    ['!=', ['get', 'kind'], 'peak'],
  ]
  return {
    original,
    hidden: original ? ['all', original as Expr, noPeakFromOverlayZoom] : noPeakFromOverlayZoom,
  }
}

type FilterMap = Pick<maplibregl.Map, 'getLayer' | 'setFilter'>

/**
 * Shows or hides the offline style's own peaks. Idempotent: always sets the
 * filter derived from the built style, so it can run on every style reload.
 */
export function applyOfflinePeakVisibility(
  map: FilterMap,
  style: maplibregl.StyleSpecification | string | null,
  hide: boolean,
): void {
  const filters = offlinePoisFilters(style)
  if (!filters || !map.getLayer(OFFLINE_POIS_LAYER_ID)) return
  map.setFilter(OFFLINE_POIS_LAYER_ID, hide ? filters.hidden : filters.original)
}
