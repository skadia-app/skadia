import { useEffect, useRef } from 'react'
import { useTranslation } from 'react-i18next'
import { applyMapStyle } from '@/lib/applyMapStyle'
import { circlePolygon, geometryCenter } from '@/lib/geoUtils'
import * as maplibregl from '@/lib/maplibre'
import { mapRequestTransform } from '@/lib/mapRequestTransform'
import { useBaseMapStyle } from '@/hooks/useBaseMapStyle'
import 'maplibre-gl/dist/maplibre-gl.css'
import type { Segment } from '@/api/segments'

interface SegmentMinimapProps {
  segment: Segment
}

export function SegmentMinimap({ segment }: SegmentMinimapProps) {
  const { t } = useTranslation()
  const mapContainer = useRef<HTMLDivElement>(null)
  const mapRef = useRef<maplibregl.Map | null>(null)
  const { style: resolvedStyle, styleKey: resolvedStyleKey } = useBaseMapStyle()
  const resolvedStyleRef = useRef(resolvedStyle)
  const resolvedStyleKeyRef = useRef(resolvedStyleKey)
  resolvedStyleRef.current = resolvedStyle
  resolvedStyleKeyRef.current = resolvedStyleKey
  const hasStyle = resolvedStyle !== null
  const appliedStyleKeyRef = useRef<string | null>(null)

  useEffect(() => {
    const initStyle = resolvedStyleRef.current
    if (!mapContainer.current || !segment.track_geojson || !initStyle) return
    appliedStyleKeyRef.current = resolvedStyleKeyRef.current

    let geometry: GeoJSON.Geometry
    try {
      geometry = JSON.parse(segment.track_geojson) as GeoJSON.Geometry
    } catch {
      return
    }

    if (!geometry || !('coordinates' in geometry) || !geometry.coordinates?.length) return

    const coords =
      geometry.type === 'LineString'
        ? (geometry.coordinates as [number, number][])
        : ((geometry as GeoJSON.MultiLineString).coordinates.flat() as [number, number][])

    if (coords.length === 0) return

    const bounds = coords.reduce((b, c) => b.extend(c), new maplibregl.LngLatBounds(coords[0], coords[0]))

    const map = new maplibregl.Map({
      container: mapContainer.current,
      style: initStyle,
      bounds,
      fitBoundsOptions: { padding: 40 },
      interactive: true,
      transformRequest: mapRequestTransform,
    })
    mapRef.current = map

    const addSegmentOverlays = () => {
      if (!map.getSource('segment')) {
        map.addSource('segment', {
          type: 'geojson',
          data: { type: 'Feature', properties: {}, geometry },
        })
      }
      if (!map.getLayer('segment-line')) {
        map.addLayer({
          id: 'segment-line',
          type: 'line',
          source: 'segment',
          paint: {
            'line-color': segment.course_kind === 'checkpoint_sequence' ? '#0F766E' : '#FF6B35',
            'line-width': segment.course_kind === 'checkpoint_sequence' ? 2 : 3,
            ...(segment.course_kind === 'checkpoint_sequence' ? { 'line-dasharray': [1.5, 2.5] } : {}),
          },
          layout: { 'line-cap': 'round', 'line-join': 'round' },
        })
      }
      if (segment.course_kind === 'checkpoint_sequence') {
        const controlFeatures = checkpointControlFeatures(segment, {
          start: t('segmentDetail.controls.start'),
          finish: t('segmentDetail.controls.finish'),
        })
        if (controlFeatures.length > 0) {
          if (!map.getSource('checkpoint-controls')) {
            map.addSource('checkpoint-controls', {
              type: 'geojson',
              data: { type: 'FeatureCollection', features: controlFeatures },
            })
          }
          if (!map.getLayer('checkpoint-control-areas')) {
            map.addLayer({
              id: 'checkpoint-control-areas',
              type: 'fill',
              source: 'checkpoint-controls',
              filter: ['==', ['get', 'kind'], 'area'],
              paint: { 'fill-color': '#0F766E', 'fill-opacity': 0.16 },
            })
          }
          if (!map.getLayer('checkpoint-control-area-outlines')) {
            map.addLayer({
              id: 'checkpoint-control-area-outlines',
              type: 'line',
              source: 'checkpoint-controls',
              filter: ['==', ['get', 'kind'], 'area'],
              paint: { 'line-color': '#0F766E', 'line-width': 1.5, 'line-opacity': 0.8 },
            })
          }
          if (!map.getLayer('checkpoint-control-points')) {
            map.addLayer({
              id: 'checkpoint-control-points',
              type: 'circle',
              source: 'checkpoint-controls',
              filter: ['==', ['get', 'kind'], 'point'],
              paint: {
                'circle-radius': 9,
                'circle-color': '#ffffff',
                'circle-stroke-width': 2,
                'circle-stroke-color': '#0F766E',
              },
            })
          }
          if (!map.getLayer('checkpoint-control-labels')) {
            map.addLayer({
              id: 'checkpoint-control-labels',
              type: 'symbol',
              source: 'checkpoint-controls',
              filter: ['==', ['get', 'kind'], 'point'],
              layout: {
                'text-field': ['get', 'label'],
                'text-font': ['Noto Sans Regular'],
                'text-size': 10,
                'text-allow-overlap': true,
              },
              paint: { 'text-color': '#0f172a' },
            })
          }
        }
      }
    }

    map.on('style.load', addSegmentOverlays)
    map.on('load', addSegmentOverlays)

    return () => {
      map.remove()
      mapRef.current = null
    }
  }, [segment, hasStyle, t])

  useEffect(() => {
    applyMapStyle(mapRef.current, resolvedStyle, resolvedStyleKey, appliedStyleKeyRef)
  }, [resolvedStyle, resolvedStyleKey])

  if (!segment.track_geojson) {
    return (
      <div
        className="border border-neutral-200 dark:border-neutral-800 rounded-lg overflow-hidden bg-neutral-100 dark:bg-neutral-800 flex items-center justify-center"
        style={{ height: '350px' }}
      >
        <span className="text-neutral-400 text-sm">{t('segmentDetail.minimap.noMapData')}</span>
      </div>
    )
  }

  return (
    <div className="border border-neutral-200 dark:border-neutral-800 rounded-lg overflow-hidden">
      <div ref={mapContainer} style={{ height: '350px', width: '100%' }} />
    </div>
  )
}

function checkpointControlFeatures(segment: Segment, labels: { start: string; finish: string }): GeoJSON.Feature[] {
  const controls = segment.controls ?? []
  return controls.flatMap((control, index): GeoJSON.Feature[] => {
    const geometry = control.geometry as GeoJSON.Geometry | undefined
    if (!geometry) return []
    const label =
      control.role === 'start' ? labels.start : control.role === 'finish' ? labels.finish : String(index + 1)
    const center = geometryCenter(geometry)
    const features: GeoJSON.Feature[] = []
    if (control.primitive === 'area') {
      if (control.geometry_shape === 'circle' && geometry.type === 'Point' && control.area_radius_m) {
        features.push({
          type: 'Feature',
          geometry: circlePolygon(geometry.coordinates as [number, number], control.area_radius_m).geometry,
          properties: { kind: 'area' },
        })
      } else if (geometry.type !== 'Point') {
        features.push({ type: 'Feature', geometry, properties: { kind: 'area' } })
      }
    }
    if (center) {
      features.push({
        type: 'Feature',
        geometry: { type: 'Point', coordinates: center },
        properties: { kind: 'point', label },
      })
    }
    return features
  })
}
