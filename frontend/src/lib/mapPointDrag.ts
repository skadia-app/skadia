/**
 * Dragging of points on a map with mouse or finger, for any editor that keeps
 * its points itself. Until the pointer has moved a few pixels it is a click.
 */
import * as maplibregl from '@/lib/maplibre'
import { attachClicks } from './mapClicks'

/** From this distance on, a press is a drag. Pass it to the map as `clickTolerance` too. */
export const DRAG_TOLERANCE_PX = 5

/** How far from the middle of a point a finger still takes hold of it. */
export const TOUCH_RADIUS_PX = 22

/** A finger that rests on a point for this long and then leaves it means its menu. */
export const LONG_PRESS_MS = 500

/**
 * Why a drag ended before the pointer was released: the editor asked for it, a second finger came down on the map, the
 * browser, the device or another button cut it short, or the dragging itself was taken off the map.
 */
export type DragCancelReason = 'cancelled' | 'second-finger' | 'interrupted' | 'detached'

export interface PointDragOptions<Id> {
  /** The point at a position of the map in pixels, and where that point is. */
  pointAt: (at: maplibregl.Point, touch: boolean) => { id: Id; lngLat: maplibregl.LngLatLike } | null
  /** Asked at every press of the left button. */
  canStartMouseDrag?: (event: maplibregl.MapMouseEvent) => boolean
  /** Includes the time before the pointer has moved far enough for a drag. */
  onPressChange?: (pressed: boolean) => void
  onDragStart: (id: Id) => void
  onDrag: (id: Id, lngLat: maplibregl.LngLat) => void
  onDragEnd: (id: Id) => void
  /** The drag was interrupted; the point belongs where it was before. */
  onDragCancel: (id: Id, reason: DragCancelReason) => void
  /** A click or tap anywhere on the map, with the point below it. Not the second one of a double click. */
  onClick?: (event: maplibregl.MapMouseEvent, id: Id | null, touch: boolean) => void
  /** The second click of a double click or the second tap of a double tap. */
  onDoubleClick?: (event: maplibregl.MapMouseEvent, touch: boolean) => void
  /**
   * A finger has rested on the point without moving it: the counterpart of a right click, which the browser does not
   * report for a finger that may drag. It comes when the finger leaves, so a drag can begin slowly.
   */
  onLongPress?: (id: Id, finger: { clientX: number; clientY: number }) => void
}

export interface PointDrag {
  isPressed: () => boolean
  isDragging: () => boolean
  /** Whether a mouse event only stands for a touch. */
  isFromTouch: (event: maplibregl.MapMouseEvent) => boolean
  /** For drags that draw: a click right before or after one is not part of a double click. */
  startClicksOver: () => void
  /** Interrupts a drag. Tells whether a point was pressed. */
  cancel: () => boolean
  /**
   * Whether a `contextmenu` event of the map may open a menu: not during a drag, nor with the button that ended one. If
   * so, the press that belongs to it is over and is not a click.
   */
  opensMenu: (event: maplibregl.MapMouseEvent) => boolean
  detach: () => void
}

interface Press<Id> {
  id: Id
  /** The finger that pressed. Others, also beside the map, do not move the point. */
  touch: number | null
  start: maplibregl.Point
  time: number
  /** From the pointer to the point, so that the point does not jump below the pointer. */
  offset: maplibregl.Point
  dragging: boolean
}

export function attachPointDrag<Id>(map: maplibregl.Map, options: PointDragOptions<Id>): PointDrag {
  let press: Press<Id> | null = null
  // A drag that returns to its start would otherwise end with a click.
  let ignoreClick = false
  // The button that interrupts a drag opens no menu, neither when it is pressed nor when it is released.
  let ignoreMenu = false

  const release = () => {
    press = null
    options.onPressChange?.(false)
    window.removeEventListener('mousemove', onMouseMove)
    window.removeEventListener('mouseup', onMouseUp)
    window.removeEventListener('blur', interrupt)
  }

  const start = (at: maplibregl.Point, time: number, touch: number | null) => {
    const hit = options.pointAt(at, touch !== null)
    if (!hit) return false
    press = { id: hit.id, touch, start: at, time, offset: map.project(hit.lngLat).sub(at), dragging: false }
    options.onPressChange?.(true)
    window.addEventListener('blur', interrupt)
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
  function cancel(reason: DragCancelReason) {
    if (!press) return false
    const { id, dragging } = press
    release()
    ignoreClick = true
    if (dragging) options.onDragCancel(id, reason)
    return true
  }
  function interrupt() {
    return cancel('interrupted')
  }

  const positionOf = (e: { clientX: number; clientY: number }) => {
    const { left, top } = map.getCanvasContainer().getBoundingClientRect()
    return new maplibregl.Point(e.clientX - left, e.clientY - top)
  }
  // The mouse is followed on the window, so a drag may leave the map.
  function onMouseMove(e: MouseEvent) {
    // The button was released where the page could not see it.
    if (e.buttons === 0) interrupt()
    else move(positionOf(e))
  }
  function onMouseUp(e: MouseEvent) {
    if (e.button === 0) end()
  }

  const onMouseDown = (e: maplibregl.MapMouseEvent) => {
    // Another button interrupts a drag, and the click of the first one is still to come.
    ignoreMenu = interrupt()
    if (e.originalEvent.button !== 0) return
    ignoreClick = false
    // Together with Ctrl the map rotates.
    if (options.canStartMouseDrag?.(e) === false || e.originalEvent.ctrlKey) return
    if (!start(e.point, e.originalEvent.timeStamp, null)) return
    // Keeps the map from moving along.
    e.preventDefault()
    window.addEventListener('mousemove', onMouseMove)
    window.addEventListener('mouseup', onMouseUp)
  }

  const onTouchStart = (e: maplibregl.MapTouchEvent) => {
    // A second finger means zooming or moving the map.
    if (cancel('second-finger')) return
    ignoreClick = false
    ignoreMenu = false
    const [finger, second] = e.originalEvent.targetTouches
    if (!second && start(positionOf(finger), e.originalEvent.timeStamp, finger.identifier)) e.preventDefault()
  }
  const onTouchMove = (e: maplibregl.MapTouchEvent) => {
    // `e.point` would be the middle of all fingers on the screen.
    const finger = Array.from(e.originalEvent.targetTouches).find(t => t.identifier === press?.touch)
    if (finger) move(positionOf(finger))
  }
  const onTouchEnd = (e: maplibregl.MapTouchEvent) => {
    const rested = press && !press.dragging && e.originalEvent.timeStamp - press.time >= LONG_PRESS_MS ? press : null
    end()
    if (rested && options.onLongPress) {
      ignoreClick = true
      options.onLongPress(rested.id, e.originalEvent.changedTouches[0])
    }
    // A short drag or an interrupted press would otherwise be followed by a click.
    if (ignoreClick && e.originalEvent.cancelable) e.originalEvent.preventDefault()
  }

  const onClick = (e: maplibregl.MapMouseEvent, touch: boolean) => {
    if (ignoreClick) {
      ignoreClick = false
      return
    }
    options.onClick?.(e, options.pointAt(e.point, touch)?.id ?? null, touch)
  }

  const onDoubleClick = (e: maplibregl.MapMouseEvent, touch: boolean) => {
    if (!ignoreClick) options.onDoubleClick?.(e, touch)
  }

  const opensMenu = ({ originalEvent: { buttons, ctrlKey } }: maplibregl.MapMouseEvent) => {
    // With Ctrl the left button itself opens the menu. Otherwise it belongs to something else.
    const isLeftHeld = (buttons & 1) !== 0 && !(ctrlKey && buttons === 1)
    if (ignoreMenu || isLeftHeld || press?.dragging) return false
    interrupt()
    // A finger is still on the map, and its release would close the menu.
    ignoreClick = true
    return true
  }

  map.on('mousedown', onMouseDown)
  map.on('touchstart', onTouchStart)
  map.on('touchmove', onTouchMove)
  map.on('touchend', onTouchEnd)
  map.on('touchcancel', interrupt)
  const clicks = attachClicks(map, onClick, onDoubleClick)

  return {
    isPressed: () => press !== null,
    isDragging: () => press?.dragging ?? false,
    isFromTouch: clicks.isFromTouch,
    startClicksOver: clicks.startOver,
    cancel: () => cancel('cancelled'),
    opensMenu,
    detach: () => {
      cancel('detached')
      map.off('mousedown', onMouseDown)
      map.off('touchstart', onTouchStart)
      map.off('touchmove', onTouchMove)
      map.off('touchend', onTouchEnd)
      map.off('touchcancel', interrupt)
      clicks.detach()
    },
  }
}
