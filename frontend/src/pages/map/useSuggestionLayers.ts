import { useEffect, useRef, useState } from 'react'
import * as maplibregl from '@/lib/maplibre'
import { SUGGESTION_COLORS } from '@/components/route-planner/RouteComparisonPanel'
import type { RouteSuggestion } from '@/api/routes'
import { suggestedLine } from '@/hooks/routePlanner/suggestion'
import { pickMaxZoomForBounds } from '@/lib/geoUtils'
import type { MapRef } from './mapRef'

const SUGGESTION_OFFSETS: [number, number][] = [
  [0, 0],
  [-3, 0],
  [3, 0],
]

export function useSuggestionLayers(
  mapRef: MapRef,
  routeSuggestions: RouteSuggestion[] | null,
  styleVersion: number,
  paused = false,
) {
  const [hoveredSuggestion, setHoveredSuggestion] = useState<number | null>(null)
  // Removing the comparison panel can skip mouseleave. Only a new result set resets the selection.
  useEffect(() => {
    setHoveredSuggestion(null)
  }, [routeSuggestions])

  const count = Math.min(routeSuggestions?.length ?? 0, SUGGESTION_OFFSETS.length)
  useEffect(() => {
    const map = mapRef.current
    if (!map || !styleVersion || !routeSuggestions) return

    const cleanup = () => {
      for (let i = 0; i < count; i++) {
        const layerId = `suggestion-layer-${i}`
        const sourceId = `suggestion-source-${i}`
        if (map.getLayer(layerId)) map.removeLayer(layerId)
        if (map.getSource(sourceId)) map.removeSource(sourceId)
      }
    }

    // Add layers for each suggestion (initial opacity/width, hover handled separately)
    routeSuggestions.forEach((s, i) => {
      if (i >= count) return
      const sourceId = `suggestion-source-${i}`
      const layerId = `suggestion-layer-${i}`

      map.addSource(sourceId, {
        type: 'geojson',
        data: { type: 'Feature', properties: {}, geometry: suggestedLine(s) },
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
    })

    return cleanup
  }, [mapRef, routeSuggestions, styleVersion, count])

  useEffect(() => {
    const map = mapRef.current
    if (!map || !styleVersion || !count || paused) return
    const canvas = map.getCanvas()
    let hovering = false
    const listeners = Array.from({ length: count }, (_, index) => {
      const layerId = `suggestion-layer-${index}`
      const enter = () => {
        hovering = true
        canvas.style.cursor = 'pointer'
        setHoveredSuggestion(index)
      }
      const leave = () => {
        hovering = false
        canvas.style.cursor = ''
        setHoveredSuggestion(null)
      }
      map.on('mouseenter', layerId, enter)
      map.on('mouseleave', layerId, leave)
      return () => {
        map.off('mouseenter', layerId, enter)
        map.off('mouseleave', layerId, leave)
      }
    })
    return () => {
      if (hovering && canvas.style.cursor === 'pointer') canvas.style.cursor = ''
      for (const detach of listeners) detach()
    }
  }, [mapRef, styleVersion, count, paused])

  // A pause consumes a pending fit even if the style has not loaded yet.
  const styleReady = styleVersion > 0
  const handled = useRef<RouteSuggestion[] | null>(null)
  useEffect(() => {
    const map = mapRef.current
    if (paused || !routeSuggestions) {
      handled.current = routeSuggestions
      return
    }
    if (!map || !styleReady || handled.current === routeSuggestions) return
    handled.current = routeSuggestions
    const coords = routeSuggestions.flatMap(s => suggestedLine(s).coordinates) as [number, number][]
    if (coords.length === 0) return
    const bounds = new maplibregl.LngLatBounds(coords[0], coords[0])
    coords.forEach(c => bounds.extend(c))
    const sw = bounds.getSouthWest()
    const ne = bounds.getNorthEast()
    map.fitBounds(bounds, { padding: 80, maxZoom: pickMaxZoomForBounds(sw.lat, sw.lng, ne.lat, ne.lng) })
  }, [mapRef, routeSuggestions, styleReady, paused])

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
