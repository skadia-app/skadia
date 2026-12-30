import type { Map as MapLibreMap, PaddingOptions } from '@/lib/maplibre'
import { TOUCH_RADIUS_PX } from '@/lib/mapPointDrag'
import { hasOwnUndo } from '@/hooks/useUndoShortcuts'
import { visibleHandles } from './outline'
import { bindPointers, blocked } from './pointers'
import { drawingView, fitSearchBounds, project, unproject, type XY, type View } from './projection'
import {
  adjust,
  captureViewport,
  draw,
  handles,
  selectionBounds,
  type DrawingMode,
  type Handle,
  type Selection,
} from './selection'

export interface DrawingControls {
  start(mode: DrawingMode): void
  edit(handle: Handle): void
  confirmCenter(): void
  cancel(): boolean
  capture(): void
  fit(padding?: number | PaddingOptions): void
}

type Anchor = { view: View; pixel: XY }
type Draft =
  { kind: 'draw'; mode: DrawingMode; anchor: Anchor | null } | { kind: 'edit'; handle: Handle; offset: number }
export interface DrawingFrame {
  view: View
  selection: Selection | null
  preview: Selection | null
  draft: Draft | null
  anchor: XY | null
  crosshair: boolean
}
export interface DrawingEvents {
  render(frame: DrawingFrame): void
  commit(selection: Selection): void
  invalid(mode: Selection['kind']): void
}

function hitAt(view: View, selection: Selection | null, pixel: XY, touch: boolean) {
  let nearest = touch ? TOUCH_RADIUS_PX : 10
  let hit = null
  if (selection)
    for (const handle of visibleHandles(view, selection)) {
      const d = Math.hypot(pixel.x - handle.pixel.x, pixel.y - handle.pixel.y)
      if (d > nearest) continue
      hit = handle
      nearest = d
    }
  return hit
}

export function attachDrawing(map: MapLibreMap, initial: Selection | null, events: DrawingEvents) {
  const canvas = map.getCanvas()
  const previousCursor = canvas.style.cursor
  const controller = new AbortController()
  let selection = initial
  let view = drawingView(map)
  let draft: Draft | null = null
  let press: { before: Draft | null; delta: XY } | null = null
  let mouse: XY | null = null
  let crosshair = false

  const center = () => ({ x: view.width / 2, y: view.height / 2 })

  function candidate(pixel: XY) {
    const p = unproject(view, pixel)
    if (!draft || !p) return null
    if (draft.kind === 'edit') {
      return selection && adjust(selection, draft.handle, { x: p.x - draft.offset, y: p.y })
    }
    const { mode, anchor } = draft
    if (!anchor) return null
    return draw(mode, anchor.view, anchor.pixel, p)
  }

  function cursor() {
    const hover = !draft && mouse && hitAt(view, selection, mouse, false)
    canvas.style.cursor = press ? 'grabbing' : draft ? 'crosshair' : hover ? 'grab' : previousCursor
  }

  function render() {
    const pixel = crosshair ? center() : mouse
    const anchor = draft?.kind === 'draw' ? draft.anchor : null
    const start = anchor && unproject(anchor.view, anchor.pixel)
    const preview = pixel ? candidate(pixel) : null
    cursor()
    events.render({
      view,
      selection,
      preview,
      draft,
      anchor: start && project(view, start),
      crosshair: !!draft && crosshair,
    })
  }

  function commit(value: Selection) {
    draft = null
    selection = value
    crosshair = false
    render()
    events.commit(value)
  }

  function first(mode: DrawingMode, pixel: XY): Draft | null {
    const point = unproject(view, pixel)
    if (!point || (mode === 'circle' && (point.y < 0 || point.y > 1))) return null
    return { kind: 'draw', mode, anchor: { view, pixel: { x: pixel.x, y: pixel.y } } }
  }

  function confirm(pixel: XY, fallback = draft) {
    if (!draft) return
    if (draft.kind === 'draw' && !draft.anchor) {
      const next = first(draft.mode, pixel)
      if (!next) events.invalid(draft.mode)
      else draft = next
      render()
      return
    }
    const value = candidate(pixel)
    if (value) commit(value)
    else {
      const mode = draft.kind === 'draw' ? draft.mode : selection!.kind
      draft = fallback
      events.invalid(mode)
      render()
    }
  }

  function target(pixel: XY) {
    return { x: pixel.x + press!.delta.x, y: pixel.y + press!.delta.y }
  }

  const pointers = bindPointers(map, {
    begin(pixel, touch) {
      const before = draft
      let delta = { x: 0, y: 0 }
      if (!draft) {
        const hit = hitAt(view, selection, pixel, touch)
        if (!hit) return false
        draft = { kind: 'edit', handle: hit.id, offset: hit.offset }
        delta = { x: hit.pixel.x - pixel.x, y: hit.pixel.y - pixel.y }
      } else if (draft.kind === 'draw' && !draft.anchor) {
        const next = first(draft.mode, pixel)
        if (!next) {
          events.invalid(draft.mode)
          return false
        }
        draft = next
      }
      press = { before, delta }
      crosshair = false
      mouse = null
      render()
      return true
    },
    move(pixel) {
      mouse = target(pixel)
      render()
    },
    end(pixel, dragged) {
      const { before } = press!
      const end = target(pixel)
      press = null
      mouse = null
      if (!dragged && (!before || (before.kind === 'draw' && !before.anchor))) {
        if (!before) draft = null
        render()
        return
      }
      confirm(end, before)
    },
    interrupt() {
      draft = press!.before
      press = null
      mouse = null
      render()
    },
    hover(point) {
      mouse = point
      if (point) crosshair = false
      if (draft) render()
      else cursor()
    },
  })

  function cancel() {
    if (pointers.cancel()) return true
    if (!draft) return false
    draft = null
    crosshair = false
    render()
    return true
  }

  function open(next: Draft) {
    pointers.cancel()
    draft = next
    mouse = null
    crosshair = true
    canvas.focus({ preventScroll: true })
    render()
  }

  function confirmCenter() {
    if (!draft || press || blocked()) return
    crosshair = true
    confirm(center())
  }

  function cameraMove() {
    const next = drawingView(map)
    // Follow consecutive world copies throughout a gesture. A corner can
    // travel more than half a world away from the original screen.
    if (draft) next.origin.x += Math.round(view.origin.x - next.origin.x)
    view = next
    render()
  }
  const { signal } = controller
  canvas.classList.add('tour-search-active')
  canvas.addEventListener(
    'keydown',
    e => {
      if (e.defaultPrevented || e.ctrlKey || e.metaKey || e.altKey || blocked() || press || !draft) return
      if (e.key.startsWith('Arrow')) {
        crosshair = true
        render()
      } else if (e.key === 'Enter') {
        e.preventDefault()
        if (!e.repeat) confirmCenter()
      }
    },
    { signal },
  )
  document.addEventListener(
    'keydown',
    e => {
      if (e.key !== 'Escape' || e.defaultPrevented || e.repeat || hasOwnUndo(e.target) || blocked()) return
      if (cancel()) e.preventDefault()
    },
    { signal, capture: true },
  )
  map.on('move', cameraMove)
  map.on('resize', cameraMove)
  render()

  const controls: DrawingControls = {
    start(mode) {
      open({ kind: 'draw', mode, anchor: null })
    },
    edit(handle) {
      const hit = selection && handles(selection).find(h => h.id === handle)
      if (hit) open({ kind: 'edit', handle, offset: Math.round(view.origin.x - hit.point.x) })
    },
    confirmCenter,
    cancel,
    capture() {
      pointers.cancel()
      const current = captureViewport(map)
      if (current) commit(current)
      else events.invalid('viewport')
    },
    fit(padding = 32) {
      if (selection) fitSearchBounds(map, selectionBounds(selection, map.getCenter().lng), padding)
    },
  }
  return {
    controls,
    detach() {
      controller.abort()
      pointers.detach()
      map.off('move', cameraMove)
      map.off('resize', cameraMove)
      canvas.classList.remove('tour-search-active')
      canvas.style.cursor = previousCursor
    },
  }
}
