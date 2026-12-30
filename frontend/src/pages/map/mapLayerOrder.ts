import type * as maplibregl from '@/lib/maplibre'
import type { useLayerOrder } from '@/hooks/useLayerOrder'
import { findFirstVectorOverlayLayer } from '@/hooks/useCoverageOverlays'
import { enforceRouteLayersOnTop } from '@/lib/mapRouteLayers'
import type { RefObject } from 'react'

type ApplyOrder = ReturnType<typeof useLayerOrder>['applyOrder']
export type LayerOrderRef = RefObject<ApplyOrder>

const INTERACTIVE_OVERLAY_LAYERS_ABOVE_TRACKS = [
  'segments-lines',
  'segment-direction-arrows',
  'segments-overlay-favorites',
  'segments-overlay-lines',
  'segments-overlay-checkpoint-lines',
  'segments-overlay-checkpoint-areas',
  'segments-overlay-checkpoint-area-outlines',
  'segments-overlay-checkpoint-points',
  'segments-overlay-checkpoint-labels',
  'segments-overlay-trails',
  'segments-wintersport',
  'segments-wassersport',
  'segments-overlay-dots',
  'custom-markers-circles',
  'custom-markers-labels',
  'suggestion-layer-0',
  'suggestion-layer-1',
  'suggestion-layer-2',
] as const

export function reconcileMapLayerOrder(map: maplibregl.Map, applyOrder: ApplyOrder) {
  applyOrder(map, background => findFirstVectorOverlayLayer(map, background))
  for (const id of INTERACTIVE_OVERLAY_LAYERS_ABOVE_TRACKS) {
    if (map.getLayer(id)) {
      try {
        map.moveLayer(id)
      } catch {
        // tolerate concurrent layer removal
      }
    }
  }
  enforceRouteLayersOnTop(map)
}

export const searchTrackLayers = ['tour-search-halo', 'tour-search-track'] as const

// A resting ruler remains visible below the search highlight. Both listeners
// must agree on the top of the stack because moving a layer emits styledata.
export function watchToolLayers(map: maplibregl.Map, ruler: string[] = []) {
  const stack = [...ruler, ...searchTrackLayers]
  function raise() {
    const present = stack.filter(id => map.getLayer(id))
    const order = map.getLayersOrder()
    if (present.every((id, i) => order[order.length - present.length + i] === id)) return
    for (const id of present) map.moveLayer(id)
  }
  map.on('styledata', raise)
  return () => map.off('styledata', raise)
}
