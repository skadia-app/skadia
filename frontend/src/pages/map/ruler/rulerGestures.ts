import { lngNear, normalizeLng } from '@/lib/catmull-rom'
import { attachPointDrag, TOUCH_RADIUS_PX } from '@/lib/mapPointDrag'
import type { Map as MapLibreMap, MapMouseEvent, Point as Pixel } from '@/lib/maplibre'
import { legLayer, legRadius } from './rulerMapLayers'
import type { Leg, Placement, Point, Selection } from './types'

export interface RulerGestures {
  points: Point[]
  legs: Leg[]
  placement: Placement | null
  crosshair: boolean
  onCrosshair: (value: boolean) => void
  onTarget: (point: Point | null) => void
  /** Canvas pixel of the mouse while its value may be shown there. */
  onPointer: (at: { x: number; y: number } | null) => void
  onPlace: (point: Point) => void
  onSelect: (selection: Selection) => void
  onDragStart: (index: number) => void
  onDragEnd: (point: Point | null) => void
}

// Retain out-of-range latitudes for the editor's validation and preview warning.
const target = ({ lat, lng }: Point) => ({ lat, lng: normalizeLng(lng) })
const blocked = () => document.querySelector('[aria-modal="true"]') !== null

function pointAt(map: MapLibreMap, points: Point[], at: Pixel, touch: boolean) {
  const near = map.unproject(at).lng
  let best = touch ? TOUCH_RADIUS_PX : 10
  let found: { id: number; lngLat: [number, number] } | null = null
  for (const [id, point] of points.entries()) {
    const lngLat: [number, number] = [lngNear(point.lng, near), point.lat]
    const pixel = map.project(lngLat)
    const distance = Math.hypot(pixel.x - at.x, pixel.y - at.y)
    if (distance > best) continue
    best = distance
    found = { id, lngLat }
  }
  return found
}

function legAt(map: MapLibreMap, legs: Leg[], at: Pixel, touch: boolean) {
  if (!legs.length || !map.getLayer(legLayer)) return null
  const pad = TOUCH_RADIUS_PX - legRadius
  const hits = map.queryRenderedFeatures(
    touch
      ? [
          [at.x - pad, at.y - pad],
          [at.x + pad, at.y + pad],
        ]
      : at,
    { layers: [legLayer] },
  )
  const index = hits[0]?.properties.index
  return Number.isInteger(index) && legs[index] ? index : null
}

function pointerCursor(hit: Selection | null, placement: Placement | null) {
  if (hit) return hit.kind === 'point' ? 'grab' : 'pointer'
  return placement ? 'crosshair' : ''
}

export function attachRulerGestures(map: MapLibreMap, current: () => RulerGestures) {
  const canvas = map.getCanvas()
  const controller = new AbortController()
  const { signal } = controller
  let mouse: Pixel | null = null
  // A pan or rotation leaves the preview at the old pixel. No value belongs there until the mouse moves freely again.
  let panned = false
  let armed = false
  let dragged: Point | null = null
  let pressedPoints: Point[] | null = null
  let moving: number | null = null
  const handle = document.createElement('div')
  handle.className = 'ruler-drag-handle'
  handle.setAttribute('aria-hidden', 'true')
  canvas.classList.add('ruler-active')

  function center() {
    const { width, height } = canvas.getBoundingClientRect()
    return target(map.unproject([width / 2, height / 2]))
  }

  function showCenter() {
    mouse = null
    current().onCrosshair(true)
    if (current().placement) current().onTarget(center())
  }

  function hitAtPointer(at: Pixel, touch = false, point?: number | null): Selection | null {
    const { points, legs, placement } = current()
    if (!points.length || (placement && placement.kind !== 'append')) return null
    // Clicks already carry the mouse hit from the drag handler.
    const index = touch || point === undefined ? pointAt(map, points, at, touch)?.id : point
    if (index != null) return { kind: 'point', index }
    const leg = legAt(map, legs, at, touch)
    return leg === null ? null : { kind: 'leg', index: leg }
  }

  function refresh(crosshair = current().crosshair) {
    if (drag.isPressed()) return
    const { placement, onTarget, onPointer } = current()
    onPointer(placement && !crosshair && !panned ? mouse : null)
    const hit = !crosshair && mouse ? hitAtPointer(mouse) : null
    canvas.style.cursor = pointerCursor(hit, placement)
    if (!placement || hit) onTarget(null)
    else if (crosshair) onTarget(center())
    else onTarget(mouse ? target(map.unproject(mouse)) : null)
  }

  // The rendered hit area can change under a stationary mouse after a route arrives.
  let recheckPointer = false
  function sourceChanged(event: { sourceId?: string }) {
    if (event.sourceId === 'ruler-confirmed') recheckPointer = true
  }
  function rendered() {
    if (!recheckPointer) return
    recheckPointer = false
    if (mouse && !current().crosshair) refresh()
  }

  function cameraMove(e: { originalEvent?: unknown }) {
    if ((e.originalEvent as Partial<MouseEvent> | undefined)?.buttons && !drag.isPressed()) panned = true
    refresh()
  }

  function mouseMove(e: MapMouseEvent) {
    if (drag.isPressed() || e.originalEvent.buttons || drag.isFromTouch(e) || blocked()) return
    mouse = e.point
    panned = false
    current().onCrosshair(false)
    refresh(false)
  }

  function mouseUp(e: MapMouseEvent) {
    // During a pan the map can suppress mousemove. Refresh at the release pixel before inertia starts.
    if (!armed && e.originalEvent.target === canvas) mouseMove(e)
  }

  function mouseLeave() {
    mouse = null
    if (drag.isPressed()) return
    current().onPointer(null)
    if (!current().crosshair) current().onTarget(null)
  }

  function confirmPointer(at: Pixel, touch = false, point?: number | null) {
    const { onSelect, placement, onCrosshair, onTarget, onPlace } = current()
    const hit = hitAtPointer(at, touch, point)
    if (hit) return onSelect(hit)
    if (!placement || touch) return
    mouse = at
    onCrosshair(false)
    onTarget(null)
    onPlace(target(map.unproject(at)))
  }

  function key(e: KeyboardEvent) {
    if (e.defaultPrevented || e.ctrlKey || e.metaKey || e.altKey || blocked() || drag.isPressed()) return
    if (e.key.startsWith('Arrow')) showCenter() // The map handles the camera movement.
    if (e.key !== 'Enter' || !current().placement) return
    e.preventDefault()
    if (e.repeat) return
    if (mouse && !current().crosshair) {
      confirmPointer(mouse)
    } else {
      showCenter()
      current().onPlace(center())
    }
  }

  function mouseDown(e: MapMouseEvent) {
    const { originalEvent: event } = e
    armed = event.target === canvas && event.button === 0 && !event.ctrlKey && !event.shiftKey && !blocked()
  }

  function touchStart() {
    armed = false
    showCenter()
  }

  // A resize also fires movestart. A point drag can itself cause a resize when the panel changes.
  function disarm() {
    armed = false
  }

  function cancel() {
    disarm()
    return drag.cancel()
  }

  function finish(point: Point | null) {
    handle.remove()
    moving = null
    dragged = null
    canvas.style.cursor = ''
    current().onDragEnd(point)
  }

  map.on('mousedown', mouseDown)
  const drag = attachPointDrag<number>(map, {
    canStartMouseDrag: (e): boolean => armed && !drag.isFromTouch(e),
    pointAt(at, touch) {
      const { placement, points } = current()
      if (touch || (placement && placement.kind !== 'append')) return null
      return pointAt(map, points, at, false)
    },
    onPressChange(pressed) {
      pressedPoints = pressed ? current().points : null
    },
    onDragStart(index) {
      moving = index
      mouse = null
      canvas.style.cursor = 'grabbing'
      map.getCanvasContainer().append(handle)
      current().onCrosshair(false)
      current().onDragStart(index)
    },
    onDrag(_, point) {
      const { x, y } = map.project([point.lng, point.lat])
      handle.style.transform = `translate(${x}px, ${y}px) translate(-50%, -50%)`
      dragged = target(point)
      current().onPointer({ x, y })
      current().onTarget(dragged)
    },
    onDragEnd: () => finish(blocked() ? null : dragged),
    onDragCancel: () => finish(null),
    onClick(e, id, fromTouch) {
      if (!armed || blocked() || e.originalEvent.target !== canvas || e.originalEvent.button !== 0) return
      armed = false
      // A late compatibility click can outlive the menu that opened the ruler.
      const touch = fromTouch || ('pointerType' in e.originalEvent && e.originalEvent.pointerType === 'touch')
      confirmPointer(e.point, touch, id)
    },
  })

  map.on('touchstart', touchStart)
  map.on('mousemove', mouseMove)
  map.on('mouseup', mouseUp)
  map.on('movestart', disarm)
  map.on('move', cameraMove)
  map.on('resize', cameraMove)
  map.on('sourcedata', sourceChanged)
  map.on('render', rendered)
  canvas.addEventListener(
    'focus',
    () => {
      if (!mouse && canvas.matches(':focus-visible') && !blocked()) showCenter()
    },
    { signal },
  )
  canvas.addEventListener('keydown', key, { signal })
  canvas.addEventListener('mouseleave', mouseLeave, { signal })
  canvas.addEventListener('contextmenu', e => e.preventDefault(), { signal })
  canvas.addEventListener('pointercancel', cancel, { signal })
  canvas.addEventListener('blur', cancel, { signal })
  window.addEventListener('blur', cancel, { signal })

  return {
    cancel,
    sync() {
      const { placement, points } = current()
      if (pressedPoints && pressedPoints !== points) cancel()
      if (moving !== null && (placement?.kind !== 'move' || placement.index !== moving)) cancel()
      refresh()
    },
    detach() {
      controller.abort()
      drag.detach()
      map.off('mousedown', mouseDown)
      map.off('touchstart', touchStart)
      map.off('mousemove', mouseMove)
      map.off('mouseup', mouseUp)
      map.off('movestart', disarm)
      map.off('move', cameraMove)
      map.off('resize', cameraMove)
      map.off('sourcedata', sourceChanged)
      map.off('render', rendered)
      canvas.classList.remove('ruler-active')
      canvas.style.cursor = ''
    },
  }
}
