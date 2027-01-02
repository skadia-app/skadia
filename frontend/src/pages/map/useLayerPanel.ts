import { useRef, useEffect, useState, useCallback, useMemo } from 'react'
import { useTranslation } from 'react-i18next'
import { localiseRadarCredit } from '@/lib/shippedOverlays'
import { useQueryClient } from '@tanstack/react-query'
import { useLocation } from 'react-router-dom'
import { COVERAGE_GROUPS, coverageDrawingOrder, coverageLayerId } from '@/lib/coverageLayers'
import { onCameraMoved } from '@/lib/mapCamera'
import { hasOverlayTimes, mapLayerId } from '@/lib/mapLayerSource'
import { isOwnMapLayer, isUserLayerEntryKey, userLayerEntryKey, userMapLayerId } from '@/lib/userMapLayer'
import { radarTimes } from '@/lib/radar/images'
import type { TimeStep } from '@/lib/wmsTime'
import { featureAvailable } from '@/lib/deploymentCapabilities'
import { useCapabilities } from '@/hooks/useCapabilities'
import { useMapLayersMerged } from '@/hooks/useMapLayers'
import { useUserMapLayers, useUserMapLayersMutations } from '@/hooks/useUserMapLayers'
import { useLayerOrder } from '@/hooks/useLayerOrder'
import type { MapLayer } from '@/api/mapLayers'
import { useCoverageOverlays } from '@/hooks/useCoverageOverlays'
import type { LayerPanelState } from '@/components/LayerPanel'
import type { MapOverlayState } from '@/lib/mapFilterState'
import type * as maplibregl from '@/lib/maplibre'
import { mapEntry } from './mapEntry'
import type { MapRef } from './mapRef'
import { reconcileMapLayerOrder } from './mapLayerOrder'
import type { TimeProgress } from './drawOverlays'
import { useLayersTooFarOut } from './useLayersTooFarOut'
import { useMapOverlays } from './useMapOverlays'
import { useUncoveredOverlays } from './useUncoveredOverlays'

const latestRadar = async (signal: AbortSignal) => (await radarTimes(signal, true))[0]

const defaultOverlayState: MapOverlayState = {
  showAvalancheReports: false,
  showTrailClosures: false,
  showClimbingClosures: false,
  showSummits: false,
  summitsOnlyVisited: false,
  showWaters: false,
  showForests: false,
  showVisitedPois: false,
  showAmenities: false,
  showSegmentsOverlay: false,
}

/** The overlays with a choice of times that are switched on, by their id on the map. */
export interface OverlayTimesState extends TimeProgress {
  layers: MapLayer[]
  times: Record<string, TimeStep | null>
  onSetTime: (id: string, time: TimeStep | null) => void
  /** Those that do not cover the middle of the map. */
  uncovered: readonly string[]
}

export function useLayerPanel(mapRef: MapRef, styleVersion: number) {
  const { t } = useTranslation()
  const location = useLocation()
  const queryClient = useQueryClient()
  const { data: caps } = useCapabilities()
  // Enabled overlays of the instance and of the user, as drawn on the map.
  const { overlay: overlayLayers } = useMapLayersMerged()
  // The panel also lists the user's overlays that are switched off.
  const { data: userLayersData } = useUserMapLayers()

  const { layerEntries, registerIds, addUserEntry, removeUserEntry, moveTo: moveLayerTo, applyOrder } = useLayerOrder()

  // Ref-stable handle on applyOrder so effects can call it without taking
  // applyOrder into their dep array (which would cause re-fire loops).
  const applyOrderRef = useRef(applyOrder)
  applyOrderRef.current = applyOrder
  // Keep the session settings when a new style removes the overlays from the map.
  const [sysOverlayEnabled, setSysOverlayEnabled] = useState<Record<string, boolean>>({})
  const [sysOverlayOpacity, setSysOverlayOpacity] = useState<Record<string, number>>({})
  const [overlayTimes, setOverlayTimes] = useState<Record<string, TimeStep | null>>({})

  const overlayVisibility = useMemo(
    () =>
      overlayLayers.map(layer => ({ layer, visible: isOwnMapLayer(layer) || Boolean(sysOverlayEnabled[layer.key]) })),
    [overlayLayers, sysOverlayEnabled],
  )
  const shownOverlays = useMemo(
    () =>
      overlayVisibility.map(({ layer, visible }) => {
        const own = isOwnMapLayer(layer)
        const opacity = (own ? undefined : sysOverlayOpacity[layer.key]) ?? layer.default_opacity ?? 100
        return {
          layer: localiseRadarCredit(layer, t),
          opacity,
          visible,
          latest: layer.source_kind === 'radar_composite' ? latestRadar : undefined,
          time: overlayTimes[mapLayerId(layer)]?.value ?? null,
        }
      }),
    [overlayVisibility, sysOverlayOpacity, overlayTimes, t],
  )
  const { status: overlayStatus, progress } = useMapOverlays(mapRef, styleVersion, shownOverlays, applyOrderRef)

  const timedOverlays = useMemo(
    () => overlayVisibility.filter(({ layer, visible }) => visible && hasOverlayTimes(layer)).map(({ layer }) => layer),
    [overlayVisibility],
  )
  const uncovered = useUncoveredOverlays(mapRef, styleVersion, timedOverlays, progress)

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
    for (const group of COVERAGE_GROUPS) {
      registerIds(group.entryKey, coverageDrawingOrder(group).map(coverageLayerId))
    }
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

  const { updateOptimistic: patchUserLayer, preview: previewUserLayer } = useUserMapLayersMutations()

  // Live preview during drag — cache-only, NO network PATCH. The slider's
  // pointer-up handler triggers the single committing PATCH via
  // patchUserLayer. At step=5 a 0→100 drag fires 21 onChange
  // events; one PATCH per step trips the backend rate limiter (HTTP 429),
  // and each failed PATCH rolls the cache back to the pre-mutation value,
  // which the controlled slider then visibly snaps to.
  const handleLiveOpacityFromPicker = useCallback(
    (id: number, opacity: number) => previewUserLayer(id, { default_opacity: opacity }),
    [previewUserLayer],
  )

  // The shared entry is cleared after both consumers read it.
  const handledEntry = useRef(false)
  useEffect(() => {
    if (handledEntry.current) return
    handledEntry.current = true
    if (mapEntry(location).segments) updateOverlay('showSegmentsOverlay', true)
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
    const activeKeys = new Set(userOverlaysForPicker.map(userLayerEntryKey))
    // Add new ones; existing ones keep their place.
    userOverlaysForPicker.forEach(ul => {
      addUserEntry(userLayerEntryKey(ul), 'below', [userMapLayerId(ul)])
    })
    // Remove stale entries
    layerEntriesRef.current
      .filter(e => isUserLayerEntryKey(e.key) && !activeKeys.has(e.key))
      .forEach(e => removeUserEntry(e.key))
  }, [userLayersData, userOverlaysForPicker, addUserEntry, removeUserEntry])

  const idsOnMap = useMemo(
    () =>
      Object.fromEntries([
        ...layerEntries.map(({ key, maplibreIds }) => [key, maplibreIds]),
        ...overlayLayers.filter(layer => !isOwnMapLayer(layer)).map(layer => [mapLayerId(layer), [mapLayerId(layer)]]),
      ]) as Record<string, string[]>,
    [layerEntries, overlayLayers],
  )
  const tooFarOut = useLayersTooFarOut(mapRef, styleVersion, idsOnMap)

  const panel: LayerPanelState = {
    overlayState,
    onOverlayChange: updateOverlay,
    coverageState,
    onCoverageUpdate: updateComposite,
    onCoverageToggleLayer: toggleCoverageLayer,
    systemOverlays: sysOverlaysForPicker,
    systemOverlayEnabled: sysOverlayEnabled,
    systemOverlayOpacity: sysOverlayOpacity,
    overlayStatus,
    tooFarOut,
    onToggleSystemOverlay: handleToggleSystemOverlay,
    onSetSystemOverlayOpacity: handleSetSystemOverlayOpacity,
    userOverlays: userOverlaysForPicker,
    onPatchUserLayer: patchUserLayer,
    onLiveOpacityPreview: handleLiveOpacityFromPicker,
    layerEntries,
    onMoveTo: moveLayerTo,
  }
  const times: OverlayTimesState = {
    layers: timedOverlays,
    uncovered,
    times: overlayTimes,
    onSetTime: handleSetOverlayTime,
    ...progress,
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
