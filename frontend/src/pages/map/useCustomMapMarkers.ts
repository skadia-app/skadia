import { useEffect, useMemo, useState, useRef } from 'react'
import { useTranslation } from 'react-i18next'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import type * as maplibregl from '@/lib/maplibre'
import { attachPointDrag, type PointDrag } from '@/lib/mapPointDrag'
import { lngNear, normalizeLng } from '@/lib/catmull-rom'
import { useModal } from '@/lib/modal'
import {
  listCustomMaps,
  listCustomMapMarkers,
  createCustomMapMarker,
  updateCustomMapMarker,
  type CustomMapMarker,
} from '@/api/customMaps'
import { customMarkerColor } from '@/lib/cssColor'
import type { MapRef } from './mapRef'

function markerFeatures(
  allMarkers: (CustomMapMarker & { mapColor?: string })[],
  drag?: { id: string; lng: number; lat: number },
): GeoJSON.FeatureCollection {
  return {
    type: 'FeatureCollection',
    features: allMarkers.map(mk => ({
      type: 'Feature',
      geometry: { type: 'Point', coordinates: drag && drag.id === mk.id ? [drag.lng, drag.lat] : [mk.lng, mk.lat] },
      properties: {
        id: mk.id,
        name: mk.name,
        color: customMarkerColor(mk.color, mk.mapColor),
        map_id: mk.map_id,
      },
    })),
  }
}

export function useCustomMapMarkers(mapRef: MapRef, styleVersion: number, showCustomMaps: boolean, dragEnabled = true) {
  const { t } = useTranslation()

  const [addMarkerModeMapID, setAddMarkerModeMapID] = useState<string | null>(null)
  const queryClient = useQueryClient()
  // Load custom map data
  const { data: customMaps = [] } = useQuery({
    queryKey: ['custom-maps'],
    queryFn: listCustomMaps,
  })

  // Load all markers for visible maps
  const { data: visibleMarkers = [] } = useQuery({
    queryKey: [
      'all-custom-map-markers',
      customMaps
        .filter(m => m.is_visible)
        .map(m => m.id)
        .join(','),
    ],
    queryFn: async () => {
      const results = await Promise.all(customMaps.filter(m => m.is_visible).map(m => listCustomMapMarkers(m.id)))
      return results.flat()
    },
    enabled: customMaps.length > 0,
  })
  // The map color is joined here: cached with the markers it would stay old after a change.
  const allMarkers = useMemo(() => {
    const mapColors = new Map(customMaps.map(m => [m.id, m.color]))
    return visibleMarkers.map(mk => ({ ...mk, mapColor: mapColors.get(mk.map_id) }))
  }, [visibleMarkers, customMaps])
  // Create marker mutation
  const createMarkerMutation = useMutation({
    mutationFn: ({ mapID, lat, lng, name }: { mapID: string; lat: number; lng: number; name: string }) =>
      createCustomMapMarker(mapID, { name, lat, lng }),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['all-custom-map-markers'] })
      queryClient.invalidateQueries({ queryKey: ['custom-maps'] })
      queryClient.invalidateQueries({ queryKey: ['custom-map-markers'] })
    },
  })
  // Custom Map Marker-Layer
  useEffect(() => {
    const map = mapRef.current
    if (!map || styleVersion === 0) return

    // Remove old marker layers
    if (map.getLayer('custom-markers-labels')) map.removeLayer('custom-markers-labels')
    if (map.getLayer('custom-markers-circles')) map.removeLayer('custom-markers-circles')
    if (map.getSource('custom-markers')) map.removeSource('custom-markers')

    if (!showCustomMaps || allMarkers.length === 0) return

    const geojson = markerFeatures(allMarkers)
    map.addSource('custom-markers', { type: 'geojson', data: geojson })

    map.addLayer({
      id: 'custom-markers-circles',
      type: 'circle',
      source: 'custom-markers',
      paint: {
        'circle-radius': 8,
        'circle-color': ['get', 'color'],
        'circle-stroke-width': 2,
        'circle-stroke-color': '#ffffff',
      },
    })

    map.addLayer({
      id: 'custom-markers-labels',
      type: 'symbol',
      source: 'custom-markers',
      layout: {
        'text-field': ['get', 'name'],
        'text-font': ['Noto Sans Regular'],
        'text-size': 11,
        'text-offset': [0, 1.5],
        'text-anchor': 'top',
      },
      paint: {
        'text-color': '#1a1a1a',
        'text-halo-color': '#ffffff',
        'text-halo-width': 2,
      },
    })
  }, [showCustomMaps, allMarkers, styleVersion])

  const markerDrag = useRef<PointDrag | null>(null)
  useEffect(() => {
    const map = mapRef.current
    if (!map || !showCustomMaps || !dragEnabled || addMarkerModeMapID) return

    const canvas = map.getCanvas()
    const draw = (position?: { id: string; lng: number; lat: number }) => {
      map.getSource<maplibregl.GeoJSONSource>('custom-markers')?.setData(markerFeatures(allMarkers, position))
    }
    let position: { lat: number; lng: number } | null = null
    const drag = attachPointDrag<CustomMapMarker>(map, {
      // DOM pins above the canvas own their press even when it bubbles up to the map.
      canStartMouseDrag: event => event.originalEvent.target === canvas,
      pointAt(at, touch) {
        if (touch || !map.getLayer('custom-markers-circles')) return null
        const hit = map.queryRenderedFeatures(at, { layers: ['custom-markers-circles'] })[0]
        const marker = hit && allMarkers.find(m => m.id === hit.properties.id)
        if (!marker) return null
        return { id: marker, lngLat: [lngNear(marker.lng, map.unproject(at).lng), marker.lat] }
      },
      onDragStart() {
        canvas.style.cursor = 'grabbing'
      },
      onDrag(marker, { lng, lat }) {
        position = { lat, lng: normalizeLng(lng) }
        draw({ id: marker.id, ...position })
      },
      onDragCancel() {
        position = null
        canvas.style.cursor = ''
        draw()
      },
      onDragEnd(marker) {
        canvas.style.cursor = ''
        if (!position) return
        const next = position
        position = null
        void updateCustomMapMarker(marker.map_id, marker.id, next)
          .catch(() => {
            if (markerDrag.current === drag && !drag.isPressed()) draw()
          })
          .finally(() => {
            queryClient.invalidateQueries({ queryKey: ['all-custom-map-markers'] })
            queryClient.invalidateQueries({ queryKey: ['custom-map-markers', marker.map_id] })
          })
      },
    })
    markerDrag.current = drag
    const onEnter = () => {
      if (!drag.isPressed()) canvas.style.cursor = 'grab'
    }
    const onLeave = () => {
      if (canvas.style.cursor === 'grab') canvas.style.cursor = ''
    }
    map.on('mouseenter', 'custom-markers-circles', onEnter)
    map.on('mouseleave', 'custom-markers-circles', onLeave)
    return () => {
      markerDrag.current = null
      drag.detach()
      map.off('mouseenter', 'custom-markers-circles', onEnter)
      map.off('mouseleave', 'custom-markers-circles', onLeave)
      onLeave()
    }
  }, [mapRef, showCustomMaps, allMarkers, styleVersion, queryClient, dragEnabled, addMarkerModeMapID])

  // Click handler for adding markers
  const { openPromptModal } = useModal()

  useEffect(() => {
    const map = mapRef.current
    if (!map) return
    if (!addMarkerModeMapID) {
      map.getCanvas().style.cursor = ''
      return
    }
    map.getCanvas().style.cursor = 'crosshair'

    function handleClick(e: maplibregl.MapMouseEvent) {
      if (!addMarkerModeMapID) return
      const { lng, lat } = e.lngLat

      openPromptModal({
        title: t('map.markerPrompt.title'),
        placeholder: t('map.markerPrompt.placeholder'),
        onConfirm: async name => {
          if (name.trim()) {
            createMarkerMutation.mutate({ mapID: addMarkerModeMapID, lat, lng, name })
          }
          setAddMarkerModeMapID(null)
          map!.getCanvas().style.cursor = ''
        },
        onCancel: () => {
          setAddMarkerModeMapID(null)
          map!.getCanvas().style.cursor = ''
        },
      })
    }

    map.on('click', handleClick)
    return () => {
      map.off('click', handleClick)
      map.getCanvas().style.cursor = ''
    }
  }, [addMarkerModeMapID, openPromptModal])
  return { addMarkerModeMapID, setAddMarkerModeMapID, markerDrag }
}
