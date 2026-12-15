import { useEffect, useState, useCallback, useMemo } from 'react'
import type * as maplibregl from '@/lib/maplibre'
import { type RouteSuggestion, type CoordRange } from '@/api/routes'
import type { useRoutePlanner } from '@/hooks/useRoutePlanner'
import { normaliseSummitProperties, TRACK_SUMMIT_ICON_IMAGE_EXPRESSION } from '@/lib/summitMarkers'
import {
  applySummitLabelStyle,
  summitLabelColors,
  summitLabelLayout,
  summitLabelMode,
  summitLabelOffset,
  summitTextField,
} from '@/lib/summitLabels'
import { SAC_COLORS, MTB_COLORS, HIGHLIGHT_COLORS, VF_COLORS, VF_UNKNOWN_COLOR } from '@/lib/scaleColors'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import type { UseBaseMapStyleMergedResult } from '@/hooks/useBaseMapStyle'
import type { MapRef } from './mapRef'
import type { StickyHighlightApi } from '@/hooks/useStickyHighlight'

// Descriptor overlay layer / source IDs
// Z-order (bottom→top):
//   LAYER_ROUTED < LAYER_VF_UNKNOWN < LAYER_SCALE_BASE < LAYER_RANGE_HIGHLIGHT < LAYER_SUMMIT_MARKERS < LAYER_HIGHLIGHT
const LAYER_VF_UNKNOWN = 'route-vf-unknown-layer'
const SOURCE_VF_UNKNOWN = 'route-vf-unknown-source'
const LAYER_SCALE_BASE = 'route-scale-base-layer'
const SOURCE_SCALE_BASE = 'route-scale-base-source'
const LAYER_RANGE_HIGHLIGHT = 'route-highlight-layer'
const SOURCE_RANGE_HIGHLIGHT = 'route-highlight-source'
// String constant matching useRouteEditor.ts LAYER_HIGHLIGHT (not exported from there).
const LAYER_ROUTE_HIGHLIGHT = 'route-planner-highlight'
const LAYER_SUMMIT_MARKERS = 'route-summit-markers-layer'
const SOURCE_SUMMIT_MARKERS = 'route-summit-markers-source'
// On-screen size of the route-planner summit markers (images are 24 CSS px).
const ROUTE_SUMMIT_ICON_PX = 18

interface DescriptorLayerOptions {
  mapRef: MapRef
  styleVersion: number
  catalog: UseBaseMapStyleMergedResult
  planner: Pick<ReturnType<typeof useRoutePlanner>, 'routeStats' | 'scaleEffective'>
  highlight: StickyHighlightApi
  activeSuggestion?: RouteSuggestion
}

export function useRouteDescriptorLayers({
  mapRef,
  styleVersion,
  catalog,
  planner,
  highlight,
  activeSuggestion,
}: DescriptorLayerOptions) {
  const { layer: selectedBaseLayer, flavor: baseFlavor } = catalog
  const { options: unitOptions } = useUnitFormatters()

  // Summit label colours follow the resolved base, not the UI theme.
  const summitLabelPaint = useMemo(
    () => summitLabelColors(selectedBaseLayer, baseFlavor),
    [selectedBaseLayer, baseFlavor],
  )
  // Route-planner summits are a subset of all summits: they never hide the
  // offline map's own peaks (label rule 3), so only rule 1 / 2 apply.
  const routeSummitTextField = useMemo(
    () => summitTextField(summitLabelMode(selectedBaseLayer, false), unitOptions),
    [selectedBaseLayer, unitOptions],
  )
  const [layersReady, setLayersReady] = useState(false)
  const [summitPinned, setSummitPinned] = useState(false)
  const [summitHovered, setSummitHovered] = useState(false)
  const summitMarkersActive = summitPinned || summitHovered
  const toggleSummitPin = useCallback(() => setSummitPinned(p => !p), [])

  useEffect(() => {
    const map = mapRef.current
    if (!map || styleVersion === 0) return
    // Create highlight layers first so each subsequent layer has its insertion anchor.
    const enforceZOrder = () => {
      const anchor = map.getLayer(LAYER_ROUTE_HIGHLIGHT) ? LAYER_ROUTE_HIGHLIGHT : undefined
      // Move from bottom to top so each subsequent moveLayer ends up below the next.
      for (const id of [LAYER_VF_UNKNOWN, LAYER_SCALE_BASE, LAYER_RANGE_HIGHLIGHT, LAYER_SUMMIT_MARKERS] as const) {
        if (map.getLayer(id)) {
          try {
            map.moveLayer(id, anchor)
          } catch {
            // Best-effort — tolerate if layer was removed between check and move.
          }
        }
      }
    }

    // 1. Range-Highlight (forest/protected descriptor-hover overlay).
    if (!map.getSource(SOURCE_RANGE_HIGHLIGHT)) {
      map.addSource(SOURCE_RANGE_HIGHLIGHT, {
        type: 'geojson',
        data: { type: 'FeatureCollection', features: [] },
      })
    }
    if (!map.getLayer(LAYER_RANGE_HIGHLIGHT)) {
      const before = map.getLayer(LAYER_ROUTE_HIGHLIGHT) ? LAYER_ROUTE_HIGHLIGHT : undefined
      map.addLayer(
        {
          id: LAYER_RANGE_HIGHLIGHT,
          type: 'line',
          source: SOURCE_RANGE_HIGHLIGHT,
          paint: {
            'line-color': [
              'match',
              ['get', 'category'],
              'forest',
              HIGHLIGHT_COLORS.forest,
              'protected',
              HIGHLIGHT_COLORS.protected,
              '#f59e0b',
            ],
            'line-width': 8,
          },
          layout: {
            'line-cap': 'round',
            'line-join': 'round',
          },
        },
        before,
      )
    }

    // 2. VF K? layer (Invariant I9 — permanently active, not pin-dependent).
    //    Renders highway=via_ferrata segments without confirmed difficulty as
    //    dashed warning stripes, regardless of whether scalePin === 'vf'.
    if (!map.getSource(SOURCE_VF_UNKNOWN)) {
      map.addSource(SOURCE_VF_UNKNOWN, {
        type: 'geojson',
        data: { type: 'FeatureCollection', features: [] },
      })
    }
    if (!map.getLayer(LAYER_VF_UNKNOWN)) {
      const before = map.getLayer(LAYER_SCALE_BASE) ? LAYER_SCALE_BASE : undefined
      map.addLayer(
        {
          id: LAYER_VF_UNKNOWN,
          type: 'line',
          source: SOURCE_VF_UNKNOWN,
          paint: {
            'line-color': VF_UNKNOWN_COLOR,
            'line-width': 6,
            'line-dasharray': [2, 2],
          },
          layout: {
            'line-cap': 'butt',
            'line-join': 'round',
          },
        },
        before,
      )
    }

    // 3. Scale-Base (SAC/MTB/VF coloured segments when a scale-pin is active).
    if (!map.getSource(SOURCE_SCALE_BASE)) {
      map.addSource(SOURCE_SCALE_BASE, {
        type: 'geojson',
        data: { type: 'FeatureCollection', features: [] },
      })
    }
    if (!map.getLayer(LAYER_SCALE_BASE)) {
      const before = map.getLayer(LAYER_RANGE_HIGHLIGHT) ? LAYER_RANGE_HIGHLIGHT : undefined
      map.addLayer(
        {
          id: LAYER_SCALE_BASE,
          type: 'line',
          source: SOURCE_SCALE_BASE,
          paint: {
            'line-color': [
              'match',
              ['get', 'level'],
              'T1',
              SAC_COLORS.T1,
              'T2',
              SAC_COLORS.T2,
              'T3',
              SAC_COLORS.T3,
              'T4',
              SAC_COLORS.T4,
              'T5',
              SAC_COLORS.T5,
              'T6',
              SAC_COLORS.T6,
              'S0',
              MTB_COLORS.S0,
              'S1',
              MTB_COLORS.S1,
              'S2',
              MTB_COLORS.S2,
              'S3',
              MTB_COLORS.S3,
              'S4',
              MTB_COLORS.S4,
              'S5',
              MTB_COLORS.S5,
              'K1',
              VF_COLORS.K1,
              'K2',
              VF_COLORS.K2,
              'K3',
              VF_COLORS.K3,
              'K4',
              VF_COLORS.K4,
              'K5',
              VF_COLORS.K5,
              'K6',
              VF_COLORS.K6,
              '#71717a',
            ],
            'line-width': 6,
          },
          layout: {
            'line-cap': 'round',
            'line-join': 'round',
          },
        },
        before,
      )
    }

    // 4. Summit markers (symbol layer — hover on summit badge in stats row).
    if (!map.getSource(SOURCE_SUMMIT_MARKERS)) {
      map.addSource(SOURCE_SUMMIT_MARKERS, {
        type: 'geojson',
        data: { type: 'FeatureCollection', features: [] },
      })
    }
    if (!map.getLayer(LAYER_SUMMIT_MARKERS)) {
      // Shared marker images (missing-image resolver set in onMapReady);
      // planned-route summits use the full slate look, shape by kind.
      map.addLayer({
        id: LAYER_SUMMIT_MARKERS,
        type: 'symbol',
        source: SOURCE_SUMMIT_MARKERS,
        layout: {
          'icon-image': TRACK_SUMMIT_ICON_IMAGE_EXPRESSION,
          'icon-size': ROUTE_SUMMIT_ICON_PX / 24,
          'icon-allow-overlap': true,
          'icon-ignore-placement': true,
          ...summitLabelLayout(routeSummitTextField, summitLabelOffset(ROUTE_SUMMIT_ICON_PX)),
        },
        paint: {
          ...summitLabelPaint,
          'text-halo-width': 1,
        },
      })
    }

    // Enforce Z-order explicitly after all addLayer calls (fixes race with useRouteEditor).
    enforceZOrder()

    setLayersReady(true)
  }, [styleVersion])
  // Use suggestion geometry while the planner is still preparing route statistics.
  const parsedCoords = useMemo<number[][]>(() => {
    if (planner.routeStats && planner.routeStats.coordinates.length >= 2) {
      return planner.routeStats.coordinates
    }
    // Fallback: activeSuggestion.geojson (suggestion flow before routeStats is set)
    return (activeSuggestion?.geojson?.features?.[0]?.geometry?.coordinates ?? []) as number[][]
  }, [planner.routeStats, activeSuggestion?.geojson])

  // scaleEffective = scalePin ?? scaleHover — hover provides a transient
  // map preview (incl. ScaleLegend), click pins persistently. Both read
  // the same range selection from routeStats.
  const scaleBaseFeatures = useMemo(() => {
    if (!planner.scaleEffective || parsedCoords.length < 2) return []
    const stats = planner.routeStats
    if (!stats) return []
    const ranges =
      planner.scaleEffective === 'sac'
        ? stats.sac_ranges
        : planner.scaleEffective === 'mtb'
          ? stats.mtb_ranges
          : planner.scaleEffective === 'vf'
            ? stats.vf_ranges
            : undefined
    if (!ranges) return []
    const features: GeoJSON.Feature[] = []
    for (const [level, levelRanges] of Object.entries(ranges)) {
      for (const r of levelRanges as CoordRange[]) {
        const slice = parsedCoords.slice(r.from, Math.min(r.to, parsedCoords.length))
        if (slice.length >= 2) {
          features.push({
            type: 'Feature',
            geometry: { type: 'LineString', coordinates: slice },
            properties: { level, category: planner.scaleEffective },
          })
        }
      }
    }
    return features
  }, [planner.scaleEffective, planner.routeStats, parsedCoords])

  useEffect(() => {
    if (!layersReady) return
    const map = mapRef.current
    if (!map) return
    const src = map.getSource(SOURCE_SCALE_BASE) as maplibregl.GeoJSONSource | undefined
    src?.setData({ type: 'FeatureCollection', features: scaleBaseFeatures })
    if (scaleBaseFeatures.length > 0) {
      const routeLine = 'route-planner-line'
      const routeCasing = 'route-planner-line-casing'
      const belowId = map.getLayer(LAYER_VF_UNKNOWN) ? LAYER_VF_UNKNOWN : LAYER_SCALE_BASE
      for (const id of [routeCasing, routeLine] as const) {
        if (map.getLayer(id)) {
          try {
            map.moveLayer(id, belowId)
          } catch (_) {
            /* layer in transition */
          }
        }
      }
    }
  }, [scaleBaseFeatures, layersReady, planner.scaleEffective, styleVersion])

  // Unknown via ferrata difficulties remain visible even without a pinned scale.
  useEffect(() => {
    if (!layersReady) return
    const map = mapRef.current
    if (!map) return
    const src = map.getSource(SOURCE_VF_UNKNOWN) as maplibregl.GeoJSONSource | undefined
    if (!src) return
    const unknown = planner.routeStats?.vf_unknown_ranges ?? []
    if (unknown.length === 0 || parsedCoords.length < 2) {
      src.setData({ type: 'FeatureCollection', features: [] })
      return
    }
    const features = unknown.map(r => ({
      type: 'Feature' as const,
      properties: {},
      geometry: {
        type: 'LineString' as const,
        coordinates: parsedCoords.slice(r.from, Math.min(r.to, parsedCoords.length)),
      },
    }))
    src.setData({ type: 'FeatureCollection', features })
  }, [planner.routeStats?.vf_unknown_ranges, parsedCoords, layersReady, styleVersion])

  // Summit markers source content (hover on summit badge)
  useEffect(() => {
    if (!layersReady) return
    const map = mapRef.current
    if (!map) return
    const src = map.getSource(SOURCE_SUMMIT_MARKERS) as maplibregl.GeoJSONSource | undefined
    const summits = summitMarkersActive ? (planner.routeStats?.summits_passed ?? []) : []
    src?.setData({
      type: 'FeatureCollection',
      features: summits.map(s => ({
        type: 'Feature' as const,
        geometry: { type: 'Point' as const, coordinates: [s.lng, s.lat] },
        properties: {
          ...normaliseSummitProperties({ name: s.name, ele_m: s.ele_m, category: s.category }),
          ele_m: s.ele_m,
          category: s.category,
        },
      })),
    })
    // Z-order: summit markers must sit above the route line (useRouteEditor adds
    // route-planner-line without beforeId, placing it above our layers).
    // On activation, explicitly move before LAYER_ROUTE_HIGHLIGHT (= above LAYER_ROUTED)
    // so summit points stay visible regardless of when useRouteEditor.addLayers ran.
    if (summits.length > 0 && map.getLayer(LAYER_SUMMIT_MARKERS)) {
      const before = map.getLayer(LAYER_ROUTE_HIGHLIGHT) ? LAYER_ROUTE_HIGHLIGHT : undefined
      try {
        map.moveLayer(LAYER_SUMMIT_MARKERS, before)
      } catch {
        /* layer in transition */
      }
    }
  }, [summitMarkersActive, planner.routeStats?.summits_passed, layersReady, styleVersion])

  // Route-planner summit labels follow base map, units and locale.
  useEffect(() => {
    const map = mapRef.current
    if (!map || !layersReady) return
    applySummitLabelStyle(map, LAYER_SUMMIT_MARKERS, routeSummitTextField, summitLabelPaint)
  }, [routeSummitTextField, summitLabelPaint, layersReady, styleVersion])

  // Highlight-Overlay source content (forest/protected descriptor-hover)
  const highlightFeatures = useMemo(() => {
    const hk = highlight.effective
    if (!hk || hk.kind !== 'descriptor') return []
    let ranges: CoordRange[] | null = null
    let category: string | undefined
    if (hk.descriptorKey === 'high_forest') {
      ranges = planner.routeStats?.forest_ranges ?? null
      category = 'forest'
    }
    if (hk.descriptorKey === 'high_protected') {
      ranges = planner.routeStats?.protected_ranges ?? null
      category = 'protected'
    }
    if (!ranges || !category) return []
    const features: GeoJSON.Feature[] = []
    for (const r of ranges) {
      const slice = parsedCoords.slice(r.from, Math.min(r.to, parsedCoords.length))
      if (slice.length >= 2) {
        features.push({
          type: 'Feature',
          geometry: { type: 'LineString', coordinates: slice },
          properties: { category },
        })
      }
    }
    return features
  }, [planner.routeStats, highlight.effective, parsedCoords])

  useEffect(() => {
    if (!layersReady) return
    const map = mapRef.current
    if (!map) return
    const src = map.getSource(SOURCE_RANGE_HIGHLIGHT) as maplibregl.GeoJSONSource | undefined
    src?.setData({ type: 'FeatureCollection', features: highlightFeatures })
  }, [highlightFeatures, layersReady, styleVersion])
  return { summitPinned, setSummitHovered, toggleSummitPin }
}
