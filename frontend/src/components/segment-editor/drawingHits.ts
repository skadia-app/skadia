/** What of the line someone draws lies at a place on the map. */
import type { RefObject } from 'react'
import type * as maplibregl from '@/lib/maplibre'
import { TOUCH_RADIUS_PX } from '@/lib/mapPointDrag'
import { latToWorldY, lngToWorldX, worldXToLng, worldYToLat } from '@/lib/webMercator'
import {
  insertionAtPosition,
  pointAtPosition,
  shiftToCopyNear,
  shownPoints,
  type DrawnPoint,
  type Position,
  type ScreenPoint,
} from './drawnLine'
import { linePasses, type ScreenPlace } from './linePasses'
import type { LinePlace, StretchEnd } from './redrawnStretch'
import type { SegmentDrawing } from './useSegmentDrawing'

/** How far from a point or the line the pointer still hits it. */
const MOUSE_RADIUS_PX = 10
export const hitRadius = (touch: boolean) => (touch ? TOUCH_RADIUS_PX : MOUSE_RADIUS_PX)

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
  /** For the copy of the line that lies near the pointer, or the given one. */
  const nearPointer = (
    pointer: maplibregl.Point,
    shift = shiftToCopyNear(latest.current.path, map.unproject(pointer).lng),
  ) => {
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
    /**
     * Where a stroke that draws a stretch of the line again begins or ends, if the line passes the pointer only once.
     * An end has to be on the same copy of the line as its beginning.
     */
    stretchEndAt: (
      pointer: maplibregl.Point,
      touch: boolean,
      beginning?: StretchEnd,
    ): StretchEnd | 'severalParts' | null => {
      const { path } = latest.current
      const { mapCoords, mapPoints, pointIndex } = path
      const { shift, toScreen } = nearPointer(pointer, beginning?.shift)
      const screen = mapCoords.map(([lng, lat]) => toScreen({ lng, lat }))
      const [pass, ...others] = linePasses(screen, [pointer.x, pointer.y], hitRadius(touch))
      if (!pass) return null
      if (others.length > 0) return 'severalParts'

      const placeOf = ({ edge, t, at }: ScreenPlace): LinePlace => {
        if (t === 0 || t === 1) return placeAt(edge + t)
        const { lng, lat } = map.unproject(at)
        return placeOnEdge({ lng: lng - shift, lat }, edge, mapCoords)
      }
      const placeAt = (order: number): LinePlace => ({ order, lng: mapCoords[order][0], lat: mapCoords[order][1] })
      const closest = placeOf(pass.closest)
      // A tilted map shows nothing of an edge that goes on behind the viewer where its end seems to be.
      if (distance(toScreen(closest), [pointer.x, pointer.y]) > hitRadius(touch) + 1) return null
      const [first, last] = [placeOf(pass.first).order, placeOf(pass.last).order]
      const isReached = (order: number) => order >= first && order <= last

      // Fixed ends are not among the points.
      const ends = [0, mapCoords.length - 1].filter(isReached)
      const reached = new Map(mapPoints.flatMap((p, i) => (isReached(pointIndex[i]) ? [[p, pointIndex[i]]] : [])))
      const shown = reached.size ? pointsOnMap(map, latest.current).flatMap(p => reached.get(p) ?? []) : []
      const offset = (order: number) => distance(screen[order], [pointer.x, pointer.y])
      const nearest = (isMeant: (order: number) => boolean = () => true) => {
        const orders = [...ends, ...shown].filter(isMeant)
        if (orders.length === 0) return null
        return placeAt(orders.reduce((best, order) => (offset(order) < offset(best) ? order : best)))
      }
      return {
        closest,
        point: nearest(),
        before: nearest(order => order <= closest.order),
        after: nearest(order => order >= closest.order),
        pass: [first, last],
        shift,
        gap: beginning ? distance(toScreen(beginning.closest), toScreen(closest)) : 0,
      }
    },
  }
}

const distance = ([ax, ay]: ScreenPoint, [bx, by]: ScreenPoint) => Math.hypot(ax - bx, ay - by)

/** Measured on the map: on a tilted one, the screen shows another share of the edge. */
function placeOnEdge({ lng, lat }: Position, edge: number, mapCoords: number[][]): LinePlace {
  const [[fromLng, fromLat], [toLng, toLat]] = [mapCoords[edge], mapCoords[edge + 1]]
  const [x, y] = [lngToWorldX(fromLng, 0), latToWorldY(fromLat, 0)]
  const [dx, dy] = [lngToWorldX(toLng, 0) - x, latToWorldY(toLat, 0) - y]
  const along = ((lngToWorldX(lng, 0) - x) * dx + (latToWorldY(lat, 0) - y) * dy) / (dx * dx + dy * dy)
  const share = Math.min(1, Math.max(0, along))
  return { order: edge + share, lng: worldXToLng(x + share * dx, 0), lat: worldYToLat(y + share * dy, 0) }
}
