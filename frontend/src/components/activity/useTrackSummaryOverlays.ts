import { useEffect, useMemo, useRef, type RefObject } from 'react'
import type { TFunction } from 'i18next'
import * as maplibregl from '@/lib/maplibre'
import type { UseBaseMapStyleResult } from '@/hooks/useBaseMapStyle'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import {
  applySummitLabelStyle,
  summitLabelColors,
  summitLabelMode,
  summitTextField,
  type SummitLabelColors,
} from '@/lib/summitLabels'
import type { HighlightedPoi, HighlightedPoiCategory, HighlightedPoiHoverKind } from './highlightedPois'
import {
  addTrackSummitLayer,
  mapStyleReady,
  trackPoiPopupHtml,
  trackSummitFeature,
  type PoiPopupFormatters,
} from './trackSummitLayer'
import { ensureTrackRangeHighlightLayers } from './trackMapRangeLayers'

const SUMMARY_SUMMIT_SOURCE_ID = 'activity-track-summary-summits-source'
const SUMMARY_SUMMIT_LAYER_ID = 'activity-track-summary-summits-layer'
const SUMMARY_POI_SOURCE_ID = 'activity-track-summary-pois-source'
const SUMMARY_POI_LAYER_ID = 'activity-track-summary-pois-layer'

function highlightedPoiKind(category: HighlightedPoiCategory): HighlightedPoiHoverKind {
  if (category === 'summit' || category === 'pass') return 'summit'
  if (category === 'still_water' || category === 'flowing_water') return 'water'
  return 'settlement'
}

function ensureSummarySource(map: maplibregl.Map, id: string) {
  if (!map.getSource(id)) map.addSource(id, { type: 'geojson', data: { type: 'FeatureCollection', features: [] } })
}

function ensureSummaryLayers(
  map: maplibregl.Map,
  summitLabelField: maplibregl.ExpressionSpecification,
  summitLabelPaint: SummitLabelColors,
  showSummits: boolean,
) {
  ensureSummarySource(map, SUMMARY_SUMMIT_SOURCE_ID)
  // Stronger active/dimmed contrast than the quiet POI layer below — pulls
  // the eye to summits/passes when the user hovers the matching pill.
  addTrackSummitLayer(map, {
    id: SUMMARY_SUMMIT_LAYER_ID,
    source: SUMMARY_SUMMIT_SOURCE_ID,
    textField: summitLabelField,
    colors: summitLabelPaint,
    visible: showSummits,
  })
  applySummitLabelStyle(map, SUMMARY_SUMMIT_LAYER_ID, summitLabelField, summitLabelPaint)

  ensureSummarySource(map, SUMMARY_POI_SOURCE_ID)
  if (!map.getLayer(SUMMARY_POI_LAYER_ID)) {
    // Water/settlement markers stay visually static — only the popover list
    // reacts to hover. User decision: keep map quiet, only summits pop.
    map.addLayer({
      id: SUMMARY_POI_LAYER_ID,
      type: 'circle',
      source: SUMMARY_POI_SOURCE_ID,
      paint: {
        'circle-radius': 4,
        'circle-color': [
          'match',
          ['get', 'category'],
          'still_water',
          '#0ea5e9',
          'flowing_water',
          '#38bdf8',
          'settlement',
          '#64748b',
          '#64748b',
        ],
        'circle-opacity': 0.68,
        'circle-stroke-color': '#ffffff',
        'circle-stroke-width': 1.5,
      },
    })
  }
  // Insert the range overlays below the POI markers after the summary layers exist.
  ensureTrackRangeHighlightLayers(map, SUMMARY_SUMMIT_LAYER_ID)
}

function updateSummaryFeatures(
  map: maplibregl.Map,
  highlightedPois: HighlightedPoi[],
  highlightedPoiHoverKind: HighlightedPoiHoverKind | null,
  poiLabels: Record<HighlightedPoiCategory, string>,
) {
  const summitFeatures = highlightedPois
    .filter(p => p.category === 'summit' || p.category === 'pass')
    .map(p =>
      trackSummitFeature(p, {
        label: poiLabels[p.category],
        active: highlightedPoiHoverKind === highlightedPoiKind(p.category),
        dimmed: highlightedPoiHoverKind != null && highlightedPoiHoverKind !== highlightedPoiKind(p.category),
      }),
    )
  // Water features carry no active/dimmed flags — paint is static.
  // Settlements (`category: 'settlement'`) are intentionally dropped from the
  // map: they're areas, not points, so a single dot at the geocoded centre
  // is misleading. The settlement count still surfaces via the StatsRow
  // pill / popover list.
  const quietPoiFeatures = highlightedPois
    .filter(p => p.category !== 'summit' && p.category !== 'pass' && p.category !== 'settlement')
    .map(p => ({
      type: 'Feature' as const,
      geometry: { type: 'Point' as const, coordinates: [p.lng, p.lat] },
      properties: {
        ...p,
        kind: highlightedPoiKind(p.category),
        label: poiLabels[p.category],
      },
    }))

  ;(map.getSource(SUMMARY_SUMMIT_SOURCE_ID) as maplibregl.GeoJSONSource | undefined)?.setData({
    type: 'FeatureCollection',
    features: summitFeatures,
  })
  ;(map.getSource(SUMMARY_POI_SOURCE_ID) as maplibregl.GeoJSONSource | undefined)?.setData({
    type: 'FeatureCollection',
    features: quietPoiFeatures,
  })
}

function attachSummaryPopups(map: maplibregl.Map, { formatDistanceCompact, formatElevation }: PoiPopupFormatters) {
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

  const layers = [SUMMARY_SUMMIT_LAYER_ID, SUMMARY_POI_LAYER_ID]
  for (const layer of layers) {
    map.on('click', layer, showPopup)
    map.on('mouseenter', layer, setPointer)
    map.on('mouseleave', layer, clearPointer)
  }
  return () => {
    popup.remove()
    if (!map.getStyle()) return
    for (const layer of layers) {
      map.off('click', layer, showPopup)
      map.off('mouseenter', layer, setPointer)
      map.off('mouseleave', layer, clearPointer)
    }
  }
}

interface SummaryOverlays {
  t: TFunction
  mapRef: RefObject<maplibregl.Map | null>
  mapLoaded: boolean
  hasTrack: boolean
  styleVersion: number
  highlightedPois: HighlightedPoi[]
  highlightedPoiHoverKind: HighlightedPoiHoverKind | null
  resolvedBaseLayer: UseBaseMapStyleResult['layer']
  baseFlavor: UseBaseMapStyleResult['flavor']
  showSummits: boolean
}

/** Owns the summary POI layers, labels and popups across style rebuilds. */
export function useTrackSummaryOverlays({
  t,
  mapRef,
  mapLoaded,
  hasTrack,
  styleVersion,
  highlightedPois,
  highlightedPoiHoverKind,
  resolvedBaseLayer,
  baseFlavor,
  showSummits,
}: SummaryOverlays) {
  const { formatDistanceCompact, formatElevation, options: unitOptions } = useUnitFormatters()
  const showSummitsRef = useRef(showSummits)
  showSummitsRef.current = showSummits
  const hasSummarySummitPois = highlightedPois.some(p => p.category === 'summit' || p.category === 'pass')
  const poiLabels = useMemo<Record<HighlightedPoiCategory, string>>(
    () => ({
      summit: t('trackMap.poi.summit'),
      pass: t('trackMap.poi.pass'),
      still_water: t('trackMap.poi.stillWater'),
      flowing_water: t('trackMap.poi.flowingWater'),
      settlement: t('trackMap.poi.settlement'),
    }),
    [t],
  )
  // Activity summits are a subset: they never hide the offline map's peaks.
  const summitLabelField = useMemo(
    () => summitTextField(summitLabelMode(resolvedBaseLayer, false), unitOptions),
    [resolvedBaseLayer, unitOptions],
  )
  const summitLabelPaint = useMemo(
    () => summitLabelColors(resolvedBaseLayer, baseFlavor),
    [resolvedBaseLayer, baseFlavor],
  )

  useEffect(() => {
    const map = mapRef.current
    // Rebuild after a style change but not while that style is still parsing.
    if (!map || !mapLoaded || !hasTrack || !mapStyleReady(map)) return
    ensureSummaryLayers(map, summitLabelField, summitLabelPaint, showSummitsRef.current)
    updateSummaryFeatures(map, highlightedPois, highlightedPoiHoverKind, poiLabels)
    return attachSummaryPopups(map, { formatDistanceCompact, formatElevation })
  }, [
    mapRef,
    formatDistanceCompact,
    formatElevation,
    hasTrack,
    hasSummarySummitPois,
    highlightedPoiHoverKind,
    highlightedPois,
    mapLoaded,
    poiLabels,
    styleVersion,
    summitLabelField,
    summitLabelPaint,
  ])

  // Summit layer visibility — toggleable via toolbar button. styleVersion:
  // setStyle drops and re-adds the layer, which must keep the toggle state.
  useEffect(() => {
    const map = mapRef.current
    if (!map || !mapLoaded) return
    const visibility = showSummits ? 'visible' : 'none'
    if (map.getLayer(SUMMARY_SUMMIT_LAYER_ID)) {
      map.setLayoutProperty(SUMMARY_SUMMIT_LAYER_ID, 'visibility', visibility)
    }
  }, [showSummits, mapLoaded, styleVersion])
  return hasSummarySummitPois
}
