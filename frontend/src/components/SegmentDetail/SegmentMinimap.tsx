import { useEffect, useRef } from 'react'
import { useTranslation } from 'react-i18next'
import { segmentLine, unwrapSegmentLine } from '@/lib/segmentCourse'
import { applyMapStyle } from '@/lib/applyMapStyle'
import { circlePolygon, geometryCenter } from '@/lib/geoUtils'
import * as maplibregl from '@/lib/maplibre'
import { mapRequestTransform } from '@/lib/mapRequestTransform'
import { useBaseMapStyle } from '@/hooks/useBaseMapStyle'
import 'maplibre-gl/dist/maplibre-gl.css'
import type { Segment } from '@/api/segments'

interface SegmentMinimapProps {
  segment: Segment
  overlay?: { versionId: string; track: string; label: string }
  onHide: () => void
}

function courseGeometry(raw: string) {
  const line = segmentLine(raw)
  let geometry: GeoJSON.LineString | GeoJSON.MultiLineString
  if (line) {
    geometry = { type: 'LineString', coordinates: unwrapSegmentLine(line) }
  } else {
    try {
      geometry = JSON.parse(raw)
      if (geometry?.type !== 'MultiLineString' || !geometry.coordinates?.length) return
    } catch {
      return
    }
  }
  return geometry
}

/** Beside the chart the map is as high as the chart, but not lower than this. */
const HEIGHT_CLASS = 'h-48 sm:h-72 lg:h-auto lg:min-h-[350px]'

/** The map of a segment. It has no border, as it fills the place it is put in. */
export function SegmentMinimap({ segment, overlay, onHide }: SegmentMinimapProps) {
  const { t } = useTranslation()
  const previousTrack = overlay?.track
  const previousVersion = overlay?.versionId
  const legend = useRef<HTMLButtonElement>(null)
  useEffect(() => {
    if (previousVersion) legend.current?.focus()
  }, [previousVersion])
  const mapContainer = useRef<HTMLDivElement>(null)
  const mapRef = useRef<maplibregl.Map | null>(null)
  const previousLayer = useRef<ReturnType<typeof previousCourseLayer> | null>(null)
  const { style: resolvedStyle, styleKey: resolvedStyleKey } = useBaseMapStyle()
  const resolvedStyleRef = useRef(resolvedStyle)
  const resolvedStyleKeyRef = useRef(resolvedStyleKey)
  resolvedStyleRef.current = resolvedStyle
  resolvedStyleKeyRef.current = resolvedStyleKey
  const hasStyle = resolvedStyle !== null
  const appliedStyleKeyRef = useRef<string | null>(null)

  useEffect(() => {
    const initStyle = resolvedStyleRef.current
    if (!mapContainer.current || !segment.track_geojson || !initStyle) return
    appliedStyleKeyRef.current = resolvedStyleKeyRef.current

    const geometry = courseGeometry(segment.track_geojson)
    if (!geometry) return
    const coords = (geometry.type === 'LineString' ? geometry.coordinates : geometry.coordinates.flat()) as [
      number,
      number,
    ][]
    if (!coords.length) return
    const bounds = coords.reduce((b, c) => b.extend(c), new maplibregl.LngLatBounds(coords[0], coords[0]))

    const map = new maplibregl.Map({
      container: mapContainer.current,
      style: initStyle,
      bounds,
      fitBoundsOptions: { padding: 40 },
      interactive: true,
      transformRequest: mapRequestTransform,
    })
    mapRef.current = map
    const layer = previousCourseLayer(map, coords[0][0])
    previousLayer.current = layer

    const addSegmentOverlays = () => {
      const checkpoints = segment.course_kind === 'checkpoint_sequence'
      addCurrentCourse(map, geometry, checkpoints)
      layer.restore()
      if (checkpoints)
        addControls(
          map,
          checkpointControlFeatures(segment, {
            start: t('segmentDetail.controls.start'),
            finish: t('segmentDetail.controls.finish'),
          }),
        )
    }

    map.on('style.load', addSegmentOverlays)
    map.on('load', addSegmentOverlays)

    return () => {
      previousLayer.current = null
      map.remove()
      mapRef.current = null
    }
  }, [segment, hasStyle, t])

  useEffect(() => {
    previousLayer.current?.setTrack(previousTrack)
  }, [segment, previousTrack, hasStyle, t])

  useEffect(() => {
    applyMapStyle(mapRef.current, resolvedStyle, resolvedStyleKey, appliedStyleKeyRef)
  }, [resolvedStyle, resolvedStyleKey])

  if (!segment.track_geojson) {
    return (
      <div className={`flex items-center justify-center bg-neutral-100 dark:bg-neutral-800 lg:h-full ${HEIGHT_CLASS}`}>
        <span className="text-sm text-neutral-500 dark:text-neutral-400">{t('segmentDetail.minimap.noMapData')}</span>
      </div>
    )
  }

  return (
    <div id="segment-map" className="flex h-full min-w-0 flex-col">
      {overlay && (
        <div className="flex flex-wrap items-center justify-between gap-2 px-3 py-2 bg-white dark:bg-neutral-900 text-sm text-neutral-800 dark:text-neutral-100">
          <div className="min-w-0 space-y-1">
            <div className="flex items-center gap-2">
              <span aria-hidden className="w-6 shrink-0 border-t-[3px] border-[#FF6B35]" />
              {t('segmentsList.leaderboard.current')}
            </div>
            <div className="flex items-center gap-2" role="status" id="segment-course-period">
              <span
                aria-hidden
                className="w-6 shrink-0 border-t-[3px] border-dashed border-sky-700 dark:border-sky-300"
              />
              {overlay.label}
            </div>
          </div>
          <button
            type="button"
            ref={legend}
            onClick={onHide}
            aria-describedby="segment-course-period"
            className="min-h-11 cursor-pointer rounded-lg border border-neutral-300 dark:border-neutral-600 px-2 text-sm focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT hover:bg-neutral-100 dark:hover:bg-neutral-800"
          >
            {t('segmentDetail.versions.hideMapCourse')}
          </button>
        </div>
      )}
      <div ref={mapContainer} className={`w-full lg:flex-1 ${HEIGHT_CLASS}`} />
    </div>
  )
}

function addCurrentCourse(
  map: maplibregl.Map,
  geometry: GeoJSON.LineString | GeoJSON.MultiLineString,
  checkpoints: boolean,
) {
  if (!map.getSource('segment')) {
    map.addSource('segment', {
      type: 'geojson',
      data: { type: 'Feature', properties: {}, geometry },
    })
  }
  if (!map.getLayer('segment-line')) {
    map.addLayer({
      id: 'segment-line',
      type: 'line',
      source: 'segment',
      paint: {
        'line-color': checkpoints ? '#0F766E' : '#FF6B35',
        'line-width': checkpoints ? 2 : 3,
        ...(checkpoints ? { 'line-dasharray': [1.5, 2.5] } : {}),
      },
      layout: { 'line-cap': 'round', 'line-join': 'round' },
    })
  }
}

// Keep the selected line through style changes without moving the camera
// again when its layers are restored.
function previousCourseLayer(map: maplibregl.Map, anchor: number) {
  let points: [number, number][] | null = null
  let fitOnShow = false

  function restore() {
    if (!points) return
    addPreviousCourse(map, points)
    if (!fitOnShow) return
    fitOnShow = false
    const bounds = map.getBounds()
    // The camera may be on another world copy than the line.
    const nearby = unwrapSegmentLine(points, map.getCenter().lng)
    if (nearby.every(point => bounds.contains(point))) return
    for (const point of nearby) bounds.extend(point)
    map.fitBounds(bounds, { padding: 40, duration: 0 })
  }

  function setTrack(raw?: string) {
    if (points) removePreviousCourse(map)
    const line = segmentLine(raw)
    points = line ? unwrapSegmentLine(line, anchor) : null
    fitOnShow = Boolean(points)
    // If the style is still loading, its load handler will add both lines.
    if (points && map.getSource('segment')) restore()
  }
  return { setTrack, restore }
}

function removePreviousCourse(map: maplibregl.Map) {
  for (const id of ['previous-segment-line', 'previous-segment-outline']) {
    if (map.getLayer(id)) map.removeLayer(id)
  }
  if (map.getSource('previous-segment')) map.removeSource('previous-segment')
}

function addPreviousCourse(map: maplibregl.Map, previous: [number, number][]) {
  if (map.getSource('previous-segment')) return
  map.addSource('previous-segment', {
    type: 'geojson',
    data: { type: 'Feature', properties: {}, geometry: { type: 'LineString', coordinates: previous } },
  })
  // A contrasting casing keeps the dashes readable on light and dark tiles.
  for (const [id, color, width] of [
    ['outline', '#ffffff', 6],
    ['line', '#0369a1', 4],
  ] as const) {
    map.addLayer({
      id: 'previous-segment-' + id,
      type: 'line',
      source: 'previous-segment',
      paint: { 'line-color': color, 'line-width': width, 'line-dasharray': [12 / width, 8 / width] },
      layout: { 'line-join': 'round' },
    })
  }
}

function addControls(map: maplibregl.Map, controlFeatures: GeoJSON.Feature[]) {
  if (controlFeatures.length === 0) return
  if (!map.getSource('checkpoint-controls')) {
    map.addSource('checkpoint-controls', {
      type: 'geojson',
      data: { type: 'FeatureCollection', features: controlFeatures },
    })
  }
  if (!map.getLayer('checkpoint-control-areas')) {
    map.addLayer({
      id: 'checkpoint-control-areas',
      type: 'fill',
      source: 'checkpoint-controls',
      filter: ['==', ['get', 'kind'], 'area'],
      paint: { 'fill-color': '#0F766E', 'fill-opacity': 0.16 },
    })
  }
  if (!map.getLayer('checkpoint-control-area-outlines')) {
    map.addLayer({
      id: 'checkpoint-control-area-outlines',
      type: 'line',
      source: 'checkpoint-controls',
      filter: ['==', ['get', 'kind'], 'area'],
      paint: { 'line-color': '#0F766E', 'line-width': 1.5, 'line-opacity': 0.8 },
    })
  }
  if (!map.getLayer('checkpoint-control-points')) {
    map.addLayer({
      id: 'checkpoint-control-points',
      type: 'circle',
      source: 'checkpoint-controls',
      filter: ['==', ['get', 'kind'], 'point'],
      paint: {
        'circle-radius': 9,
        'circle-color': '#ffffff',
        'circle-stroke-width': 2,
        'circle-stroke-color': '#0F766E',
      },
    })
  }
  if (!map.getLayer('checkpoint-control-labels')) {
    map.addLayer({
      id: 'checkpoint-control-labels',
      type: 'symbol',
      source: 'checkpoint-controls',
      filter: ['==', ['get', 'kind'], 'point'],
      layout: {
        'text-field': ['get', 'label'],
        'text-font': ['Noto Sans Regular'],
        'text-size': 10,
        'text-allow-overlap': true,
      },
      paint: { 'text-color': '#0f172a' },
    })
  }
}

function checkpointControlFeatures(segment: Segment, labels: { start: string; finish: string }): GeoJSON.Feature[] {
  const controls = segment.controls ?? []
  return controls.flatMap((control, index): GeoJSON.Feature[] => {
    const geometry = control.geometry as GeoJSON.Geometry | undefined
    if (!geometry) return []
    const label =
      control.role === 'start' ? labels.start : control.role === 'finish' ? labels.finish : String(index + 1)
    const center = geometryCenter(geometry)
    const features: GeoJSON.Feature[] = []
    if (control.primitive === 'area') {
      if (control.geometry_shape === 'circle' && geometry.type === 'Point' && control.area_radius_m) {
        features.push({
          type: 'Feature',
          geometry: circlePolygon(geometry.coordinates as [number, number], control.area_radius_m).geometry,
          properties: { kind: 'area' },
        })
      } else if (geometry.type !== 'Point') {
        features.push({ type: 'Feature', geometry, properties: { kind: 'area' } })
      }
    }
    if (center) {
      features.push({
        type: 'Feature',
        geometry: { type: 'Point', coordinates: center },
        properties: { kind: 'point', label },
      })
    }
    return features
  })
}
