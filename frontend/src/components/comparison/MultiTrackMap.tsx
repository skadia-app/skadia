// MultiTrackMap — generic N-track MapLibre map.
// Reads sources from SourcesContext, hover markers from useComparisonStore.
// No fusion/comparison/recording-group specific logic.

import { useEffect, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import * as maplibregl from '@/lib/maplibre'
import type { LngLatLike } from 'maplibre-gl'
import 'maplibre-gl/dist/maplibre-gl.css'
import { useQuery } from '@tanstack/react-query'
import { apiClient } from '@/api/client'
import ColorPicker from '@/components/ColorPicker'
import { buildLayerStyle } from '@/lib/mapStyles'
import { mapRequestTransform } from '@/lib/mapRequestTransform'
import { useMapLayers } from '@/hooks/useMapLayers'
import { useCapabilities } from '@/hooks/useCapabilities'
import {
  addHeatmapLayers,
  removeHeatmapLayers,
  buildHeatmapTileUrl,
  loadHeatmapColor,
  saveHeatmapColor,
} from '@/lib/mapHeatmap'
import { getSourceLineStyle, type SourceLineStyle } from '@/lib/comparisonColors'
import { useSources } from './SourcesContext'
import { useComparisonStore } from './useComparisonStore'

// ── Props ─────────────────────────────────────────────────────────────────────

interface MultiTrackMapProps {
  showStyleSwitcher?: boolean
  showHeatmap?: boolean
  height?: string
  className?: string
}

// ── Component ─────────────────────────────────────────────────────────────────

export default function MultiTrackMap({
  showStyleSwitcher = true,
  showHeatmap: showHeatmapProp = true,
  height = '100%',
  className,
}: MultiTrackMapProps) {
  const { t } = useTranslation()
  const { visibleSources } = useSources()
  const hoverPoints = useComparisonStore(s => s.hoverPoints)

  const containerRef = useRef<HTMLDivElement>(null)
  const mapRef = useRef<maplibregl.Map | null>(null)
  const hoverMarkersRef = useRef<maplibregl.Marker[]>([])
  const pendingCameraRestoreRef = useRef<{ center: LngLatLike; zoom: number } | null>(null)
  const visibleSourcesRef = useRef(visibleSources)
  const [styleVersion, setStyleVersion] = useState(0)

  const { base } = useMapLayers()
  const { data: caps } = useCapabilities()
  const [baseStyle, setBaseStyle] = useState<string>(() => {
    try {
      const d = JSON.parse(localStorage.getItem('skadia-map-defaults') ?? '{}') as Record<string, unknown>
      return (d.baseStyle as string) ?? 'osm'
    } catch {
      return 'osm'
    }
  })

  // Sync baseStyle to DB reality: if the persisted key is no longer in base
  // (admin disabled it), fall back to base[0].
  useEffect(() => {
    if (base.length > 0 && !base.find(l => l.key === baseStyle)) {
      setBaseStyle(base[0].key)
    }
  }, [base, baseStyle])

  const selectedBaseLayer = base.find(l => l.key === baseStyle) ?? base[0]

  // Refs kept current so the map-init closure always sees the latest layer/caps.
  const selectedBaseLayerRef = useRef(selectedBaseLayer)
  const capsRef = useRef(caps)
  useEffect(() => {
    selectedBaseLayerRef.current = selectedBaseLayer
  }, [selectedBaseLayer])
  useEffect(() => {
    capsRef.current = caps
  }, [caps])

  const prevBaseStyleRef = useRef<string>(baseStyle)
  const [showHeatmapState, setShowHeatmapState] = useState(false)
  const [heatmapColor, setHeatmapColor] = useState<string>(loadHeatmapColor)

  const { data: meData } = useQuery({
    queryKey: ['me'],
    queryFn: () => apiClient<{ user_id: string }>('/me'),
    staleTime: Infinity,
  })
  const userId = meData?.user_id ?? ''

  // Keep ref in sync
  useEffect(() => {
    visibleSourcesRef.current = visibleSources
  }, [visibleSources])

  // ── Map init ────────────────────────────────────────────────────────────────
  useEffect(() => {
    if (!containerRef.current || mapRef.current) return

    const layer = selectedBaseLayerRef.current
    const initStyle = layer ? buildLayerStyle(layer, capsRef.current ?? {}) : null
    if (!initStyle) return

    const map = new maplibregl.Map({
      container: containerRef.current,
      style: initStyle as import('maplibre-gl').StyleSpecification | string,
      center: [14, 47],
      zoom: 4,
      transformRequest: mapRequestTransform,
    })

    map.addControl(new maplibregl.NavigationControl(), 'top-right')
    mapRef.current = map

    map.on('load', () => {
      fitBounds(map, visibleSourcesRef.current)
      visibleSourcesRef.current.forEach((src, idx) => addTrackLayer(map, src.id, src.color, buildCoords(src), idx))
    })

    map.on('style.load', () => {
      if (pendingCameraRestoreRef.current) {
        map.jumpTo(pendingCameraRestoreRef.current)
        pendingCameraRestoreRef.current = null
      }
      visibleSourcesRef.current.forEach((src, idx) => addTrackLayer(map, src.id, src.color, buildCoords(src), idx))
      setStyleVersion(v => v + 1)
    })

    return () => {
      hoverMarkersRef.current.forEach(m => m.remove())
      hoverMarkersRef.current = []
      map.remove()
      mapRef.current = null
    }
    // selectedBaseLayer?.key triggers init once layers arrive; mapRef.current guard prevents re-init.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [selectedBaseLayer?.key])

  // ── Style switcher ──────────────────────────────────────────────────────────
  useEffect(() => {
    const map = mapRef.current
    if (!map || prevBaseStyleRef.current === baseStyle || !selectedBaseLayer) return
    prevBaseStyleRef.current = baseStyle
    pendingCameraRestoreRef.current = {
      center: map.getCenter() as LngLatLike,
      zoom: map.getZoom(),
    }
    map.setStyle(buildLayerStyle(selectedBaseLayer, caps ?? {}) as import('maplibre-gl').StyleSpecification | string)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [baseStyle, selectedBaseLayer, caps])

  // ── Heatmap ─────────────────────────────────────────────────────────────────
  useEffect(() => {
    const map = mapRef.current
    if (!map || styleVersion === 0) return
    removeHeatmapLayers(map)
    if (showHeatmapState && userId) {
      const firstLayerId =
        visibleSourcesRef.current.length > 0 ? `track-line-${visibleSourcesRef.current[0].id}` : undefined
      addHeatmapLayers(map, buildHeatmapTileUrl(userId), heatmapColor, firstLayerId)
    }
  }, [showHeatmapState, heatmapColor, styleVersion, userId])

  // ── Track updates ───────────────────────────────────────────────────────────
  useEffect(() => {
    const map = mapRef.current
    if (!map || !map.loaded()) return

    // Render in reverse order so primary (index 0) is drawn LAST = top layer
    const reversed = [...visibleSources].reverse()
    reversed.forEach(src => {
      const idx = visibleSources.indexOf(src)
      const coords = buildCoords(src)
      const sourceId = `track-${src.id}`
      const existing = map.getSource(sourceId) as maplibregl.GeoJSONSource | undefined

      if (coords.length < 2) return

      const geojson: GeoJSON.Feature<GeoJSON.LineString> = {
        type: 'Feature',
        properties: {},
        geometry: { type: 'LineString', coordinates: coords },
      }

      if (existing) {
        existing.setData(geojson)
      } else {
        addTrackLayer(map, src.id, src.color, coords, idx)
      }
    })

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

  const handleHeatmapColorChange = (hex: string) => {
    setHeatmapColor(hex)
    saveHeatmapColor(hex)
  }

  const hasData = visibleSources.some(s => (s.streams?.length ?? 0) > 0)

  return (
    <div
      className={`relative w-full min-h-64 rounded-xl overflow-hidden border border-neutral-200 dark:border-neutral-800 ${className ?? ''}`}
      style={{ height }}
    >
      <div ref={containerRef} className="w-full h-full" />

      {/* Style switcher + heatmap */}
      {showStyleSwitcher && (
        <div className="absolute top-3 left-3 z-10 flex items-center gap-1.5 flex-wrap pointer-events-auto">
          <div className="flex items-center gap-0.5 bg-white/90 dark:bg-neutral-800/90 backdrop-blur-sm rounded-lg shadow-md p-0.5">
            {base.map(l => (
              <button
                key={l.key}
                onClick={() => setBaseStyle(l.key)}
                className={[
                  'px-2 py-1 rounded-md text-xs font-medium transition-colors cursor-pointer',
                  baseStyle === l.key
                    ? 'bg-accent-DEFAULT text-white'
                    : 'text-neutral-600 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-700',
                ].join(' ')}
              >
                {l.name}
              </button>
            ))}
          </div>
          {showHeatmapProp && (
            <div className="flex items-center gap-1 bg-white/90 dark:bg-neutral-800/90 backdrop-blur-sm rounded-lg shadow-md px-2 py-1">
              <button
                onClick={() => setShowHeatmapState(v => !v)}
                title={showHeatmapState ? t('comparisonCharts.hideHeatmap') : t('comparisonCharts.showHeatmap')}
                className={[
                  'flex items-center gap-1.5 text-xs font-medium rounded-md px-1.5 py-0.5 transition-colors cursor-pointer',
                  showHeatmapState
                    ? 'text-accent-DEFAULT'
                    : 'text-neutral-600 dark:text-neutral-300 hover:text-neutral-900 dark:hover:text-white',
                ].join(' ')}
              >
                <svg className="w-3.5 h-3.5" viewBox="0 0 24 24" fill="currentColor">
                  <path d="M12 2C8.5 6 6 9 6 13a6 6 0 0012 0c0-2.5-1-4.5-2.5-6.5C14.5 8.5 13.5 10 13 12c-.5-1.5-.5-3 0-5.5C12.5 5 12.2 3.5 12 2z" />
                </svg>
                {t('comparisonCharts.heatmap')}
              </button>
              {showHeatmapState && <ColorPicker value={heatmapColor} onChange={handleHeatmapColorChange} />}
            </div>
          )}
        </div>
      )}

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

function addTrackLayer(map: maplibregl.Map, id: string, color: string, coords: [number, number][], idx: number): void {
  const sourceId = `track-${id}`
  const layerId = `track-line-${id}`
  if (map.getSource(sourceId) || coords.length < 2) return

  const dasharray = idx % 3 === 0 ? undefined : idx % 3 === 1 ? [4, 2] : [2, 2]
  const lineWidth = idx === 0 ? 4 : idx === 1 ? 3 : 2.5

  map.addSource(sourceId, {
    type: 'geojson',
    data: { type: 'Feature', properties: {}, geometry: { type: 'LineString', coordinates: coords } },
  })
  map.addLayer({
    id: layerId,
    type: 'line',
    source: sourceId,
    layout: { 'line-join': 'round', 'line-cap': 'round' },
    paint: {
      'line-color': color,
      'line-width': lineWidth,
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
