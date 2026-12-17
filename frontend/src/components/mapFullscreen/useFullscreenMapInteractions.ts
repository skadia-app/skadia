import { useRef, useCallback, type RefObject } from 'react'
import * as maplibregl from '@/lib/maplibre'
import type { StreamPoint } from '@/api/types'
import { buildTrackMapFitTarget } from '../activity/trackMapZoom'

export function useFullscreenMapInteractions(
  mapRef: RefObject<maplibregl.Map | null>,
  streams: StreamPoint[],
  coordinates: [number, number][],
) {
  const markerRef = useRef<maplibregl.Marker | null>(null)
  // ── Move hover marker on map ──────────────────────────────────────────────
  const moveMarker = useCallback(
    (index: number | null) => {
      const map = mapRef.current
      if (!map || coordinates.length < 2) return

      const point = index != null ? streams[index] : null
      const hasPos = point?.lat != null && point?.lng != null

      if (hasPos) {
        const lngLat: [number, number] = [point.lng!, point.lat!]
        if (!markerRef.current) {
          const el = document.createElement('div')
          el.style.cssText =
            'width:12px;height:12px;border-radius:50%;background:#fff;border:2px solid #f97316;box-shadow:0 0 4px rgba(0,0,0,0.3);'
          markerRef.current = new maplibregl.Marker({ element: el }).setLngLat(lngLat).addTo(map)
        } else {
          markerRef.current.setLngLat(lngLat)
        }
      } else if (markerRef.current) {
        markerRef.current.remove()
        markerRef.current = null
      }
    },
    [coordinates, streams],
  )

  // ── Highlight map segment on zoom ─────────────────────────────────────────
  // Note: line-color/opacity overrides removed — useMetricColoring is authoritative for track-line
  // paint properties. Brush only does fitBounds zoom to the selected segment.
  const highlightMapSegment = useCallback(
    (startIdx: number, endIdx: number) => {
      const map = mapRef.current
      if (!map) return

      const applyHighlight = () => {
        const segCoords = streams
          .slice(startIdx, endIdx + 1)
          .filter((s): s is StreamPoint & { lat: number; lng: number } => s.lat != null && s.lng != null)
          .map(s => [s.lng, s.lat] as [number, number])

        if (segCoords.length >= 2) {
          const bounds = new maplibregl.LngLatBounds()
          for (const c of segCoords) bounds.extend(c)
          map.fitBounds(bounds, { padding: 50, maxZoom: 18, duration: 600 })
        }
      }

      if (map.isStyleLoaded()) applyHighlight()
      else map.once('load', applyHighlight)
    },
    [streams],
  )

  const clearMapHighlight = useCallback(() => {
    const map = mapRef.current
    if (!map) return

    // Note: line-color/opacity overrides removed — useMetricColoring is authoritative.
    const apply = () => {
      const target = buildTrackMapFitTarget(streams, coordinates, null)
      if (!target) return

      const bounds = new maplibregl.LngLatBounds()
      for (const c of target.coordinates) bounds.extend(c)
      map.fitBounds(bounds, { padding: 60, maxZoom: target.maxZoom, duration: 600 })
    }

    if (map.isStyleLoaded()) apply()
    else map.once('load', apply)
  }, [coordinates])

  return { moveMarker, highlightMapSegment, clearMapHighlight }
}
