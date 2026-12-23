import { useRef, useEffect, useState, useCallback, useMemo } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { useNavigate, useLocation } from 'react-router-dom'
import { onCameraMoved } from '@/lib/mapCamera'
import { mapLayerId } from '@/lib/mapLayerSource'
import { isOwnMapLayer, userMapLayerId } from '@/lib/userMapLayer'
import type { TimeStep } from '@/lib/wmsTime'
import { featureAvailable } from '@/lib/deploymentCapabilities'
import { useCapabilities } from '@/hooks/useCapabilities'
import { useMapLayersMerged } from '@/hooks/useMapLayers'
import { useUserMapLayers, useUserMapLayersMutations } from '@/hooks/useUserMapLayers'
import { useLayerOrder } from '@/hooks/useLayerOrder'
import type { MapLayer, UserMapLayer } from '@/api/mapLayers'
import { useCurrentUserId } from '@/providers/UserProvider'
import { useCoverageOverlays } from '@/hooks/useCoverageOverlays'
import type { LayerPanelProps } from '@/components/LayerPanel'
import type { MapOverlayState } from '@/lib/mapFilterState'
import type * as maplibregl from '@/lib/maplibre'
import type { MapRef } from './mapRef'
import { reconcileMapLayerOrder } from './mapLayerOrder'
import { useMapOverlays } from './useMapOverlays'

const defaultOverlayState: MapOverlayState = {
  showSummits: false,
  summitsOnlyVisited: false,
  showWaters: false,
  showForests: false,
  showVisitedPois: false,
  showAmenities: false,
  showSegmentsOverlay: false,
}

/** The overlays with a choice of times that are switched on, by their id on the map. */
export interface OverlayTimesState {
  layers: MapLayer[]
  times: Record<string, TimeStep | null>
  onSetTime: (id: string, time: TimeStep | null) => void
  /** Overlays that still show their former time. */
  slow: readonly string[]
}

export function useLayerPanel(mapRef: MapRef, styleVersion: number) {
  const navigate = useNavigate()
  const location = useLocation()
  const queryClient = useQueryClient()
  const { data: caps } = useCapabilities()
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
  // Keep the session settings when a new style removes the overlays from the map.
  const [sysOverlayEnabled, setSysOverlayEnabled] = useState<Record<string, boolean>>({})
  const [sysOverlayOpacity, setSysOverlayOpacity] = useState<Record<string, number>>({})
  const [overlayTimes, setOverlayTimes] = useState<Record<string, TimeStep | null>>({})

  const shownOverlays = useMemo(
    () =>
      overlayLayers.map(layer => {
        const own = isOwnMapLayer(layer)
        const opacity = (own ? undefined : sysOverlayOpacity[layer.key]) ?? layer.default_opacity ?? 100
        const visible = own || Boolean(sysOverlayEnabled[layer.key])
        return { layer, opacity, visible, time: overlayTimes[mapLayerId(layer)]?.value ?? null }
      }),
    [overlayLayers, sysOverlayEnabled, sysOverlayOpacity, overlayTimes],
  )
  const { status: overlayStatus, slowTimes } = useMapOverlays(mapRef, styleVersion, shownOverlays, applyOrderRef)

  // Whether there is data for a chosen time is checked in the middle of the map.
  useEffect(() => {
    const map = mapRef.current
    if (!map || styleVersion === 0) return
    return onCameraMoved(map, () => void queryClient.invalidateQueries({ queryKey: ['map-time-check'] }))
  }, [mapRef, styleVersion, queryClient])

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
  }, [])

  const handleSetSystemOverlayOpacity = useCallback((key: string, opacity: number) => {
    setSysOverlayOpacity(prev => ({ ...prev, [key]: opacity }))
  }, [])

  const handleSetOverlayTime = useCallback((id: string, time: TimeStep | null) => {
    setOverlayTimes(prev => ({ ...prev, [id]: time }))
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
  // Overlays of the instance.
  const sysOverlaysForPicker = overlayLayers.filter(l => !isOwnMapLayer(l))
  const userOverlaysForPicker = useMemo(
    () => (userLayersData ?? []).filter(ul => ul.role === 'overlay'),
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
      addUserEntry(`user-${ul.id}`, 'below', [userMapLayerId(ul)])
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
    overlayStatus,
    onToggleSystemOverlay: handleToggleSystemOverlay,
    onSetSystemOverlayOpacity: handleSetSystemOverlayOpacity,
    userOverlays: userOverlaysForPicker,
    onPatchUserLayer: handlePatchUserLayerFromPicker,
    onLiveOpacityPreview: handleLiveOpacityFromPicker,
    layerEntries,
    onMoveTo: moveLayerTo,
    onChangeZone: changeLayerZone,
  }
  const times: OverlayTimesState = {
    layers: shownOverlays
      .filter(({ layer, visible }) => visible && layer.time_mode === 'wms')
      .map(({ layer }) => layer),
    times: overlayTimes,
    onSetTime: handleSetOverlayTime,
    slow: slowTimes,
  }
  return { panel, times, applyOrderRef, applyOrder, registerIds }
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
