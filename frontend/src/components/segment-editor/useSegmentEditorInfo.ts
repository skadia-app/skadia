import { useMemo } from 'react'
import { haversineM } from '@/lib/geoUtils'
import type { SegmentEditorModalProps } from '../SegmentEditorModal'
import type { TrackPoint } from './TrackModeBottomBar'

export function useSegmentEditorInfo(
  mode: SegmentEditorModalProps['mode'],
  editedTrackPoints: TrackPoint[],
  range: [number, number],
  drawnCoords: [number, number][],
) {
  // ── Live-Info for sub-range ───────────────────────────────────────────────
  return useMemo(() => {
    if (mode === 'track') {
      const subset = editedTrackPoints.slice(range[0], range[1] + 1)
      let dist = 0,
        gain = 0,
        loss = 0
      for (let i = 1; i < subset.length; i++) {
        const a = subset[i - 1]
        const b = subset[i]
        dist += haversineM(a.lat, a.lng, b.lat, b.lng) / 1000
        if (a.elevation != null && b.elevation != null) {
          const dh = b.elevation - a.elevation
          if (dh > 0) gain += dh
          else loss += -dh
        }
      }
      return { distanceKm: dist, gainM: gain, lossM: loss }
    }
    if (mode === 'draw' && drawnCoords.length >= 2) {
      let dist = 0
      for (let i = 1; i < drawnCoords.length; i++) {
        const [lng1, lat1] = drawnCoords[i - 1]
        const [lng2, lat2] = drawnCoords[i]
        dist += haversineM(lat1, lng1, lat2, lng2) / 1000
      }
      return { distanceKm: dist, gainM: 0, lossM: 0 }
    }
    return null
  }, [mode, editedTrackPoints, range, drawnCoords])
}
