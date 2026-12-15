import { useRef, useEffect, useMemo } from 'react'
import { useQuery } from '@tanstack/react-query'
import type * as maplibregl from '@/lib/maplibre'
import { getTileBaseUrl } from '@/lib/mapRequestTransform'
import type { useLayerOrder } from '@/hooks/useLayerOrder'
import { apiClient } from '@/api/client'
import { fetchSummitTileVersion } from '@/api/summits'
import { enforceRouteLayersOnTop } from '@/lib/mapRouteLayers'
import {
  SUMMITS_LAYER,
  SUMMITS_VISITED_LAYER,
  summitOverlayActive,
  summitOverlayEnabled,
  syncSummitOverlay,
} from '@/lib/summitOverlay'
import { useSystemLayerVisibility } from '@/hooks/useSystemLayerVisibility'
import {
  applyOfflinePeakVisibility,
  applySummitLabelStyle,
  shouldHideOfflinePeaks,
  summitLabelColors,
  summitLabelMode,
  summitTextField,
} from '@/lib/summitLabels'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import type { UseBaseMapStyleMergedResult } from '@/hooks/useBaseMapStyle'
import type { MapOverlayState } from '@/lib/mapFilterState'
import type { MapRef } from './mapRef'

interface GeographicOverlayOptions {
  mapRef: MapRef
  styleVersion: number
  catalog: UseBaseMapStyleMergedResult
  currentUserId: string
  overlayState: MapOverlayState
  registerIds: ReturnType<typeof useLayerOrder>['registerIds']
}
export function useGeographicOverlays({
  mapRef,
  styleVersion,
  catalog,
  currentUserId,
  overlayState,
  registerIds,
}: GeographicOverlayOptions) {
  const { layer: selectedBaseLayer, style: resolvedBaseStyle, flavor: baseFlavor } = catalog
  const { options: unitOptions } = useUnitFormatters()

  // Summit label colours follow the resolved base, not the UI theme.
  const summitLabelPaint = useMemo(
    () => summitLabelColors(selectedBaseLayer, baseFlavor),
    [selectedBaseLayer, baseFlavor],
  )
  // Track which user_id was last used for each source so changes
  // (for example after loading the /me response) trigger a reload. The summit
  // source also tracks the tile version, see the summit layer effect.
  const lastSummitsSourceKey = useRef<string>('')
  const lastForestsUserId = useRef<string>('')
  const lastPoisUserId = useRef<string>('')
  // The summit tiles carry the user's visited state and are cached by URL, so the
  // URL includes a version that changes when the user's summit visits change.
  // The layer waits until the lookup has settled; a failed lookup only means
  // the URL has no version.
  const { visibility: systemLayerVisibility } = useSystemLayerVisibility()
  // The admin can disable the summits layer (layer visibility config) while
  // the user's saved overlay state still has it switched on.
  const summitsAdminEnabled = systemLayerVisibility('summits').enabled
  const { data: summitTileVersion, isPending: summitTileVersionPending } = useQuery({
    queryKey: ['summit-tile-version', currentUserId],
    queryFn: fetchSummitTileVersion,
    enabled:
      summitOverlayEnabled({ showSummits: overlayState.showSummits, adminEnabled: summitsAdminEnabled }) &&
      currentUserId !== '',
    staleTime: 0,
    refetchOnMount: 'always',
    retry: false,
  })

  const { data: visitedPoisGeoJSON } = useQuery({
    queryKey: ['visited-pois'],
    queryFn: () => apiClient<GeoJSON.FeatureCollection>('/geo/visited-pois'),
    enabled: overlayState.showVisitedPois,
  })
  // Summit layer
  // Rule 3 of the summit labels: on the offline base, the overlay showing all
  // summits hides the offline map's own peaks and labels its markers instead.
  const summitOverlayGate = useMemo(
    () => ({
      showSummits: overlayState.showSummits,
      adminEnabled: summitsAdminEnabled,
      userId: currentUserId,
      tileVersionPending: summitTileVersionPending,
    }),
    [overlayState.showSummits, summitsAdminEnabled, currentUserId, summitTileVersionPending],
  )
  // Peaks are hidden only while the summit layers are actually drawn.
  const hideOfflinePeaks = shouldHideOfflinePeaks(selectedBaseLayer, {
    overlayVisible: summitOverlayActive(summitOverlayGate),
    onlyVisited: overlayState.summitsOnlyVisited,
  })
  const overlaySummitTextField = useMemo(
    () => summitTextField(summitLabelMode(selectedBaseLayer, hideOfflinePeaks), unitOptions),
    [selectedBaseLayer, hideOfflinePeaks, unitOptions],
  )

  // The saved layer order stores maplibre ids per entry: pick up both summit
  // layers (visited last, so it stays above the unvisited markers).
  useEffect(() => {
    registerIds('summits', [SUMMITS_LAYER, SUMMITS_VISITED_LAYER])
  }, [registerIds])

  useEffect(() => {
    const map = mapRef.current
    if (!map || styleVersion === 0) return
    syncSummitOverlay(map, {
      ...summitOverlayGate,
      onlyVisited: overlayState.summitsOnlyVisited,
      tileVersion: summitTileVersion,
      tileBaseUrl: getTileBaseUrl(),
      lastSourceKey: lastSummitsSourceKey,
      textField: overlaySummitTextField,
      labelColors: summitLabelPaint,
      applyLabelStyle: id => applySummitLabelStyle(map, id, overlaySummitTextField, summitLabelPaint),

      onLayersReady: () => enforceRouteLayersOnTop(map),
    })
  }, [
    summitOverlayGate,
    overlayState.summitsOnlyVisited,
    styleVersion,
    summitTileVersion,
    overlaySummitTextField,
    summitLabelPaint,
  ])

  // Offline base: hide its own peaks while the overlay shows all summits, and
  // restore them otherwise. Built from the freshly built style object and
  // re-applied on every style reload, so it is idempotent.
  useEffect(() => {
    const map = mapRef.current
    if (!map || styleVersion === 0) return
    applyOfflinePeakVisibility(map, resolvedBaseStyle, hideOfflinePeaks)
  }, [styleVersion, resolvedBaseStyle, hideOfflinePeaks])

  // Water layer
  useEffect(() => {
    const map = mapRef.current
    if (!map || styleVersion === 0) return
    const martinBase = getTileBaseUrl()

    if (overlayState.showWaters) {
      if (!map.getSource('waters-source')) {
        map.addSource('waters-source', {
          type: 'vector',
          tiles: [`${martinBase}/waters/{z}/{x}/{y}`],
          minzoom: 0,
          maxzoom: 14,
        })
      }
      if (!map.getLayer('waters-layer')) {
        map.addLayer({
          id: 'waters-layer',
          type: 'line',
          source: 'waters-source',
          'source-layer': 'waters',
          minzoom: 8,
          paint: {
            'line-color': '#3b82f6',
            'line-width': ['interpolate', ['linear'], ['zoom'], 8, 1, 14, 2] as maplibregl.ExpressionSpecification,
            'line-opacity': 0.6,
          },
        })
      }

      enforceRouteLayersOnTop(map)
    } else {
      if (map.getLayer('waters-layer')) map.removeLayer('waters-layer')
      if (map.getSource('waters-source')) map.removeSource('waters-source')
    }
  }, [overlayState.showWaters, styleVersion])

  // Forest layer
  useEffect(() => {
    const map = mapRef.current
    if (!map || styleVersion === 0) return
    const martinBase = getTileBaseUrl()
    const forestTileUrl = `${martinBase}/forests/{z}/{x}/{y}?user_id=${encodeURIComponent(currentUserId)}`

    if (overlayState.showForests) {
      // Per-user tiles: wait for the user id (see the summit layer).
      if (!currentUserId) return
      // Reload source when user_id changed.
      if (map.getSource('forests-source') && lastForestsUserId.current !== currentUserId) {
        if (map.getLayer('forests-layer')) map.removeLayer('forests-layer')
        map.removeSource('forests-source')
      }
      if (!map.getSource('forests-source')) {
        map.addSource('forests-source', {
          type: 'vector',
          tiles: [forestTileUrl],
          minzoom: 0,
          maxzoom: 14,
        })
        lastForestsUserId.current = currentUserId
      }
      if (!map.getLayer('forests-layer')) {
        map.addLayer({
          id: 'forests-layer',
          type: 'line',
          source: 'forests-source',
          'source-layer': 'forests',
          minzoom: 9,
          paint: {
            'line-color': ['case', ['get', 'visited'], '#22c55e', '#9ca3af'] as maplibregl.ExpressionSpecification,
            'line-width': 1.5,
            'line-opacity': 0.8,
          },
        })
      }

      enforceRouteLayersOnTop(map)
    } else {
      if (map.getLayer('forests-layer')) map.removeLayer('forests-layer')
      if (map.getSource('forests-source')) map.removeSource('forests-source')
    }
  }, [overlayState.showForests, styleVersion, currentUserId])

  // Visited refreshment stop layer
  useEffect(() => {
    const map = mapRef.current
    if (!map || styleVersion === 0) return

    if (overlayState.showVisitedPois && visitedPoisGeoJSON) {
      if (map.getSource('visited-pois-source')) {
        ;(map.getSource('visited-pois-source') as maplibregl.GeoJSONSource).setData(visitedPoisGeoJSON)
      } else {
        map.addSource('visited-pois-source', { type: 'geojson', data: visitedPoisGeoJSON })
      }
      if (!map.getLayer('visited-pois-layer')) {
        map.addLayer({
          id: 'visited-pois-layer',
          type: 'circle',
          source: 'visited-pois-source',
          paint: {
            'circle-radius': 8,
            'circle-color': '#f97316',
            'circle-stroke-color': 'white',
            'circle-stroke-width': 2,
          },
        })
      }

      enforceRouteLayersOnTop(map)
    } else {
      if (map.getLayer('visited-pois-layer')) map.removeLayer('visited-pois-layer')
      if (map.getSource('visited-pois-source')) map.removeSource('visited-pois-source')
    }
  }, [overlayState.showVisitedPois, visitedPoisGeoJSON, styleVersion])

  // POIs layer (Martin MVT)
  useEffect(() => {
    const map = mapRef.current
    if (!map || styleVersion === 0) return
    const martinBase = getTileBaseUrl()

    if (overlayState.showAmenities) {
      const poisTileUrl = `${martinBase}/pois_mvt/{z}/{x}/{y}`

      // Reload source when user_id changes
      if (map.getSource('pois-source') && lastPoisUserId.current !== currentUserId) {
        if (map.getLayer('pois-layer')) map.removeLayer('pois-layer')
        map.removeSource('pois-source')
      }
      if (!map.getSource('pois-source')) {
        map.addSource('pois-source', {
          type: 'vector',
          tiles: [poisTileUrl],
          minzoom: 0,
          maxzoom: 14,
        })
        lastPoisUserId.current = currentUserId
      }
      if (!map.getLayer('pois-layer')) {
        map.addLayer({
          id: 'pois-layer',
          type: 'circle',
          source: 'pois-source',
          'source-layer': 'pois_mvt',
          minzoom: 10,
          paint: {
            'circle-color': '#f97316',
            'circle-radius': 6,
            'circle-stroke-width': 1.5,
            'circle-stroke-color': '#fff',
          },
        })
      }

      enforceRouteLayersOnTop(map)
    } else {
      if (map.getLayer('pois-layer')) map.removeLayer('pois-layer')
      if (map.getSource('pois-source')) map.removeSource('pois-source')
    }
  }, [overlayState.showAmenities, styleVersion, currentUserId])
}
