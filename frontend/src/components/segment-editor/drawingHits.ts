/** What of the line someone draws lies at a place on the map. */
import type { RefObject } from 'react'
import type * as maplibregl from '@/lib/maplibre'
import { TOUCH_RADIUS_PX } from '@/lib/mapPointDrag'
import {
  insertionAtPosition,
  pointAtPosition,
  shiftToCopyNear,
  shownPoints,
  type DrawnPoint,
  type Position,
  type ScreenPoint,
} from './drawnLine'
import type { SegmentDrawing } from './useSegmentDrawing'

/** How far from a point or the line the pointer still hits it. */
const MOUSE_RADIUS_PX = 10
const hitRadius = (touch: boolean) => (touch ? TOUCH_RADIUS_PX : MOUSE_RADIUS_PX)

/** Points of a stroke can be taken hold of once their neighbours are this far away. */
const MOUSE_SPACING_PX = 24
const TOUCH_SPACING_PX = 44
const pointSpacing = () => (window.matchMedia?.('(pointer: coarse)').matches ? TOUCH_SPACING_PX : MOUSE_SPACING_PX)

/** The drawing of the last render, for listeners that stay attached while it changes. */
export type LatestDrawing = RefObject<SegmentDrawing>
export type HitTest = ReturnType<typeof createHitTest>

/** The points that can be seen and taken hold of at the current zoom of the map. */
export function pointsOnMap(
  map: maplibregl.Map,
  { path, fixed, selected, tool }: Pick<SegmentDrawing, 'path' | 'fixed' | 'selected' | 'tool'>,
): DrawnPoint[] {
  const toScreen = ({ lng, lat }: Position): ScreenPoint => {
    const { x, y } = map.project([lng, lat])
    return [x, y]
  }
  return shownPoints({ path, fixed, selectedId: selected?.id, tool }, toScreen, pointSpacing())
}

/** Where the next point or stroke goes on. */
export function lineEnd({ path: { mapPoints, mapCoords }, fixed }: SegmentDrawing): Position | undefined {
  const last = mapPoints.at(-1)
  if (last || !fixed) return last
  const [lng, lat] = mapCoords[0]
  return { lng, lat }
}

/** What of the line lies below the pointer. */
export function createHitTest(map: maplibregl.Map, latest: LatestDrawing) {
  /** For the copy of the line that lies near the pointer. */
  const nearPointer = (pointer: maplibregl.Point) => {
    const shift = shiftToCopyNear(latest.current.path, map.unproject(pointer).lng)
    const toScreen = (at: Position): ScreenPoint => {
      const { x, y } = map.project([at.lng + shift, at.lat])
      return [x, y]
    }
    return { shift, toScreen }
  }
  const isNear = (pointer: maplibregl.Point, touch: boolean, at: Position) => {
    const [x, y] = nearPointer(pointer).toScreen(at)
    return Math.hypot(x - pointer.x, y - pointer.y) <= hitRadius(touch)
  }
  return {
    /** The end of the line, if the pointer is there. */
    lineEndAt: (pointer: maplibregl.Point, touch: boolean): Position | null => {
      const end = lineEnd(latest.current)
      return end && isNear(pointer, touch, end) ? end : null
    },
    /** The fixed end that the line has to reach, if the pointer is there. */
    fixedEndAt: (pointer: maplibregl.Point, touch: boolean): Position | null => {
      const { path, fixed } = latest.current
      if (!fixed?.to) return null
      const [lng, lat] = path.mapCoords[path.mapCoords.length - 1]
      return isNear(pointer, touch, { lng, lat }) ? { lng, lat } : null
    },
    /** The point as it lies near the pointer. */
    pointAt: (pointer: maplibregl.Point, touch = false): DrawnPoint | null => {
      const { shift, toScreen } = nearPointer(pointer)
      const at: ScreenPoint = [pointer.x, pointer.y]
      const point = pointAtPosition(pointsOnMap(map, latest.current), toScreen, at, hitRadius(touch))
      return point && { ...point, lng: point.lng + shift }
    },
    /** Where a click would insert a point into the line. */
    insertionAt: (pointer: maplibregl.Point, touch = false) => {
      const { full, path } = latest.current
      if (full) return null
      const { toScreen } = nearPointer(pointer)
      const hit = insertionAtPosition(path, toScreen, [pointer.x, pointer.y], hitRadius(touch))
      return hit && { index: hit.index, lngLat: map.unproject(hit.screen) }
    },
  }
}
