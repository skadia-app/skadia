import { useRef, useEffect, useImperativeHandle, forwardRef } from 'react'
import * as maplibregl from '@/lib/maplibre'
import { mapRequestTransform } from '@/lib/mapRequestTransform'
import { useBaseMapStyle } from '@/hooks/useBaseMapStyle'
import 'maplibre-gl/dist/maplibre-gl.css'
import { apiFetch } from '@/lib/auth'
import { sportChartColor } from '@/lib/sportColors'

interface GeoJSONFeature {
  type: 'Feature'
  geometry: {
    type: string
    coordinates: number[][] | number[][][]
  }
  properties: {
    activity_id: string
    sport_type: string
    title: string
    child_index: number
  }
}

interface FeatureCollection {
  type: 'FeatureCollection'
  features: GeoJSONFeature[]
}

export interface MultisportMapHandle {
  setHoverPoint(point: { lat: number; lng: number } | null): void
}

interface Props {
  activityId: string
  className?: string
  hoveredActivityId?: string | null
}

export const MultisportMap = forwardRef<MultisportMapHandle, Props>(function MultisportMap(
  { activityId, className, hoveredActivityId },
  ref,
) {
  const containerRef = useRef<HTMLDivElement>(null)
  const mapRef = useRef<maplibregl.Map | null>(null)
  const featureIdsRef = useRef<{ sourceId: string; activityId: string }[]>([])
  const hoverMarkerRef = useRef<maplibregl.Marker | null>(null)

  useImperativeHandle(
    ref,
    () => ({
      setHoverPoint(point) {
        hoverMarkerRef.current?.remove()
        hoverMarkerRef.current = null
        if (!point) return
        const map = mapRef.current
        if (!map) return
        const el = document.createElement('div')
        el.style.width = '10px'
        el.style.height = '10px'
        el.style.borderRadius = '50%'
        el.style.backgroundColor = 'white'
        el.style.border = '2px solid #f97316'
        el.style.boxShadow = '0 0 4px #f97316'
        hoverMarkerRef.current = new maplibregl.Marker({ element: el }).setLngLat([point.lng, point.lat]).addTo(map)
      },
    }),
    [],
  )

  const { style: resolvedStyle, styleKey: resolvedStyleKey } = useBaseMapStyle()
  const resolvedStyleRef = useRef(resolvedStyle)
  const resolvedStyleKeyRef = useRef(resolvedStyleKey)
  resolvedStyleRef.current = resolvedStyle
  resolvedStyleKeyRef.current = resolvedStyleKey
  const hasStyle = resolvedStyle !== null
  const appliedStyleKeyRef = useRef<string | null>(null)
  const combinedDataRef = useRef<FeatureCollection | null>(null)

  useEffect(() => {
    const el = containerRef.current
    const initStyle = resolvedStyleRef.current
    if (!el || !initStyle) return
    appliedStyleKeyRef.current = resolvedStyleKeyRef.current

    const map = new maplibregl.Map({
      container: el,
      style: initStyle,
      zoom: 10,
      center: [10, 48],
      attributionControl: { compact: true },
      transformRequest: mapRequestTransform,
    })

    mapRef.current = map

    map.addControl(new maplibregl.NavigationControl({ showCompass: false }), 'top-right')
    map.addControl(new maplibregl.AttributionControl({ compact: true }), 'bottom-right')

    let fitDone = false
    let disposed = false

    const renderCombinedTracks = (data: FeatureCollection) => {
      if (disposed || !data.features?.length) return
      const bounds = new maplibregl.LngLatBounds()
      data.features.forEach(f => {
        const coords = f.geometry.coordinates
        if (f.geometry.type === 'LineString') {
          ;(coords as number[][]).forEach(([lng, lat]) => bounds.extend([lng, lat]))
        } else if (f.geometry.type === 'MultiLineString') {
          ;(coords as number[][][]).forEach(line => line.forEach(([lng, lat]) => bounds.extend([lng, lat])))
        }
      })

      featureIdsRef.current = []
      data.features.forEach((feature, i) => {
        const sourceId = `ms-track-${i}`
        const color = sportChartColor(feature.properties.sport_type)

        if (!map.getSource(sourceId)) {
          map.addSource(sourceId, {
            type: 'geojson',
            data: {
              type: 'Feature',
              geometry: feature.geometry as GeoJSON.Geometry,
              properties: feature.properties,
            },
          })
        }

        if (!map.getLayer(`${sourceId}-glow`)) {
          map.addLayer({
            id: `${sourceId}-glow`,
            type: 'line',
            source: sourceId,
            layout: { 'line-cap': 'round', 'line-join': 'round' },
            paint: { 'line-color': color, 'line-width': 8, 'line-opacity': 0.22 },
          })
        }

        if (!map.getLayer(`${sourceId}-line`)) {
          map.addLayer({
            id: `${sourceId}-line`,
            type: 'line',
            source: sourceId,
            layout: { 'line-cap': 'round', 'line-join': 'round' },
            paint: { 'line-color': color, 'line-width': 3 },
          })
        }

        featureIdsRef.current.push({ sourceId, activityId: feature.properties.activity_id })
      })

      if (!fitDone && !bounds.isEmpty()) {
        map.fitBounds(bounds, { padding: 48, animate: false, maxZoom: 15 })
        fitDone = true
      }
    }

    map.on('style.load', () => {
      if (combinedDataRef.current) {
        renderCombinedTracks(combinedDataRef.current)
      }
    })

    map.on('load', async () => {
      let data: FeatureCollection
      try {
        const res = await apiFetch(`/api/v1/activities/${activityId}/combined-track`)
        if (!res.ok) return
        data = (await res.json()) as FeatureCollection
      } catch {
        return
      }
      if (disposed) return
      combinedDataRef.current = data
      renderCombinedTracks(data)
    })

    return () => {
      disposed = true
      combinedDataRef.current = null
      hoverMarkerRef.current?.remove()
      hoverMarkerRef.current = null
      mapRef.current = null
      featureIdsRef.current = []
      map.remove()
    }
  }, [activityId, hasStyle])

  useEffect(() => {
    const map = mapRef.current
    if (!map || !resolvedStyle || !resolvedStyleKey || appliedStyleKeyRef.current === resolvedStyleKey) return
    appliedStyleKeyRef.current = resolvedStyleKey
    map.setStyle(resolvedStyle)
  }, [resolvedStyle, resolvedStyleKey])

  useEffect(() => {
    const map = mapRef.current
    if (!map || !map.isStyleLoaded()) return
    featureIdsRef.current.forEach(({ sourceId, activityId }) => {
      const isHovered = hoveredActivityId == null || activityId === hoveredActivityId
      const lineOpacity = isHovered ? 1 : 0.15
      const glowOpacity = isHovered ? 0.22 : 0.05
      if (map.getLayer(`${sourceId}-line`)) {
        map.setPaintProperty(`${sourceId}-line`, 'line-opacity', lineOpacity)
      }
      if (map.getLayer(`${sourceId}-glow`)) {
        map.setPaintProperty(`${sourceId}-glow`, 'line-opacity', glowOpacity)
      }
    })
  }, [hoveredActivityId])

  return <div ref={containerRef} className={className ?? 'h-80 w-full rounded-lg overflow-hidden'} />
})
