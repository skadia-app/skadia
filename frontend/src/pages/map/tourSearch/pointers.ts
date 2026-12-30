import type { Map as MapLibreMap, MapMouseEvent, MapTouchEvent } from '@/lib/maplibre'
import { DRAG_TOLERANCE_PX } from '@/lib/mapPointDrag'
import type { XY } from './projection'

export const blocked = () => document.querySelector('[aria-modal="true"]') !== null

interface Callbacks {
  begin(point: XY, touch: boolean): boolean
  move(point: XY): void
  end(point: XY, dragged: boolean): void
  hover(point: XY | null): void
  interrupt(): void
}

// Work in screen coordinates through release. A ground-only point drag cannot
// distinguish a ray above the horizon or an unclipped rectangle corner.
export function bindPointers(map: MapLibreMap, input: Callbacks) {
  const canvas = map.getCanvas()
  const controller = new AbortController()
  const { signal } = controller
  let press: { start: XY; finger: number | null; dragged: boolean } | null = null
  let ownedClick = false
  let claimedTouch: number | null = null

  function pixel(event: MouseEvent | Touch) {
    const { left, top } = canvas.getBoundingClientRect()
    return { x: event.clientX - left, y: event.clientY - top }
  }
  function cancel() {
    if (!press) return false
    press = null
    input.interrupt()
    return true
  }
  function move(point: XY, release = false) {
    if (!press || blocked()) return cancel()
    const { start } = press
    press.dragged ||= Math.hypot(point.x - start.x, point.y - start.y) >= DRAG_TOLERANCE_PX
    if (release) {
      const { dragged } = press
      press = null
      input.end(point, dragged)
    } else if (press.dragged) input.move(point)
  }

  function mouseDown(e: MapMouseEvent) {
    const event = e.originalEvent
    ownedClick = false
    if (
      cancel() ||
      event.target !== canvas ||
      event.button !== 0 ||
      event.ctrlKey ||
      event.shiftKey ||
      event.metaKey ||
      event.altKey ||
      blocked()
    )
      return
    if (
      'sourceCapabilities' in event &&
      (event.sourceCapabilities as { firesTouchEvents?: boolean } | null)?.firesTouchEvents
    )
      return
    if (!input.begin(e.point, false)) return
    ownedClick = true
    e.preventDefault()
    press = { start: e.point, finger: null, dragged: false }
  }
  function mouseMove(e: MapMouseEvent) {
    if (!press && !e.originalEvent.buttons && !blocked()) input.hover(e.point)
  }
  function doubleClick(e: MapMouseEvent) {
    if (ownedClick) e.preventDefault()
  }
  function touchStart(e: MapTouchEvent) {
    const { target, touches } = e.originalEvent
    if (cancel() || target !== canvas || touches.length !== 1 || blocked()) return
    const finger = touches[0]
    const start = pixel(finger)
    if (!input.begin(start, true)) return
    e.preventDefault()
    claimedTouch = finger.identifier
    press = { start, finger: finger.identifier, dragged: false }
  }

  window.addEventListener(
    'mousemove',
    e => {
      if (press?.finger !== null) return
      if (e.buttons & 1) move(pixel(e))
      else cancel()
    },
    { signal },
  )
  window.addEventListener(
    'mouseup',
    e => {
      if (press?.finger === null && e.button === 0) move(pixel(e), true)
    },
    { signal },
  )
  // Observe additional fingers even if they land outside the canvas. Never
  // prevent their events, so the map receives the complete two-finger gesture.
  window.addEventListener(
    'touchstart',
    e => {
      if (e.touches.length > 1) {
        claimedTouch = null
        cancel()
      }
    },
    { signal, capture: true },
  )
  window.addEventListener(
    'touchmove',
    e => {
      if (press?.finger == null) return
      const finger = Array.from(e.touches).find(t => t.identifier === press?.finger)
      if (finger && e.touches.length === 1) move(pixel(finger))
      else cancel()
    },
    { signal, capture: true },
  )
  window.addEventListener(
    'touchend',
    e => {
      if (claimedTouch === null) return
      const finger = Array.from(e.changedTouches).find(t => t.identifier === claimedTouch)
      if (!finger) return
      // An interrupted single tap must not reappear as a compatibility click.
      claimedTouch = null
      if (e.cancelable) e.preventDefault()
      if (press?.finger === finger.identifier) move(pixel(finger), true)
    },
    { signal, capture: true, passive: false },
  )
  window.addEventListener(
    'touchcancel',
    () => {
      claimedTouch = null
      cancel()
    },
    { signal, capture: true },
  )
  window.addEventListener('blur', cancel, { signal })
  canvas.addEventListener('pointercancel', cancel, { signal })
  canvas.addEventListener(
    'mouseleave',
    () => {
      if (!press) input.hover(null)
    },
    { signal },
  )
  canvas.addEventListener(
    'contextmenu',
    e => {
      if (press) e.preventDefault()
    },
    { signal },
  )
  map.on('mousedown', mouseDown)
  map.on('mousemove', mouseMove)
  map.on('dblclick', doubleClick)
  map.on('touchstart', touchStart)
  return {
    cancel,
    detach() {
      controller.abort()
      press = null
      map.off('mousedown', mouseDown)
      map.off('mousemove', mouseMove)
      map.off('dblclick', doubleClick)
      map.off('touchstart', touchStart)
    },
  }
}
