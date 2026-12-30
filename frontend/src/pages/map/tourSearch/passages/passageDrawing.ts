import type { Map as MapLibreMap } from '@/lib/maplibre'
import { bindDrawingCanvas, bindPointers, blocked, nearestHandle } from '../pointers'
import { drawingView, unproject, type View, type XY } from '../projection'
import { adjust, circleCenter, type Circle, type Handle } from '../selection'
import {
  conflicts,
  controlCircle,
  grips,
  maxControls,
  validRadius,
  validSequence,
  type PassageControl,
} from './controls'

// Local row identity survives moves and radius edits, but never enters a search.
type EditorPoint = Circle & { rowId: number }
type Target = { index: number; handle: Handle | 'insert' }
type RadiusEdit = { index: number; value: string }
export interface PassageFrame {
  view: View
  points: EditorPoint[]
  overlaps: Set<number>
  error: 'outside' | 'range' | null
  target: Target | null
  radius: RadiusEdit | null
  crosshair: boolean
  editing: boolean
}

// Apply the same projection and radius checks to previews and committed drops.
function placeControl(
  points: EditorPoint[],
  { index, handle }: Target,
  groundPoint: XY | null,
  rowId: number,
): PassageFrame['error'] {
  if (!groundPoint) return 'outside'
  const center = circleCenter(groundPoint)
  if (!center) return 'outside'
  if (handle === 'insert') {
    points.splice(index, 0, { ...controlCircle({ center, radiusM: 30 }), rowId })
    return null
  }
  const updated = adjust(points[index], handle, groundPoint)
  if (!updated || !validRadius(updated.area.radiusM)) return 'range'
  if (handle === 'radius') updated.area.radiusM = Math.round(updated.area.radiusM)
  points[index] = { ...updated, rowId: points[index].rowId }
  return null
}

export function attachPassages(
  map: MapLibreMap,
  initial: PassageControl[],
  render: (frame: PassageFrame) => void,
  commit: (controls: PassageControl[]) => void,
) {
  const canvas = map.getCanvas()
  const previousCursor = canvas.style.cursor
  let view = drawingView(map)
  let points = initial.map((point, rowId) => ({ ...controlCircle(point), rowId }))
  let nextId = points.length
  let saved = validSequence(points) ? points : []
  let edit: Target | null = null
  let drag: { target: Target; delta: XY } | null = null
  let radius: RadiusEdit | null = null
  let error: PassageFrame['error'] = null
  let crosshair = false
  let zoomPaused = false

  const target = (): Target | null => edit ?? (points.length < 2 ? { index: points.length, handle: 'insert' } : null)
  const dirty = () => !!(edit || radius || error || drag || (points !== saved && points.length))
  function previewRadius() {
    if (!radius || !validRadius(Number(radius.value))) return points
    const { index, value } = radius
    const next = points.slice()
    next[index] = { ...points[index], area: { ...points[index].area, radiusM: Number(value) } }
    return next
  }

  function show(visible = previewRadius()) {
    const aim = target()
    if (aim && !zoomPaused && map.doubleClickZoom.isEnabled()) {
      // A quick pair of taps places both ends, even when they are close.
      map.doubleClickZoom.disable()
      zoomPaused = true
    } else if (!aim && zoomPaused) {
      map.doubleClickZoom.enable()
      zoomPaused = false
    }
    canvas.style.cursor = drag ? 'grabbing' : aim ? 'crosshair' : previousCursor
    render({
      view,
      points: visible,
      overlaps: conflicts(visible),
      error,
      target: aim,
      radius,
      crosshair: !!aim && crosshair,
      editing: dirty(),
    })
  }

  function accept(next: EditorPoint[]) {
    points = next
    edit = radius = error = null
    crosshair = false
    if (validSequence(next)) {
      saved = next
      commit(next.map(({ area: { center, radiusM } }) => ({ center, radiusM })))
    }
    show()
  }

  function place(target: Target, pixel: XY, preview = false) {
    if (target.handle === 'insert' && points.length >= maxControls) return
    const next = points.slice()
    error = placeControl(next, target, unproject(view, pixel), nextId)
    if (error || preview) show(next)
    else {
      if (target.handle === 'insert') nextId++
      accept(next)
    }
  }

  function confirmCenter() {
    const aim = target()
    if (!aim || drag || radius || blocked()) return
    canvas.focus({ preventScroll: true })
    place(aim, { x: view.width / 2, y: view.height / 2 })
    crosshair = true
    show()
  }

  const hit = (pixel: XY, touch: boolean) => nearestHandle(grips(view, points), pixel, touch)
  function dropAt(pixel: XY, preview: boolean) {
    const { target, delta } = drag!
    if (!preview) drag = null
    place(target, { x: pixel.x + delta.x, y: pixel.y + delta.y }, preview)
  }
  const pointers = bindPointers(map, {
    begin(pixel, touch) {
      if (radius) return false
      if (target()) return 'tap'
      const grip = hit(pixel, touch)
      if (!grip) return false
      drag = { target: grip, delta: { x: grip.pixel.x - pixel.x, y: grip.pixel.y - pixel.y } }
      show()
      return true
    },
    move(pixel) {
      dropAt(pixel, true)
    },
    end(pixel, dragged) {
      if (drag && dragged) return dropAt(pixel, false)
      drag = null
      const aim = target()
      if (aim) place(aim, pixel)
      else show()
    },
    hover(pixel) {
      if (!target() && !radius) canvas.style.cursor = pixel && hit(pixel, false) ? 'grab' : previousCursor
    },
    interrupt() {
      if (!drag) return
      drag = null
      error = null
      show()
    },
  })

  function cancel() {
    if (pointers.cancel()) return true
    if (!dirty()) return false
    points = saved
    edit = radius = error = null
    crosshair = false
    show()
    return true
  }
  const detach = bindDrawingCanvas(map, {
    cameraMove() {
      view = drawingView(map)
      show()
    },
    aiming: () => !drag && !radius && !!target(),
    showCenter() {
      crosshair = true
      show()
    },
    confirmCenter,
    cancel,
  })
  show()
  return {
    cancel,
    confirmCenter,
    start(index: number, handle: Target['handle']) {
      pointers.cancel()
      edit = { index, handle }
      crosshair = true
      error = null
      canvas.focus({ preventScroll: true })
      show()
    },
    setRadius(index: number, value: string) {
      radius = { index, value }
      error = validRadius(Number(value)) ? null : 'range'
      show()
    },
    applyRadius() {
      if (radius && !error) accept(previewRadius())
    },
    changeVia(index: number, delta: -1 | 0 | 1) {
      if (index <= 0 || index >= points.length - 1 || index + delta <= 0 || index + delta >= points.length - 1) return
      const next = points.slice()
      const [moved] = next.splice(index, 1)
      if (delta) next.splice(index + delta, 0, moved)
      accept(next)
    },
    clear() {
      pointers.cancel()
      saved = []
      accept(saved)
      commit([])
    },
    detach() {
      pointers.detach()
      detach()
      if (zoomPaused) map.doubleClickZoom.enable()
    },
  }
}

export type PassageActions = ReturnType<typeof attachPassages>
