import { useCallback, useEffect, useMemo, useRef, type RefObject } from 'react'
import { useTranslation } from 'react-i18next'
import * as maplibregl from '@/lib/maplibre'
import { useNoDoubleTapZoom } from '@/lib/mapClicks'
import { attachPointDrag, type PointDrag } from '@/lib/mapPointDrag'
import { lngNear } from '@/lib/catmull-rom'
import { hasOwnUndo } from '@/hooks/useUndoShortcuts'
import { createHitTest, type HitTest, type LatestDrawing } from './drawingHits'
import {
  addDrawingLayers,
  CHANGE_SOURCE,
  collection,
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
import { createMoveTool } from './movedPoint'
import type { SegmentDrawing } from './useSegmentDrawing'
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

/** Clicks add, select or insert points; presses that move drag them. */
function attachPoints(
  map: maplibregl.Map,
  latest: LatestDrawing,
  labels: RefObject<EndLabels>,
  { pointAt, insertionAt }: HitTest,
): PointDrag {
  const canvas = map.getCanvas()
  const move = createMoveTool(map, latest, labels)
  return attachPointDrag<number>(map, {
    pointAt: (at, touch) => {
      const point = pointAt(at, touch)
      return point && { id: point.id, lngLat: [point.lng, point.lat] }
    },
    onDragStart: id => {
      canvas.style.cursor = 'grabbing'
      move.start(id)
    },
    onDrag: (_, at) => move.follow(at),
    onDragEnd: () => {
      canvas.style.cursor = 'grab'
      move.finish()
    },
    onDragCancel: () => {
      canvas.style.cursor = ''
      move.cancel()
    },
    onClick: (e, id, touch) => {
      const { drawing, addPoint, insertPoint, selectPoint } = latest.current
      const insertion = drawing || id !== null ? null : insertionAt(e.point, touch)
      if (drawing) addPoint(e.lngLat)
      else if (id !== null) selectPoint(id)
      else if (insertion) insertPoint(insertion.index, insertion.lngLat)
    },
  })
}

/** Shows what a click would do, and ends drawing with a double click. */
function attachHover(
  map: maplibregl.Map,
  latest: LatestDrawing,
  { pointAt, insertionAt }: HitTest,
  drag: PointDrag,
): () => void {
  const canvas = map.getCanvas()
  const showNext = (next: GeoJSON.GeoJSON | null, cursor: string) => {
    canvas.style.cursor = cursor
    setData(map, NEXT_SOURCE, next ?? NOTHING)
  }

  const onMouseMove = (e: maplibregl.MapMouseEvent) => {
    if (drag.isDragging()) return
    const { drawing, full, path } = latest.current
    const overPoint = pointAt(e.point) !== null
    if (drawing) {
      const first = latest.current.fixed?.from
      const last = path.mapPoints.at(-1) ?? (first && { lng: first[0], lat: first[1] })
      const next = last && !full ? lineFeature([[lngNear(last.lng, e.lngLat.lng), last.lat], e.lngLat.toArray()]) : null
      showNext(next, overPoint ? 'grab' : full ? '' : 'crosshair')
      return
    }
    const insertion = overPoint ? null : insertionAt(e.point)
    if (insertion) showNext(pointFeature(insertion.lngLat.toArray()), 'copy')
    else showNext(null, overPoint ? 'grab' : '')
  }
  const onMouseOut = () => setData(map, NEXT_SOURCE, NOTHING)
  const onDoubleClick = (e: maplibregl.MapMouseEvent) => {
    const { drawing, finishDrawing } = latest.current
    const touch = drag.isFromTouch(e)
    // Zooms only where the click did nothing else.
    if (drawing || pointAt(e.point, touch) || insertionAt(e.point, touch)) e.preventDefault()
    // Two quick taps are too easily meant as two points.
    if (drawing && !touch) finishDrawing()
  }

  map.on('mousemove', onMouseMove)
  map.on('mouseout', onMouseOut)
  map.on('dblclick', onDoubleClick)
  return () => {
    map.off('mousemove', onMouseMove)
    map.off('mouseout', onMouseOut)
    map.off('dblclick', onDoubleClick)
  }
}

/** Shows the drawn line on the map and turns clicks and drags into steps of `useSegmentDrawing`. */
export function useSegmentDrawingMap(enabled: boolean, map: DrawingMap, drawing: SegmentDrawing) {
  const { mapRef, hasStyle, styleVersion } = map
  const { t } = useTranslation()
  const { path, selected, fixed, moving } = drawing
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
      for (const id of [LINE_SOURCE, POINTS_SOURCE, NEXT_SOURCE, CHANGE_SOURCE]) setData(map, id, NOTHING)
      return
    }
    addDrawingLayers(map)
    // The course editor shows the line as a part of its course.
    showLines(map, LINE_SOURCE, fixed ? [] : (moving?.rest ?? [path.mapCoords]))
    const points = path.mapPoints.filter(p => p !== moving?.point)
    setData(map, POINTS_SOURCE, collection(pointFeatures(points, { path, selected }, labels)))
    setData(map, NEXT_SOURCE, NOTHING)
    if (!moving) setData(map, CHANGE_SOURCE, NOTHING)
  }, [enabled, mapRef, styleVersion, path, selected, moving, fixed, isDrawing, labels])

  useEffect(() => {
    const map = mapRef.current
    if (!enabled || !hasStyle || !map) return
    const hits = createHitTest(map, latest)
    const drag = attachPoints(map, latest, latestLabels, hits)
    dragRef.current = drag
    const detachHover = attachHover(map, latest, hits, drag)
    return () => {
      detachHover()
      drag.detach()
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
      const handled = step ? nudgeSelected(...step) : e.key === 'Enter' && !isPressable(e.target) && finishDrawing()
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

/** Enter presses the control that has the focus. */
function isPressable(target: EventTarget | null): boolean {
  return target instanceof Element && target.closest('button, a[href], input, summary') !== null
}
