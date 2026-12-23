/**
 * Dragging of points on a map with mouse or finger, for any editor that keeps
 * its points itself. Until the pointer has moved a few pixels it is a click.
 */
import * as maplibregl from '@/lib/maplibre'

/** From this distance on, a press is a drag. Pass it to the map as `clickTolerance` too. */
export const DRAG_TOLERANCE_PX = 5

/** Compatibility mouse events after a touch arrive within this time. */
const AFTER_TOUCH_MS = 1000

export interface PointDragOptions<Id> {
  /** The point at a position of the map in pixels, and where that point is. */
  pointAt: (at: maplibregl.Point, touch: boolean) => { id: Id; lngLat: maplibregl.LngLatLike } | null
  onDragStart: (id: Id) => void
  onDrag: (id: Id, lngLat: maplibregl.LngLat) => void
  onDragEnd: (id: Id) => void
  /** The drag was interrupted; the point belongs where it was before. */
  onDragCancel: (id: Id) => void
  /** A click or tap anywhere on the map, with the point below it. */
  onClick: (event: maplibregl.MapMouseEvent, id: Id | null) => void
}

export interface PointDrag {
  isDragging: () => boolean
  /** Interrupts a drag. Tells whether a point was pressed. */
  cancel: () => boolean
  detach: () => void
}

interface Press<Id> {
  id: Id
  /** The finger that pressed. Others, also beside the map, do not move the point. */
  touch: number | null
  start: maplibregl.Point
  /** From the pointer to the point, so that the point does not jump below the pointer. */
  offset: maplibregl.Point
  dragging: boolean
}

export function attachPointDrag<Id>(map: maplibregl.Map, options: PointDragOptions<Id>): PointDrag {
  let press: Press<Id> | null = null
  // A drag that returns to its start would otherwise end with a click.
  let ignoreClick = false
  let lastTouch = -Infinity

  const release = () => {
    press = null
    window.removeEventListener('mousemove', onMouseMove)
    window.removeEventListener('mouseup', onMouseUp)
    window.removeEventListener('blur', cancel)
  }

  const start = (at: maplibregl.Point, touch: number | null) => {
    const hit = options.pointAt(at, touch !== null)
    if (!hit) return false
    press = { id: hit.id, touch, start: at, offset: map.project(hit.lngLat).sub(at), dragging: false }
    window.addEventListener('blur', cancel)
    return true
  }

  const move = (at: maplibregl.Point) => {
    if (!press) return
    if (!press.dragging) {
      if (at.dist(press.start) < DRAG_TOLERANCE_PX) return
      press.dragging = true
      options.onDragStart(press.id)
    }
    options.onDrag(press.id, map.unproject(at.add(press.offset)))
  }

  const end = () => {
    if (!press) return
    const { id, dragging } = press
    release()
    if (!dragging) return
    ignoreClick = true
    options.onDragEnd(id)
  }

  /** Tells whether a point was pressed, moved or not. The click that may follow does not count. */
  function cancel() {
    if (!press) return false
    const { id, dragging } = press
    release()
    ignoreClick = true
    if (dragging) options.onDragCancel(id)
    return true
  }

  const positionOf = (e: { clientX: number; clientY: number }) => {
    const { left, top } = map.getCanvasContainer().getBoundingClientRect()
    return new maplibregl.Point(e.clientX - left, e.clientY - top)
  }
  // The mouse is followed on the window, so a drag may leave the map.
  function onMouseMove(e: MouseEvent) {
    // The button was released where the page could not see it.
    if (e.buttons === 0) cancel()
    else move(positionOf(e))
  }
  function onMouseUp(e: MouseEvent) {
    if (e.button === 0) end()
  }

  const onMouseDown = (e: maplibregl.MapMouseEvent) => {
    // Another button interrupts a drag, and the click of the first one is still to come.
    cancel()
    if (e.originalEvent.button !== 0) return
    ignoreClick = false
    // Together with Ctrl the map rotates.
    if (e.originalEvent.ctrlKey) return
    if (!start(e.point, null)) return
    // Keeps the map from moving along.
    e.preventDefault()
    window.addEventListener('mousemove', onMouseMove)
    window.addEventListener('mouseup', onMouseUp)
  }

  const onTouchStart = (e: maplibregl.MapTouchEvent) => {
    // A second finger means zooming or moving the map.
    if (cancel()) return
    ignoreClick = false
    const [finger, second] = e.originalEvent.targetTouches
    if (!second && start(positionOf(finger), finger.identifier)) e.preventDefault()
  }
  const onTouchMove = (e: maplibregl.MapTouchEvent) => {
    // `e.point` would be the middle of all fingers on the screen.
    const finger = Array.from(e.originalEvent.targetTouches).find(t => t.identifier === press?.touch)
    if (finger) move(positionOf(finger))
  }
  const onTouchEnd = (e: maplibregl.MapTouchEvent) => {
    lastTouch = e.originalEvent.timeStamp
    end()
    // A short drag or an interrupted press would otherwise be followed by a click.
    if (ignoreClick && e.originalEvent.cancelable) e.originalEvent.preventDefault()
  }

  const onClick = (e: maplibregl.MapMouseEvent) => {
    if (ignoreClick) {
      ignoreClick = false
      return
    }
    const touch = e.originalEvent.timeStamp - lastTouch < AFTER_TOUCH_MS
    options.onClick(e, options.pointAt(e.point, touch)?.id ?? null)
  }

  map.on('mousedown', onMouseDown)
  map.on('touchstart', onTouchStart)
  map.on('touchmove', onTouchMove)
  map.on('touchend', onTouchEnd)
  map.on('touchcancel', cancel)
  map.on('click', onClick)

  return {
    isDragging: () => press?.dragging ?? false,
    cancel,
    detach: () => {
      cancel()
      map.off('mousedown', onMouseDown)
      map.off('touchstart', onTouchStart)
      map.off('touchmove', onTouchMove)
      map.off('touchend', onTouchEnd)
      map.off('touchcancel', cancel)
      map.off('click', onClick)
    },
  }
}
