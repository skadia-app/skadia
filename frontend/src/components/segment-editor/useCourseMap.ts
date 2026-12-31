import { useEffect, useRef } from 'react'
import { useTranslation } from 'react-i18next'
import { boundsOfRange } from '@/hooks/routePlanner/routeLine'
import { lngNear } from '@/lib/catmull-rom'
import { attachPointDrag, TOUCH_RADIUS_PX } from '@/lib/mapPointDrag'
import type * as maplibregl from '@/lib/maplibre'
import { unwrapSegmentLine } from '@/lib/segmentCourse'
import { EDIT_CASING_COLOR, EDIT_COLOR, EDIT_COLOR_ALTERNATE, EDIT_POINT_COLOR } from './editorColors'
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
import { needsBridge } from './rideCourse'
import type { RideTool } from './useCourseRide'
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
  for (const layer of editLineLayers('course-current', 'course-current', EDIT_COLOR_ALTERNATE, 0.7)) map.addLayer(layer)
  map.addLayer({
    id: 'ride-background',
    source: 'ride-background',
    type: 'line',
    paint: { 'line-color': EDIT_COLOR, 'line-opacity': 0.35, 'line-width': 4 },
  })
  for (const layer of editLineLayers('course-preview', 'course-preview')) map.addLayer(layer)
  for (const layer of editLineLayers('ride-extension', 'ride-extension', EDIT_COLOR_ALTERNATE)) map.addLayer(layer)
  map.addLayer({
    id: 'ride-bridge',
    source: 'ride-bridge',
    type: 'line',
    paint: { 'line-color': EDIT_COLOR, 'line-width': 6, 'line-dasharray': [1, 1] },
  })
  map.addLayer({
    id: 'ride-direction',
    source: 'ride-extension',
    type: 'symbol',
    layout: {
      'symbol-placement': 'line',
      'symbol-spacing': 100,
      'icon-image': 'arrow',
      'icon-size': 0.7,
      'icon-allow-overlap': true,
    },
  })
  for (const layer of editPointLayers('ride-visits', 'ride-visit-labels', 'ride-visits')) map.addLayer(layer)
  const [ends, labels] = editPointLayers('course-ends', 'course-labels', 'course-ends')
  map.addLayer(ends)
  map.addLayer({ ...labels, layout: { ...labels.layout, 'text-allow-overlap': true, 'text-ignore-placement': true } })
  // A border for the rings below, a little wider than they are.
  map.addLayer({
    id: 'course-marks-casing',
    source: 'course-marks',
    type: 'circle',
    paint: {
      'circle-radius': 15.5,
      'circle-opacity': 0,
      'circle-stroke-width': ['case', ['get', 'active'], 5.5, 3.5],
      'circle-stroke-color': EDIT_CASING_COLOR,
    },
  })
  map.addLayer({
    id: 'course-marks',
    source: 'course-marks',
    type: 'circle',
    paint: {
      'circle-radius': 16,
      'circle-color': EDIT_POINT_COLOR,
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

const empty: GeoJSON.FeatureCollection = { type: 'FeatureCollection', features: [] }

function showExtension(map: maplibregl.Map, preview: MeasuredCourse, extension: RideTool['extension'], anchor: number) {
  const ends = { start: preview.coords[0], end: preview.coords.at(-1)! }
  if (!extension) {
    put(map, 'ride-bridge', empty)
    put(map, 'ride-extension', empty)
    return ends
  }
  const { line: guide, side, visit, piece } = extension
  const bridge = needsBridge(visit.offset)
  put(
    map,
    'ride-bridge',
    bridge ? line(unwrapSegmentLine([ends[side], pointAtMetres(guide, visit.at)], anchor)) : empty,
  )
  const points = piece ? unwrapSegmentLine(piece.section, anchor) : []
  if (bridge) points.shift()
  if (points.length) {
    ends[side] = points.at(-1)!
    if (side === 'start') points.reverse()
  }
  put(map, 'ride-extension', points.length > 1 ? line(points) : empty)
  return ends
}

function frameVisit(
  map: maplibregl.Map,
  container: HTMLElement,
  track: MeasuredCourse,
  at: number,
  base: CoursePoint,
  changed: boolean,
) {
  const padding = openingPadding(container)
  const { clientWidth: w, clientHeight: h } = container
  const [x, y] = pointAtMetres(track, at)
  const point: CoursePoint = [lngNear(x, track.mapCoords[0][0]), y]
  const endpoint: CoursePoint = [lngNear(base[0], point[0]), base[1]]
  const visible = (coord: CoursePoint) => {
    const p = map.project(coord)
    return p.x >= padding.left && p.x <= w - padding.right && p.y >= padding.top && p.y <= h - padding.bottom
  }
  if (changed && visible(point) && visible(endpoint)) return
  const bounds = boundsOfRange(
    { ...track, coords: track.mapCoords },
    Math.max(0, at - 500),
    Math.min(track.lengthM, at + 500),
  )
  if (!bounds) return
  const [west, south, east, north] = bounds
  map.fitBounds(
    [
      Math.min(west, endpoint[0]),
      Math.min(south, endpoint[1]),
      Math.max(east, endpoint[0]),
      Math.max(north, endpoint[1]),
    ],
    { padding, duration: 0 },
  )
}

/** While extending, leave the large background lines in place and update only the new piece. */
export function useCourseMap(
  { mapRef, mapContainerRef, styleVersion, hasStyle, takeCamera }: EditorMap,
  current: CoursePoint[],
  preview: MeasuredCourse,
  selection: Selection | null,
  fixed?: FixedEnds,
  ride?: RideTool,
  /** The preview without the lines beside a point that is being dragged. */
  aroundMoving?: CoursePoint[][],
) {
  const { t } = useTranslation()
  const cancel = useRef<() => boolean>(null)
  const latest = useRef(selection)
  latest.current = selection
  const enabled = !!selection
  const extension = ride?.extension
  const recording = ride?.picked?.line ?? extension?.line
  const fit = ride?.mapRange
  const guide = recording ?? preview
  const anchor = guide.mapCoords[0][0]
  useEffect(() => {
    const map = mapRef.current
    if (!map || !styleVersion) return
    put(map, 'ride-background', recording ? line(recording.mapCoords) : { type: 'FeatureCollection', features: [] })
  }, [mapRef, styleVersion, recording])
  const lastRecording = useRef<MeasuredCourse | undefined>(undefined)
  const draft = recording ? undefined : preview
  const visit = extension?.visit
  const base = extension ? preview.coords[extension.side === 'start' ? 0 : preview.coords.length - 1] : undefined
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
    if (recording && visit && base) {
      frameVisit(map, container, recording, visit.at, base, previous === recording)
      return
    }
    const padding = openingPadding(container)
    const track = recording ?? draft!
    const [a, b] = fit && recording ? fit : [0, track.coords.length - 1]
    const bounds = boundsOfRange({ ...track, coords: track.mapCoords }, track.distancesM[a], track.distancesM[b])
    if (bounds) map.fitBounds(bounds, { padding, duration: 0 })
  }, [mapRef, mapContainerRef, hasStyle, takeCamera, recording, fit, draft, visit, base])
  useEffect(() => {
    const map = mapRef.current
    if (!map || !styleVersion) return
    put(map, 'course-current', line(unwrapSegmentLine(current, anchor)))
  }, [mapRef, styleVersion, current, anchor])

  useEffect(() => {
    const map = mapRef.current
    if (!map || !styleVersion) return
    const parts = (aroundMoving ?? [preview.coords])
      .filter(part => part.length > 1)
      .map(part => line(unwrapSegmentLine(part, anchor)))
    put(map, 'course-preview', parts.length === 1 ? parts[0] : { type: 'FeatureCollection', features: parts })
  }, [mapRef, styleVersion, preview, aroundMoving, anchor])

  const visits = extension?.visits
  useEffect(() => {
    const map = mapRef.current
    if (!map || !styleVersion) return
    put(map, 'ride-visits', {
      type: 'FeatureCollection',
      features:
        visits?.map(({ at }, i) => {
          const [x, y] = pointAtMetres(guide, at)
          return dot([lngNear(x, anchor), y], { label: String(i + 1) })
        }) ?? [],
    })
  }, [mapRef, styleVersion, guide, visits, anchor])

  useEffect(() => {
    const map = mapRef.current
    if (!map || !styleVersion) return
    const { start, end } = showExtension(map, preview, extension, anchor)
    const ends = [
      dot([lngNear(start[0], anchor), start[1]], { label: t('segmentEditor.checkpoint.startShort') }),
      dot([lngNear(end[0], anchor), end[1]], { label: t('segmentEditor.checkpoint.finishShort') }),
    ]
    // While an end itself is being dragged, its letter would stay behind.
    const features = ends.filter((_, i) => aroundMoving?.[i].length !== 0)
    put(map, 'course-ends', { type: 'FeatureCollection', features })
  }, [mapRef, styleVersion, preview, aroundMoving, t, extension, anchor])

  useEffect(() => {
    const map = mapRef.current
    if (!map || !styleVersion) return
    // A style replacement can start in an earlier effect of this very render.
    if (!map.getSource('course-preview')) return
    const features = markFeatures(guide, selection, anchor, fixed)
    if (extension) features.splice(extension.side === 'start' ? 1 : 0, 1)
    put(map, 'course-marks', { type: 'FeatureCollection', features })
    layers(map)
  }, [mapRef, styleVersion, selection, guide, anchor, fixed, extension])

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
