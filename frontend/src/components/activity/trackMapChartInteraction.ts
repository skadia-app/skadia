import { useEffect, type RefObject } from 'react'
import * as maplibregl from '@/lib/maplibre'
import type { StreamPoint } from '@/api/types'
import type { ZoomRange } from '@/components/ActivityCharts'
import { buildTrackMapFitTarget } from './trackMapZoom'

export function ensureChartHighlight(map: maplibregl.Map, sportColor: string) {
  if (!map.getSource('highlight')) {
    map.addSource('highlight', {
      type: 'geojson',
      data: { type: 'Feature', properties: {}, geometry: { type: 'LineString', coordinates: [] } },
    })
  }
  if (!map.getLayer('highlight-line')) {
    map.addLayer({
      id: 'highlight-line',
      type: 'line',
      source: 'highlight',
      layout: { 'line-join': 'round', 'line-cap': 'round', visibility: 'none' },
      paint: { 'line-color': sportColor, 'line-width': 4, 'line-opacity': 1 },
    })
  }
}

interface HoverInput {
  mapRef: RefObject<maplibregl.Map | null>
  markerRef: RefObject<maplibregl.Marker | null>
  hasTrack: boolean
  streams: StreamPoint[]
  hoverIndex: number | null
}

export function useTrackMapHover({ mapRef, markerRef, hasTrack, streams, hoverIndex }: HoverInput) {
  // Hover indices refer to the full stream, not the filtered coordinate array.
  useEffect(() => {
    const map = mapRef.current
    if (!map || !hasTrack) return

    const point = hoverIndex != null ? streams[hoverIndex] : null
    const hasPos = point?.lat != null && point?.lng != null

    if (hasPos) {
      const lngLat: [number, number] = [point.lng!, point.lat!]
      if (!markerRef.current) {
        const el = document.createElement('div')
        el.className = 'track-hover-marker'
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
  }, [hoverIndex, streams, hasTrack])
}

interface ZoomInput {
  mapRef: RefObject<maplibregl.Map | null>
  hasTrack: boolean
  mapLoaded: boolean
  streams: StreamPoint[]
  coordinates: [number, number][]
  sportColor: string
  zoomRange: ZoomRange | null
}

export function useTrackMapZoom({
  mapRef,
  hasTrack,
  mapLoaded,
  streams,
  coordinates,
  sportColor,
  zoomRange,
}: ZoomInput) {
  // Chart brush/wheel zoom drives the map viewport and visible selection overlay directly.
  useEffect(() => {
    const map = mapRef.current
    if (!map || !hasTrack) return
    let cancelled = false

    const apply = () => {
      if (cancelled) return
      if (!map.getLayer('track-line')) {
        map.once('load', apply)
        map.once('idle', apply)
        return
      }
      ensureChartHighlight(map, sportColor)

      const target = buildTrackMapFitTarget(streams, coordinates, zoomRange)

      const highlight = zoomRange ? target : null
      const highlightSource = map.getSource('highlight') as maplibregl.GeoJSONSource | undefined
      highlightSource?.setData({
        type: 'Feature',
        properties: {},
        geometry: { type: 'LineString', coordinates: highlight?.coordinates ?? [] },
      })
      if (map.getLayer('highlight-line')) {
        map.setLayoutProperty('highlight-line', 'visibility', highlight ? 'visible' : 'none')
      }

      if (!target) return

      const bounds = new maplibregl.LngLatBounds()
      for (const c of target.coordinates) bounds.extend(c)
      map.fitBounds(bounds, {
        padding: target.padding,
        maxZoom: target.maxZoom,
        duration: 600,
      })
    }

    apply()
    return () => {
      cancelled = true
      map.off('load', apply)
      map.off('idle', apply)
    }
    // NOTE: line-color and line-opacity are handled by useMetricColoring via the `inside` feature property.
  }, [zoomRange, mapLoaded]) // eslint-disable-line react-hooks/exhaustive-deps
}
