import { useRef, useEffect } from 'react'
import { useTranslation } from 'react-i18next'
import { applyMapStyle } from '@/lib/applyMapStyle'
import * as maplibregl from '@/lib/maplibre'
import { mapRequestTransform } from '@/lib/mapRequestTransform'
import 'maplibre-gl/dist/maplibre-gl.css'
import type { SummitVisit } from '@/api/summits'
import { useBaseMapStyle } from '@/hooks/useBaseMapStyle'
import { attachSummitClusterLayers, summitsWithCoords, type SummitClusterLayers } from './summitClusterLayers'

interface SummitMapProps {
  summits: SummitVisit[]
  selectedSummit?: SummitVisit | null
  /** Also gets the current zoom of the map. */
  onSelectSummit: (summit: SummitVisit, zoom: number) => void
  onMaximize: () => void
}

export default function SummitMap({ summits, selectedSummit, onSelectSummit, onMaximize }: SummitMapProps) {
  const { t } = useTranslation()
  const mapContainer = useRef<HTMLDivElement>(null)
  const mapRef = useRef<maplibregl.Map | null>(null)
  const clusterLayersRef = useRef<SummitClusterLayers | null>(null)

  const { style: mapStyle, styleKey } = useBaseMapStyle()
  const mapStyleRef = useRef(mapStyle)
  const styleKeyRef = useRef(styleKey)
  mapStyleRef.current = mapStyle
  styleKeyRef.current = styleKey
  const hasStyle = mapStyle !== null
  const appliedStyleKeyRef = useRef<string | null>(null)
  const summitsRef = useRef(summits)
  const selectedSummitRef = useRef(selectedSummit)
  const onSelectSummitRef = useRef(onSelectSummit)
  summitsRef.current = summits
  selectedSummitRef.current = selectedSummit
  onSelectSummitRef.current = onSelectSummit

  // Initialize only after layout produced a measurable container, then keep the
  // MapLibre canvas in sync with embedded tab/layout size changes.
  useEffect(() => {
    const el = mapContainer.current
    if (!el || mapRef.current || !hasStyle) return

    const initialWithCoords = summitsWithCoords(summits)
    let map: maplibregl.Map | null = null
    let disposed = false

    let center: [number, number] = [11.4, 47.3]
    if (initialWithCoords.length > 0) {
      const lats = initialWithCoords.map(s => s.lat!)
      const lngs = initialWithCoords.map(s => s.lng!)
      center = [(Math.min(...lngs) + Math.max(...lngs)) / 2, (Math.min(...lats) + Math.max(...lats)) / 2]
    }

    const initMap = () => {
      const initStyle = mapStyleRef.current
      if (disposed || map || !initStyle || el.clientWidth === 0 || el.clientHeight === 0) return
      appliedStyleKeyRef.current = styleKeyRef.current

      map = new maplibregl.Map({
        container: el,
        style: initStyle,
        center,
        zoom: 7,
        transformRequest: mapRequestTransform,
      })

      map.addControl(new maplibregl.NavigationControl(), 'top-right')

      const created = map
      const clusterLayers = attachSummitClusterLayers(map, summit =>
        onSelectSummitRef.current(summit, created.getZoom()),
      )
      clusterLayers.setSummits(summitsRef.current, selectedSummitRef.current)
      clusterLayersRef.current = clusterLayers

      map.on('load', () => {
        if (!map) return
        map.resize()
        const currentWithCoords = summitsWithCoords(summitsRef.current)
        if (currentWithCoords.length > 1) {
          const bounds = new maplibregl.LngLatBounds()
          currentWithCoords.forEach(s => bounds.extend([s.lng!, s.lat!]))
          map.fitBounds(bounds, { padding: 60, maxZoom: 13 })
        } else if (currentWithCoords.length === 1) {
          map.setCenter([currentWithCoords[0].lng!, currentWithCoords[0].lat!])
          map.setZoom(12)
        }
      })

      mapRef.current = map
    }

    const resizeObserver = new ResizeObserver(() => {
      if (!map) {
        initMap()
      } else {
        map.resize()
      }
    })
    resizeObserver.observe(el)
    initMap()

    return () => {
      disposed = true
      resizeObserver.disconnect()
      clusterLayersRef.current?.destroy()
      clusterLayersRef.current = null
      map?.remove()
      mapRef.current = null
    }
    // hasStyle flips false -> true once layers+capabilities finish loading; mapRef.current guard prevents re-init.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [hasStyle])

  useEffect(() => {
    applyMapStyle(mapRef.current, mapStyle, styleKey, appliedStyleKeyRef)
  }, [mapStyle, styleKey])

  // Update the drawn entries when summits or the selection change
  useEffect(() => {
    clusterLayersRef.current?.setSummits(summits, selectedSummit)
  }, [summits, selectedSummit])

  // Center the selected summit and keep the zoom
  useEffect(() => {
    if (!mapRef.current || !selectedSummit) return
    if (selectedSummit.lat == null || selectedSummit.lng == null) return
    mapRef.current.easeTo({ center: [selectedSummit.lng, selectedSummit.lat] })
  }, [selectedSummit])

  return (
    <div
      ref={mapContainer}
      className="relative w-full h-[500px] rounded-xl border border-neutral-200 dark:border-neutral-800 overflow-hidden"
    >
      {/* Maximize button */}
      <button
        onClick={onMaximize}
        className="cursor-pointer absolute top-3 left-3 z-10 bg-white/90 dark:bg-neutral-800/90 backdrop-blur-sm
                   rounded-lg p-1.5 shadow-sm hover:bg-white dark:hover:bg-neutral-700 transition-colors"
        title={t('summitCollection.map.maximize')}
      >
        <svg
          xmlns="http://www.w3.org/2000/svg"
          viewBox="0 0 20 20"
          fill="currentColor"
          className="w-4 h-4 text-neutral-600 dark:text-neutral-300"
        >
          <path d="M13.28 7.78l3.22-3.22v2.69a.75.75 0 001.5 0v-4.5a.75.75 0 00-.75-.75h-4.5a.75.75 0 000 1.5h2.69l-3.22 3.22a.75.75 0 001.06 1.06zM2 17.25v-4.5a.75.75 0 011.5 0v2.69l3.22-3.22a.75.75 0 011.06 1.06L4.56 16.5h2.69a.75.75 0 010 1.5h-4.5a.75.75 0 01-.75-.75z" />
        </svg>
      </button>
    </div>
  )
}
