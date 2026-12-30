import { useEffect, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import * as maplibregl from '@/lib/maplibre'
import { fetchSegments, type Segment } from '@/api/segments'
import { segmentNamePopupHtml } from '@/components/map/SegmentsOverlay'
import { useSportColor } from '@/lib/globalSportSettings'
import { matchSportColors } from '@/lib/mapSportColors'
import { segmentGroupColor } from '@/lib/sportGroupColors'
import { enforceRouteLayersOnTop } from '@/lib/mapRouteLayers'
import type { MapRef } from './mapRef'

const SEGMENT_COLORS = {
  bike: '#F97316',
  foot: '#22C55E',
  swim: '#06B6D4',
  ski: '#3B82F6',
  paddle: '#3B82F6',
  generic: '#6B7280',
}

// The toolbar shows segment starts and direction arrows. The separate
// SegmentsOverlay component handles the filter panel's course geometry.
export function useSegmentLayer(mapRef: MapRef, styleVersion: number, showSegments: boolean, interactive = true) {
  const getSportColor = useSportColor()
  const [segmentBbox, setSegmentBbox] = useState<string>('')
  // Segments
  const { data: segmentRaw } = useQuery({
    queryKey: ['map-segments', segmentBbox],
    queryFn: () => fetchSegments({ ...(segmentBbox ? { bbox: segmentBbox } : {}), include_geojson: true, limit: -1 }),
    enabled: showSegments,
  })
  const segmentData = segmentRaw?.segments
  // Segment Layer
  useEffect(() => {
    const map = mapRef.current
    if (!map || styleVersion === 0) return

    // Cleanup old segment layers
    if (map.getLayer('segment-direction-arrows')) map.removeLayer('segment-direction-arrows')
    if (map.getSource('segments-tracks')) map.removeSource('segments-tracks')
    if (map.getLayer('segments-lines')) map.removeLayer('segments-lines')
    if (map.getSource('segments-geojson')) map.removeSource('segments-geojson')

    if (!showSegments || !segmentData?.length) return

    // Build GeoJSON point features from segments that have coordinate data
    const features: GeoJSON.Feature[] = segmentData
      .filter((s: Segment) => {
        const meta = s.segment_type_meta as Record<string, unknown> | undefined
        return meta && typeof meta.start_lat === 'number' && typeof meta.start_lng === 'number'
      })
      .map((s: Segment) => {
        const meta = s.segment_type_meta as Record<string, unknown>
        return {
          type: 'Feature' as const,
          geometry: {
            type: 'Point' as const,
            coordinates: [meta.start_lng as number, meta.start_lat as number],
          },
          properties: {
            id: s.id,
            name: s.name,
            sport_group: s.sport_group,
            distance_m: s.distance_m ?? 0,
            effort_count: s.effort_count,
          },
        }
      })

    if (features.length === 0) return

    map.addSource('segments-geojson', {
      type: 'geojson',
      data: { type: 'FeatureCollection', features },
    })

    map.addLayer({
      id: 'segments-lines',
      type: 'circle',
      source: 'segments-geojson',
      paint: {
        'circle-radius': 7,
        'circle-stroke-width': 2,
        'circle-stroke-color': '#ffffff',
        'circle-opacity': 0.9,
      },
    })

    enforceRouteLayersOnTop(map)

    // Build LineString features for direction arrows (segments with track_geojson)
    const trackFeatures: GeoJSON.Feature[] = segmentData
      .filter((s: Segment) => !!s.track_geojson)
      .reduce<GeoJSON.Feature[]>((acc, s: Segment) => {
        let geometry: GeoJSON.Geometry
        try {
          geometry = JSON.parse(s.track_geojson!) as GeoJSON.Geometry
        } catch {
          return acc
        }
        acc.push({
          type: 'Feature' as const,
          geometry,
          properties: {
            id: s.id,
            name: s.name,
            sport_group: s.sport_group,
          },
        })
        return acc
      }, [])

    let arrowImg: HTMLImageElement | undefined
    if (trackFeatures.length > 0) {
      map.addSource('segments-tracks', {
        type: 'geojson',
        data: { type: 'FeatureCollection', features: trackFeatures },
      })

      // Register arrow icon and add symbol layer for direction arrows.
      const arrowSVG = `<svg xmlns="http://www.w3.org/2000/svg" width="20" height="20" viewBox="0 0 20 20"><path d="M10 3 L16 17 L10 13 L4 17 Z" fill="white" opacity="0.9"/></svg>`
      arrowImg = new Image(20, 20)
      arrowImg.onload = () => {
        if (!arrowImg || !map.getSource('segments-tracks')) return

        if (!map.hasImage('segment-arrow')) {
          map.addImage('segment-arrow', arrowImg)
        }
        if (!map.getLayer('segment-direction-arrows')) {
          map.addLayer({
            id: 'segment-direction-arrows',
            type: 'symbol',
            source: 'segments-tracks',
            layout: {
              'symbol-placement': 'line',
              'symbol-spacing': 120,
              'icon-image': 'segment-arrow',
              'icon-size': 0.7,
              'icon-allow-overlap': true,
              'icon-rotation-alignment': 'map',
            },
            paint: {
              'icon-opacity': 0.75,
            },
          })

          enforceRouteLayersOnTop(map)
        }
      }
      arrowImg.src = 'data:image/svg+xml,' + encodeURIComponent(arrowSVG)
    }

    return () => {
      if (arrowImg) arrowImg.onload = null
    }
  }, [showSegments, segmentData, styleVersion])

  // Pausing hover keeps the source, palette and direction arrows intact.
  useEffect(() => {
    const map = mapRef.current
    if (!interactive || !showSegments || !styleVersion || !map?.getLayer('segments-lines')) return
    const popup = new maplibregl.Popup({
      closeButton: false,
      closeOnClick: false,
      offset: 12,
    })
    let hovering = false
    const onEnter = (e: maplibregl.MapLayerMouseEvent) => {
      hovering = true
      map.getCanvas().style.cursor = 'pointer'
      if (e.features?.[0]) {
        const coords = (e.features[0].geometry as GeoJSON.Point).coordinates.slice() as [number, number]
        const name = e.features[0].properties?.name ?? ''
        popup.setLngLat(coords).setHTML(segmentNamePopupHtml(name)).addTo(map)
      }
    }
    const onLeave = () => {
      if (hovering && map.getCanvas().style.cursor === 'pointer') map.getCanvas().style.cursor = ''
      hovering = false
      popup.remove()
    }
    map.on('mouseenter', 'segments-lines', onEnter)
    map.on('mouseleave', 'segments-lines', onLeave)
    return () => {
      map.off('mouseenter', 'segments-lines', onEnter)
      map.off('mouseleave', 'segments-lines', onLeave)
      onLeave()
    }
  }, [showSegments, segmentData, styleVersion, interactive])

  // Repaint after a layer rebuild or palette change without reparsing the tracks.
  useEffect(() => {
    const map = mapRef.current
    if (!showSegments || !styleVersion || !map?.getLayer('segments-lines')) return
    const color = matchSportColors(
      'sport_group',
      Object.entries(SEGMENT_COLORS).map(([group, fallback]) => [
        group,
        segmentGroupColor(group, getSportColor, fallback),
      ]),
      SEGMENT_COLORS.generic,
    )
    map.setPaintProperty('segments-lines', 'circle-color', color)
  }, [showSegments, segmentData, styleVersion, getSportColor])

  // Update segment bbox on map move
  useEffect(() => {
    const map = mapRef.current
    if (!map || !showSegments || !styleVersion) return

    function updateBbox() {
      const bounds = map!.getBounds()
      const bbox = `${bounds.getWest().toFixed(6)},${bounds.getSouth().toFixed(6)},${bounds.getEast().toFixed(6)},${bounds.getNorth().toFixed(6)}`
      setSegmentBbox(bbox)
    }

    updateBbox()
    map.on('moveend', updateBbox)
    return () => {
      map.off('moveend', updateBbox)
    }
  }, [showSegments, styleVersion])
}
