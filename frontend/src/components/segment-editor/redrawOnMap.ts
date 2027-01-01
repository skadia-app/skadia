/** Draws a stretch of a finished line again. */
import type * as maplibregl from '@/lib/maplibre'
import { hitRadius, type HitTest, type LatestDrawing } from './drawingHits'
import { CHANGE_SOURCE, DROPPED_SOURCE, lineFeature, NEXT_SOURCE, NOTHING, setData } from './drawingLayers'
import type { Position } from './drawnLine'
import { beginStroke, extendStroke, strokeLengthPx, strokeLine, type Stroke } from './freehandStroke'
import { planRedraw, type RedrawPlan, type RedrawProblem, type StretchEnd } from './redrawnStretch'
import { isOnMap, SHORTEST_KEPT_STROKE_PX, type StrokeTool } from './strokeOnMap'

interface Redraw {
  stroke: Stroke
  /** Where the pointer is. */
  at: maplibregl.Point
  /** Until the pointer has left the place that it pressed, the stroke is a click with a shaky hand. */
  hasLeft: boolean
  plan: RedrawPlan | null
  problem: RedrawProblem | null
}

const line = (positions: Position[]) =>
  positions.length > 1 ? lineFeature(positions.map(({ lng, lat }) => [lng, lat])) : NOTHING

/** The line changes only when the stroke ends. Until then, the map shows what it will lose. */
export function createRedrawTool(
  map: maplibregl.Map,
  latest: LatestDrawing,
  { stretchEndAt }: HitTest,
): StrokeTool & {
  /** Whether the last press began no stroke because the line passes there several times. */
  isAmbiguous: () => boolean
} {
  let pressed: { at: maplibregl.Point; touch: boolean } | null = null
  let start: StretchEnd | 'severalParts' | null = null
  let redraw: Redraw | null = null

  const update = ({ stroke, at, hasLeft }: Redraw): Pick<Redraw, 'plan' | 'problem'> => {
    const nothing = { plan: null, problem: null }
    if (!pressed || !start || typeof start === 'string' || !hasLeft || !isOnMap(map, at)) return nothing
    const end = stretchEndAt(at, pressed.touch, start)
    const result =
      end && typeof end === 'object' ? planRedraw(latest.current, start, end, stroke, hitRadius(pressed.touch)) : end
    if (!result) return nothing
    return typeof result === 'string' ? { plan: null, problem: result } : { plan: result, problem: null }
  }

  const follow = (lngLat: Position) => {
    if (!redraw || !pressed || !start || typeof start === 'string') return
    const { stroke } = redraw
    redraw.at = map.project([lngLat.lng, lngLat.lat])
    redraw.hasLeft ||= redraw.at.dist(pressed.at) > hitRadius(pressed.touch)
    if (isOnMap(map, redraw.at)) extendStroke(stroke, lngLat, map.getZoom())
    Object.assign(redraw, update(redraw))
    // The bar tells why only at the end: a longer text there would move the map below the pointer.
    map.getCanvas().style.cursor = redraw.problem ? 'not-allowed' : 'crosshair'
    setData(map, DROPPED_SOURCE, line(redraw.plan?.dropped ?? []))
    setData(
      map,
      CHANGE_SOURCE,
      line(redraw.plan?.drawn ?? strokeLine({ ...stroke, from: start.point ?? start.closest })),
    )
  }
  /** The wheel can move the map below the pointer. */
  const onMapMove = () => {
    if (redraw) follow(map.unproject(redraw.at))
  }

  /** Ends the stroke. */
  const release = () => {
    map.off('move', onMapMove)
    map.getCanvas().style.cursor = ''
    const ended = redraw
    redraw = null
    return ended
  }
  const clear = () => {
    setData(map, CHANGE_SOURCE, NOTHING)
    setData(map, DROPPED_SOURCE, NOTHING)
  }

  return {
    isAmbiguous: () => start === 'severalParts',
    press: (at, touch) => {
      pressed = { at, touch }
      start = stretchEndAt(at, touch)
      return start !== null && start !== 'severalParts'
    },
    start: () => {
      if (!pressed) return
      const stroke = beginStroke(map.unproject(pressed.at), map.getZoom(), null)
      redraw = { stroke, at: pressed.at, hasLeft: false, plan: null, problem: null }
      map.on('move', onMapMove)
      setData(map, NEXT_SOURCE, NOTHING)
    },
    follow,
    finish: () => {
      const ended = release()
      if (!ended) return
      // The map shows the change until the line has it.
      if (ended.plan) latest.current.redrawStretch(ended.plan)
      else clear()
      if (ended.hasLeft && !ended.plan) latest.current.notify(ended.problem ?? 'offLine')
    },
    interrupt: reason => {
      const ended = release()
      // The map may be gone already, and what it shows with it.
      if (!ended || reason === 'detached') return null
      clear()
      const isLong = ended.hasLeft && strokeLengthPx(ended.stroke) >= SHORTEST_KEPT_STROKE_PX
      const isMeant = reason === 'interrupted' ? ended.hasLeft : reason === 'second-finger' && isLong
      return isMeant ? 'interrupted' : null
    },
  }
}
