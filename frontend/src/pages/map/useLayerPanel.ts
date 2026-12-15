import { useRef, useEffect, useState, useCallback, useMemo } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { useNavigate, useLocation } from 'react-router-dom'
import { expandSwitch, opacityPercentToFloat } from '@/lib/mapStyles'
import { featureAvailable } from '@/lib/deploymentCapabilities'
import { mapLayerStackDiff } from '@/lib/mapLayerStackDiff'
import { useCapabilities } from '@/hooks/useCapabilities'
import { useUserMapLayers, useUserMapLayersMutations } from '@/hooks/useUserMapLayers'
import { useLayerOrder } from '@/hooks/useLayerOrder'
import type { MapLayer, UserMapLayer } from '@/api/mapLayers'
import { useCurrentUserId } from '@/providers/UserProvider'
import { useCoverageOverlays } from '@/hooks/useCoverageOverlays'
import type { LayerPanelProps } from '@/components/LayerPanel'
import type { MapOverlayState } from '@/lib/mapFilterState'
import type { MapRef } from './mapRef'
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

export function useLayerPanel(mapRef: MapRef, styleVersion: number, systemOverlayLayers: MapLayer[]) {
  const navigate = useNavigate()
  const location = useLocation()
  const queryClient = useQueryClient()
  const { data: caps } = useCapabilities()
  // Overlay re-apply: track the previous stack to compute minimal diffs.
  const prevOverlayStackRef = useRef<MapLayer[]>([])
  // User-custom layers (personal raster overlays) — still fetched separately
  // for the overlay diff pipeline (mapLayerStackDiff) which keeps its own logic.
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
  // Runs whenever the capability-passing system overlay list or user layers change.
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
      const opacity = (l.is_system ? sysOverlayOpacity[l.key] : undefined) ?? l.default_opacity ?? 100
      if (op.op === 'paint-update') {
        if (map.getLayer(l.key)) {
          try {
            map.setPaintProperty(l.key, 'raster-opacity', opacityPercentToFloat(opacity))
          } catch {
            /* layer might be transient */
          }
        }
        return
      }
      if (op.op === 'remove' || op.op === 'replace') {
        if (map.getLayer(l.key)) map.removeLayer(l.key)
        if (map.getSource(l.key)) map.removeSource(l.key)
      }
      if (op.op === 'add' || op.op === 'replace') {
        if (!map.getSource(l.key)) {
          map.addSource(l.key, {
            type: 'raster',
            tiles: expandSwitch(l.url_template!),
            tileSize: 256,
            attribution: l.attribution ?? '',
            ...(l.min_zoom != null && { minzoom: l.min_zoom }),
            ...(l.max_zoom != null && { maxzoom: l.max_zoom }),
          })
        }
        if (!map.getLayer(l.key)) {
          map.addLayer(
            {
              id: l.key,
              type: 'raster',
              source: l.key,
              layout: { visibility: l.is_system && !sysOverlayEnabled[l.key] ? 'none' : 'visible' },
              paint: { 'raster-opacity': opacityPercentToFloat(opacity) },
            },
            BEFORE_ID,
          )
        }
      }
    }

    // System overlays: role='overlay', enabled=true, capability-passing.
    const sysOverlays = systemOverlayLayers.filter(l => l.enabled && l.source_kind === 'raster_tiles')

    // User-custom raster overlays only: role='overlay', source_kind='raster_tiles'.
    // vector_style user overlays are out of scope — MapLibre style-composition would be
    // needed and is not yet implemented. Base-role user layers are excluded here because
    // they switch the whole map style (handled in the base-style selector, not the diff stack).
    const userOverlays: MapLayer[] = (userLayersData ?? [])
      .filter(ul => ul.enabled && ul.role === 'overlay' && ul.source_kind === 'raster_tiles')
      .map(ul => ({
        id: ul.id,
        key: `user-overlay-${ul.id}`,
        role: 'overlay' as const,
        name: ul.name,
        source_kind: 'raster_tiles' as const,
        url_template: ul.url_template,
        attribution: ul.attribution,
        min_zoom: ul.min_zoom,
        max_zoom: ul.max_zoom,
        default_opacity: ul.default_opacity,
        is_system: false,
        enabled: ul.enabled,
        sort_order: ul.sort_order,
        proxy_through_backend: false,
        created_at: ul.created_at,
        updated_at: ul.updated_at,
      }))

    const next = [...sysOverlays, ...userOverlays]
    // A style reload can remove the layers even when the catalog is unchanged.
    const mounted = prevOverlayStackRef.current.filter(layer => map.getLayer(layer.key))
    const ops = mapLayerStackDiff(mounted, next)
    for (const op of ops) {
      applyStackOp(op)
    }
    prevOverlayStackRef.current = next

    // Re-apply layer ordering whenever overlays were added or replaced.
    // Without this, addLayer's BEFORE_ID anchor (gps-track-line-casing or top-of-stack)
    // wins over the user-controlled order in layerEntries, and overlay positions
    // drift to the top whenever userLayersData refetches (toggles, opacity, etc.).
    // paint-update keeps the layer in place, so no reorder needed.
    if (ops.some(op => op.op === 'add' || op.op === 'replace')) {
      requestAnimationFrame(() => {
        const m = mapRef.current
        if (!m) return
        reconcileMapLayerOrder(m, applyOrderRef.current)
      })
    }
  }, [mapRef, styleVersion, systemOverlayLayers, userLayersData, sysOverlayEnabled, sysOverlayOpacity])
  const coverageTilesAvailable = featureAvailable(caps, 'coverage_tiles')
  const {
    coverageState,
    updateComposite,
    toggleLayer: toggleCoverageLayer,
  } = useCoverageOverlays(mapRef.current, styleVersion, coverageTilesAvailable)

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
    if (map && map.getLayer(key)) {
      map.setLayoutProperty(key, 'visibility', enabled ? 'visible' : 'none')
    }
  }, [])

  const handleSetSystemOverlayOpacity = useCallback((key: string, opacity: number) => {
    setSysOverlayOpacity(prev => ({ ...prev, [key]: opacity }))
    const map = mapRef.current
    if (map && map.getLayer(key)) {
      map.setPaintProperty(key, 'raster-opacity', opacityPercentToFloat(opacity))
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
  const sysOverlaysForPicker = systemOverlayLayers.filter(l => l.enabled && l.is_system)
  // User raster overlays only — vector_style overlays are out of scope for overlay use.
  const userOverlaysForPicker = useMemo(
    () => (userLayersData ?? []).filter(ul => ul.role === 'overlay' && ul.source_kind === 'raster_tiles'),
    [userLayersData],
  )

  // Sync user overlay entries into layerOrder
  const layerEntriesRef = useRef(layerEntries)
  layerEntriesRef.current = layerEntries

  useEffect(() => {
    const activeKeys = new Set(userOverlaysForPicker.map(ul => `user-${ul.id}`))
    // Add new (idempotent — addUserEntry is no-op if key exists)
    userOverlaysForPicker.forEach(ul => {
      addUserEntry(`user-${ul.id}`, 'below', [`user-overlay-${ul.id}`])
    })
    // Remove stale entries
    layerEntriesRef.current
      .filter(e => e.key.startsWith('user-') && !activeKeys.has(e.key))
      .forEach(e => removeUserEntry(e.key))
  }, [userOverlaysForPicker, addUserEntry, removeUserEntry])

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
