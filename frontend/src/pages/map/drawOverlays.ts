import type { MapLayer } from '@/api/mapLayers'
import { findFirstVectorOverlayLayer } from '@/hooks/useCoverageOverlays'
import type * as maplibregl from '@/lib/maplibre'
import { renderFingerprint } from '@/lib/mapLayerSource'
import {
  addOverlay,
  isOnMap,
  isOverlayLoaded,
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
  /** The chosen time, null for the current state. */
  time: string | null
}

interface DrawnOverlay extends ShownOverlay {
  overlay: MapOverlay
  /** The one for the former time, shown until `overlay` is loaded. */
  former?: MapOverlay
  /** Since the time was chosen, in milliseconds, until `overlay` is loaded. */
  waited?: number
  /** The map refused all sources. It would refuse them again. */
  refused?: boolean
}

/** Overlays by their id on the map, from bottom to top. */
export type OverlayStack = Map<string, DrawnOverlay>

/** After this time the images of a new time are shown even if some are still missing. */
export const LONGEST_WAIT_MS = 15_000

const isSame = (a: MapLayer, b: MapLayer) =>
  renderFingerprint(a) === renderFingerprint(b) && a.sort_order === b.sort_order

/** At no opacity a layer is hidden: objects whose own opacity cannot be calculated would stay opaque. */
const isVisible = ({ visible, opacity }: ShownOverlay) => visible && opacity > 0

/** Shows an overlay for another time. The former one stays in view until the images of the new one are there. */
function changeTime(map: maplibregl.Map, old: DrawnOverlay, next: DrawnOverlay): DrawnOverlay {
  const former = old.former ?? old.overlay
  // Stops the requests for a time that was passed before it was shown.
  if (old.former) removeOverlay(map, old.overlay)
  const [{ id }] = former.layers
  if (id === next.overlay.layers[0].id) return { ...next, overlay: former }
  addOverlay(map, next.overlay, { opacity: 0, visible: isVisible(next) }, map.getLayer(id) && id)
  return { ...next, former, waited: 0 }
}

/** Changes the time, the opacity and the visibility of an overlay on the map. */
function updateView(map: maplibregl.Map, old: DrawnOverlay, next: DrawnOverlay): DrawnOverlay {
  const drawn =
    next.time === old.time
      ? { ...next, overlay: old.overlay, former: old.former, waited: old.waited }
      : changeTime(map, old, next)
  const shown = drawn.former ?? drawn.overlay
  if (next.opacity !== old.opacity) setOverlayOpacity(map, shown, next.opacity)
  if (isVisible(next) !== isVisible(old)) {
    setOverlayVisible(map, drawn.overlay, isVisible(next))
    if (drawn.former) setOverlayVisible(map, drawn.former, isVisible(next))
  }
  return { ...drawn, refused: old.refused }
}

/**
 * Shows the overlays whose images for a new time are there, and removes the
 * former ones. `passed` are the milliseconds since the last call. Returns how
 * long the others have been loading, by their id. Not for an event of the map:
 * it also sends some while overlays are changed.
 */
export function showLoadedTimes(map: maplibregl.Map, drawn: OverlayStack, passed: number): Map<string, number> {
  const waiting = new Map<string, number>()
  for (const [id, entry] of drawn) {
    if (entry.waited === undefined) continue
    const waited = entry.waited + passed
    // The map loads nothing for a hidden overlay.
    const loading = isVisible(entry) && !isOverlayLoaded(map, entry.overlay)
    if (loading) waiting.set(id, waited)
    const former = loading && waited < LONGEST_WAIT_MS ? entry.former : undefined
    if (entry.former && !former) {
      setOverlayOpacity(map, entry.overlay, entry.opacity)
      removeOverlay(map, entry.former)
    }
    drawn.set(id, { ...entry, former, waited: loading ? waited : undefined })
  }
  return waiting
}

/** Removes what is outdated and changes the view of what stays, without loading it again. */
function updateDrawn(map: maplibregl.Map, drawn: OverlayStack, next: OverlayStack): void {
  for (const [id, old] of drawn) {
    const entry = next.get(id)
    // A new base map has removed the overlays.
    if (!old.refused && !isOnMap(map, old.overlay)) drawn.delete(id)
    else if (!entry || !isSame(old.layer, entry.layer)) {
      removeOverlay(map, old.overlay)
      if (old.former) removeOverlay(map, old.former)
      drawn.delete(id)
    } else {
      drawn.set(id, updateView(map, old, entry))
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
