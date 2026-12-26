import { useSportColor } from '@/lib/globalSportSettings'
import { useRef, useEffect, useImperativeHandle, forwardRef, useMemo, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { Mountain } from 'lucide-react'
import { applyMapStyle } from '@/lib/applyMapStyle'
import * as maplibregl from '@/lib/maplibre'
import { mapRequestTransform } from '@/lib/mapRequestTransform'
import { useBaseMapStyle } from '@/hooks/useBaseMapStyle'
import 'maplibre-gl/dist/maplibre-gl.css'
import { apiFetch } from '@/lib/auth'
import { sportChartColor } from '@/lib/sportColors'
import { registerSummitMarkerImages } from '@/lib/summitMarkers'
import { applySummitLabelStyle, summitLabelColors, summitLabelMode, summitTextField } from '@/lib/summitLabels'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { ActivityPartLoadError } from './ActivityPartLoadError'
import type { MultisportSummitPoi } from './highlightedPois'
import { mapToolbarButtonClass } from './mapToolbarButton'
import { addTrackSummitLayer, mapStyleReady, trackPoiPopupHtml, trackSummitFeature } from './trackSummitLayer'

const SUMMIT_SOURCE_ID = 'multisport-summits-source'
const SUMMIT_LAYER_ID = 'multisport-summits-layer'
const EMPTY_SUMMITS: MultisportSummitPoi[] = []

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
  /** Summits and passes of the sub-activities. */
  summits?: MultisportSummitPoi[]
}

export const MultisportMap = forwardRef<MultisportMapHandle, Props>(function MultisportMap(
  { activityId, className, hoveredActivityId, summits = EMPTY_SUMMITS },
  ref,
) {
  const sportColor = useSportColor()
  const trackColor = (sport: string) => sportColor(sport, sportChartColor(sport))
  const trackColorRef = useRef(trackColor)
  trackColorRef.current = trackColor
  const { t } = useTranslation()
  const { formatDistanceCompact, formatElevation, options: unitOptions } = useUnitFormatters()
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

  const {
    style: resolvedStyle,
    styleKey: resolvedStyleKey,
    layer: resolvedBaseLayer,
    flavor: baseFlavor,
  } = useBaseMapStyle()
  // Bumped whenever a (new) style has loaded and the tracks are drawn, so
  // style-dependent layers are re-added after setStyle.
  const [styleVersion, setStyleVersion] = useState(0)
  const [trackLoadError, setTrackLoadError] = useState(false)
  const [showSummits, setShowSummits] = useState(true)
  const showSummitsRef = useRef(showSummits)
  showSummitsRef.current = showSummits
  // Multisport summits are a subset: they never hide the offline map's peaks.
  const summitLabelField = useMemo(
    () => summitTextField(summitLabelMode(resolvedBaseLayer, false), unitOptions),
    [resolvedBaseLayer, unitOptions],
  )
  const summitLabelPaint = useMemo(
    () => summitLabelColors(resolvedBaseLayer, baseFlavor),
    [resolvedBaseLayer, baseFlavor],
  )
  const poiLabels = useMemo(() => ({ summit: t('trackMap.poi.summit'), pass: t('trackMap.poi.pass') }), [t])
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
    setTrackLoadError(false)
    if (!el || !initStyle) return
    appliedStyleKeyRef.current = resolvedStyleKeyRef.current
    // A new map has no style yet: keep style-dependent effects off until it loads.
    setStyleVersion(0)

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
    const unregisterSummitImages = registerSummitMarkerImages(map)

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
        const color = trackColorRef.current(feature.properties.sport_type)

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

        // Tracks may arrive after the summit layer was added: keep them below it.
        const beforeId = map.getLayer(SUMMIT_LAYER_ID) ? SUMMIT_LAYER_ID : undefined
        if (!map.getLayer(`${sourceId}-glow`)) {
          map.addLayer(
            {
              id: `${sourceId}-glow`,
              type: 'line',
              source: sourceId,
              layout: { 'line-cap': 'round', 'line-join': 'round' },
              paint: { 'line-color': color, 'line-width': 8, 'line-opacity': 0.22 },
            },
            beforeId,
          )
        }

        if (!map.getLayer(`${sourceId}-line`)) {
          map.addLayer(
            {
              id: `${sourceId}-line`,
              type: 'line',
              source: sourceId,
              layout: { 'line-cap': 'round', 'line-join': 'round' },
              paint: { 'line-color': color, 'line-width': 3 },
            },
            beforeId,
          )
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
      if (!disposed) setStyleVersion(v => v + 1)
    })

    map.on('load', async () => {
      let data: FeatureCollection
      try {
        const res = await apiFetch(`/api/v1/activities/${activityId}/combined-track`)
        if (!res.ok) {
          if (!disposed) setTrackLoadError(true)
          return
        }
        data = (await res.json()) as FeatureCollection
      } catch {
        if (!disposed) setTrackLoadError(true)
        return
      }
      if (disposed) return
      combinedDataRef.current = data
      renderCombinedTracks(data)
      setStyleVersion(v => v + 1)
    })

    return () => {
      disposed = true
      combinedDataRef.current = null
      hoverMarkerRef.current?.remove()
      hoverMarkerRef.current = null
      mapRef.current = null
      featureIdsRef.current = []
      unregisterSummitImages()
      map.remove()
    }
  }, [activityId, hasStyle])

  useEffect(() => {
    const map = mapRef.current
    if (!map || !styleVersion) return
    combinedDataRef.current?.features.forEach((feature, i) => {
      const color = trackColorRef.current(feature.properties.sport_type)
      for (const id of [`ms-track-${i}-line`, `ms-track-${i}-glow`]) {
        if (map.getLayer(id)) map.setPaintProperty(id, 'line-color', color)
      }
    })
  }, [sportColor, styleVersion])

  useEffect(() => {
    applyMapStyle(mapRef.current, resolvedStyle, resolvedStyleKey, appliedStyleKeyRef)
  }, [resolvedStyle, resolvedStyleKey])

  // Summit source, layer and handlers; re-added after every style load.
  useEffect(() => {
    const map = mapRef.current
    // A style rebuild after setStyle may still be loading; styleVersion re-runs this effect.
    if (!map || styleVersion === 0 || !mapStyleReady(map)) return

    if (!map.getSource(SUMMIT_SOURCE_ID)) {
      map.addSource(SUMMIT_SOURCE_ID, { type: 'geojson', data: { type: 'FeatureCollection', features: [] } })
    }
    addTrackSummitLayer(map, {
      id: SUMMIT_LAYER_ID,
      source: SUMMIT_SOURCE_ID,
      textField: summitLabelField,
      colors: summitLabelPaint,
      visible: showSummitsRef.current,
    })
    applySummitLabelStyle(map, SUMMIT_LAYER_ID, summitLabelField, summitLabelPaint)

    const popup = new maplibregl.Popup({ closeButton: false, closeOnClick: true, offset: 10 })
    const showPopup = (e: maplibregl.MapMouseEvent & { features?: maplibregl.MapGeoJSONFeature[] }) => {
      const props = e.features?.[0]?.properties
      if (!props) return
      popup.setLngLat(e.lngLat).setHTML(trackPoiPopupHtml(props, { formatElevation, formatDistanceCompact })).addTo(map)
    }
    const setPointer = () => {
      map.getCanvas().style.cursor = 'pointer'
    }
    const clearPointer = () => {
      map.getCanvas().style.cursor = ''
    }
    map.on('click', SUMMIT_LAYER_ID, showPopup)
    map.on('mouseenter', SUMMIT_LAYER_ID, setPointer)
    map.on('mouseleave', SUMMIT_LAYER_ID, clearPointer)
    return () => {
      popup.remove()
      if (!map.getStyle()) return
      map.off('click', SUMMIT_LAYER_ID, showPopup)
      map.off('mouseenter', SUMMIT_LAYER_ID, setPointer)
      map.off('mouseleave', SUMMIT_LAYER_ID, clearPointer)
    }
  }, [formatDistanceCompact, formatElevation, styleVersion, summitLabelField, summitLabelPaint])

  // Summit features. Kept apart from the layer effect so a hover only swaps
  // the data and leaves an open popup and the handlers alone.
  useEffect(() => {
    const map = mapRef.current
    if (!map || styleVersion === 0) return
    ;(map.getSource(SUMMIT_SOURCE_ID) as maplibregl.GeoJSONSource | undefined)?.setData({
      type: 'FeatureCollection',
      features: summits.map(p =>
        trackSummitFeature(p, {
          label: poiLabels[p.category === 'pass' ? 'pass' : 'summit'],
          active: false,
          dimmed: hoveredActivityId != null && !p.activityIds.includes(hoveredActivityId),
        }),
      ),
    })
  }, [hoveredActivityId, poiLabels, styleVersion, summits])

  // Summit visibility toggle. styleVersion: setStyle drops and re-adds the
  // layer, which must keep the toggle state.
  useEffect(() => {
    const map = mapRef.current
    if (!map || styleVersion === 0 || !map.getLayer(SUMMIT_LAYER_ID)) return
    map.setLayoutProperty(SUMMIT_LAYER_ID, 'visibility', showSummits ? 'visible' : 'none')
  }, [showSummits, styleVersion])

  useEffect(() => {
    const map = mapRef.current
    if (!map) return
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
    // styleVersion: tracks are redrawn at full opacity after a style load.
  }, [hoveredActivityId, styleVersion])

  return (
    <div className={`relative ${className ?? 'h-80 w-full rounded-lg overflow-hidden'}`}>
      <div ref={containerRef} className="h-full w-full" />
      {trackLoadError && (
        <div className="absolute inset-x-3 bottom-10 z-10 rounded-lg bg-white/95 dark:bg-neutral-900/95 p-3 shadow-md">
          <ActivityPartLoadError part="combinedTrack" />
        </div>
      )}
      {summits.length > 0 && (
        <div className="absolute top-3 left-3 z-10 flex gap-2">
          <button
            type="button"
            onClick={() => setShowSummits(p => !p)}
            className={mapToolbarButtonClass(showSummits)}
            aria-pressed={showSummits}
            title={showSummits ? t('trackMap.hideSummits') : t('trackMap.showSummits')}
          >
            <Mountain className="w-4 h-4" aria-hidden="true" />
          </button>
        </div>
      )}
    </div>
  )
})
