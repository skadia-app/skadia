import { useCallback, useEffect, useMemo, useRef, type RefObject } from 'react'
import { useTranslation } from 'react-i18next'
import * as maplibregl from '@/lib/maplibre'
import { attachHeldSpace, isPressable, type HeldSpace } from '@/lib/heldSpace'
import { useNoDoubleTapZoom } from '@/lib/mapClicks'
import { attachPointDrag, type PointDrag } from '@/lib/mapPointDrag'
import { lngNear } from '@/lib/catmull-rom'
import { hasOwnUndo } from '@/hooks/useUndoShortcuts'
import { createHitTest, lineEnd, pointsOnMap, type HitTest, type LatestDrawing } from './drawingHits'
import {
  addDrawingLayers,
  CHANGE_SOURCE,
  collection,
  DROPPED_SOURCE,
  LINE_SOURCE,
  lineFeature,
  NEXT_SOURCE,
  NOTHING,
  pointFeature,
  pointFeatures,
  POINTS_SOURCE,
  setData,
  showLines,
  type EndLabels,
} from './drawingLayers'
import type { DrawnPoint } from './drawnLine'
import { createMoveTool } from './movedPoint'
import { createRedrawTool } from './redrawOnMap'
import { createStrokeTool, holdControlsBack, holdKeysBack, type StrokeTool } from './strokeOnMap'
import type { DrawNotice, SegmentDrawing } from './useSegmentDrawing'
import type { useSegmentEditorMap } from './useSegmentEditorMap'

type DrawingMap = Pick<ReturnType<typeof useSegmentEditorMap>, 'mapRef' | 'hasStyle' | 'styleVersion'>

const ARROW_KEYS: Partial<Record<string, [x: number, y: number]>> = {
  ArrowLeft: [-1, 0],
  ArrowRight: [1, 0],
  ArrowUp: [0, -1],
  ArrowDown: [0, 1],
}
/** With Shift, an arrow key moves a point by this many pixels instead of one. */
const FAST_NUDGE_PX = 10

const STROKE = 'stroke'

/**
 * Clicks add, select or insert points; presses that move drag them. With the freehand tool, a press that moves draws
 * a stroke instead. It continues the line, or replaces a stretch of it once drawing has ended.
 */
function attachPoints(
  map: maplibregl.Map,
  latest: LatestDrawing,
  labels: RefObject<EndLabels>,
  hits: HitTest,
  space: HeldSpace,
): PointDrag {
  const canvas = map.getCanvas()
  const { pointAt, insertionAt } = hits
  const addition = createStrokeTool(map, latest, hits)
  const redraw = createRedrawTool(map, latest, hits)
  let stroke: StrokeTool = addition
  const move = createMoveTool(map, latest, labels)
  let releaseActions: (() => void) | null = null
  // The press moves the map, and the click after it means nothing.
  let isForMap = false

  const holdActionsBack = () => {
    const releaseControls = holdControlsBack(map)
    // A point that is being dragged leaves the keys alone: undo and Escape take it back.
    const releaseKeys = latest.current.tool === 'freehand' ? holdKeysBack(() => drag.cancel()) : null
    return () => {
      releaseControls()
      releaseKeys?.()
    }
  }

  const drag = attachPointDrag<number | typeof STROKE>(map, {
    pointAt: (at, touch) => {
      const { tool, drawing } = latest.current
      if (tool === 'freehand') {
        stroke = drawing ? addition : redraw
        return stroke.press(at, touch) ? { id: STROKE, lngLat: map.unproject(at).toArray() } : null
      }
      const point = pointAt(at, touch)
      return point && { id: point.id, lngLat: [point.lng, point.lat] }
    },
    canStartMouseDrag: ({ originalEvent: { shiftKey } }) => {
      isForMap = space.isHeld() || (shiftKey && latest.current.tool === 'freehand')
      return !isForMap
    },
    onPressChange: isPressed => {
      releaseActions?.()
      releaseActions = isPressed ? holdActionsBack() : null
    },
    onDragStart: id => {
      if (id === STROKE) {
        stroke.start()
        return
      }
      canvas.style.cursor = 'grabbing'
      move.start(id)
    },
    onDrag: (id, at) => {
      if (id === STROKE) stroke.follow(at)
      else move.follow(at)
    },
    onDragEnd: id => {
      if (id === STROKE) {
        stroke.finish()
        drag.startClicksOver()
        return
      }
      canvas.style.cursor = 'grab'
      move.finish()
    },
    onDragCancel: (id, reason) => {
      if (id === STROKE) {
        const notice = stroke.interrupt(reason)
        if (reason === 'second-finger') notices.showAfterGesture(notice)
        else if (reason !== 'detached' && notice) latest.current.notify(notice)
        drag.startClicksOver()
        return
      }
      canvas.style.cursor = ''
      move.cancel()
    },
    onClick: (e, _, touch) => {
      if (isForMap && !touch) {
        isForMap = false
        drag.startClicksOver()
        return
      }
      const { drawing, addPoint, insertPoint, selectPoint, notify } = latest.current
      notify(null)
      if (drawing) {
        addPoint(e.lngLat)
        return
      }
      const point = pointAt(e.point, touch)
      const insertion = point ? null : insertionAt(e.point, touch)
      if (point) selectPoint(point.id)
      else if (insertion) insertPoint(insertion.index, insertion.lngLat)
    },
    onDoubleClick: (_, touch) => {
      // Two quick taps are too easily meant as two points.
      if (!touch && !isForMap) latest.current.finishDrawing()
    },
  })
  const notices = attachNotices(map, latest, touch => (touch || !isForMap) && redraw.isAmbiguous())
  return {
    ...drag,
    detach: () => {
      notices.detach()
      drag.detach()
    },
  }
}

/**
 * Messages that come or go because the map was moved. They wait for the end of the movement: the bar changes its height
 * with them, which moves the map below the pointer and ends the gesture.
 */
function attachNotices(map: maplibregl.Map, latest: LatestDrawing, isAmbiguous: (touch: boolean) => boolean) {
  let waiting: DrawNotice | null = null
  let isMoving = false
  // Two fingers move the map at any time. This does not answer a message.
  let isAnswer = false
  const show = () => {
    if (waiting || isAnswer) latest.current.notify(waiting)
    waiting = null
    isAnswer = false
  }
  const onDragStart = ({ originalEvent }: { originalEvent?: Event }) => {
    const { tool, drawing } = latest.current
    const fingers = originalEvent && 'touches' in originalEvent ? (originalEvent as TouchEvent).touches.length : 0
    isMoving = true
    isAnswer = fingers < 2
    // Says why a press on the line has moved the map.
    if (isAnswer && tool === 'freehand' && !drawing && isAmbiguous(fingers > 0)) waiting = 'severalParts'
  }
  const onDragEnd = () => {
    isMoving = false
    show()
  }
  const onTouchEnd = ({ originalEvent }: maplibregl.MapTouchEvent) => {
    if (!isMoving && waiting && originalEvent.targetTouches.length === 0) show()
  }
  map.on('dragstart', onDragStart)
  map.on('dragend', onDragEnd)
  map.on('touchend', onTouchEnd)
  map.on('touchcancel', onTouchEnd)
  return {
    /** Two fingers are on the map. */
    showAfterGesture: (notice: DrawNotice | null) => {
      waiting = notice
    },
    detach: () => {
      map.off('dragstart', onDragStart)
      map.off('dragend', onDragEnd)
      map.off('touchend', onTouchEnd)
      map.off('touchcancel', onTouchEnd)
    },
  }
}

/** The straight line from the last point to the next one. */
function connectionTo(at: maplibregl.LngLat, current: SegmentDrawing): GeoJSON.GeoJSON | null {
  const last = lineEnd(current)
  return last ? lineFeature([[lngNear(last.lng, at.lng), last.lat], at.toArray()]) : null
}

/** What a click there would do, and the cursor that says so. */
function nextClick(
  { point, lngLat }: maplibregl.MapMouseEvent,
  current: SegmentDrawing,
  { pointAt, insertionAt, stretchEndAt }: HitTest,
): [next: GeoJSON.GeoJSON | null, cursor: string] {
  const { drawing, full, tool } = current
  if (drawing) {
    const canGrab = tool === 'points' && pointAt(point) !== null
    return [full ? null : connectionTo(lngLat, current), canGrab ? 'grab' : full ? '' : 'crosshair']
  }
  if (pointAt(point)) return [null, tool === 'points' ? 'grab' : 'pointer']
  const insertion = insertionAt(point)
  if (insertion) return [pointFeature(insertion.lngLat.toArray()), 'copy']
  // A full line takes no point, but a stretch of it can still be drawn again.
  return [null, full && tool === 'freehand' && stretchEndAt(point, false) ? 'crosshair' : '']
}

/** Shows what a click would do. */
function attachHover(
  map: maplibregl.Map,
  latest: LatestDrawing,
  hits: HitTest,
  drag: PointDrag,
  space: HeldSpace,
): () => void {
  const canvas = map.getCanvas()
  const showNext = (next: GeoJSON.GeoJSON | null, cursor: string) => {
    canvas.style.cursor = cursor
    setData(map, NEXT_SOURCE, next ?? NOTHING)
  }

  const onMouseMove = (e: maplibregl.MapMouseEvent) => {
    if (drag.isDragging()) return
    if (space.isHeld()) {
      showNext(null, e.originalEvent.buttons ? 'grabbing' : 'grab')
      return
    }
    showNext(...nextClick(e, latest.current, hits))
  }
  const onMouseOut = () => setData(map, NEXT_SOURCE, NOTHING)
  let wasDrawing = false
  const onPress = () => {
    wasDrawing = latest.current.drawing
  }
  const onDoubleClick = (e: maplibregl.MapMouseEvent) => {
    const touch = drag.isFromTouch(e)
    // Zooms only where the click did nothing else, such as ending drawing.
    const isDrawing = wasDrawing || latest.current.drawing
    if (isDrawing || hits.pointAt(e.point, touch) || hits.insertionAt(e.point, touch)) e.preventDefault()
  }

  map.on('mousemove', onMouseMove)
  map.on('mouseout', onMouseOut)
  map.on('mousedown', onPress)
  map.on('touchstart', onPress)
  map.on('dblclick', onDoubleClick)
  return () => {
    map.off('mousemove', onMouseMove)
    map.off('mouseout', onMouseOut)
    map.off('mousedown', onPress)
    map.off('touchstart', onPress)
    map.off('dblclick', onDoubleClick)
  }
}

/** Shows the points of the line, and more of them once zooming in makes room. */
function showPoints(
  map: maplibregl.Map,
  drawing: Pick<SegmentDrawing, 'path' | 'selected' | 'moving' | 'fixed' | 'tool'>,
  labels: EndLabels,
): (() => void) | undefined {
  const { path, tool, moving } = drawing
  let shown: DrawnPoint[] | null = null
  const show = () => {
    const next = pointsOnMap(map, drawing).filter(p => p !== moving?.point)
    if (shown && next.length === shown.length && next.every((p, i) => p === shown![i])) return
    shown = next
    setData(map, POINTS_SOURCE, collection(pointFeatures(shown, drawing, labels)))
  }
  show()
  if (tool !== 'points' || path.mapPoints.every(p => !p.freehand)) return
  map.on('move', show)
  return () => void map.off('move', show)
}

/** Shows the drawn line on the map and turns clicks and drags into steps of `useSegmentDrawing`. */
export function useSegmentDrawingMap(enabled: boolean, map: DrawingMap, drawing: SegmentDrawing) {
  const { mapRef, hasStyle, styleVersion } = map
  const { t } = useTranslation()
  const { path, selected, fixed, tool, moving } = drawing
  const isDrawing = drawing.drawing
  const dragRef = useRef<PointDrag | null>(null)
  const labels = useMemo(
    () =>
      fixed
        ? { start: '', finish: '' }
        : {
            start: t('segmentEditor.checkpoint.startShort'),
            finish: t('segmentEditor.checkpoint.finishShort'),
          },
    [fixed, t],
  )
  // The map listeners stay attached while the line changes.
  const latest = useRef(drawing)
  const latestLabels = useRef(labels)
  useEffect(() => {
    latest.current = drawing
    latestLabels.current = labels
  })

  useEffect(() => {
    const map = mapRef.current
    if (!map || styleVersion === 0) return
    if (!enabled) {
      for (const id of [LINE_SOURCE, POINTS_SOURCE, NEXT_SOURCE, CHANGE_SOURCE, DROPPED_SOURCE])
        setData(map, id, NOTHING)
      return
    }
    addDrawingLayers(map)
    // The course editor shows the line as a part of its course.
    showLines(map, LINE_SOURCE, fixed ? [] : (moving?.rest ?? [path.mapCoords]))
    setData(map, NEXT_SOURCE, NOTHING)
    setData(map, DROPPED_SOURCE, NOTHING)
    if (!moving) setData(map, CHANGE_SOURCE, NOTHING)

    return showPoints(map, { path, selected, moving, fixed, tool }, labels)
  }, [enabled, mapRef, styleVersion, path, selected, moving, fixed, tool, isDrawing, labels])

  useEffect(() => {
    const map = mapRef.current
    if (!enabled || !hasStyle || !map) return
    const hits = createHitTest(map, latest)
    let drag: PointDrag | null = null
    const space = attachHeldSpace({
      enabled: () => latest.current.tool === 'freehand' && !drag?.isPressed(),
      isPointerOverMap: () => map.getCanvasContainer().matches(':hover'),
      onChange: held => {
        map.getCanvas().style.cursor = held ? 'grab' : latest.current.drawing ? 'crosshair' : ''
        if (held) setData(map, NEXT_SOURCE, NOTHING)
      },
    })
    drag = attachPoints(map, latest, latestLabels, hits, space)
    dragRef.current = drag
    const detachHover = attachHover(map, latest, hits, drag, space)
    return () => {
      detachHover()
      drag.detach()
      space.detach()
      dragRef.current = null
    }
  }, [enabled, hasStyle, mapRef])

  useNoDoubleTapZoom(mapRef, enabled && hasStyle && isDrawing)

  /** Ends the first of these that is going on: a drag, drawing, a selection. Tells whether there was one. */
  const stepBack = useCallback(() => {
    if (!enabled) return false
    const { finishDrawing, deselect } = latest.current
    return dragRef.current?.cancel() || finishDrawing() || deselect()
  }, [enabled])

  /** Moves the selected point by pixels, however far the map is zoomed in. */
  const nudgeSelected = useCallback(
    (x: number, y: number) => {
      const map = mapRef.current
      const { selected, nudgePoint } = latest.current
      if (!map || !selected) return false
      // The map must not move below a point that is being dragged.
      if (dragRef.current?.isDragging()) return true
      const at = map.project([lngNear(selected.lng, map.getCenter().lng), selected.lat])
      nudgePoint(selected.id, map.unproject([at.x + x, at.y + y]))
      return true
    },
    [mapRef],
  )

  return { stepBack, nudgeSelected }
}

/** Enter ends drawing, arrow keys move the selected point. */
export function useSegmentDrawingKeys(
  enabled: boolean,
  { finishDrawing }: Pick<SegmentDrawing, 'finishDrawing'>,
  nudgeSelected: (x: number, y: number) => boolean,
  /** Contains the map and its bar. Elsewhere, arrow keys keep their meaning. */
  workAreaRef: RefObject<HTMLElement | null>,
) {
  useEffect(() => {
    if (!enabled) return
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.defaultPrevented || e.ctrlKey || e.metaKey || e.altKey || hasOwnUndo(e.target)) return
      const inWorkArea = e.target === document.body || workAreaRef.current?.contains(e.target as Node)
      const step = inWorkArea ? arrowStep(e) : null
      // A held Enter is one press: after it chose a place in the search, its repeats arrive at the map.
      const handled = step
        ? nudgeSelected(...step)
        : e.key === 'Enter' && !e.repeat && !isPressable(e.target) && finishDrawing()
      if (!handled) return
      e.preventDefault()
      e.stopPropagation()
    }
    // Before the map, which would move with the arrow keys.
    document.addEventListener('keydown', onKeyDown, true)
    return () => document.removeEventListener('keydown', onKeyDown, true)
  }, [enabled, finishDrawing, nudgeSelected, workAreaRef])
}

/** By how many pixels an arrow key moves the selected point, or null if the key has another meaning. */
function arrowStep({ key, shiftKey }: KeyboardEvent): [x: number, y: number] | null {
  const arrow = ARROW_KEYS[key]
  if (!arrow) return null
  const pixels = shiftKey ? FAST_NUDGE_PX : 1
  return [arrow[0] * pixels, arrow[1] * pixels]
}
