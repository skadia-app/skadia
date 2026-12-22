import { useEffect, useMemo, useState, useSyncExternalStore } from 'react'
import type { StyleSpecification } from 'maplibre-gl'
import { useTranslation } from 'react-i18next'
import type { MapLayer } from '@/api/mapLayers'
import { useCapabilities } from '@/hooks/useCapabilities'
import {
  useMapLayers,
  useMapLayersMerged,
  type DisabledLayer,
  type UseMapLayersMergedResult,
  type UseMapLayersResult,
} from '@/hooks/useMapLayers'
import { loadDefaultBaseStyle } from '@/lib/mapDefaults'
import { renderFingerprint } from '@/lib/mapLayerSource'
import { buildLayerStyle, normalizeBasemapLang, type Capabilities } from '@/lib/mapStyles'
import {
  consumeOfflineFallbackToast,
  getExternalBaseProbeStatus,
  getOwnOriginProbeStatus,
  probeExternalBaseLayer,
  resolveExternalProbeTarget,
  retryExternalBaseProbe,
  subscribeExternalBaseProbe,
  watchExternalBaseHost,
} from '@/lib/offlineFallbackProbe'
import { useTheme } from '@/lib/theme'
import { useOptionalToast } from '@/lib/toast'

export interface UseBaseMapStyleOptions {
  /**
   * Explicit base layer key from a map's layer picker. When omitted or null,
   * the user's stored default (`skadia-map-defaults.defaultBaseStyle`) is used.
   */
  selectedKey?: string | null
  /** Optional filter applied to candidate base layers (e.g. while a consumer restricts source kinds). */
  filterBaseLayers?: (layers: MapLayer[]) => MapLayer[]
}

export interface UseBaseMapStyleResult {
  /** True while map layers or deployment capabilities are still loading. */
  isLoading: boolean
  /** Resolved base layer, or null while loading or if no base layer is available. */
  layer: MapLayer | null
  /** Built MapLibre style object or style URL string, or null while loading. */
  style: StyleSpecification | string | null
  /**
   * Opaque identifier of the resolved style; changes whenever the map should
   * call setStyle(), also when only the address of the layer changed. Use
   * `layer.key` to compare or store a selection.
   */
  styleKey: string | null
  /** Available base layers (after optional filterBaseLayers). */
  baseLayers: MapLayer[]
  /** Capability-blocked enabled layers from the catalog. */
  disabledLayers: DisabledLayer[]
  /** True when an automatic session fallback overrode the requested external layer. */
  isFallbackActive: boolean
  /** Flavor the offline vector base is built with (follows the UI theme). */
  flavor: 'light' | 'dark'
}

export interface UseBaseMapStyleMergedResult extends UseBaseMapStyleResult {
  systemBase: MapLayer[]
  systemOverlay: MapLayer[]
}

/** Identifies a layer together with what it draws; not a layer key. */
function renderKey(layer: MapLayer): string {
  return `${layer.key}:${renderFingerprint(layer)}`
}

function useResolveBaseMapStyle(
  layersResult: UseMapLayersResult,
  options?: UseBaseMapStyleOptions,
): UseBaseMapStyleResult {
  // Every map resolves its style here: keep the geodata version fresh while it is open.
  const { data: caps, isLoading: capsLoading } = useCapabilities({ whileMapOpen: true })
  const { theme } = useTheme()
  const { i18n, t } = useTranslation()
  const toast = useOptionalToast()
  const flavor = theme === 'dark' ? 'dark' : 'light'
  const lang = normalizeBasemapLang(i18n.language)
  const filterFn = options?.filterBaseLayers
  const rawBase = layersResult.base ?? []
  const disabledLayers = layersResult.disabled ?? []

  const baseLayers = useMemo(() => (filterFn ? filterFn(rawBase) : rawBase), [filterFn, rawBase])

  // Wait for both map layers and capabilities before returning a style so maps
  // never initialize on the wrong layer during a cold-load race.
  const catalogLoading = Boolean(layersResult.isLoading || layersResult.capabilitiesLoading || capsLoading)

  const requestedKey = options?.selectedKey ?? loadDefaultBaseStyle()

  const candidateLayer = useMemo<MapLayer | null>(() => {
    if (catalogLoading || baseLayers.length === 0) return null
    return baseLayers.find(l => l.key === requestedKey) ?? baseLayers[0] ?? null
  }, [catalogLoading, baseLayers, requestedKey])

  const offlineLayer = useMemo<MapLayer | null>(
    () => baseLayers.find(l => l.source_kind === 'protomaps_offline') ?? null,
    [baseLayers],
  )

  const probeTarget = useMemo(
    () => (candidateLayer ? resolveExternalProbeTarget(candidateLayer) : null),
    [candidateLayer],
  )
  const probeOrigin = probeTarget?.origin ?? null

  const probeStatus = useSyncExternalStore(
    subscribeExternalBaseProbe,
    () => getExternalBaseProbeStatus(probeOrigin),
    () => getExternalBaseProbeStatus(probeOrigin),
  )

  // Only run the browser reachability probe when the chosen layer is external
  // AND an offline base map is available to fall back to.
  const shouldProbe = Boolean(candidateLayer && offlineLayer && probeOrigin !== null)

  useEffect(() => {
    if (!shouldProbe || !candidateLayer) return
    if (probeStatus === 'idle') {
      void probeExternalBaseLayer(candidateLayer)
    }
  }, [shouldProbe, candidateLayer, probeStatus])

  // While this map uses an external layer, keep checking its host so a
  // connection lost mid-session moves the map to the offline layer.
  useEffect(() => {
    if (!shouldProbe || !probeOrigin) return
    return watchExternalBaseHost(probeOrigin)
  }, [shouldProbe, probeOrigin])

  // Explicitly picking a layer whose host was unreachable checks the host
  // again (rate-limited in the probe module) instead of keeping the session
  // fallback forever.
  const explicitKey = options?.selectedKey ?? null
  useEffect(() => {
    if (explicitKey && shouldProbe && probeStatus === 'unreachable') {
      retryExternalBaseProbe(probeOrigin)
    }
  }, [explicitKey, shouldProbe, probeStatus, probeOrigin])

  // Wait for the probe before exposing an external style so MapLibre does not
  // fire external tile requests when offline.
  const probePending = shouldProbe && (probeStatus === 'idle' || probeStatus === 'pending')
  // The offline map comes from the Skadia server itself: when that is out of
  // reach too (remote server, internet gone), switching would only replace
  // the tiles already shown with nothing, so the map keeps its layer.
  const ownOriginStatus = useSyncExternalStore(
    subscribeExternalBaseProbe,
    getOwnOriginProbeStatus,
    getOwnOriginProbeStatus,
  )
  const isFallbackActive = Boolean(
    shouldProbe && probeStatus === 'unreachable' && offlineLayer && ownOriginStatus !== 'unreachable',
  )

  useEffect(() => {
    if (!isFallbackActive || !toast) return
    if (consumeOfflineFallbackToast()) {
      toast.addToast({
        type: 'info',
        title: t('map.offlineFallback.title'),
        message: t('map.offlineFallback.message'),
        duration: 5000,
      })
    }
  }, [isFallbackActive, toast, t])

  const resolvedLayer = useMemo<MapLayer | null>(() => {
    if (catalogLoading || probePending || !candidateLayer) return null
    if (isFallbackActive && offlineLayer) return offlineLayer
    return candidateLayer
  }, [catalogLoading, probePending, candidateLayer, isFallbackActive, offlineLayer])

  // Once a map has a style, switching to a layer whose host is still being
  // probed keeps the previous layer instead of returning null: a null style
  // would make consumers tear down and rebuild their map (losing camera and
  // edit state). Only the initial style waits for the probe.
  // The layer itself is remembered, not its key: when only its address was
  // changed, the catalog already holds the new, unchecked version.
  const [lastLayer, setLastLayer] = useState<MapLayer | null>(null)
  if (resolvedLayer && (!lastLayer || renderKey(resolvedLayer) !== renderKey(lastLayer))) {
    setLastLayer(resolvedLayer)
  }
  const heldLayer = !resolvedLayer && probePending && !catalogLoading ? lastLayer : null
  const layer = resolvedLayer ?? heldLayer
  const isLoading = catalogLoading || (probePending && heldLayer === null)

  const styleKey = layer
    ? layer.source_kind === 'protomaps_offline'
      ? `${renderKey(layer)}:${flavor}:${lang}`
      : renderKey(layer)
    : null

  const style = useMemo<StyleSpecification | string | null>(() => {
    if (!layer) return null
    try {
      return buildLayerStyle(layer, (caps ?? {}) as Capabilities, { flavor, lang })
    } catch {
      return null
    }
  }, [layer, caps, flavor, lang])

  return {
    isLoading,
    layer,
    style,
    styleKey,
    baseLayers,
    disabledLayers,
    isFallbackActive,
    flavor,
  }
}

/**
 * Resolves the active base map layer and MapLibre style from the system catalog,
 * waiting for both map layers and capabilities to load.
 */
export function useBaseMapStyle(options?: UseBaseMapStyleOptions): UseBaseMapStyleResult {
  const layersResult = useMapLayers()
  return useResolveBaseMapStyle(layersResult, options)
}

/**
 * Merged variant (system + user-owned custom base layers) for MapPage.
 */
export function useBaseMapStyleMerged(options?: UseBaseMapStyleOptions): UseBaseMapStyleMergedResult {
  const layersResult: UseMapLayersMergedResult = useMapLayersMerged()
  const resolved = useResolveBaseMapStyle(layersResult, options)
  return {
    ...resolved,
    systemBase: layersResult.systemBase ?? [],
    systemOverlay: layersResult.systemOverlay ?? [],
  }
}
