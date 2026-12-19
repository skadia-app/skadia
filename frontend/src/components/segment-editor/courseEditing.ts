import { useCallback, useEffect, useRef, useState } from 'react'
import type { TFunction } from 'i18next'
import type { CheckpointControl } from '@/api/segments'
import type * as maplibregl from '@/lib/maplibre'
import { haversineM } from '@/lib/geoUtils'
import type { SegmentEditorModalProps } from '../SegmentEditorModal'
import {
  buildCheckpointControlPreviewData,
  createCheckpointControlAtCoordinate,
  normalizeCheckpointControlOrder,
} from './checkpointGeometry'
import { detectLapCrossings } from './TrackMode'
import type { TrackPoint } from './TrackModeBottomBar'
import type { useSegmentEditorMap } from './useSegmentEditorMap'

export type CheckpointInsertShape = 'point' | 'circle' | 'polygon'
type CourseMap = Pick<ReturnType<typeof useSegmentEditorMap>, 'mapRef' | 'hasStyle' | 'styleVersion'>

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
  // Track the number of sources from the previous render so cleanup is exact.
  const prevLapSegCountRef = useRef(0)

  // ── Lap-mode: visualize detected crossings ────────────────────────────────
  useEffect(() => {
    const map = mapRef.current
    if (!map || mode !== 'lap' || lapCrossings.length < 2) return
    if (styleVersion === 0) return

    // Remove old lap layers (only up to the count added in the previous render).
    const existingLayers = map.getStyle()?.layers ?? []
    existingLayers.forEach(l => {
      if (l.id.startsWith('lap-segment-')) map.removeLayer(l.id)
    })
    // prevLapSegCountRef tracks how many lap-seg-{i} sources were registered
    // previously (indices 1..prevCount), avoiding an arbitrary upper-bound magic number.
    for (let i = 1; i <= prevLapSegCountRef.current; i++) {
      if (map.getSource(`lap-seg-${i}`)) map.removeSource(`lap-seg-${i}`)
    }

    // Add colored lap segments
    const colors = ['#f97316', '#f59e0b']
    for (let i = 1; i < lapCrossings.length; i++) {
      const start = lapCrossings[i - 1]
      const end = lapCrossings[i]
      const coords = trackPoints.slice(start, end + 1).map(p => [p.lng, p.lat])
      const srcId = `lap-seg-${i}`
      map.addSource(srcId, {
        type: 'geojson',
        data: {
          type: 'Feature',
          properties: {},
          geometry: { type: 'LineString', coordinates: coords },
        } as GeoJSON.Feature,
      })
      map.addLayer({
        id: `lap-segment-${i}`,
        type: 'line',
        source: srcId,
        paint: {
          'line-color': colors[(i - 1) % colors.length],
          'line-width': 4,
          'line-opacity': 0.9,
        },
      })
    }
    // Record how many sources were added so cleanup is exact on the next render.
    prevLapSegCountRef.current = lapCrossings.length - 1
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

  useEffect(() => {
    if (!hasStyle || mode !== 'checkpoint') return
    const map = mapRef.current
    if (!map) return
    const handler = (e: maplibregl.MapMouseEvent) => {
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
    }
    map.on('click', handler)
    return () => {
      map.off('click', handler)
    }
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
      start: t('segmentDetail.controls.start'),
      finish: t('segmentDetail.controls.finish'),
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
        paint: { 'fill-color': '#f97316', 'fill-opacity': 0.13 },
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
          'circle-color': '#ffffff',
          'circle-stroke-width': 2,
          'circle-stroke-color': '#f97316',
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
        paint: { 'text-color': '#111827' },
      })
    }
  }, [mapRef, mode, checkpointControls, styleVersion, t])
}
