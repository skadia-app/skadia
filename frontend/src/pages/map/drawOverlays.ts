import type { MapLayer } from '@/api/mapLayers'
import { findFirstVectorOverlayLayer } from '@/hooks/useCoverageOverlays'
import type * as maplibregl from '@/lib/maplibre'
import { hasOverlayTimes, renderFingerprint } from '@/lib/mapLayerSource'
import {
  addOverlay,
  isOnMap,
  isOverlayLoaded,
  layersOfOverlay,
  type MapOverlay,
  rasterOverlay,
  removeOverlay,
  setOverlayOpacity,
  setOverlayVisible,
} from '@/lib/mapOverlay'
import { type FailedTile, keepImage, leavesGap } from '@/lib/tileRetry'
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

/** An overlay with what it puts on the map. */
export interface PlannedOverlay extends ShownOverlay {
  overlay: MapOverlay
}

/** What the map has of an overlay for one time. */
interface Drawing {
  overlay: MapOverlay
  time: string | null
  /** When the map began to load it, in milliseconds since 1970. Undefined while it was never visible. */
  since: number | undefined
  /** Its images that could not be loaded, also those no longer in view. */
  failed: Set<FailedTile>
}

interface DrawnOverlay extends ShownOverlay {
  drawing: Drawing
  /** Shown until `drawing` is loaded: the one for the former time or an older one of the current state. */
  former?: Drawing
  /** `drawing` only renews the current state. */
  renewing?: boolean
  /** The current state is not renewed before this time, because the last try failed. */
  renewAfter?: number
  /** Since a map with times was switched on or changed its time, in milliseconds, until `drawing` is loaded. */
  waited?: number
  /** The map refused all sources. It would refuse them again. */
  refused?: boolean
}

/** Overlays by their id on the map, from bottom to top. */
export type OverlayStack = Map<string, DrawnOverlay>

/** After this time the images of a new time are shown even if some are still missing. */
export const LONGEST_WAIT_MS = 15_000

/** How old the current state gets before it is loaded again. */
export const RENEW_MS = 5 * 60_000

/** After this time it is tried again when images failed, and then as often as usual. */
export const RETRY_MS = 60_000

const isSame = (a: MapLayer, b: MapLayer) =>
  renderFingerprint(a) === renderFingerprint(b) && a.sort_order === b.sort_order

/** At no opacity a layer is hidden: objects whose own opacity cannot be calculated would stay opaque. */
const isVisible = ({ visible, opacity }: ShownOverlay) => visible && opacity > 0

/** Those with times say how long they take, others do not. */
const beginToWait = (entry: ShownOverlay) => (hasOverlayTimes(entry.layer) ? 0 : undefined)

const beginDrawing = (overlay: MapOverlay, entry: ShownOverlay): Drawing => ({
  overlay,
  time: entry.time,
  since: isVisible(entry) ? Date.now() : undefined,
  failed: new Set(),
})

/** How many images are missing on the map because they could not be loaded. */
const gaps = ({ failed }: Drawing) => [...failed].filter(leavesGap).length

/** Adds `overlay` unseen in the place of what the map shows of an overlay. */
function addBehind(map: maplibregl.Map, overlay: MapOverlay, shown: Drawing, entry: ShownOverlay): void {
  const [{ id }] = shown.overlay.layers
  addOverlay(map, overlay, { opacity: 0, visible: isVisible(entry) }, map.getLayer(id) && id)
}

/** Shows an overlay for another time. The former one stays in view until the images of the new one are there. */
function changeTime(
  map: maplibregl.Map,
  old: DrawnOverlay,
  { overlay, ...next }: PlannedOverlay,
): Omit<DrawnOverlay, 'refused'> {
  const shown = old.former ?? old.drawing
  // Stops the requests for a time that was passed before it was shown.
  if (old.former) removeOverlay(map, old.drawing.overlay)
  if (shown.time === next.time) return { ...next, drawing: shown, waited: 0 }
  addBehind(map, overlay, shown, next)
  return { ...next, drawing: beginDrawing(overlay, next), former: shown, waited: 0 }
}

/** Changes the time, the opacity and the visibility of an overlay on the map. */
function updateView(map: maplibregl.Map, old: DrawnOverlay, planned: PlannedOverlay): DrawnOverlay {
  const { overlay: _, ...next } = planned
  const drawn: DrawnOverlay = next.time === old.time ? { ...old, ...next } : changeTime(map, old, planned)
  const shown = drawn.former ?? drawn.drawing
  if (next.opacity !== old.opacity) setOverlayOpacity(map, shown.overlay, next.opacity)
  if (isVisible(next) !== isVisible(old)) {
    setOverlayVisible(map, drawn.drawing.overlay, isVisible(next))
    if (drawn.former) setOverlayVisible(map, drawn.former.overlay, isVisible(next))
    // The map loads what it did not need while the overlay was hidden.
    if (isVisible(next)) {
      drawn.drawing.since ??= Date.now()
      if (!drawn.renewing) drawn.waited ??= beginToWait(next)
    }
  }
  return { ...drawn, refused: old.refused }
}

/** Shows the new images of the current state. Those that failed do not replace better ones. */
function endRenewing(map: maplibregl.Map, entry: DrawnOverlay, former: Drawing): DrawnOverlay {
  const { drawing } = entry
  // The map loads nothing for a hidden overlay.
  const visible = isVisible(entry)
  if (visible && !isOverlayLoaded(map, drawing.overlay)) return entry
  const settled = { ...entry, former: undefined, renewing: undefined }
  if (!visible || gaps(drawing) > gaps(former)) {
    removeOverlay(map, drawing.overlay)
    const wait = entry.renewAfter === undefined ? RETRY_MS : RENEW_MS
    return { ...settled, drawing: former, renewAfter: visible ? Date.now() + wait : undefined }
  }
  setOverlayOpacity(map, drawing.overlay, entry.opacity)
  removeOverlay(map, former.overlay)
  return { ...settled, renewAfter: undefined }
}

/** Shows the images for a new time, after `waited` milliseconds even without those that are missing. */
function endWaiting(map: maplibregl.Map, entry: DrawnOverlay, waited: number): DrawnOverlay {
  // The map loads nothing for a hidden overlay.
  const loading = isVisible(entry) && !isOverlayLoaded(map, entry.drawing.overlay)
  const former = loading && waited < LONGEST_WAIT_MS ? entry.former : undefined
  if (entry.former && !former) {
    setOverlayOpacity(map, entry.drawing.overlay, entry.opacity)
    removeOverlay(map, entry.former.overlay)
  }
  return { ...entry, former, waited: loading ? waited : undefined }
}

/**
 * Shows what is loaded instead of what it replaces, and removes that. `passed`
 * are the milliseconds since the last call. Not for an event of the map: it also
 * sends some while overlays are changed.
 */
export function showLoaded(map: maplibregl.Map, drawn: OverlayStack, passed: number): void {
  for (const [id, entry] of drawn) {
    if (entry.renewing && entry.former) drawn.set(id, endRenewing(map, entry, entry.former))
    else if (entry.waited !== undefined) drawn.set(id, endWaiting(map, entry, entry.waited + passed))
  }
}

/** Whether images are still missing that `showLoaded` waits for. */
export const isLoading = (drawn: OverlayStack): boolean =>
  [...drawn.values()].some(({ renewing, waited }) => renewing || waited !== undefined)

/** Whether an overlay with times shows its current state, completely loaded. */
const showsCurrentState = (entry: DrawnOverlay) =>
  hasOverlayTimes(entry.layer) &&
  entry.time === null &&
  isVisible(entry) &&
  !entry.refused &&
  entry.waited === undefined

/**
 * Loads the current state of the overlays with times again when it is old,
 * because their services rarely say how long it stays valid. With `fillGaps`
 * also when images are missing.
 */
export function renewCurrentStates(map: maplibregl.Map, drawn: OverlayStack, fillGaps = false): void {
  const now = Date.now()
  for (const [id, entry] of drawn) {
    const { drawing, layer, renewAfter = 0 } = entry
    if (!showsCurrentState(entry) || entry.renewing) continue
    const isOld = now >= Math.max((drawing.since ?? now) + RENEW_MS, renewAfter)
    if (!isOld && !(fillGaps && gaps(drawing) > 0)) continue
    // Two of them take turns on the map.
    const overlay = rasterOverlay(layer, null, drawing.overlay.layers[0].id === id)
    if (!overlay) continue
    addBehind(map, overlay, drawing, entry)
    drawn.set(id, { ...entry, drawing: beginDrawing(overlay, entry), former: drawing, renewing: true })
  }
}

/** Notes an image that could not be loaded. Overlays with times keep the one they had. */
export function noteFailure(drawn: OverlayStack, sourceId: string, tile: FailedTile): void {
  for (const entry of drawn.values()) {
    if (!hasOverlayTimes(entry.layer)) continue
    for (const images of [entry.drawing, entry.former]) {
      if (!images || !(sourceId in images.overlay.sources)) continue
      keepImage(tile)
      images.failed.add(tile)
    }
  }
}

/** How far the overlays with times are, by their id. */
export interface TimeProgress {
  /** Those whose images for their time take long. */
  slow: readonly string[]
  /** The chosen times whose images are all there. */
  inView: Readonly<Record<string, string>>
  /** Those that lack images because they could not be loaded. While the current state is renewed, the one still shown counts. */
  incomplete: readonly string[]
  /** When the map began to load the current state, where that is long ago. */
  outdated: Readonly<Record<string, number>>
}

/** After this time the panel says that a map is still loading. */
const NOTED_WAIT_MS = 1000

export function timeProgress(drawn: OverlayStack): TimeProgress {
  const entries = [...drawn].filter(([, entry]) => hasOverlayTimes(entry.layer))
  const ids = (matching: (entry: DrawnOverlay) => boolean) =>
    entries.filter(([, entry]) => matching(entry)).map(([id]) => id)
  const oldest = Date.now() - 2 * RENEW_MS
  return {
    slow: ids(({ waited = 0 }) => waited > NOTED_WAIT_MS),
    inView: Object.fromEntries(
      entries.flatMap(([id, { time, waited }]) => (time !== null && waited === undefined ? [[id, time]] : [])),
    ),
    incomplete: ids(({ drawing, former, renewing }) => gaps((renewing && former) || drawing) > 0),
    outdated: Object.fromEntries(
      entries.flatMap(([id, entry]) => {
        const { since } = entry.former ?? entry.drawing
        return showsCurrentState(entry) && since !== undefined && since < oldest ? [[id, since]] : []
      }),
    ),
  }
}

/** Removes what is outdated and changes the view of what stays, without loading it again. */
function updateDrawn(map: maplibregl.Map, drawn: OverlayStack, next: ReadonlyMap<string, PlannedOverlay>): void {
  for (const [id, old] of drawn) {
    const entry = next.get(id)
    // A new base map has removed the overlays.
    if (!old.refused && !isOnMap(map, old.drawing.overlay)) drawn.delete(id)
    else if (!entry || !isSame(old.layer, entry.layer)) {
      removeOverlay(map, old.drawing.overlay)
      if (old.former) removeOverlay(map, old.former.overlay)
      drawn.delete(id)
    } else {
      drawn.set(id, updateView(map, old, entry))
    }
  }
}

/** The layer an overlay of the instance has to stay below. */
function layerAbove(
  map: maplibregl.Map,
  id: string,
  drawn: OverlayStack,
  next: ReadonlyMap<string, PlannedOverlay>,
): string | undefined {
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
export function drawOverlays(
  map: maplibregl.Map,
  drawn: OverlayStack,
  next: ReadonlyMap<string, PlannedOverlay>,
): Record<string, number> {
  // Everything outdated goes first, so that the order of the remaining overlays is right.
  updateDrawn(map, drawn, next)
  const added: Record<string, number> = {}
  for (const [id, { overlay, ...entry }] of next) {
    if (drawn.has(id)) continue
    const before = isOwnMapLayer(entry.layer) ? undefined : layerAbove(map, id, drawn, next)
    added[id] = addOverlay(map, overlay, { opacity: entry.opacity, visible: isVisible(entry) }, before)
    drawn.set(id, {
      ...entry,
      drawing: beginDrawing(overlay, entry),
      waited: beginToWait(entry),
      refused: !isOnMap(map, overlay),
    })
  }
  return added
}
