import { useCallback, useEffect, useState } from 'react'
import type { TFunction } from 'i18next'
import type { CheckpointControl } from '@/api/segments'
import type * as maplibregl from '@/lib/maplibre'
import { attachClicks, useNoDoubleTapZoom } from '@/lib/mapClicks'
import type { SegmentEditorModalProps } from '../SegmentEditorModal'
import {
  buildCheckpointControlPreviewData,
  createCheckpointControlAtCoordinate,
  normalizeCheckpointControlOrder,
} from './checkpointGeometry'
import { EDIT_COLOR } from './editorColors'
import { editPointLayers } from './editorLayers'
import type { useSegmentEditorMap } from './useSegmentEditorMap'

export type CheckpointInsertShape = 'point' | 'circle' | 'polygon'
type CourseMap = Pick<ReturnType<typeof useSegmentEditorMap>, 'mapRef' | 'hasStyle' | 'styleVersion'>

export function useSegmentCourseState() {
  const [checkpointControls, setCheckpointControls] = useState<CheckpointControl[]>([])
  const [checkpointInsertShape, setCheckpointInsertShape] = useState<CheckpointInsertShape>('point')
  const [checkpointInsertRadiusM, setCheckpointInsertRadiusM] = useState(30)
  const clearCheckpoints = useCallback(() => setCheckpointControls([]), [])

  return {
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
  course: ReturnType<typeof useSegmentCourseState>,
  t: TFunction,
) {
  const { mapRef, hasStyle, styleVersion } = map
  const { checkpointControls, setCheckpointControls, checkpointInsertShape, checkpointInsertRadiusM } = course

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
      for (const layer of editPointLayers(circleID, labelID, sourceID)) {
        map.addLayer({ ...layer, filter: ['==', ['get', 'kind'], 'control'] })
      }
    }
  }, [mapRef, mode, checkpointControls, styleVersion, t])
}
