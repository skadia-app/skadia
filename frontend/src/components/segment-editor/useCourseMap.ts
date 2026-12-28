import { useEffect, useRef } from 'react'
import { useTranslation } from 'react-i18next'
import { boundsOfRange } from '@/hooks/routePlanner/routeLine'
import { lngNear } from '@/lib/catmull-rom'
import { attachPointDrag, TOUCH_RADIUS_PX } from '@/lib/mapPointDrag'
import type * as maplibregl from '@/lib/maplibre'
import { unwrapSegmentLine } from '@/lib/segmentCourse'
import { EDIT_COLOR, EDIT_COLOR_ALTERNATE, EDIT_CASING_COLOR } from './editorColors'
import { shiftToCopyNear, type FixedEnds } from './drawnLine'
import { editLineLayers, editPointLayers } from './editorLayers'
import {
  followMark,
  tappedMetres,
  pointAtMetres,
  type CoursePoint,
  type CourseRange,
  type Mark,
  type MeasuredCourse,
} from './measuredCourse'
import { openingPadding, addArrowLayer, type useSegmentEditorMap } from './useSegmentEditorMap'

interface Selection {
  range: CourseRange
  active: Mark
  move: (mark: Mark, m: number) => CourseRange
  select: (mark: Mark) => void
}

type EditorMap = ReturnType<typeof useSegmentEditorMap>

function put(map: maplibregl.Map, id: string, data: GeoJSON.GeoJSON) {
  const source = map.getSource(id) as maplibregl.GeoJSONSource | undefined
  if (source) source.setData(data)
  else map.addSource(id, { type: 'geojson', data })
}

function line(coordinates: CoursePoint[]): GeoJSON.Feature<GeoJSON.LineString> {
  return { type: 'Feature', properties: {}, geometry: { type: 'LineString', coordinates } }
}

function dot(coordinates: CoursePoint, properties: GeoJSON.GeoJsonProperties): GeoJSON.Feature<GeoJSON.Point> {
  return { type: 'Feature', properties, geometry: { type: 'Point', coordinates } }
}

function layers(map: maplibregl.Map) {
  if (map.getLayer('course-current')) return
  map.addLayer({
    id: 'course-current',
    source: 'course-current',
    type: 'line',
    paint: { 'line-color': EDIT_COLOR_ALTERNATE, 'line-opacity': 0.4, 'line-width': 6 },
  })
  map.addLayer({
    id: 'ride-background',
    source: 'ride-background',
    type: 'line',
    paint: { 'line-color': EDIT_COLOR, 'line-opacity': 0.35, 'line-width': 4 },
  })
  for (const layer of editLineLayers('course-preview', 'course-preview')) map.addLayer(layer)
  const [ends, labels] = editPointLayers('course-ends', 'course-labels', 'course-ends')
  map.addLayer(ends)
  map.addLayer({ ...labels, layout: { ...labels.layout, 'text-allow-overlap': true, 'text-ignore-placement': true } })
  map.addLayer({
    id: 'course-marks',
    source: 'course-marks',
    type: 'circle',
    paint: {
      'circle-radius': 16,
      'circle-color': EDIT_CASING_COLOR,
      'circle-opacity': 0.12,
      'circle-stroke-width': ['case', ['get', 'active'], 4, 2],
      'circle-stroke-color': ['case', ['get', 'active'], EDIT_COLOR_ALTERNATE, EDIT_COLOR],
    },
  })
  addArrowLayer(map, 'course-preview')
}

function markPoint(line: MeasuredCourse, range: CourseRange, mark: Mark) {
  return pointAtMetres(line, range[mark === 'start' ? 0 : 1])
}

function hitMark(map: maplibregl.Map, at: maplibregl.Point, line: MeasuredCourse, { range, active }: Selection) {
  const lng = map.unproject(at).lng
  const hit = (id: Mark) => {
    const [x, y] = markPoint(line, range, id)
    const lngLat: CoursePoint = [lngNear(x, lng), y]
    return { id, lngLat, distance: map.project(lngLat).dist(at) }
  }
  const first = hit(active)
  const other = hit(active === 'start' ? 'end' : 'start')
  return first.distance <= other.distance + 0.01 ? first : other
}

function markFeatures(preview: MeasuredCourse, selection: Selection | null, anchor: number, fixed?: FixedEnds) {
  const features = selection
    ? (['start', 'end'] as const).map(mark => {
        const [x, y] = markPoint(preview, selection.range, mark)
        return dot([lngNear(x, anchor), y], { active: selection.active === mark })
      })
    : []
  if (fixed) {
    for (const [x, y] of fixed.to ? [fixed.from, fixed.to] : [fixed.from])
      features.push(dot([lngNear(x, anchor), y], { active: false }))
  }
  return features
}

function tapLine(
  map: maplibregl.Map,
  e: maplibregl.MapMouseEvent,
  touch: boolean,
  preview: MeasuredCourse,
  selection: Selection,
) {
  const mark = selection.active
  const shift = shiftToCopyNear(preview, e.lngLat.lng)
  const at = tappedMetres(
    preview,
    selection.range[mark === 'start' ? 0 : 1],
    ([lng, lat]) => {
      const { x, y } = map.project([lng + shift, lat])
      return [x, y]
    },
    [e.point.x, e.point.y],
    touch ? TOUCH_RADIUS_PX : 12,
  )
  if (at !== null) selection.move(mark, at)
}

/** Moving a mark updates only the two rings, never the large line sources. */
export function useCourseMap(
  { mapRef, mapContainerRef, styleVersion, hasStyle, takeCamera }: EditorMap,
  current: CoursePoint[],
  preview: MeasuredCourse,
  selection: Selection | null,
  fixed?: FixedEnds,
  recording?: MeasuredCourse,
  fit?: [number, number],
) {
  const { t } = useTranslation()
  const cancel = useRef<() => boolean>(null)
  const latest = useRef(selection)
  latest.current = selection
  const enabled = !!selection
  const guide = recording ?? preview
  const anchor = guide.mapCoords[0][0]
  useEffect(() => {
    const map = mapRef.current
    if (!map || !styleVersion) return
    put(map, 'ride-background', recording ? line(recording.mapCoords) : { type: 'FeatureCollection', features: [] })
  }, [mapRef, styleVersion, recording])
  const lastRecording = useRef<MeasuredCourse | undefined>(undefined)
  const draft = recording ? undefined : preview
  useEffect(() => {
    const map = mapRef.current
    const container = mapContainerRef.current
    if (!map || !container || !hasStyle) return
    const previous = lastRecording.current
    lastRecording.current = recording
    if (!recording && !previous) return
    takeCamera()
    // Read the new grid size before fitting, ahead of the map's resize observer.
    map.resize()
    const padding = openingPadding(container)
    const track = recording ?? draft!
    const [a, b] = fit && recording ? fit : [0, track.coords.length - 1]
    const bounds = boundsOfRange({ ...track, coords: track.mapCoords }, track.distancesM[a], track.distancesM[b])
    if (bounds) map.fitBounds(bounds, { padding, duration: 0 })
  }, [mapRef, mapContainerRef, hasStyle, takeCamera, recording, fit, draft])
  useEffect(() => {
    const map = mapRef.current
    if (!map || !styleVersion) return
    put(map, 'course-current', line(unwrapSegmentLine(current, anchor)))
  }, [mapRef, styleVersion, current, anchor])

  useEffect(() => {
    const map = mapRef.current
    if (!map || !styleVersion) return
    put(
      map,
      'course-preview',
      preview.coords.length > 1 ? line(preview.mapCoords) : { type: 'FeatureCollection', features: [] },
    )
    put(map, 'course-ends', {
      type: 'FeatureCollection',
      features: [
        dot(preview.mapCoords[0], { label: t('segmentEditor.checkpoint.startShort') }),
        dot(preview.mapCoords.at(-1)!, { label: t('segmentEditor.checkpoint.finishShort') }),
      ],
    })
  }, [mapRef, styleVersion, preview, t])

  useEffect(() => {
    const map = mapRef.current
    if (!map || !styleVersion) return
    // A style replacement can start in an earlier effect of this very render.
    if (!map.getSource('course-preview')) return
    const features = markFeatures(guide, selection, anchor, fixed)
    put(map, 'course-marks', { type: 'FeatureCollection', features })
    layers(map)
  }, [mapRef, styleVersion, selection, guide, anchor, fixed])

  useEffect(() => {
    const map = mapRef.current
    if (!map || !hasStyle || !enabled) return
    let before = 0
    let previous = 0
    // Writes to the step the drag began in, even when an undo interrupts it.
    let restore: Selection['move'] | undefined
    const drag = attachPointDrag<Mark>(map, {
      pointAt: (at, touch) => {
        const selection = latest.current
        if (!selection) return null
        const hit = hitMark(map, at, guide, selection)
        return hit.distance <= (touch ? TOUCH_RADIUS_PX : 20) ? hit : null
      },
      onDragStart: mark => {
        const { range, move } = latest.current!
        before = previous = range[mark === 'start' ? 0 : 1]
        restore = move
      },
      onDrag: (mark, at) => {
        const next = latest.current!.move(mark, followMark(guide, previous, [at.lng, at.lat]))
        previous = next[mark === 'start' ? 0 : 1]
      },
      onDragCancel: mark => restore?.(mark, before),
      onDragEnd: () => {},
      onClick: (e, id, touch) => {
        const s = latest.current
        if (!s) return
        if (id) {
          s.select(id)
          return
        }
        tapLine(map, e, touch, guide, s)
      },
    })
    cancel.current = drag.cancel
    return () => {
      cancel.current = null
      drag.detach()
    }
  }, [mapRef, hasStyle, enabled, guide])
  return () => cancel.current?.()
}
