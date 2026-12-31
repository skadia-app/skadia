import type { Map as MapLibreMap, MapMouseEvent, MapTouchEvent } from '@/lib/maplibre'
import { hasOwnUndo } from '@/hooks/useUndoShortcuts'
import { DRAG_TOLERANCE_PX, TOUCH_RADIUS_PX } from '@/lib/mapPointDrag'
import type { XY } from './projection'

export const blocked = () => document.querySelector('[aria-modal="true"]') !== null

export function isSearchEscape(event: KeyboardEvent) {
  return event.key === 'Escape' && !event.defaultPrevented && !event.repeat && !hasOwnUndo(event.target) && !blocked()
}

interface Callbacks {
  // Observe taps without capturing the drag that could turn into a map pan.
  begin(point: XY, touch: boolean): boolean | 'tap'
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
  let press: { start: XY; finger: number | null; dragged: boolean; tapOnly: boolean } | null = null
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
    if (press.tapOnly && press.dragged) return cancel()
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
    const claim = input.begin(e.point, false)
    if (!claim) return
    ownedClick = true
    if (claim !== 'tap') e.preventDefault()
    press = { start: e.point, finger: null, dragged: false, tapOnly: claim === 'tap' }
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
    const claim = input.begin(start, true)
    if (!claim) return
    if (claim !== 'tap') e.preventDefault()
    claimedTouch = finger.identifier
    press = { start, finger: finger.identifier, dragged: false, tapOnly: claim === 'tap' }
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

export function nearestHandle<T extends { pixel: XY }>(handles: T[], pixel: XY, touch: boolean) {
  let nearest = touch ? TOUCH_RADIUS_PX : 10
  let hit: T | null = null
  for (const handle of handles) {
    const d = Math.hypot(pixel.x - handle.pixel.x, pixel.y - handle.pixel.y)
    if (d > nearest) continue
    hit = handle
    nearest = d
  }
  return hit
}

interface CanvasActions {
  cameraMove(): void
  aiming(): boolean
  showCenter(): void
  confirmCenter(): void
  cancel(): boolean
}

export function bindDrawingCanvas(map: MapLibreMap, actions: CanvasActions) {
  const canvas = map.getCanvas()
  const previousCursor = canvas.style.cursor
  const controller = new AbortController()
  const { signal } = controller
  canvas.classList.add('tour-search-active')
  canvas.addEventListener(
    'keydown',
    e => {
      if (e.defaultPrevented || e.ctrlKey || e.metaKey || e.altKey || blocked() || !actions.aiming()) return
      if (e.key.startsWith('Arrow')) actions.showCenter()
      else if (e.key === 'Enter') {
        e.preventDefault()
        if (!e.repeat) actions.confirmCenter()
      }
    },
    { signal },
  )
  document.addEventListener(
    'keydown',
    e => {
      if (!isSearchEscape(e)) return
      if (actions.cancel()) e.preventDefault()
    },
    { signal, capture: true },
  )
  map.on('move', actions.cameraMove)
  map.on('resize', actions.cameraMove)
  return () => {
    controller.abort()
    map.off('move', actions.cameraMove)
    map.off('resize', actions.cameraMove)
    canvas.classList.remove('tour-search-active')
    canvas.style.cursor = previousCursor
  }
}
