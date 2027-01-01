/** Draws a freehand stroke on the map. */
import { lngNear } from '@/lib/catmull-rom'
import type * as maplibregl from '@/lib/maplibre'
import type { DragCancelReason } from '@/lib/mapPointDrag'
import { lineEnd, type HitTest, type LatestDrawing } from './drawingHits'
import { lineFeature, NEXT_SOURCE, NOTHING, setData, CHANGE_SOURCE } from './drawingLayers'
import type { Position } from './drawnLine'
import { beginStroke, extendStroke, strokeLengthPx, strokeLine, strokePoints, type Stroke } from './freehandStroke'

/** A second finger within this length of a stroke shows that both were meant to move the map. */
const SHORTEST_KEPT_STROKE_PX = 30

/** What a second finger or the mouse could use beside the map. */
const CONTROL_EVENTS = ['pointerdown', 'mousedown', 'touchstart', 'touchend', 'click', 'dblclick', 'contextmenu']

function stop(e: Event) {
  if (e.cancelable) e.preventDefault()
  e.stopPropagation()
}

/** Keeps everything beside the map from being used while something is being drawn or dragged on it. */
export function holdControlsBack(map: maplibregl.Map): () => void {
  const onEvent = (e: Event) => {
    if (!map.getCanvasContainer().contains(e.target as Node)) stop(e)
  }
  for (const name of CONTROL_EVENTS) window.addEventListener(name, onEvent, { capture: true, passive: false })
  return () => {
    for (const name of CONTROL_EVENTS) window.removeEventListener(name, onEvent, true)
  }
}

/** Keeps the keys from changing the line, the map or the editor. Only Escape does something. */
export function holdKeysBack(onEscape: () => void): () => void {
  const onKeyDown = (e: KeyboardEvent) => {
    stop(e)
    if (e.key === 'Escape') onEscape()
  }
  window.addEventListener('keydown', onKeyDown, true)
  return () => window.removeEventListener('keydown', onKeyDown, true)
}

/** The stroke that is being drawn. Only its own small source changes until it ends. */
export function createStrokeTool(map: maplibregl.Map, latest: LatestDrawing, { lineEndAt, fixedEndAt }: HitTest) {
  let pressed: { at: maplibregl.Point; touch: boolean } | null = null
  let stroke: Stroke | null = null
  /** A stroke that begins beside the line is connected with it, like a click there would be. */
  let connection: Position | undefined
  let to: Position | null = null

  const isOnMap = ({ x, y }: maplibregl.Point) => {
    const { clientWidth, clientHeight } = map.getCanvas()
    return x >= 0 && y >= 0 && x <= clientWidth && y <= clientHeight
  }
  const clear = () => {
    stroke = null
    setData(map, CHANGE_SOURCE, NOTHING)
  }
  const finish = () => {
    if (!stroke) return
    const points = strokePoints(stroke, to)
    // The line takes over from the stroke once it has its points.
    if (points.length > 0) latest.current.addStroke(points)
    else clear()
    stroke = null
  }
  const isLong = () => stroke !== null && strokeLengthPx(stroke) >= SHORTEST_KEPT_STROKE_PX
  return {
    press: (at: maplibregl.Point, touch: boolean) => {
      pressed = { at, touch }
    },
    start: () => {
      if (!pressed) return
      const from = lineEndAt(pressed.at, pressed.touch)
      stroke = beginStroke(map.unproject(pressed.at), map.getZoom(), from)
      connection = from ? undefined : lineEnd(latest.current)
      to = null
      setData(map, NEXT_SOURCE, NOTHING)
    },
    follow: (lngLat: Position) => {
      const at = map.project([lngLat.lng, lngLat.lat])
      if (!stroke || !pressed || !isOnMap(at)) return
      extendStroke(stroke, lngLat, map.getZoom())
      to = fixedEndAt(at, pressed.touch)
      const line = strokeLine(stroke, to).map(({ lng, lat }) => [lng, lat])
      if (connection) line.unshift([lngNear(connection.lng, line[0][0]), connection.lat])
      setData(map, CHANGE_SOURCE, line.length > 1 ? lineFeature(line) : NOTHING)
    },
    finish,
    /** Something else than the release ended the stroke. */
    interrupt: (reason: DragCancelReason) => {
      // The map may be gone already, and what it shows with it.
      if (reason === 'detached') stroke = null
      else if (reason === 'interrupted' || (reason === 'second-finger' && isLong())) finish()
      else clear()
    },
  }
}
