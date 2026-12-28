import { useCallback, useEffect, useRef, type RefObject } from 'react'
import { useTranslation } from 'react-i18next'
import * as maplibregl from '@/lib/maplibre'
import { useNoDoubleTapZoom } from '@/lib/mapClicks'
import { attachPointDrag, TOUCH_RADIUS_PX, type PointDrag } from '@/lib/mapPointDrag'
import { lngNear } from '@/lib/catmull-rom'
import { hasOwnUndo } from '@/hooks/useUndoShortcuts'
import {
  insertionAtPosition,
  pointAtPosition,
  shiftToCopyNear,
  type DrawnPoint,
  type Position,
  type ScreenPoint,
} from './drawnLine'
import { EDIT_CASING_COLOR, EDIT_COLOR, EDIT_LABEL_COLOR } from './editorColors'
import { editLineLayers } from './editorLayers'
import type { SegmentDrawing } from './useSegmentDrawing'
import type { useSegmentEditorMap } from './useSegmentEditorMap'

type DrawingMap = Pick<ReturnType<typeof useSegmentEditorMap>, 'mapRef' | 'hasStyle' | 'styleVersion'>

const LINE_SOURCE = 'drawn-line'
const POINTS_SOURCE = 'drawn-points'
/** What the next click would do: the line to the pointer, or the point it would insert. */
const NEXT_SOURCE = 'drawn-next'

/** The lowest of the layers. */
export const DRAWN_LINE_CASING_LAYER = 'drawn-line-casing'

/** How far from a point or the line the pointer still hits it. */
const MOUSE_RADIUS_PX = 10
const hitRadius = (touch: boolean) => (touch ? TOUCH_RADIUS_PX : MOUSE_RADIUS_PX)

const ARROW_KEYS: Partial<Record<string, [x: number, y: number]>> = {
  ArrowLeft: [-1, 0],
  ArrowRight: [1, 0],
  ArrowUp: [0, -1],
  ArrowDown: [0, 1],
}
/** With Shift, an arrow key moves a point by this many pixels instead of one. */
const FAST_NUDGE_PX = 10

const NOTHING: GeoJSON.FeatureCollection = { type: 'FeatureCollection', features: [] }

const pointFeature = (coordinates: GeoJSON.Position, properties: GeoJSON.GeoJsonProperties = {}): GeoJSON.Feature => ({
  type: 'Feature',
  properties,
  geometry: { type: 'Point', coordinates },
})
const lineFeature = (coordinates: GeoJSON.Position[]): GeoJSON.Feature => ({
  type: 'Feature',
  properties: {},
  geometry: { type: 'LineString', coordinates },
})

/** One letter each. */
interface EndLabels {
  start: string
  finish: string
}

function pointFeatures(
  { smooth: { mapPoints }, selected }: Pick<SegmentDrawing, 'smooth' | 'selected'>,
  labels: EndLabels,
): GeoJSON.FeatureCollection {
  return {
    type: 'FeatureCollection',
    features: mapPoints.map((p, i) =>
      pointFeature([p.lng, p.lat], {
        order: p.id,
        // Letters, so that start and finish differ without colours too.
        end: !labels.start ? '' : i === 0 ? labels.start : i === mapPoints.length - 1 ? labels.finish : '',
        finish: !!labels.finish && i > 0 && i === mapPoints.length - 1,
        corner: p.corner,
        selected: p.id === selected?.id,
      }),
    ),
  }
}

function setData(map: maplibregl.Map, source: string, data: GeoJSON.GeoJSON) {
  ;(map.getSource(source) as maplibregl.GeoJSONSource | undefined)?.setData(data)
}

/** Adds sources and layers unless the current style already has them. */
function addDrawingLayers(map: maplibregl.Map) {
  if (map.getSource(LINE_SOURCE)) return
  for (const source of [LINE_SOURCE, NEXT_SOURCE, POINTS_SOURCE]) {
    map.addSource(source, { type: 'geojson', data: NOTHING })
  }
  const isEnd: maplibregl.ExpressionSpecification = ['!=', ['get', 'end'], '']
  // An end needs no corner; its letter needs a light ground.
  const filled: maplibregl.ExpressionSpecification = ['all', ['get', 'corner'], ['!', isEnd]]
  for (const layer of editLineLayers('drawn-line', LINE_SOURCE)) map.addLayer(layer)
  map.addLayer({
    id: 'drawn-next-line',
    type: 'line',
    source: NEXT_SOURCE,
    filter: ['==', ['geometry-type'], 'LineString'],
    paint: { 'line-color': EDIT_COLOR, 'line-width': 3, 'line-dasharray': [2, 2], 'line-opacity': 0.8 },
  })
  map.addLayer({
    id: 'drawn-next-point',
    type: 'circle',
    source: NEXT_SOURCE,
    filter: ['==', ['geometry-type'], 'Point'],
    paint: {
      'circle-radius': 6,
      'circle-color': EDIT_CASING_COLOR,
      'circle-opacity': 0.6,
      'circle-stroke-width': 2,
      'circle-stroke-color': EDIT_COLOR,
      'circle-stroke-opacity': 0.6,
    },
  })
  map.addLayer({
    id: 'drawn-point-selection',
    type: 'circle',
    source: POINTS_SOURCE,
    filter: ['get', 'selected'],
    paint: { 'circle-radius': 16, 'circle-color': EDIT_COLOR, 'circle-opacity': 0.35 },
  })
  map.addLayer({
    id: 'drawn-point',
    type: 'circle',
    source: POINTS_SOURCE,
    // The point on top is the one a press takes.
    layout: { 'circle-sort-key': ['get', 'order'] },
    paint: {
      'circle-radius': ['case', isEnd, 10, 6],
      'circle-color': ['case', filled, EDIT_COLOR, EDIT_CASING_COLOR],
      // The finish has a thicker ring, for maps without the font of the letters.
      'circle-stroke-width': ['case', ['get', 'finish'], 4, 2],
      'circle-stroke-color': ['case', filled, EDIT_CASING_COLOR, EDIT_COLOR],
    },
  })
  map.addLayer({
    id: 'drawn-point-label',
    type: 'symbol',
    source: POINTS_SOURCE,
    filter: isEnd,
    layout: {
      'text-field': ['get', 'end'],
      'text-font': ['Noto Sans Regular'],
      'text-size': 12,
      'text-allow-overlap': true,
      'text-ignore-placement': true,
    },
    paint: { 'text-color': EDIT_LABEL_COLOR },
  })
}

/** The drawing of the last render, for listeners that stay attached while it changes. */
type LatestDrawing = RefObject<SegmentDrawing>
type HitTest = ReturnType<typeof createHitTest>

/** What of the line lies below the pointer. */
function createHitTest(map: maplibregl.Map, latest: LatestDrawing) {
  /** For the copy of the line that lies near the pointer. */
  const nearPointer = (pointer: maplibregl.Point) => {
    const shift = shiftToCopyNear(latest.current.smooth, map.unproject(pointer).lng)
    const toScreen = (at: Position): ScreenPoint => {
      const { x, y } = map.project([at.lng + shift, at.lat])
      return [x, y]
    }
    return { shift, toScreen }
  }
  return {
    /** The point as it lies near the pointer. */
    pointAt: (pointer: maplibregl.Point, touch = false): DrawnPoint | null => {
      const { shift, toScreen } = nearPointer(pointer)
      const at: ScreenPoint = [pointer.x, pointer.y]
      const point = pointAtPosition(latest.current.smooth.mapPoints, toScreen, at, hitRadius(touch))
      return point && { ...point, lng: point.lng + shift }
    },
    /** Where a click would insert a point into the line. */
    insertionAt: (pointer: maplibregl.Point, touch = false) => {
      const { full, smooth } = latest.current
      if (full) return null
      const { toScreen } = nearPointer(pointer)
      const hit = insertionAtPosition(smooth, toScreen, [pointer.x, pointer.y], hitRadius(touch))
      return hit && { index: hit.index, lngLat: map.unproject(hit.screen) }
    },
  }
}

/** Clicks add, select or insert points; presses that move drag them. */
function attachPoints(map: maplibregl.Map, latest: LatestDrawing, { pointAt, insertionAt }: HitTest): PointDrag {
  const canvas = map.getCanvas()
  return attachPointDrag<number>(map, {
    pointAt: (at, touch) => {
      const point = pointAt(at, touch)
      return point && { id: point.id, lngLat: [point.lng, point.lat] }
    },
    onDragStart: id => {
      canvas.style.cursor = 'grabbing'
      latest.current.startMove(id)
    },
    onDrag: (id, at) => latest.current.moveTo(id, at),
    onDragEnd: () => {
      canvas.style.cursor = 'grab'
      latest.current.finishMove()
    },
    onDragCancel: () => {
      canvas.style.cursor = ''
      latest.current.cancelMove()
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
    const { drawing, full, smooth } = latest.current
    const overPoint = pointAt(e.point) !== null
    if (drawing) {
      const first = latest.current.fixed?.from
      const last = smooth.mapPoints.at(-1) ?? (first && { lng: first[0], lat: first[1] })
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
  const { smooth, selected, fixed } = drawing
  const isDrawing = drawing.drawing
  const dragRef = useRef<PointDrag | null>(null)
  // The map listeners stay attached while the line changes.
  const latest = useRef(drawing)
  useEffect(() => {
    latest.current = drawing
  })

  useEffect(() => {
    const map = mapRef.current
    if (!map || styleVersion === 0) return
    if (!enabled) {
      for (const id of [LINE_SOURCE, POINTS_SOURCE, NEXT_SOURCE]) setData(map, id, NOTHING)
      return
    }
    addDrawingLayers(map)
    setData(map, LINE_SOURCE, fixed || smooth.mapCoords.length < 2 ? NOTHING : lineFeature(smooth.mapCoords))
    const labels = fixed
      ? { start: '', finish: '' }
      : {
          start: t('segmentEditor.checkpoint.startShort'),
          finish: t('segmentEditor.checkpoint.finishShort'),
        }
    setData(map, POINTS_SOURCE, pointFeatures({ smooth, selected }, labels))
    setData(map, NEXT_SOURCE, NOTHING)
  }, [enabled, mapRef, styleVersion, smooth, selected, fixed, isDrawing, t])

  useEffect(() => {
    const map = mapRef.current
    if (!enabled || !hasStyle || !map) return
    const hits = createHitTest(map, latest)
    const drag = attachPoints(map, latest, hits)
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
