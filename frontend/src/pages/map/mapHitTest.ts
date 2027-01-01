import type { Map as MapLibreMap, MapMouseEvent, PointLike } from '@/lib/maplibre'
import { CLOSURE_LINE_LAYERS, CLOSURE_SYMBOL_LAYERS, TRAIL_CLOSURES } from '@/lib/trailClosures'

const SEGMENT_LAYERS = [
  'segments-lines',
  'segments-overlay-favorites',
  'segments-overlay-trails',
  'segments-wintersport',
  'segments-wassersport',
  'segments-overlay-lines',
  'segments-overlay-dots',
  'segments-overlay-checkpoint-lines',
  'segments-overlay-checkpoint-points',
] as const

const INTERACTIVE_LAYERS = [
  'custom-markers-circles',
  'custom-markers-labels',
  ...SEGMENT_LAYERS,
  'suggestion-layer-0',
  'suggestion-layer-1',
  'suggestion-layer-2',
] as const

type Area = PointLike | [PointLike, PointLike]

function featuresAt(map: MapLibreMap, area: Area, ids: readonly string[]) {
  const layers = ids.filter(id => Boolean(map.getLayer(id)))
  return layers.length > 0 ? map.queryRenderedFeatures(area, { layers }) : []
}

export function hitMapObject(map: MapLibreMap, point: PointLike) {
  return featuresAt(map, point, INTERACTIVE_LAYERS).length > 0
}

const CLOSURE_TOLERANCE_PX = 6

function closureFeatures(map: MapLibreMap, { x, y }: { x: number; y: number }, layers: readonly string[]) {
  const area: Area = [
    [x - CLOSURE_TOLERANCE_PX, y - CLOSURE_TOLERANCE_PX],
    [x + CLOSURE_TOLERANCE_PX, y + CLOSURE_TOLERANCE_PX],
  ]
  return featuresAt(map, area, layers)
}

const idOf = ({ properties }: { properties: Record<string, unknown> }) => Number(properties.id)
const placeOf = ({ geometry }: { geometry: GeoJSON.Geometry }) =>
  geometry.type === 'Point' ? geometry.coordinates.join() : null

/**
 * The notices whose symbol a click there hits, and those with the same place:
 * the map draws one symbol of them and does not find the others.
 */
function symbolIds(map: MapLibreMap, point: { x: number; y: number }): number[] {
  const hits = closureFeatures(map, point, CLOSURE_SYMBOL_LAYERS)
  const places = new Set(hits.map(placeOf))
  places.delete(null)
  if (places.size === 0) return hits.map(idOf)
  const [, layer] = CLOSURE_SYMBOL_LAYERS
  const all = map.querySourceFeatures(TRAIL_CLOSURES, {
    sourceLayer: 'symbols',
    filter: map.getFilter(layer) ?? undefined,
  })
  return [...hits, ...all.filter(feature => places.has(placeOf(feature)))].map(idOf)
}

/** Whether a click there belongs to the symbol of a closed trail, which is above everything else. */
export const hitClosureSymbol = (map: MapLibreMap, point: { x: number; y: number }): boolean =>
  closureFeatures(map, point, CLOSURE_SYMBOL_LAYERS).length > 0

const POINTER_LAYERS = [...CLOSURE_SYMBOL_LAYERS, ...CLOSURE_LINE_LAYERS, ...SEGMENT_LAYERS]

/**
 * Takes the hand away when the mouse leaves a notice or a segment, unless it is
 * on another one. The map reports this once, at the first point beside the
 * feature, so the tolerance of a click does not count here.
 */
export function leaveClosureOrSegment(map: MapLibreMap, { point, originalEvent }: MapMouseEvent) {
  const leavesMap = originalEvent.type === 'mouseout'
  if (leavesMap || featuresAt(map, point, POINTER_LAYERS).length === 0) map.getCanvas().style.cursor = ''
}

/**
 * The numbers of the notices that a click there opens, each one once. What is
 * visible on top counts: symbols, then segments, then the lines of closed
 * trails, then activities.
 */
export function closuresAt(map: MapLibreMap, point: { x: number; y: number }): number[] {
  const symbols = symbolIds(map, point)
  if (symbols.length === 0 && featuresAt(map, [point.x, point.y], SEGMENT_LAYERS).length > 0) return []
  return [...new Set([...symbols, ...closureFeatures(map, point, CLOSURE_LINE_LAYERS).map(idOf)])]
}
