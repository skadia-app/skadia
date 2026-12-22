import { useRef, useEffect, useState, useCallback, useMemo } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { useNavigate, useLocation } from 'react-router-dom'
import { buildRasterSource, mapLayerId } from '@/lib/mapLayerSource'
import { opacityPercentToFloat } from '@/lib/mapStyles'
import { isOwnMapLayer, userLayerToMapLayer } from '@/lib/userMapLayer'
import { featureAvailable } from '@/lib/deploymentCapabilities'
import { mapLayerStackDiff } from '@/lib/mapLayerStackDiff'
import { useCapabilities } from '@/hooks/useCapabilities'
import { useMapLayersMerged } from '@/hooks/useMapLayers'
import { useUserMapLayers, useUserMapLayersMutations } from '@/hooks/useUserMapLayers'
import { useLayerOrder } from '@/hooks/useLayerOrder'
import type { MapLayer, UserMapLayer } from '@/api/mapLayers'
import { useCurrentUserId } from '@/providers/UserProvider'
import { useCoverageOverlays } from '@/hooks/useCoverageOverlays'
import type { LayerPanelProps } from '@/components/LayerPanel'
import type { MapOverlayState } from '@/lib/mapFilterState'
import type { MapRef } from './mapRef'
import type * as maplibregl from '@/lib/maplibre'
import { reconcileMapLayerOrder } from './mapLayerOrder'

const defaultOverlayState: MapOverlayState = {
  showSummits: false,
  summitsOnlyVisited: false,
  showWaters: false,
  showForests: false,
  showVisitedPois: false,
  showAmenities: false,
  showSegmentsOverlay: false,
}

export function useLayerPanel(mapRef: MapRef, styleVersion: number) {
  const navigate = useNavigate()
  const location = useLocation()
  const queryClient = useQueryClient()
  const { data: caps } = useCapabilities()
  // Overlay re-apply: track the previous stack to compute minimal diffs.
  const prevOverlayStackRef = useRef<MapLayer[]>([])
  // Enabled overlays of the instance and of the user, as drawn on the map.
  const { overlay: overlayLayers } = useMapLayersMerged()
  // The panel also lists the user's overlays that are switched off.
  const { data: userLayersData } = useUserMapLayers()

  const {
    layerEntries,
    registerIds,
    addUserEntry,
    removeUserEntry,
    moveTo: moveLayerTo,
    changeZone: changeLayerZone,
    applyOrder,
  } = useLayerOrder()

  // Ref-stable handle on applyOrder so effects can call it without taking
  // applyOrder into their dep array (which would cause re-fire loops).
  const applyOrderRef = useRef(applyOrder)
  applyOrderRef.current = applyOrder
  // Keep the session settings when a new style replaces the raster layers.
  const [sysOverlayEnabled, setSysOverlayEnabled] = useState<Record<string, boolean>>({})
  const [sysOverlayOpacity, setSysOverlayOpacity] = useState<Record<string, number>>({})

  // System-overlay + user-custom stack re-apply
  //
  // Runs whenever the overlays of the instance or of the user change.
  // Uses mapLayerStackDiff to compute minimal add/remove/replace operations so
  // MapLibre only re-fetches tiles for layers that actually changed.
  //
  // Place raster overlays below GPS tracks.
  useEffect(() => {
    const map = mapRef.current
    if (!map || styleVersion === 0) return

    const BEFORE_ID = map.getLayer('gps-track-line-casing') ? 'gps-track-line-casing' : undefined

    function applyStackOp(op: import('@/lib/mapLayerStackDiff').StackDiffOp) {
      if (!map) return
      const l = op.layer
      const id = mapLayerId(l)
      const opacity = (isOwnMapLayer(l) ? undefined : sysOverlayOpacity[l.key]) ?? l.default_opacity ?? 100
      if (op.op === 'paint-update') {
        if (map.getLayer(id)) {
          try {
            map.setPaintProperty(id, 'raster-opacity', opacityPercentToFloat(opacity))
          } catch {
            /* layer might be transient */
          }
        }
        return
      }
      if (op.op === 'remove' || op.op === 'replace') {
        if (map.getLayer(id)) map.removeLayer(id)
        if (map.getSource(id)) map.removeSource(id)
      }
      if (op.op === 'add' || op.op === 'replace') {
        const source = buildRasterSource(l)
        if (source === null) return
        if (!map.getSource(id)) {
          map.addSource(id, source)
        }
        if (!map.getLayer(id)) {
          map.addLayer(
            {
              id,
              type: 'raster',
              source: id,
              layout: { visibility: !isOwnMapLayer(l) && !sysOverlayEnabled[l.key] ? 'none' : 'visible' },
              paint: { 'raster-opacity': opacityPercentToFloat(opacity) },
            },
            BEFORE_ID,
          )
        }
      }
    }

    // Raster overlays only: MapLibre cannot combine a vector_style overlay with
    // the style of the base map.
    const next = overlayLayers.filter(l => l.source_kind === 'raster_tiles')
    // A style reload can remove the layers even when the catalog is unchanged.
    const mounted = prevOverlayStackRef.current.filter(layer => map.getLayer(mapLayerId(layer)))
    const ops = mapLayerStackDiff(mounted, next)
    for (const op of ops) {
      applyStackOp(op)
    }
    prevOverlayStackRef.current = next

    // Re-apply layer ordering whenever overlays were added or replaced.
    // Without this, addLayer's BEFORE_ID anchor (gps-track-line-casing or top-of-stack)
    // wins over the user-controlled order in layerEntries, and overlay positions
    // drift to the top whenever the user's layers are refetched (toggles, opacity, etc.).
    // paint-update keeps the layer in place, so no reorder needed.
    if (ops.some(op => op.op === 'add' || op.op === 'replace')) {
      requestAnimationFrame(() => {
        const m = mapRef.current
        if (!m) return
        reconcileMapLayerOrder(m, applyOrderRef.current)
      })
    }
  }, [mapRef, styleVersion, overlayLayers, sysOverlayEnabled, sysOverlayOpacity])
  const restoreOrder = useCallback((map: maplibregl.Map) => void reconcileMapLayerOrder(map, applyOrderRef.current), [])
  const coverageTilesAvailable = featureAvailable(caps, 'coverage_tiles')
  const {
    coverageState,
    updateComposite,
    toggleLayer: toggleCoverageLayer,
  } = useCoverageOverlays(mapRef.current, styleVersion, coverageTilesAvailable, restoreOrder)

  useEffect(() => {
    if (styleVersion === 0 || !coverageTilesAvailable) return
    registerIds('coverage-nature', [
      'coverage-landuse-layer',
      'coverage-forest-layer',
      'coverage-water-layer',
      'coverage-river_proximity-layer',
      'coverage-protected-layer',
    ])
    registerIds('coverage-noise', ['coverage-noise-layer'])
    registerIds('coverage-traffic', ['coverage-urbanization-layer', 'coverage-traffic-layer'])
  }, [styleVersion, coverageTilesAvailable, registerIds])
  const [overlayState, setOverlayState] = useState<MapOverlayState>(() => {
    try {
      const saved = localStorage.getItem('skadia-map-overlays')
      return saved ? { ...defaultOverlayState, ...JSON.parse(saved) } : defaultOverlayState
    } catch {
      return defaultOverlayState
    }
  })

  const updateOverlay = useCallback((key: keyof MapOverlayState, value: boolean) => {
    setOverlayState(prev => {
      const next = { ...prev, [key]: value }
      localStorage.setItem('skadia-map-overlays', JSON.stringify(next))
      return next
    })
  }, [])

  const handleToggleSystemOverlay = useCallback((key: string, enabled: boolean) => {
    setSysOverlayEnabled(prev => ({ ...prev, [key]: enabled }))
    const map = mapRef.current
    const id = mapLayerId({ scope: 'instance', key })
    if (map?.getLayer(id)) {
      map.setLayoutProperty(id, 'visibility', enabled ? 'visible' : 'none')
    }
  }, [])

  const handleSetSystemOverlayOpacity = useCallback((key: string, opacity: number) => {
    setSysOverlayOpacity(prev => ({ ...prev, [key]: opacity }))
    const map = mapRef.current
    const id = mapLayerId({ scope: 'instance', key })
    if (map?.getLayer(id)) {
      map.setPaintProperty(id, 'raster-opacity', opacityPercentToFloat(opacity))
    }
  }, [])

  // User layer mutations for the overlay picker
  const userLayerMutations = useUserMapLayersMutations()
  const userMapLayersUserId = useCurrentUserId()

  const handlePatchUserLayerFromPicker = useCallback(
    (id: number, patch: Partial<{ enabled: boolean; default_opacity: number }>) => {
      const queryKey = ['user-map-layers', userMapLayersUserId] as const
      void queryClient.cancelQueries({ queryKey })
      const optimisticPrev = queryClient.getQueryData<UserMapLayer[]>(queryKey)
      queryClient.setQueryData<UserMapLayer[]>(queryKey, old =>
        (old ?? []).map(l => (l.id === id ? { ...l, ...patch } : l)),
      )
      userLayerMutations.update.mutate({ id, body: patch, optimisticPrev })
    },
    [userLayerMutations.update, queryClient, userMapLayersUserId],
  )

  // Live preview during drag — cache-only, NO network PATCH. The slider's
  // pointer-up handler triggers the single committing PATCH via
  // handlePatchUserLayerFromPicker. At step=5 a 0→100 drag fires 21 onChange
  // events; one PATCH per step trips the backend rate limiter (HTTP 429),
  // and each failed PATCH rolls the cache back to the pre-mutation value,
  // which the controlled slider then visibly snaps to.
  const handleLiveOpacityFromPicker = useCallback(
    (id: number, opacity: number) => {
      queryClient.setQueryData<UserMapLayer[]>(['user-map-layers', userMapLayersUserId], old =>
        (old ?? []).map(l => (l.id === id ? { ...l, default_opacity: opacity } : l)),
      )
    },
    [queryClient, userMapLayersUserId],
  )

  // location.state: activateSegmentsOverlay — for example from SegmentsPage
  useEffect(() => {
    if (location.state?.activateSegmentsOverlay) {
      updateOverlay('showSegmentsOverlay', true)
      // Clear state so back-navigation does not activate it again.
      navigate(location.pathname, { replace: true, state: null })
    }
  }, [])
  // System overlay layers from the catalog (raster or vector_style, enabled).
  const sysOverlaysForPicker = overlayLayers.filter(l => !isOwnMapLayer(l))
  // User raster overlays only — vector_style overlays are out of scope for overlay use.
  const userOverlaysForPicker = useMemo(
    () => (userLayersData ?? []).filter(ul => ul.role === 'overlay' && ul.source_kind === 'raster_tiles'),
    [userLayersData],
  )

  // Sync user overlay entries into layerOrder
  const layerEntriesRef = useRef(layerEntries)
  layerEntriesRef.current = layerEntries

  useEffect(() => {
    // Before they are loaded, none is stale: their stored places would be lost.
    if (!userLayersData) return
    const activeKeys = new Set(userOverlaysForPicker.map(ul => `user-${ul.id}`))
    // Add new ones; existing ones keep their place.
    userOverlaysForPicker.forEach(ul => {
      addUserEntry(`user-${ul.id}`, 'below', [mapLayerId(userLayerToMapLayer(ul))])
    })
    // Remove stale entries
    layerEntriesRef.current
      .filter(e => e.key.startsWith('user-') && !activeKeys.has(e.key))
      .forEach(e => removeUserEntry(e.key))
  }, [userLayersData, userOverlaysForPicker, addUserEntry, removeUserEntry])

  const panel: LayerPanelProps = {
    overlayState,
    onOverlayChange: updateOverlay,
    coverageState,
    onCoverageUpdate: updateComposite,
    onCoverageToggleLayer: toggleCoverageLayer,
    systemOverlays: sysOverlaysForPicker,
    systemOverlayEnabled: sysOverlayEnabled,
    systemOverlayOpacity: sysOverlayOpacity,
    onToggleSystemOverlay: handleToggleSystemOverlay,
    onSetSystemOverlayOpacity: handleSetSystemOverlayOpacity,
    userOverlays: userOverlaysForPicker,
    onPatchUserLayer: handlePatchUserLayerFromPicker,
    onLiveOpacityPreview: handleLiveOpacityFromPicker,
    layerEntries,
    onMoveTo: moveLayerTo,
    onChangeZone: changeLayerZone,
  }
  return { panel, applyOrderRef, applyOrder, registerIds }
}

export function useRestoreLayerOrder(
  mapRef: MapRef,
  styleVersion: number,
  applyOrder: ReturnType<typeof useLayerOrder>['applyOrder'],
) {
  // Re-apply layer ordering after every style reload.
  // rAF-defer ensures overlay-addition effects have run in the same tick.
  useEffect(() => {
    const map = mapRef.current
    if (!map || styleVersion === 0) return
    const id = requestAnimationFrame(() => {
      reconcileMapLayerOrder(map, applyOrder)
    })
    return () => cancelAnimationFrame(id)
  }, [mapRef, styleVersion, applyOrder])
}
