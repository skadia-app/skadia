/** What of the line someone draws lies at a place on the map. */
import type { RefObject } from 'react'
import type * as maplibregl from '@/lib/maplibre'
import { TOUCH_RADIUS_PX } from '@/lib/mapPointDrag'
import {
  insertionAtPosition,
  pointAtPosition,
  shiftToCopyNear,
  type DrawnPoint,
  type Position,
  type ScreenPoint,
} from './drawnLine'
import type { SegmentDrawing } from './useSegmentDrawing'

/** How far from a point or the line the pointer still hits it. */
const MOUSE_RADIUS_PX = 10
const hitRadius = (touch: boolean) => (touch ? TOUCH_RADIUS_PX : MOUSE_RADIUS_PX)

/** The drawing of the last render, for listeners that stay attached while it changes. */
export type LatestDrawing = RefObject<SegmentDrawing>
export type HitTest = ReturnType<typeof createHitTest>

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
  return {
    /** The point as it lies near the pointer. */
    pointAt: (pointer: maplibregl.Point, touch = false): DrawnPoint | null => {
      const { shift, toScreen } = nearPointer(pointer)
      const at: ScreenPoint = [pointer.x, pointer.y]
      const point = pointAtPosition(latest.current.path.mapPoints, toScreen, at, hitRadius(touch))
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
