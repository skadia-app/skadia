import { useEffect, useRef } from 'react'
import { useTranslation } from 'react-i18next'
import * as maplibregl from '@/lib/maplibre'
import { mapRequestTransform } from '@/lib/mapRequestTransform'
import 'maplibre-gl/dist/maplibre-gl.css'
import { useBaseMapStyle } from '@/hooks/useBaseMapStyle'

interface MapPreviewProps {
  geojsonTrack: string | null | undefined
  /**
   * CSS height string for the map container.
   * Default '200px' suits inline-editor contexts (track/draw mode).
   * Pass '160px' for compact modal contexts (SegmentEditModal).
   */
  height?: string
  className?: string
}

export function MapPreview({ geojsonTrack, height = '200px', className }: MapPreviewProps) {
  const { t } = useTranslation()
  const containerRef = useRef<HTMLDivElement>(null)
  const mapRef = useRef<maplibregl.Map | null>(null)

  const { style: mapStyle, styleKey } = useBaseMapStyle()
  const mapStyleRef = useRef(mapStyle)
  const styleKeyRef = useRef(styleKey)
  mapStyleRef.current = mapStyle
  styleKeyRef.current = styleKey
  const hasStyle = mapStyle !== null
  const appliedStyleKeyRef = useRef<string | null>(null)

  useEffect(() => {
    const initStyle = mapStyleRef.current
    if (!containerRef.current || !geojsonTrack || !initStyle) return
    appliedStyleKeyRef.current = styleKeyRef.current

    // Accept both a bare LineString Geometry (what the backend returns via
    // ST_AsGeoJSON) and a wrapped Feature<LineString>.
    let parsed: GeoJSON.Feature<GeoJSON.LineString> | GeoJSON.LineString
    try {
      parsed = typeof geojsonTrack === 'string' ? JSON.parse(geojsonTrack) : (geojsonTrack as any)
    } catch (e) {
      console.warn('MapPreview: invalid GeoJSON', e)
      return
    }

    const lineString: GeoJSON.LineString =
      parsed.type === 'Feature' ? (parsed.geometry as GeoJSON.LineString) : (parsed as GeoJSON.LineString)
    const coords = lineString?.coordinates ?? []
    const geojson: GeoJSON.Feature<GeoJSON.LineString> = {
      type: 'Feature',
      properties: {},
      geometry: lineString,
    }

    const map = new maplibregl.Map({
      container: containerRef.current,
      style: initStyle,
      center: (coords[0] as [number, number]) ?? [11, 47],
      zoom: coords.length < 2 ? 14 : 10,
      interactive: true,
      attributionControl: { compact: true },
      transformRequest: mapRequestTransform,
    })
    mapRef.current = map

    let fitDone = false
    const addTrackLayers = () => {
      if (!map.getSource('track')) {
        map.addSource('track', { type: 'geojson', data: geojson })
      }
      // White casing underneath for contrast against busy topo tiles.
      if (!map.getLayer('track-line-casing')) {
        map.addLayer({
          id: 'track-line-casing',
          type: 'line',
          source: 'track',
          layout: { 'line-join': 'round', 'line-cap': 'round' },
          paint: { 'line-color': '#ffffff', 'line-width': 7, 'line-opacity': 0.95 },
        })
      }
      if (!map.getLayer('track-line')) {
        map.addLayer({
          id: 'track-line',
          type: 'line',
          source: 'track',
          layout: { 'line-join': 'round', 'line-cap': 'round' },
          paint: { 'line-color': '#F97316', 'line-width': 4, 'line-opacity': 1.0 },
        })
      }

      if (!fitDone && coords.length >= 2) {
        const bounds = new maplibregl.LngLatBounds(coords[0] as [number, number], coords[0] as [number, number])
        coords.forEach(c => bounds.extend(c as [number, number]))
        map.fitBounds(bounds, { padding: 20, animate: false })
        fitDone = true
      }
    }

    map.on('style.load', addTrackLayers)
    map.on('load', addTrackLayers)

    return () => {
      if (mapRef.current) {
        mapRef.current.remove()
        mapRef.current = null
      }
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [geojsonTrack, hasStyle])

  useEffect(() => {
    const map = mapRef.current
    if (!map || !mapStyle || !styleKey || appliedStyleKeyRef.current === styleKey) return
    appliedStyleKeyRef.current = styleKey
    map.setStyle(mapStyle)
  }, [mapStyle, styleKey])

  if (!geojsonTrack) {
    return (
      <div
        className={`flex items-center justify-center bg-neutral-100 dark:bg-neutral-800 text-neutral-500 text-sm rounded-lg ${className}`}
        style={{ height }}
      >
        {t('segmentEditor.mapPreviewUnavailable')}
      </div>
    )
  }

  return (
    <div
      ref={containerRef}
      style={{ height, width: '100%' }}
      className={`rounded-lg overflow-hidden border border-neutral-200 dark:border-neutral-700 ${className}`}
    />
  )
}
