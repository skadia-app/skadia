import { useEffect, useState } from 'react'
import * as maplibregl from '@/lib/maplibre'
import { SUGGESTION_COLORS } from '@/components/route-planner/RouteComparisonPanel'
import type { RouteSuggestion } from '@/api/routes'
import { pickMaxZoomForBounds } from '@/lib/geoUtils'
import type { MapRef } from './mapRef'

const SUGGESTION_OFFSETS: [number, number][] = [
  [0, 0],
  [-3, 0],
  [3, 0],
]

export function useSuggestionLayers(mapRef: MapRef, routeSuggestions: RouteSuggestion[] | null, styleVersion: number) {
  const [hoveredSuggestion, setHoveredSuggestion] = useState<number | null>(null)
  // Removing the comparison panel can skip mouseleave. Only a new result set resets the selection.
  useEffect(() => {
    setHoveredSuggestion(null)
  }, [routeSuggestions])

  useEffect(() => {
    const map = mapRef.current
    if (!map || !styleVersion || !routeSuggestions) return
    const count = Math.min(routeSuggestions.length, SUGGESTION_OFFSETS.length)

    let hovering = false
    const cleanup = () => {
      if (hovering && map.getCanvas().style.cursor === 'pointer') map.getCanvas().style.cursor = ''
      for (let i = 0; i < count; i++) {
        const layerId = `suggestion-layer-${i}`
        const sourceId = `suggestion-source-${i}`
        map.off('mouseenter', layerId, handleMouseEnter)
        map.off('mouseleave', layerId, handleMouseLeave)
        if (map.getLayer(layerId)) map.removeLayer(layerId)
        if (map.getSource(sourceId)) map.removeSource(sourceId)
      }
    }

    function handleMouseEnter(e: maplibregl.MapLayerMouseEvent) {
      hovering = true
      map!.getCanvas().style.cursor = 'pointer'
      const feature = e.features?.[0]
      if (feature?.layer?.id) {
        const idx = parseInt(feature.layer.id.replace('suggestion-layer-', ''), 10)
        if (!isNaN(idx)) setHoveredSuggestion(idx)
      }
    }

    function handleMouseLeave() {
      hovering = false
      map!.getCanvas().style.cursor = ''
      setHoveredSuggestion(null)
    }

    // Add layers for each suggestion (initial opacity/width, hover handled separately)
    routeSuggestions.forEach((s, i) => {
      if (i >= count) return
      const sourceId = `suggestion-source-${i}`
      const layerId = `suggestion-layer-${i}`

      map.addSource(sourceId, {
        type: 'geojson',
        data: s.geojson,
      })

      map.addLayer({
        id: layerId,
        type: 'line',
        source: sourceId,
        paint: {
          'line-color': SUGGESTION_COLORS[i % SUGGESTION_COLORS.length],
          'line-width': 4,
          'line-opacity': 0.4,
          'line-translate': SUGGESTION_OFFSETS[i % SUGGESTION_OFFSETS.length],
        },
        layout: {
          'line-cap': 'round',
          'line-join': 'round',
        },
      })

      map.on('mouseenter', layerId, handleMouseEnter)
      map.on('mouseleave', layerId, handleMouseLeave)
    })

    return cleanup
  }, [mapRef, routeSuggestions, styleVersion])

  // Only new suggestions should move the camera. A style switch preserves the viewport.
  const styleReady = styleVersion > 0
  useEffect(() => {
    const map = mapRef.current
    if (!map || !styleReady || !routeSuggestions) return
    if (routeSuggestions.length > 0 && routeSuggestions[0]?.geojson?.features?.[0]?.geometry?.coordinates?.length) {
      const allCoords: [number, number][] = []
      routeSuggestions.forEach(s => {
        const coords = s.geojson?.features?.[0]?.geometry?.coordinates
        if (coords) {
          for (const c of coords) {
            allCoords.push([c[0], c[1]])
          }
        }
      })
      if (allCoords.length > 0) {
        const bounds = new maplibregl.LngLatBounds(allCoords[0], allCoords[0])
        allCoords.forEach(c => bounds.extend(c))
        const sw = bounds.getSouthWest()
        const ne = bounds.getNorthEast()
        map.fitBounds(bounds, { padding: 80, maxZoom: pickMaxZoomForBounds(sw.lat, sw.lng, ne.lat, ne.lng) })
      }
    }
  }, [mapRef, routeSuggestions, styleReady])

  // Update suggestion layer paint properties on hover without rebuilding layers
  useEffect(() => {
    const map = mapRef.current
    if (!map || !styleVersion || !routeSuggestions) return

    for (let i = 0; i < routeSuggestions.length; i++) {
      const layerId = `suggestion-layer-${i}`
      if (!map.getLayer(layerId)) continue
      const isHovered = hoveredSuggestion === i
      map.setPaintProperty(layerId, 'line-opacity', isHovered ? 0.9 : 0.4)
      map.setPaintProperty(layerId, 'line-width', isHovered ? 6 : 4)
    }
  }, [mapRef, hoveredSuggestion, routeSuggestions, styleVersion])
  return { hoveredSuggestion, setHoveredSuggestion }
}
