import { useRef, useCallback, useEffect, type RefObject } from 'react'
import * as maplibregl from '@/lib/maplibre'
import type { StreamPoint } from '@/api/types'
import { buildTrackMapFitTarget } from '../activity/trackMapZoom'

export function useFullscreenMapInteractions(
  mapRef: RefObject<maplibregl.Map | null>,
  streams: StreamPoint[],
  coordinates: [number, number][],
  applyCameraFit: (map: maplibregl.Map, runFit: (duration: number) => void) => void,
) {
  const markerRef = useRef<maplibregl.Marker | null>(null)
  const pendingFitRef = useRef<{ map: maplibregl.Map; cancel: () => void } | null>(null)
  const cancelPendingFit = useCallback(() => pendingFitRef.current?.cancel(), [])
  useEffect(() => cancelPendingFit, [cancelPendingFit])
  useEffect(() => {
    if (pendingFitRef.current?.map !== mapRef.current) cancelPendingFit()
  })

  const fitWhenReady = useCallback(
    (map: maplibregl.Map, applyFit: () => void) => {
      cancelPendingFit()
      if (map.isStyleLoaded()) {
        applyFit()
        return
      }
      let canceled = false
      const cancel = () => {
        canceled = true
        map.off('style.load', apply)
        map.off('load', apply)
        map.off('render', apply)
        map.off('remove', cancel)
        if (pendingFitRef.current?.cancel === cancel) pendingFitRef.current = null
      }
      const apply = () => {
        if (canceled) return
        if (mapRef.current !== map) {
          cancel()
          return
        }
        if (!map.isStyleLoaded()) return
        cancel()
        applyFit()
      }
      pendingFitRef.current = { map, cancel }
      // Sources can finish after style.load, including during later tile loads.
      // Observe rendering only while an explicit camera request is pending.
      map.on('style.load', apply)
      map.on('load', apply)
      map.on('render', apply)
      map.on('remove', cancel)
    },
    [mapRef, cancelPendingFit],
  )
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

  const fitCamera = useCallback(
    (map: maplibregl.Map, bounds: maplibregl.LngLatBounds, options: { padding: number; maxZoom: number }) => {
      const { clientWidth, clientHeight } = map.getCanvas()
      const { top = 0, bottom = 0, left = 0, right = 0 } = map.getPadding()
      if (clientWidth <= left + right + 2 * options.padding || clientHeight <= top + bottom + 2 * options.padding)
        return

      try {
        const camera = map.cameraForBounds(bounds, options)
        if (!camera || !Number.isFinite(camera.zoom)) return
      } catch (error) {
        // The native camera viewport can lag the CSS size. At zero available space
        // the fit can produce a NaN center instead of returning undefined.
        if (error instanceof Error && error.message === 'Invalid LngLat object: (NaN, NaN)') return
        throw error
      }

      applyCameraFit(map, duration => map.fitBounds(bounds, { ...options, duration }))
    },
    [applyCameraFit],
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
          fitCamera(map, bounds, { padding: 50, maxZoom: 18 })
        }
      }

      fitWhenReady(map, applyHighlight)
    },
    [streams, fitWhenReady, fitCamera],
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
      fitCamera(map, bounds, { padding: 60, maxZoom: target.maxZoom })
    }

    fitWhenReady(map, apply)
  }, [coordinates, streams, fitWhenReady, fitCamera])

  return { moveMarker, highlightMapSegment, clearMapHighlight }
}
