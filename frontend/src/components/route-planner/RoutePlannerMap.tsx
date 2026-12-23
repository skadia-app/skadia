import { forwardRef, useEffect, useImperativeHandle, useRef } from 'react'
import * as maplibregl from '@/lib/maplibre'
import type { StyleSpecification } from 'maplibre-gl'
import { mapRequestTransform } from '@/lib/mapRequestTransform'
import { pickMaxZoomForBounds } from '@/lib/geoUtils'
import { keepControlsAboveAttribution } from '@/lib/mapAttribution'
import { createViewportWriter, type StoredViewport } from '@/lib/mapViewport'

export interface RoutePlannerMapHandle {
  setHoverPoint(p: { lat: number; lng: number } | null): void
  fitBoundsToBBox(
    bbox: [number, number, number, number],
    opts?: { padding?: number; animate?: boolean; maxZoom?: number },
  ): void
  fitBoundsToFullRoute(): void
}

interface RoutePlannerMapProps {
  className?: string
  initialStyle: StyleSpecification | string
  initialCenter: [number, number]
  initialZoom: number
  onMapReady: (map: maplibregl.Map) => void
  onMapDispose: () => void
  onStyleLoad: (map: maplibregl.Map) => void
  onTilesLoadingChange: (loading: boolean) => void
  fullRouteCoords?: [number, number][]
  getViewportSnapshot: () => StoredViewport
}

export const RoutePlannerMap = forwardRef<RoutePlannerMapHandle, RoutePlannerMapProps>(function RoutePlannerMap(
  {
    className = 'w-full h-full',
    initialStyle,
    initialCenter,
    initialZoom,
    onMapReady,
    onMapDispose,
    onStyleLoad,
    onTilesLoadingChange,
    fullRouteCoords = [],
    getViewportSnapshot,
  },
  ref,
) {
  const containerRef = useRef<HTMLDivElement>(null)
  const mapRef = useRef<maplibregl.Map | null>(null)
  const fullRouteCoordsRef = useRef<[number, number][]>([])
  const fullRouteBoundsRef = useRef<maplibregl.LngLatBounds | null>(null)
  const hoverMarkerRef = useRef<maplibregl.Marker | null>(null)

  useEffect(() => {
    fullRouteCoordsRef.current = fullRouteCoords
    if (fullRouteCoords.length === 0) {
      fullRouteBoundsRef.current = null
      return
    }
    const bounds = new maplibregl.LngLatBounds(fullRouteCoords[0], fullRouteCoords[0])
    for (const coord of fullRouteCoords) bounds.extend(coord)
    fullRouteBoundsRef.current = bounds
  }, [fullRouteCoords])

  useImperativeHandle(
    ref,
    () => ({
      setHoverPoint(point) {
        const map = mapRef.current
        if (!point) {
          hoverMarkerRef.current?.remove()
          hoverMarkerRef.current = null
          return
        }
        if (!map) return
        if (hoverMarkerRef.current) {
          // Reuse existing marker — only update position, no DOM churn
          hoverMarkerRef.current.setLngLat([point.lng, point.lat])
        } else {
          // Lazy-create once; the element lives for the full marker lifetime
          const el = document.createElement('div')
          el.style.width = '10px'
          el.style.height = '10px'
          el.style.borderRadius = '50%'
          el.style.backgroundColor = 'white'
          el.style.border = '2px solid #f97316'
          el.style.boxShadow = '0 0 4px #f97316'
          hoverMarkerRef.current = new maplibregl.Marker({ element: el }).setLngLat([point.lng, point.lat]).addTo(map)
        }
      },
      fitBoundsToBBox(bbox, opts) {
        const map = mapRef.current
        if (!map) return
        const [minLng, minLat, maxLng, maxLat] = bbox
        const bounds = new maplibregl.LngLatBounds([minLng, minLat], [maxLng, maxLat])
        map.fitBounds(bounds, {
          padding: opts?.padding ?? 48,
          animate: opts?.animate,
          maxZoom: opts?.maxZoom,
        })
      },
      fitBoundsToFullRoute() {
        const map = mapRef.current
        const bounds = fullRouteBoundsRef.current
        if (!map || !bounds) return
        const sw = bounds.getSouthWest()
        const ne = bounds.getNorthEast()
        map.fitBounds(bounds, { padding: 80, maxZoom: pickMaxZoomForBounds(sw.lat, sw.lng, ne.lat, ne.lng) })
      },
      // eslint-disable-next-line react-hooks/exhaustive-deps -- handle methods read refs lazily; no captured state
    }),
    [],
  )

  useEffect(() => {
    const container = containerRef.current
    if (!container) return

    const map = new maplibregl.Map({
      container,
      style: initialStyle,
      center: initialCenter,
      zoom: initialZoom,
      clickTolerance: 5,
      // Without a choice here the sources can be folded away on narrow maps only.
      attributionControl: {},
      transformRequest: mapRequestTransform,
    })

    mapRef.current = map
    onMapReady(map)

    map.addControl(new maplibregl.NavigationControl(), 'top-left')

    map.on('style.load', () => {
      onStyleLoad(map)
    })

    const saveViewport = createViewportWriter()
    const initialCameraCenter = map.getCenter()
    let lastLng = initialCameraCenter.lng
    let lastLat = initialCameraCenter.lat
    let lastZoom = map.getZoom()
    function scheduleViewportSave() {
      const c = map.getCenter()
      const zoom = map.getZoom()
      // Resize and style changes also emit moveend without changing the camera.
      if (c.lng === lastLng && c.lat === lastLat && zoom === lastZoom) return
      lastLng = c.lng
      lastLat = c.lat
      lastZoom = zoom
      const snapshot = getViewportSnapshot()
      saveViewport({ ...snapshot, center: [c.lng, c.lat], zoom })
    }
    map.on('moveend', scheduleViewportSave)
    map.on('zoomend', scheduleViewportSave)

    map.on('sourcedataloading', e => {
      if (e.sourceId === 'heatmap') onTilesLoadingChange(true)
    })
    map.on('idle', () => onTilesLoadingChange(false))

    const ro = new ResizeObserver(() => map.resize())
    ro.observe(container)
    const endAttribution = keepControlsAboveAttribution(container)

    return () => {
      ro.disconnect()
      endAttribution()
      hoverMarkerRef.current?.remove()
      hoverMarkerRef.current = null
      map.remove()
      mapRef.current = null
      onMapDispose()
    }
  }, []) // eslint-disable-line react-hooks/exhaustive-deps

  return <div ref={containerRef} className={className} />
})
