import type { Map as MapLibreMap, PointLike } from '@/lib/maplibre'

const INTERACTIVE_LAYERS = [
  'custom-markers-circles',
  'custom-markers-labels',
  'segments-lines',
  'segments-overlay-favorites',
  'segments-overlay-trails',
  'segments-wintersport',
  'segments-wassersport',
  'segments-overlay-lines',
  'segments-overlay-dots',
  'segments-overlay-checkpoint-lines',
  'segments-overlay-checkpoint-points',
  'suggestion-layer-0',
  'suggestion-layer-1',
  'suggestion-layer-2',
] as const

export function hitMapObject(map: MapLibreMap, point: PointLike) {
  const layers = INTERACTIVE_LAYERS.filter(id => Boolean(map.getLayer(id)))
  return layers.length > 0 && map.queryRenderedFeatures(point, { layers }).length > 0
}
