import { useEffect, useMemo, useRef } from 'react'
import { useTranslation } from 'react-i18next'
import * as maplibregl from '@/lib/maplibre'
import { mapRequestTransform } from '@/lib/mapRequestTransform'
import 'maplibre-gl/dist/maplibre-gl.css'
import type { StreamPoint } from '@/api/types'
import { useBaseMapStyle } from '@/hooks/useBaseMapStyle'
import { lineStringToSvgPoints } from '@/lib/trackSvg'

interface ActivityQuickEditMiniMapProps {
  streams: StreamPoint[]
  loading: boolean
}

export function trackCoordsFromStreams(streams: StreamPoint[]): [number, number][] {
  return streams.filter(s => s.lat != null && s.lng != null).map(s => [s.lng!, s.lat!] as [number, number])
}

function fallbackSvgPoints(coords: [number, number][]): string | null {
  if (coords.length < 2) return null
  return lineStringToSvgPoints(JSON.stringify({ type: 'LineString', coordinates: coords }), 200, 12)
}

export default function ActivityQuickEditMiniMap({ streams, loading }: ActivityQuickEditMiniMapProps) {
  const { t } = useTranslation()
  const mapContainerRef = useRef<HTMLDivElement>(null)
  const mapRef = useRef<maplibregl.Map | null>(null)
  const coords = useMemo(() => trackCoordsFromStreams(streams), [streams])
  const fallbackPoints = useMemo(() => fallbackSvgPoints(coords), [coords])
  const { style: resolvedStyle, styleKey: resolvedStyleKey } = useBaseMapStyle()
  const resolvedStyleRef = useRef(resolvedStyle)
  const resolvedStyleKeyRef = useRef(resolvedStyleKey)
  resolvedStyleRef.current = resolvedStyle
  resolvedStyleKeyRef.current = resolvedStyleKey
  const hasStyle = resolvedStyle !== null
  const appliedStyleKeyRef = useRef<string | null>(null)

  useEffect(() => {
    const el = mapContainerRef.current
    const initStyle = resolvedStyleRef.current
    if (!el || coords.length < 2 || mapRef.current || !initStyle) return
    appliedStyleKeyRef.current = resolvedStyleKeyRef.current

    const bounds = coords.reduce((b, c) => b.extend(c), new maplibregl.LngLatBounds(coords[0], coords[0]))

    let fitDone = false
    const map = new maplibregl.Map({
      container: el,
      style: initStyle,
      center: coords[0],
      zoom: 12,
      interactive: false,
      attributionControl: { compact: true },
      transformRequest: mapRequestTransform,
    })
    mapRef.current = map
    map.addControl(new maplibregl.AttributionControl({ compact: true }), 'top-left')

    const addTrack = () => {
      if (!map.getSource('quick-edit-track')) {
        map.addSource('quick-edit-track', {
          type: 'geojson',
          data: {
            type: 'Feature',
            properties: {},
            geometry: { type: 'LineString', coordinates: coords },
          },
        })
      }
      if (!map.getLayer('quick-edit-track-line')) {
        map.addLayer({
          id: 'quick-edit-track-line',
          type: 'line',
          source: 'quick-edit-track',
          layout: { 'line-join': 'round', 'line-cap': 'round' },
          paint: { 'line-color': '#F97316', 'line-width': 4, 'line-opacity': 0.9 },
        })
      }
      if (!fitDone) {
        map.fitBounds(bounds, { padding: 28, animate: false })
        fitDone = true
      }
    }

    map.on('style.load', addTrack)
    map.on('load', () => {
      requestAnimationFrame(() => map.resize())
      addTrack()
    })

    return () => {
      map.remove()
      mapRef.current = null
    }
  }, [coords, hasStyle])

  useEffect(() => {
    const map = mapRef.current
    if (!map || !resolvedStyle || !resolvedStyleKey || appliedStyleKeyRef.current === resolvedStyleKey) return
    appliedStyleKeyRef.current = resolvedStyleKey
    map.setStyle(resolvedStyle)
  }, [resolvedStyle, resolvedStyleKey])

  if (loading) {
    return (
      <div className="flex h-full w-full items-center justify-center text-sm text-neutral-400">
        {t('activityQuickEditMiniMap.loadingTrack')}
      </div>
    )
  }

  if (coords.length < 2) {
    return (
      <div className="flex h-full w-full items-center justify-center text-sm text-neutral-400">
        {t('activityQuickEditMiniMap.noTrack')}
      </div>
    )
  }

  return (
    <>
      {hasStyle ? (
        <div ref={mapContainerRef} className="h-full w-full" />
      ) : fallbackPoints ? (
        <svg viewBox="0 0 200 200" className="h-full w-full bg-neutral-100 dark:bg-neutral-800">
          <polyline
            points={fallbackPoints}
            fill="none"
            stroke="currentColor"
            strokeWidth="4"
            strokeLinecap="round"
            strokeLinejoin="round"
            className="text-accent-DEFAULT"
          />
        </svg>
      ) : null}
    </>
  )
}
