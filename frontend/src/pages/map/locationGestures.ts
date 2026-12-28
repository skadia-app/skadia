import type { Map as MapLibreMap, MapMouseEvent } from '@/lib/maplibre'
import { DRAG_TOLERANCE_PX, LONG_PRESS_MS, type PointDrag } from '@/lib/mapPointDrag'
import { normalizeMapCoordinates, type MapCoordinates } from '@/lib/mapCoordinates'
import { hitMapObject } from './mapHitTest'

export interface LocationSelection {
  point: MapCoordinates
  x: number
  y: number
  zoom: number
}

interface Options {
  markerDrag: React.RefObject<PointDrag | null>
  menu: React.RefObject<HTMLElement | null>
  select: (selection: LocationSelection | null) => void
}

function consume(event: Event) {
  if (event.cancelable) event.preventDefault()
  event.stopPropagation()
}

function moved(start: Touch, finger: Pick<Touch, 'clientX' | 'clientY'>) {
  return Math.hypot(start.clientX - finger.clientX, start.clientY - finger.clientY) >= DRAG_TOLERANCE_PX
}

/** Listen before map tools so a dismissal cannot also start a drag, select a track or activate a pin. */
export function attachLocationGestures(map: MapLibreMap, { markerDrag, menu, select }: Options) {
  const canvas = map.getCanvas()
  let press: { start: Touch; time: number; selection: LocationSelection } | null = null
  let suppressClick = false
  let touch = false

  function close() {
    press = null
    select(null)
  }

  function location(x: number, y: number) {
    if (map.isMoving() || markerDrag.current?.isPressed() || document.querySelector('[aria-modal="true"]')) return null
    if (hitMapObject(map, [x, y])) return null
    const point = normalizeMapCoordinates(map.unproject([x, y]))
    return point && { x, y, point, zoom: map.getZoom() }
  }

  function onMenu(e: MapMouseEvent) {
    // The map also synthesizes a contextmenu while a finger is still down.
    if (touch || e.originalEvent.target !== canvas || (e.originalEvent.buttons & 1 && !e.originalEvent.ctrlKey)) return
    if (markerDrag.current && !markerDrag.current.opensMenu(e)) return
    const selection = location(e.point.x, e.point.y)
    if (selection) select(selection)
  }

  function onKey(e: KeyboardEvent) {
    if (touch && (e.key === 'Enter' || e.key === ' ')) suppressClick = false
    if (e.target !== canvas || !(e.key === 'ContextMenu' || (e.shiftKey && e.key === 'F10'))) return
    consume(e)
    const rect = canvas.getBoundingClientRect()
    const x = rect.width / 2
    const y = rect.height / 2
    if (document.elementFromPoint(rect.left + x, rect.top + y) !== canvas) return
    const selection = location(x, y)
    if (selection) select(selection)
  }

  function outside(e: Event) {
    return menu.current && !menu.current.contains(e.target as Node)
  }
  function onMouseDown(e: MouseEvent) {
    touch = false
    suppressClick = false
    if (!outside(e)) return
    close()
    if (e.button === 2 || (e.button === 0 && e.ctrlKey)) return
    suppressClick = true
    consume(e)
  }

  function onTouchStart(e: TouchEvent) {
    press = null
    touch = true
    suppressClick = false
    if (outside(e)) {
      close()
      suppressClick = true
      consume(e)
      return
    }
    if (e.target !== canvas || e.touches.length !== 1) return
    const start = e.touches[0]
    const rect = canvas.getBoundingClientRect()
    const selection = location(start.clientX - rect.left, start.clientY - rect.top)
    if (selection) press = { start, time: e.timeStamp, selection }
  }
  function onTouchMove(e: TouchEvent) {
    if (press && (e.touches.length !== 1 || moved(press.start, e.touches[0]))) press = null
  }
  // Some browsers deliver short excursions as pointer moves before the first touchmove.
  function onPointerMove(e: PointerEvent) {
    if (!press || e.pointerType !== 'touch') return
    const { start } = press
    if (moved(start, e) || e.getCoalescedEvents?.().some(sample => moved(start, sample))) press = null
  }
  function onTouchEnd(e: TouchEvent) {
    const held = press
    press = null
    const finger = e.changedTouches[0]
    if (
      !held ||
      !finger ||
      e.touches.length ||
      finger.identifier !== held.start.identifier ||
      moved(held.start, finger) ||
      e.timeStamp - held.time < LONG_PRESS_MS
    )
      return
    const { x, y } = held.selection
    if (!location(x, y)) return
    // Allow the map to finish its gesture but suppress the compatibility click.
    if (e.cancelable) e.preventDefault()
    suppressClick = true
    select(held.selection)
  }
  function onClick(e: MouseEvent) {
    if (suppressClick) {
      suppressClick = false
      consume(e)
    } else if (outside(e)) {
      consume(e)
      close()
    }
  }

  const events = new AbortController()
  const capture = { capture: true, passive: false, signal: events.signal }
  window.addEventListener('keydown', onKey, capture)
  window.addEventListener('mousedown', onMouseDown, capture)
  window.addEventListener('click', onClick, capture)
  window.addEventListener('touchstart', onTouchStart, capture)
  window.addEventListener('pointermove', onPointerMove, { ...capture, passive: true })
  window.addEventListener('touchmove', onTouchMove, { ...capture, passive: true })
  window.addEventListener('touchend', onTouchEnd, capture)
  window.addEventListener('touchcancel', close, capture)
  window.addEventListener('blur', close, { signal: events.signal })
  map.on('contextmenu', onMenu)
  map.on('movestart', close)
  map.on('resize', close)
  map.on('style.load', close)
  return () => {
    events.abort()
    map.off('contextmenu', onMenu)
    map.off('movestart', close)
    map.off('resize', close)
    map.off('style.load', close)
  }
}
