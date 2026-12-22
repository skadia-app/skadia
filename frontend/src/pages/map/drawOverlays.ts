import type { MapLayer } from '@/api/mapLayers'
import { findFirstVectorOverlayLayer } from '@/hooks/useCoverageOverlays'
import type * as maplibregl from '@/lib/maplibre'
import { renderFingerprint } from '@/lib/mapLayerSource'
import {
  addOverlay,
  isOnMap,
  layersOfOverlay,
  type MapOverlay,
  removeOverlay,
  setOverlayOpacity,
  setOverlayVisible,
} from '@/lib/mapOverlay'
import { isOwnMapLayer } from '@/lib/userMapLayer'

/** An overlay as the user has set it. */
export interface ShownOverlay {
  layer: MapLayer
  /** In percent. */
  opacity: number
  visible: boolean
}

interface DrawnOverlay extends ShownOverlay {
  overlay: MapOverlay
  /** The map refused all sources. It would refuse them again. */
  refused?: boolean
}

/** Overlays by their id on the map, from bottom to top. */
export type OverlayStack = Map<string, DrawnOverlay>

const isSame = (a: MapLayer, b: MapLayer) =>
  renderFingerprint(a) === renderFingerprint(b) && a.sort_order === b.sort_order

/** At no opacity a layer is hidden: objects whose own opacity cannot be calculated would stay opaque. */
const isVisible = ({ visible, opacity }: ShownOverlay) => visible && opacity > 0

/** Removes what is outdated and changes the view of what stays, without loading it again. */
function updateDrawn(map: maplibregl.Map, drawn: OverlayStack, next: OverlayStack): void {
  for (const [id, old] of drawn) {
    const entry = next.get(id)
    // A new base map has removed the overlays.
    if (!old.refused && !isOnMap(map, old.overlay)) drawn.delete(id)
    else if (!entry || !isSame(old.layer, entry.layer)) {
      removeOverlay(map, old.overlay)
      drawn.delete(id)
    } else {
      if (entry.opacity !== old.opacity) setOverlayOpacity(map, old.overlay, entry.opacity)
      if (isVisible(entry) !== isVisible(old)) setOverlayVisible(map, old.overlay, isVisible(entry))
      drawn.set(id, { ...old, ...entry, overlay: old.overlay })
    }
  }
}

/** The layer an overlay of the instance has to stay below. */
function layerAbove(map: maplibregl.Map, id: string, drawn: OverlayStack, next: OverlayStack): string | undefined {
  const order = [...next.keys()]
  const above = [...drawn]
    .filter(([other, { layer }]) => isOwnMapLayer(layer) || order.indexOf(other) > order.indexOf(id))
    .flatMap(([other]) => layersOfOverlay(map, other))
  const foreground = findFirstVectorOverlayLayer(map)
  return map
    .getLayersOrder()
    .find(layer => layer === foreground || layer.startsWith('coverage-') || above.includes(layer))
}

/**
 * Changes the overlays on the map from `drawn` to `next` and keeps `drawn` up to
 * date. Returns the added ones with the number of layers the map refused, for
 * example because of an error in the style. Those of the user lie on top until
 * they are moved to their place.
 */
export function drawOverlays(map: maplibregl.Map, drawn: OverlayStack, next: OverlayStack): Record<string, number> {
  // Everything outdated goes first, so that the order of the remaining overlays is right.
  updateDrawn(map, drawn, next)
  const added: Record<string, number> = {}
  for (const [id, entry] of next) {
    if (drawn.has(id)) continue
    const before = isOwnMapLayer(entry.layer) ? undefined : layerAbove(map, id, drawn, next)
    added[id] = addOverlay(map, entry.overlay, { opacity: entry.opacity, visible: isVisible(entry) }, before)
    drawn.set(id, { ...entry, refused: !isOnMap(map, entry.overlay) })
  }
  return added
}
