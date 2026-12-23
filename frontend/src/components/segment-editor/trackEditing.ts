import { useCallback, useEffect, useMemo, useState } from 'react'
import * as maplibregl from '@/lib/maplibre'
import { haversineM } from '@/lib/geoUtils'
import { moveRangeEnd } from '@/hooks/useRangeBrush'
import type { SegmentEditorModalProps } from '../SegmentEditorModal'
import { EDIT_COLOR } from './editorColors'
import { editLineLayers } from './editorLayers'
import type { TrackPoint } from './TrackModeBottomBar'
import type { useSegmentEditorMap } from './useSegmentEditorMap'

type TrackRange = [number, number]
type TrackMap = Pick<ReturnType<typeof useSegmentEditorMap>, 'mapRef' | 'hasStyle' | 'styleVersion'>

export function useSegmentTrackState(trackPoints: TrackPoint[]) {
  // ── Track-mode state ──────────────────────────────────────────────────────
  const [reversed, setReversed] = useState(false)
  const editedTrackPoints = useMemo(
    () => (reversed ? [...trackPoints].reverse() : trackPoints),
    [trackPoints, reversed],
  )

  // ── Hover-index: driven by TrackModeBottomBar chart hover ────────────────
  // Null = no hover; a number = index into editedTrackPoints.
  // The MapLibre hover-point layer reads this to place the circle marker.
  const [hoverIndex, setHoverIndex] = useState<number | null>(null)

  const initialRange = useMemo<[number, number]>(() => [0, Math.max(0, trackPoints.length - 1)], [trackPoints.length])
  const [range, setRange] = useState<[number, number]>(initialRange)
  // hasUserSelection: false = no highlighted sub-segment layer rendered (e.g. after Reset).
  // Becomes true on first map click-to-place or drag/brush interaction.
  const [hasUserSelection, setHasUserSelection] = useState(false)

  const selectRange = useCallback((next: TrackRange) => {
    setHasUserSelection(true)
    setRange(next)
  }, [])

  const handleRangeReset = useCallback(() => {
    setRange(initialRange)
    setHasUserSelection(false)
  }, [initialRange])

  /** Turns the track around and keeps the selected section. */
  const handleTrackReverse = useCallback(() => {
    setReversed(value => !value)
    setRange(([start, end]) => [initialRange[1] - end, initialRange[1] - start])
  }, [initialRange])

  /** Back to the whole track in its original direction. */
  const handleTrackReset = useCallback(() => {
    setReversed(false)
    handleRangeReset()
  }, [handleRangeReset])

  const changed = reversed || range[0] !== initialRange[0] || range[1] !== initialRange[1]

  return {
    editedTrackPoints,
    changed,
    range,
    setRange,
    hasUserSelection,
    setHasUserSelection,
    hoverIndex,
    setHoverIndex,
    selectRange,
    handleRangeReset,
    handleTrackReverse,
    handleTrackReset,
  }
}

export function useSegmentTrackMap(
  mode: SegmentEditorModalProps['mode'],
  map: TrackMap,
  track: ReturnType<typeof useSegmentTrackState>,
) {
  const { mapRef, hasStyle, styleVersion } = map
  const { editedTrackPoints, range, setRange, hasUserSelection, setHasUserSelection, hoverIndex } = track

  // ── Track-mode: segment preview layer ────────────────────────────────────
  useEffect(() => {
    const map = mapRef.current
    if (!map || mode !== 'track') return
    if (styleVersion === 0) return
    // No highlighted sub-segment when hasUserSelection is false (e.g. after Reset).
    if (!hasUserSelection) {
      const src = map.getSource('segment-preview') as maplibregl.GeoJSONSource | undefined
      if (src) {
        src.setData({ type: 'Feature', properties: {}, geometry: { type: 'LineString', coordinates: [] } })
      }
      return
    }
    const subset = editedTrackPoints.slice(range[0], range[1] + 1)
    if (subset.length < 2) return
    const coords = subset.map(p => [p.lng, p.lat])
    const geom: GeoJSON.Feature = {
      type: 'Feature',
      properties: {},
      geometry: { type: 'LineString', coordinates: coords },
    }
    const src = map.getSource('segment-preview') as maplibregl.GeoJSONSource | undefined
    if (src) {
      src.setData(geom)
    } else {
      map.addSource('segment-preview', { type: 'geojson', data: geom })
      // The arrows of the track also show the direction of the selected section.
      const arrows = map.getLayer('activity-track-arrows') ? 'activity-track-arrows' : undefined
      for (const layer of editLineLayers('segment-preview-line', 'segment-preview')) map.addLayer(layer, arrows)
    }
  }, [mapRef, mode, range, editedTrackPoints, hasUserSelection, styleVersion])

  // ── Track-mode: hover-point marker ───────────────────────────────────────
  // Syncs a MapLibre circle marker with the chart's hover position.
  // Source id: 'hover-point'  Layer id: 'hover-point-marker'
  // Only active when mode === 'track'; hidden when hoverIndex is null.
  useEffect(() => {
    const map = mapRef.current
    if (!map || mode !== 'track') return
    if (styleVersion === 0) return

    const emptyGeoJSON: GeoJSON.Feature = {
      type: 'Feature',
      properties: {},
      geometry: { type: 'Point', coordinates: [] },
    }

    const src = map.getSource('hover-point') as maplibregl.GeoJSONSource | undefined
    if (hoverIndex !== null && hoverIndex >= 0 && hoverIndex < editedTrackPoints.length) {
      const pt = editedTrackPoints[hoverIndex]
      const pointFeature: GeoJSON.Feature = {
        type: 'Feature',
        properties: {},
        geometry: { type: 'Point', coordinates: [pt.lng, pt.lat] },
      }
      if (src) {
        src.setData(pointFeature)
      } else {
        map.addSource('hover-point', { type: 'geojson', data: pointFeature })
        map.addLayer({
          id: 'hover-point-marker',
          type: 'circle',
          source: 'hover-point',
          paint: {
            'circle-radius': 8,
            'circle-color': EDIT_COLOR,
            'circle-stroke-color': '#ffffff',
            'circle-stroke-width': 2,
            'circle-opacity': 0.95,
          },
        })
      }
    } else {
      // No hover: hide the marker by emptying the source data (keeps layer registered)
      if (src) {
        src.setData(emptyGeoJSON)
      }
      // Source does not exist yet — nothing to do; it will be created on first hover
    }
  }, [mapRef, mode, hoverIndex, editedTrackPoints, styleVersion])

  // Click effects rerun when a delayed basemap allows map creation above.
  // ── Click-to-place: lat-corrected nearest-point (track) ──────────────────
  useEffect(() => {
    if (!hasStyle || mode !== 'track' || editedTrackPoints.length < 2) return
    const map = mapRef.current
    if (!map) return
    const handler = (e: maplibregl.MapMouseEvent) => {
      const { lng, lat } = e.lngLat
      const coslat = Math.cos((lat * Math.PI) / 180) ** 2
      let bestIdx = 0
      let bestDist = Infinity
      for (let i = 0; i < editedTrackPoints.length; i++) {
        const dLat = editedTrackPoints[i].lat - lat
        const dLng = editedTrackPoints[i].lng - lng
        const d = dLat * dLat + coslat * dLng * dLng
        if (d < bestDist) {
          bestDist = d
          bestIdx = i
        }
      }
      // Guard: don't hijack clicks that are far from the track (e.g. map panning).
      // Compute true metric distance to the best candidate point.
      const MAX_CLICK_DISTANCE_M = 200
      const bestPointDistM = haversineM(editedTrackPoints[bestIdx].lat, editedTrackPoints[bestIdx].lng, lat, lng)
      if (bestPointDistM > MAX_CLICK_DISTANCE_M) return
      setHasUserSelection(true)
      setRange(prev => {
        const distStart = Math.abs(bestIdx - prev[0])
        const distEnd = Math.abs(bestIdx - prev[1])
        // Move the start when both endpoints are equally close.
        return moveRangeEnd(prev, distStart <= distEnd ? 'start' : 'end', bestIdx, editedTrackPoints.length)
      })
    }
    map.on('click', handler)
    return () => {
      map.off('click', handler)
    }
  }, [hasStyle, mapRef, mode, editedTrackPoints, setHasUserSelection, setRange])

  // ── Track-mode: commit range → fitBounds ─────────────────────────────────
  const commitRangeToMap = useCallback(
    (r: [number, number]) => {
      const map = mapRef.current
      if (!map || mode !== 'track') return
      if (editedTrackPoints.length === 0) return
      const subset = editedTrackPoints.slice(r[0], r[1] + 1)
      const bounds = new maplibregl.LngLatBounds()
      subset.forEach(p => bounds.extend([p.lng, p.lat]))
      map.fitBounds(bounds, { padding: 40, duration: 300 })
    },
    [mapRef, mode, editedTrackPoints],
  )

  return { commitRangeToMap }
}
