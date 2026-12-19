import { useRef, useEffect } from 'react'
import { mapRequestTransform } from '@/lib/mapRequestTransform'
import { useBaseMapStyle } from '@/hooks/useBaseMapStyle'
import * as maplibregl from '@/lib/maplibre'
import 'maplibre-gl/dist/maplibre-gl.css'

export function LocationPinMiniMap({
  lat,
  lng,
  onCoordinatesChange,
}: {
  lat: number | null
  lng: number | null
  onCoordinatesChange: (lat: number, lng: number) => void
}) {
  const mapContainerRef = useRef<HTMLDivElement>(null)
  const mapRef = useRef<maplibregl.Map | null>(null)
  const markerRef = useRef<maplibregl.Marker | null>(null)
  const coordinatesRef = useRef({ lat, lng })
  coordinatesRef.current = { lat, lng }
  const { style: resolvedStyle, styleKey: resolvedStyleKey } = useBaseMapStyle()
  const resolvedStyleRef = useRef(resolvedStyle)
  const resolvedStyleKeyRef = useRef(resolvedStyleKey)
  resolvedStyleRef.current = resolvedStyle
  resolvedStyleKeyRef.current = resolvedStyleKey
  const hasStyle = resolvedStyle !== null
  const appliedStyleKeyRef = useRef<string | null>(null)

  useEffect(() => {
    const container = mapContainerRef.current
    const initStyle = resolvedStyleRef.current
    if (!container || !initStyle) return
    appliedStyleKeyRef.current = resolvedStyleKeyRef.current

    const map = new maplibregl.Map({
      container,
      style: initStyle,
      center: [lng ?? 10.0, lat ?? 51.0],
      zoom: lat != null ? 11 : 5,
      attributionControl: { compact: true },
      transformRequest: mapRequestTransform,
    })
    mapRef.current = map

    map.on('load', () => {
      if (mapRef.current !== map) return
      const { lat: currentLat, lng: currentLng } = coordinatesRef.current
      const marker = new maplibregl.Marker({ color: '#f97316', draggable: true })
        .setLngLat([currentLng ?? 10.0, currentLat ?? 51.0])
        .addTo(map)
      markerRef.current = marker
      if (currentLat != null && currentLng != null && !map.getBounds().contains([currentLng, currentLat])) {
        map.flyTo({ center: [currentLng, currentLat], zoom: 11 })
      }

      marker.on('dragend', () => {
        if (mapRef.current !== map) return
        const { lat: newLat, lng: newLng } = marker.getLngLat()
        onCoordinatesChange(newLat, newLng)
      })

      map.on('click', e => {
        if (mapRef.current !== map) return
        const { lat: newLat, lng: newLng } = e.lngLat
        marker.setLngLat([newLng, newLat])
        onCoordinatesChange(newLat, newLng)
      })
    })

    return () => {
      mapRef.current = null
      markerRef.current = null
      map.remove()
    }
  }, [hasStyle]) // eslint-disable-line react-hooks/exhaustive-deps

  useEffect(() => {
    const map = mapRef.current
    if (!map || !resolvedStyle || !resolvedStyleKey || appliedStyleKeyRef.current === resolvedStyleKey) return
    appliedStyleKeyRef.current = resolvedStyleKey
    map.setStyle(resolvedStyle)
  }, [resolvedStyle, resolvedStyleKey])

  // Sync marker when lat/lng changes externally (e.g., user types in inputs)
  useEffect(() => {
    const map = mapRef.current
    const marker = markerRef.current
    if (!map || !marker || lat == null || lng == null) return
    marker.setLngLat([lng, lat])
    if (!map.getBounds().contains([lng, lat])) {
      map.flyTo({ center: [lng, lat], zoom: 11 })
    }
  }, [lat, lng])

  return (
    <div
      ref={mapContainerRef}
      className="w-full rounded-lg overflow-hidden border border-neutral-200 dark:border-neutral-700"
      style={{ height: 400 }}
    />
  )
}
