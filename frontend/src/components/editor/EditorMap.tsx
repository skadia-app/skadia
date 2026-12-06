import { useRef, useEffect, useState } from 'react'
import * as maplibregl from '@/lib/maplibre'
import { mapRequestTransform } from '@/lib/mapRequestTransform'
import { useBaseMapStyle } from '@/hooks/useBaseMapStyle'
import 'maplibre-gl/dist/maplibre-gl.css'

type EditorMapMode = 'trim' | 'split'

interface EditorMapProps {
  trackGeoJSON: GeoJSON.LineString
  outlierPoints?: { lat: number; lng: number; time: string }[]
  trimStart?: number // Index in track coordinates
  trimEnd?: number
  /** Index of split point in track coordinates (split mode) */
  splitIndex?: number
  /** Current mode controls which visualization is shown */
  mode?: EditorMapMode
  onTrackClick?: (index: number, time: string) => void
  className?: string
}

export function EditorMap({
  trackGeoJSON,
  outlierPoints,
  trimStart,
  trimEnd,
  splitIndex,
  mode = 'trim',
  onTrackClick,
  className,
}: EditorMapProps) {
  const mapRef = useRef<maplibregl.Map | null>(null)
  const containerRef = useRef<HTMLDivElement>(null)
  const [styleVersion, setStyleVersion] = useState(0)
  const { style: resolvedStyle, styleKey: resolvedStyleKey } = useBaseMapStyle()
  const resolvedStyleRef = useRef(resolvedStyle)
  const resolvedStyleKeyRef = useRef(resolvedStyleKey)
  resolvedStyleRef.current = resolvedStyle
  resolvedStyleKeyRef.current = resolvedStyleKey
  const hasStyle = resolvedStyle !== null
  const appliedStyleKeyRef = useRef<string | null>(null)
  // Keep stable refs for callbacks to avoid re-creating the map
  const onTrackClickRef = useRef(onTrackClick)
  onTrackClickRef.current = onTrackClick
  const trackRef = useRef(trackGeoJSON)
  trackRef.current = trackGeoJSON

  // Create map once style is resolved
  useEffect(() => {
    const initStyle = resolvedStyleRef.current
    if (!containerRef.current || !initStyle) return
    if (trackGeoJSON.coordinates.length < 2) return
    appliedStyleKeyRef.current = resolvedStyleKeyRef.current

    const bounds = getBounds(trackGeoJSON.coordinates)

    const map = new maplibregl.Map({
      container: containerRef.current,
      style: initStyle,
      bounds: bounds as maplibregl.LngLatBoundsLike,
      fitBoundsOptions: { padding: 40 },
      transformRequest: mapRequestTransform,
    })

    map.addControl(new maplibregl.NavigationControl(), 'top-right')

    let clickHandlersBound = false
    const addEditorOverlays = () => {
      // Full track (grey, thin)
      if (!map.getSource('track-full')) {
        map.addSource('track-full', {
          type: 'geojson',
          data: { type: 'Feature', geometry: trackRef.current, properties: {} },
        })
      }
      if (!map.getLayer('track-full-line')) {
        map.addLayer({
          id: 'track-full-line',
          type: 'line',
          source: 'track-full',
          paint: { 'line-color': '#6b7280', 'line-width': 2, 'line-opacity': 0.4 },
        })
      }

      // Active segment after trim (blue, thick)
      const activeCoords = trackRef.current.coordinates.slice(
        trimStart ?? 0,
        (trimEnd ?? trackRef.current.coordinates.length - 1) + 1,
      )
      if (!map.getSource('track-active')) {
        map.addSource('track-active', {
          type: 'geojson',
          data: {
            type: 'Feature',
            geometry: { type: 'LineString', coordinates: activeCoords },
            properties: {},
          },
        })
      }
      if (!map.getLayer('track-active-line')) {
        map.addLayer({
          id: 'track-active-line',
          type: 'line',
          source: 'track-active',
          paint: { 'line-color': '#3b82f6', 'line-width': 3 },
        })
      }

      // Start/End marker sources
      if (!map.getSource('trim-markers')) {
        map.addSource('trim-markers', {
          type: 'geojson',
          data: { type: 'FeatureCollection', features: [] },
        })
      }
      if (!map.getLayer('trim-marker-start')) {
        map.addLayer({
          id: 'trim-marker-start',
          type: 'circle',
          source: 'trim-markers',
          filter: ['==', ['get', 'role'], 'start'],
          paint: {
            'circle-radius': 7,
            'circle-color': '#22c55e',
            'circle-stroke-width': 2,
            'circle-stroke-color': '#fff',
          },
        })
      }
      if (!map.getLayer('trim-marker-end')) {
        map.addLayer({
          id: 'trim-marker-end',
          type: 'circle',
          source: 'trim-markers',
          filter: ['==', ['get', 'role'], 'end'],
          paint: {
            'circle-radius': 7,
            'circle-color': '#ef4444',
            'circle-stroke-width': 2,
            'circle-stroke-color': '#fff',
          },
        })
      }

      // Split-point marker source
      if (!map.getSource('split-marker')) {
        map.addSource('split-marker', {
          type: 'geojson',
          data: { type: 'FeatureCollection', features: [] },
        })
      }
      if (!map.getLayer('split-marker-point')) {
        map.addLayer({
          id: 'split-marker-point',
          type: 'circle',
          source: 'split-marker',
          paint: {
            'circle-radius': 9,
            'circle-color': '#f59e0b',
            'circle-stroke-width': 2.5,
            'circle-stroke-color': '#fff',
          },
        })
      }
      if (!map.getLayer('split-marker-label')) {
        map.addLayer({
          id: 'split-marker-label',
          type: 'symbol',
          source: 'split-marker',
          layout: {
            'text-field': '\u2702',
            'text-font': ['Noto Sans Regular'],
            'text-size': 14,
            'text-offset': [0, -1.4],
            'text-allow-overlap': true,
          },
        })
      }

      // GPS outlier source
      if (!map.getSource('outliers')) {
        map.addSource('outliers', {
          type: 'geojson',
          data: { type: 'FeatureCollection', features: [] },
        })
      }
      if (!map.getLayer('outlier-points')) {
        map.addLayer({
          id: 'outlier-points',
          type: 'circle',
          source: 'outliers',
          paint: {
            'circle-radius': 6,
            'circle-color': '#f97316',
            'circle-stroke-width': 2,
            'circle-stroke-color': '#fff',
          },
        })
      }

      if (!clickHandlersBound) {
        clickHandlersBound = true
        map.on('click', 'track-full-line', e => {
          if (!e.lngLat) return
          const clickedCoord = [e.lngLat.lng, e.lngLat.lat]
          const nearest = findNearestIndex(trackRef.current.coordinates, clickedCoord)
          onTrackClickRef.current?.(nearest.index, '')
        })
        map.on('click', 'track-active-line', e => {
          if (!e.lngLat) return
          const clickedCoord = [e.lngLat.lng, e.lngLat.lat]
          const nearest = findNearestIndex(trackRef.current.coordinates, clickedCoord)
          onTrackClickRef.current?.(nearest.index, '')
        })
      }

      map.getCanvas().style.cursor = 'crosshair'
      setStyleVersion(v => v + 1)
    }

    map.on('style.load', addEditorOverlays)
    map.on('load', addEditorOverlays)

    mapRef.current = map
    return () => {
      map.remove()
      mapRef.current = null
    }
    // Only recreate map if the track itself changes (different activity) or style first resolves
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [trackGeoJSON, hasStyle])

  useEffect(() => {
    const map = mapRef.current
    if (!map || !resolvedStyle || !resolvedStyleKey || appliedStyleKeyRef.current === resolvedStyleKey) return
    appliedStyleKeyRef.current = resolvedStyleKey
    map.setStyle(resolvedStyle)
  }, [resolvedStyle, resolvedStyleKey])

  // Update trim / split region without recreating map
  useEffect(() => {
    const map = mapRef.current
    if (!map || styleVersion === 0) return

    const coords = trackGeoJSON.coordinates

    if (mode === 'trim') {
      // Show trimmed region: full track gray, active region blue
      const start = trimStart ?? 0
      const end = (trimEnd ?? coords.length - 1) + 1
      const activeCoords = coords.slice(start, end)

      const activeSource = map.getSource('track-active') as maplibregl.GeoJSONSource | undefined
      activeSource?.setData({
        type: 'Feature',
        geometry: { type: 'LineString', coordinates: activeCoords.length >= 2 ? activeCoords : coords },
        properties: {},
      })

      // Trim-Marker aktualisieren
      const markerSource = map.getSource('trim-markers') as maplibregl.GeoJSONSource | undefined
      const features: GeoJSON.Feature[] = []
      if (coords[start]) {
        features.push({
          type: 'Feature',
          geometry: { type: 'Point', coordinates: coords[start] },
          properties: { role: 'start' },
        })
      }
      const endIdx = end - 1
      if (coords[endIdx]) {
        features.push({
          type: 'Feature',
          geometry: { type: 'Point', coordinates: coords[endIdx] },
          properties: { role: 'end' },
        })
      }
      markerSource?.setData({ type: 'FeatureCollection', features })

      // Hide split marker
      const splitSource = map.getSource('split-marker') as maplibregl.GeoJSONSource | undefined
      splitSource?.setData({ type: 'FeatureCollection', features: [] })
    } else {
      // Split mode: show full track as active, show split marker
      const activeSource = map.getSource('track-active') as maplibregl.GeoJSONSource | undefined
      activeSource?.setData({
        type: 'Feature',
        geometry: { type: 'LineString', coordinates: coords },
        properties: {},
      })

      // Hide trim markers
      const markerSource = map.getSource('trim-markers') as maplibregl.GeoJSONSource | undefined
      markerSource?.setData({ type: 'FeatureCollection', features: [] })

      // Show split marker
      const splitSource = map.getSource('split-marker') as maplibregl.GeoJSONSource | undefined
      const idx = splitIndex ?? 0
      if (idx > 0 && idx < coords.length && coords[idx]) {
        splitSource?.setData({
          type: 'FeatureCollection',
          features: [
            {
              type: 'Feature',
              geometry: { type: 'Point', coordinates: coords[idx] },
              properties: {},
            },
          ],
        })
      } else {
        splitSource?.setData({ type: 'FeatureCollection', features: [] })
      }
    }
  }, [trimStart, trimEnd, splitIndex, trackGeoJSON, mode, styleVersion])

  // Update outlier points
  useEffect(() => {
    const map = mapRef.current
    if (!map || styleVersion === 0) return

    const source = map.getSource('outliers') as maplibregl.GeoJSONSource | undefined
    source?.setData({
      type: 'FeatureCollection',
      features: (outlierPoints ?? []).map(p => ({
        type: 'Feature' as const,
        geometry: { type: 'Point' as const, coordinates: [p.lng, p.lat] },
        properties: { time: p.time },
      })),
    })
  }, [outlierPoints, styleVersion])

  return <div ref={containerRef} className={className ?? 'h-64 rounded-lg overflow-hidden'} />
}

function getBounds(coords: number[][]): [[number, number], [number, number]] {
  let minLng = Infinity,
    maxLng = -Infinity,
    minLat = Infinity,
    maxLat = -Infinity
  for (const [lng, lat] of coords) {
    if (lng < minLng) minLng = lng
    if (lng > maxLng) maxLng = lng
    if (lat < minLat) minLat = lat
    if (lat > maxLat) maxLat = lat
  }
  return [
    [minLng, minLat],
    [maxLng, maxLat],
  ]
}

function findNearestIndex(coords: number[][], target: number[]) {
  let bestIdx = 0,
    bestDist = Infinity
  for (let i = 0; i < coords.length; i++) {
    const d = (coords[i][0] - target[0]) ** 2 + (coords[i][1] - target[1]) ** 2
    if (d < bestDist) {
      bestDist = d
      bestIdx = i
    }
  }
  return { index: bestIdx, distance: Math.sqrt(bestDist) }
}
