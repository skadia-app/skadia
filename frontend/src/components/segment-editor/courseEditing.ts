import { useCallback, useEffect, useRef, useState } from 'react'
import type { TFunction } from 'i18next'
import type { CheckpointControl } from '@/api/segments'
import type * as maplibregl from '@/lib/maplibre'
import { haversineM } from '@/lib/geoUtils'
import { attachClicks, useNoDoubleTapZoom } from '@/lib/mapClicks'
import type { SegmentEditorModalProps } from '../SegmentEditorModal'
import {
  buildCheckpointControlPreviewData,
  createCheckpointControlAtCoordinate,
  normalizeCheckpointControlOrder,
} from './checkpointGeometry'
import { EDIT_CASING_COLOR, EDIT_COLOR, EDIT_COLOR_ALTERNATE, EDIT_LABEL_COLOR } from './editorColors'
import { detectLapCrossings } from './TrackMode'
import type { TrackPoint } from './TrackModeBottomBar'
import type { useSegmentEditorMap } from './useSegmentEditorMap'

export type CheckpointInsertShape = 'point' | 'circle' | 'polygon'
type CourseMap = Pick<ReturnType<typeof useSegmentEditorMap>, 'mapRef' | 'hasStyle' | 'styleVersion'>
type LapOverlay = {
  layerId: string
  sourceId: string
  layer: NonNullable<ReturnType<maplibregl.Map['getLayer']>>
  source: NonNullable<ReturnType<maplibregl.Map['getSource']>>
}

export function useSegmentCourseState() {
  // ── Lap-mode state ────────────────────────────────────────────────────────
  const [lapCrossings, setLapCrossings] = useState<number[]>([])
  const detectedLaps = Math.max(0, lapCrossings.length - 1)
  const [checkpointControls, setCheckpointControls] = useState<CheckpointControl[]>([])
  const [checkpointInsertShape, setCheckpointInsertShape] = useState<CheckpointInsertShape>('point')
  const [checkpointInsertRadiusM, setCheckpointInsertRadiusM] = useState(30)
  const clearLaps = useCallback(() => setLapCrossings([]), [])
  const clearCheckpoints = useCallback(() => setCheckpointControls([]), [])

  return {
    lapCrossings,
    setLapCrossings,
    detectedLaps,
    clearLaps,
    checkpointControls,
    setCheckpointControls,
    checkpointInsertShape,
    setCheckpointInsertShape,
    checkpointInsertRadiusM,
    setCheckpointInsertRadiusM,
    clearCheckpoints,
  }
}

export function useSegmentCourseMap(
  mode: SegmentEditorModalProps['mode'],
  map: CourseMap,
  trackPoints: TrackPoint[],
  course: ReturnType<typeof useSegmentCourseState>,
  t: TFunction,
) {
  const { mapRef, hasStyle, styleVersion } = map
  const {
    lapCrossings,
    setLapCrossings,
    checkpointControls,
    setCheckpointControls,
    checkpointInsertShape,
    checkpointInsertRadiusM,
  } = course
  const lapOverlaysRef = useRef<{
    map: maplibregl.Map
    styleVersion: number
    overlays: LapOverlay[]
  } | null>(null)

  // ── Lap-mode: visualize detected crossings ────────────────────────────────
  useEffect(() => {
    const map = mapRef.current
    if (!map) return
    const previous = lapOverlaysRef.current
    const overlays: LapOverlay[] = []
    lapOverlaysRef.current = { map, styleVersion, overlays }

    // A replacement style may reuse our old IDs for its own layers or sources.
    if (previous?.map === map && previous.styleVersion === styleVersion) {
      for (const { layerId, layer } of previous.overlays) {
        if (map.getLayer(layerId) === layer) map.removeLayer(layerId)
      }
      if (previous.overlays.length > 0) {
        const referencedSources = new Set(
          map.getStyle()?.layers.flatMap(layer => ('source' in layer ? [layer.source] : [])),
        )
        for (const { sourceId, source } of previous.overlays) {
          if (map.getSource(sourceId) === source && !referencedSources.has(sourceId)) {
            map.removeSource(sourceId)
          }
        }
      }
    }
    if (mode !== 'lap' || styleVersion === 0) return

    // Add colored lap segments
    const colors = [EDIT_COLOR, EDIT_COLOR_ALTERNATE]
    for (let i = 1; i < lapCrossings.length; i++) {
      const start = lapCrossings[i - 1]
      const end = lapCrossings[i]
      const coords = trackPoints.slice(start, end + 1).map(p => [p.lng, p.lat])
      let sourceId = `lap-seg-${i}`
      let layerId = `lap-segment-${i}`
      for (let suffix = 1; map.getSource(sourceId) || map.getLayer(layerId); suffix++) {
        sourceId = `lap-seg-${i}-${suffix}`
        layerId = `lap-segment-${i}-${suffix}`
      }
      map.addSource(sourceId, {
        type: 'geojson',
        data: {
          type: 'Feature',
          properties: {},
          geometry: { type: 'LineString', coordinates: coords },
        } as GeoJSON.Feature,
      })
      const source = map.getSource(sourceId)
      if (!source) continue
      let installed = false
      try {
        map.addLayer({
          id: layerId,
          type: 'line',
          source: sourceId,
          paint: {
            'line-color': colors[(i - 1) % colors.length],
            'line-width': 4,
            'line-opacity': 0.9,
          },
        })
        const layer = map.getLayer(layerId)
        if (layer && 'source' in layer && layer.source === sourceId) {
          overlays.push({ layerId, sourceId, layer, source })
          installed = true
        }
      } finally {
        if (!installed && map.getSource(sourceId) === source) map.removeSource(sourceId)
      }
    }
  }, [mapRef, mode, lapCrossings, trackPoints, styleVersion])

  // ── Lap-mode: click to place finish line ─────────────────────────────────
  useEffect(() => {
    if (!hasStyle || mode !== 'lap' || lapCrossings.length > 0) return
    const map = mapRef.current
    if (!map) return
    const handler = (e: maplibregl.MapMouseEvent) => {
      // Find nearest track point to click
      const { lng, lat } = e.lngLat
      let bestIdx = 0
      let bestDist = Infinity
      for (let i = 0; i < trackPoints.length; i++) {
        const d = haversineM(trackPoints[i].lat, trackPoints[i].lng, lat, lng)
        if (d < bestDist) {
          bestDist = d
          bestIdx = i
        }
      }
      const crossings = detectLapCrossings(trackPoints, bestIdx)
      setLapCrossings(crossings)
    }
    map.on('click', handler)
    return () => {
      map.off('click', handler)
    }
  }, [hasStyle, mapRef, mode, lapCrossings.length, trackPoints, setLapCrossings])

  useNoDoubleTapZoom(mapRef, hasStyle && mode === 'checkpoint')

  useEffect(() => {
    if (!hasStyle || mode !== 'checkpoint') return
    const map = mapRef.current
    if (!map) return
    return attachClicks(map, e => {
      setCheckpointControls(prev => {
        const nextIndex = prev.length
        const role: 'start' | 'finish' = nextIndex === 0 ? 'start' : 'finish'
        const controls: CheckpointControl[] = normalizeCheckpointControlOrder(prev).map((control, idx, all) => ({
          ...control,
          role: idx === all.length - 1 ? ('checkpoint' as const) : control.role,
        }))
        const radius = Math.min(5000, Math.max(1, checkpointInsertRadiusM))
        controls.push(
          createCheckpointControlAtCoordinate([e.lngLat.lng, e.lngLat.lat], {
            sequenceIndex: nextIndex,
            role,
            shape: checkpointInsertShape,
            radiusM: radius,
          }),
        )
        return normalizeCheckpointControlOrder(controls)
      })
    }).detach
  }, [hasStyle, mapRef, mode, checkpointInsertRadiusM, checkpointInsertShape, setCheckpointControls])

  useEffect(() => {
    if (mode !== 'checkpoint') return
    const map = mapRef.current
    if (!map || styleVersion === 0) return
    const sourceID = 'checkpoint-controls'
    const lineID = 'checkpoint-display-line'
    const radiusID = 'checkpoint-control-radii'
    const circleID = 'checkpoint-control-circles'
    const labelID = 'checkpoint-control-labels'
    const data = buildCheckpointControlPreviewData(checkpointControls, {
      start: t('segmentEditor.checkpoint.startShort'),
      finish: t('segmentEditor.checkpoint.finishShort'),
    })
    if (!map.getSource(sourceID)) {
      map.addSource(sourceID, { type: 'geojson', data })
    } else {
      ;(map.getSource(sourceID) as maplibregl.GeoJSONSource).setData(data)
    }
    if (!map.getLayer(lineID)) {
      map.addLayer({
        id: lineID,
        type: 'line',
        source: sourceID,
        filter: ['==', ['get', 'kind'], 'connector'],
        paint: { 'line-color': '#525252', 'line-width': 2, 'line-dasharray': [2, 2], 'line-opacity': 0.65 },
      })
    }
    if (!map.getLayer(radiusID)) {
      map.addLayer({
        id: radiusID,
        type: 'fill',
        source: sourceID,
        filter: ['==', ['get', 'kind'], 'area'],
        paint: { 'fill-color': EDIT_COLOR, 'fill-opacity': 0.13 },
      })
    }
    if (!map.getLayer(circleID)) {
      map.addLayer({
        id: circleID,
        type: 'circle',
        source: sourceID,
        filter: ['==', ['get', 'kind'], 'control'],
        paint: {
          'circle-radius': 13,
          'circle-color': EDIT_CASING_COLOR,
          'circle-stroke-width': 2,
          'circle-stroke-color': EDIT_COLOR,
        },
      })
    }
    if (!map.getLayer(labelID)) {
      map.addLayer({
        id: labelID,
        type: 'symbol',
        source: sourceID,
        filter: ['==', ['get', 'kind'], 'control'],
        layout: {
          'text-field': ['get', 'label'],
          'text-font': ['Noto Sans Regular'],
          'text-size': 11,
        },
        paint: { 'text-color': EDIT_LABEL_COLOR },
      })
    }
  }, [mapRef, mode, checkpointControls, styleVersion, t])
}
