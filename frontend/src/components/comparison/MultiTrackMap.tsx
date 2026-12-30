// MultiTrackMap — generic N-track MapLibre map.
// Reads sources from SourcesContext, hover markers from useComparisonStore.
// No fusion/comparison/recording-group specific logic.

import { useEffect, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { applyMapStyle } from '@/lib/applyMapStyle'
import * as maplibregl from '@/lib/maplibre'
import type { LngLatLike } from 'maplibre-gl'
import 'maplibre-gl/dist/maplibre-gl.css'
import { mapRequestTransform } from '@/lib/mapRequestTransform'
import { loadDefaultBaseStyle } from '@/lib/mapDefaults'
import { MapLayerButtons } from '@/components/MapLayerGroups'
import { MapCloseButton, MapToolbar } from '@/components/MapToolbar'
import { useBaseMapStyle } from '@/hooks/useBaseMapStyle'
import { getSourceLineStyle, type SourceLineStyle } from '@/lib/comparisonColors'
import { mapStyleReady } from '@/components/activity/trackSummitLayer'
import { useSources, type SourceInfo } from './SourcesContext'
import { useComparisonStore } from './useComparisonStore'

// ── Props ─────────────────────────────────────────────────────────────────────

interface MultiTrackMapProps {
  showStyleSwitcher?: boolean
  height?: string
  className?: string
  /** Set in full screen: shows a button that closes the map. */
  onClose?: () => void
}

// ── Component ─────────────────────────────────────────────────────────────────

export default function MultiTrackMap({
  showStyleSwitcher = true,
  height = '100%',
  className,
  onClose,
}: MultiTrackMapProps) {
  const { t } = useTranslation()
  const { visibleSources } = useSources()
  const hoverPoints = useComparisonStore(s => s.hoverPoints)

  const containerRef = useRef<HTMLDivElement>(null)
  const mapRef = useRef<maplibregl.Map | null>(null)
  const hoverMarkersRef = useRef<maplibregl.Marker[]>([])
  const drawnTracksRef = useRef(new Set<string>())
  const pendingCameraRestoreRef = useRef<{ center: LngLatLike; zoom: number } | null>(null)
  const visibleSourcesRef = useRef(visibleSources)

  const [baseStyle, setBaseStyle] = useState<string>(loadDefaultBaseStyle)
  const {
    baseLayers: base,
    style: resolvedStyle,
    styleKey: resolvedStyleKey,
    selectedKey,
  } = useBaseMapStyle({ selectedKey: baseStyle })

  // Refs kept current so the map-init closure always sees the latest style.
  const resolvedStyleRef = useRef(resolvedStyle)
  const resolvedStyleKeyRef = useRef(resolvedStyleKey)
  resolvedStyleRef.current = resolvedStyle
  resolvedStyleKeyRef.current = resolvedStyleKey
  const hasStyle = resolvedStyle !== null
  const appliedStyleKeyRef = useRef<string | null>(null)
  // Keep ref in sync
  useEffect(() => {
    visibleSourcesRef.current = visibleSources
  }, [visibleSources])

  // ── Map init ────────────────────────────────────────────────────────────────
  useEffect(() => {
    if (!containerRef.current || mapRef.current) return

    const initStyle = resolvedStyleRef.current
    if (!initStyle) return
    appliedStyleKeyRef.current = resolvedStyleKeyRef.current

    const map = new maplibregl.Map({
      container: containerRef.current,
      style: initStyle,
      center: [14, 47],
      zoom: 4,
      transformRequest: mapRequestTransform,
    })

    map.addControl(new maplibregl.NavigationControl(), 'top-right')
    mapRef.current = map

    map.on('load', () => {
      fitBounds(map, visibleSourcesRef.current)
      syncTracks(map, visibleSourcesRef.current, drawnTracksRef.current)
    })

    map.on('style.load', () => {
      if (pendingCameraRestoreRef.current) {
        map.jumpTo(pendingCameraRestoreRef.current)
        pendingCameraRestoreRef.current = null
      }
      syncTracks(map, visibleSourcesRef.current, drawnTracksRef.current)
    })

    return () => {
      hoverMarkersRef.current.forEach(m => m.remove())
      hoverMarkersRef.current = []
      map.remove()
      mapRef.current = null
    }
    // hasStyle flips false -> true once layers+capabilities finish loading; mapRef.current guard prevents re-init.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [hasStyle])

  // ── Style switcher ──────────────────────────────────────────────────────────
  useEffect(() => {
    const map = mapRef.current
    if (!map) return
    applyMapStyle(map, resolvedStyle, resolvedStyleKey, appliedStyleKeyRef, () => {
      pendingCameraRestoreRef.current = {
        center: map.getCenter() as LngLatLike,
        zoom: map.getZoom(),
      }
    })
  }, [resolvedStyle, resolvedStyleKey])

  // ── Track updates ───────────────────────────────────────────────────────────
  useEffect(() => {
    const map = mapRef.current
    // Not map.loaded(): that is false while tiles load, and the change would be lost.
    if (!map || !mapStyleReady(map)) return

    syncTracks(map, visibleSources, drawnTracksRef.current)
    fitBounds(map, visibleSources, { animate: true })
  }, [visibleSources])

  // ── Hover markers ───────────────────────────────────────────────────────────
  // Reposition existing markers via setLngLat() to avoid DOM thrashing at 60fps.
  // Only create/remove marker DOM elements when the source count changes.
  useEffect(() => {
    const map = mapRef.current
    const points = hoverPoints ?? []
    const existing = hoverMarkersRef.current

    // Add markers for any new sources (count grew)
    for (let i = existing.length; i < points.length; i++) {
      const el = document.createElement('div')
      el.style.width = '10px'
      el.style.height = '10px'
      el.style.borderRadius = '50%'
      el.style.backgroundColor = 'white'
      el.style.border = `2px solid ${points[i].color}`
      el.style.boxShadow = `0 0 4px ${points[i].color}`
      const marker = new maplibregl.Marker({ element: el }).setLngLat([points[i].lng, points[i].lat])
      if (map) marker.addTo(map)
      existing.push(marker)
    }

    // Remove markers for sources that no longer exist (count shrank)
    while (existing.length > points.length) {
      existing.pop()!.remove()
    }

    // Reposition + update color for all remaining markers
    points.forEach((point, i) => {
      existing[i].setLngLat([point.lng, point.lat])
      const el = existing[i].getElement()
      el.style.border = `2px solid ${point.color}`
      el.style.boxShadow = `0 0 4px ${point.color}`
    })
  }, [hoverPoints])

  const hasData = visibleSources.some(s => (s.streams?.length ?? 0) > 0)

  return (
    <div
      className={`relative w-full min-h-64 rounded-xl overflow-hidden border border-neutral-200 dark:border-neutral-800 ${className ?? ''}`}
      style={{ height }}
    >
      <div ref={containerRef} className="w-full h-full" />

      {showStyleSwitcher && (
        <MapToolbar buttons={onClose ? 1 : 0}>
          <MapLayerButtons layers={base} selectedKey={selectedKey} onSelect={setBaseStyle} />
        </MapToolbar>
      )}
      {onClose && <MapCloseButton title={t('workshopOperations.recordingGroup.closeEsc')} onClose={onClose} />}

      {/* Legend */}
      {hasData && (
        <div className="absolute bottom-3 left-3 bg-white/90 dark:bg-neutral-900/90 backdrop-blur-sm rounded-lg px-3 py-2 space-y-1 pointer-events-none">
          {visibleSources.map((src, idx) => {
            const lineStyle = getSourceLineStyle(idx)
            return (
              <div key={src.id} className="flex items-center gap-2">
                <LegendLine color={src.color} lineStyle={lineStyle} />
                <span className="text-xs text-neutral-700 dark:text-neutral-300">{src.label}</span>
              </div>
            )
          })}
        </div>
      )}

      {/* Empty state */}
      {!hasData && (
        <div className="absolute inset-0 flex items-center justify-center pointer-events-none">
          <span className="text-xs text-neutral-400 bg-white/80 dark:bg-neutral-900/80 px-3 py-1.5 rounded-lg">
            {t('comparisonCharts.loadingGpsData')}
          </span>
        </div>
      )}
    </div>
  )
}

// ── Legend line indicator ─────────────────────────────────────────────────────

function LegendLine({ color, lineStyle }: { color: string; lineStyle: SourceLineStyle }) {
  if (lineStyle === 'solid') {
    return (
      <div className="rounded-full flex-shrink-0" style={{ backgroundColor: color, width: '16px', height: '3px' }} />
    )
  }
  if (lineStyle === 'dashed') {
    return (
      <svg width="16" height="3" viewBox="0 0 16 3" fill="none" className="flex-shrink-0">
        <line x1="0" y1="1.5" x2="16" y2="1.5" stroke={color} strokeWidth="2" strokeDasharray="4 2" />
      </svg>
    )
  }
  return (
    <svg width="16" height="3" viewBox="0 0 16 3" fill="none" className="flex-shrink-0">
      <line x1="0" y1="1.5" x2="16" y2="1.5" stroke={color} strokeWidth="2" strokeDasharray="2 2" />
    </svg>
  )
}

// ── Helpers ───────────────────────────────────────────────────────────────────

function buildCoords(src: { streams?: import('@/api/types').StreamPoint[] }): [number, number][] {
  if (!src.streams) return []
  return src.streams.filter(p => p.lat != null && p.lng != null).map(p => [p.lng!, p.lat!])
}

/**
 * Brings the track layers in line with the sources: tracks of sources that are
 * gone are removed, colors, widths and stacking follow the order of the sources.
 * `drawn` holds the IDs of the tracks on the map.
 */
function syncTracks(map: maplibregl.Map, sources: SourceInfo[], drawn: Set<string>): void {
  const tracks = sources
    .map((src, idx) => ({ src, idx, coords: buildCoords(src) }))
    .filter(track => track.coords.length >= 2)

  const wanted = new Set(tracks.map(track => track.src.id))
  for (const id of drawn) {
    if (wanted.has(id)) continue
    if (map.getLayer(`track-line-${id}`)) map.removeLayer(`track-line-${id}`)
    if (map.getSource(`track-${id}`)) map.removeSource(`track-${id}`)
    drawn.delete(id)
  }

  // Render in reverse order so primary (index 0) is drawn LAST = top layer
  for (const { src, idx, coords } of tracks.reverse()) {
    const existing = map.getSource(`track-${src.id}`) as maplibregl.GeoJSONSource | undefined
    if (existing) {
      existing.setData(lineFeature(coords))
      const layerId = `track-line-${src.id}`
      map.setPaintProperty(layerId, 'line-color', src.color)
      map.setPaintProperty(layerId, 'line-width', trackWidth(idx))
      map.setPaintProperty(layerId, 'line-dasharray', trackDasharray(idx))
      map.moveLayer(layerId)
    } else {
      addTrackLayer(map, src.id, src.color, coords, idx)
    }
    drawn.add(src.id)
  }
}

function lineFeature(coords: [number, number][]): GeoJSON.Feature<GeoJSON.LineString> {
  return { type: 'Feature', properties: {}, geometry: { type: 'LineString', coordinates: coords } }
}

function trackDasharray(idx: number): number[] | undefined {
  return idx % 3 === 0 ? undefined : idx % 3 === 1 ? [4, 2] : [2, 2]
}

function trackWidth(idx: number): number {
  return idx === 0 ? 4 : idx === 1 ? 3 : 2.5
}

function addTrackLayer(map: maplibregl.Map, id: string, color: string, coords: [number, number][], idx: number): void {
  const sourceId = `track-${id}`
  const layerId = `track-line-${id}`
  const dasharray = trackDasharray(idx)

  map.addSource(sourceId, { type: 'geojson', data: lineFeature(coords) })
  map.addLayer({
    id: layerId,
    type: 'line',
    source: sourceId,
    layout: { 'line-join': 'round', 'line-cap': 'round' },
    paint: {
      'line-color': color,
      'line-width': trackWidth(idx),
      'line-opacity': 0.88,
      ...(dasharray ? { 'line-dasharray': dasharray } : {}),
    },
  })
}

function fitBounds(
  map: maplibregl.Map,
  sources: { streams?: import('@/api/types').StreamPoint[] }[],
  opts: { animate?: boolean } = {},
): void {
  const allPoints = sources.flatMap(s => (s.streams ?? []).filter(p => p.lat != null && p.lng != null))
  if (allPoints.length === 0) return
  const bounds = new maplibregl.LngLatBounds()
  allPoints.forEach(p => bounds.extend([p.lng!, p.lat!]))
  map.fitBounds(bounds, { padding: 40, maxZoom: 16, duration: opts.animate ? 800 : 0 })
}
