import { useMemo } from 'react'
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
import { buildLayerStyle, normalizeBasemapLang, type Capabilities } from '@/lib/mapStyles'
import { useTheme } from '@/lib/theme'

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
  /** Stable identifier for the resolved style; changes whenever the map should call setStyle(). */
  styleKey: string | null
  /** Available base layers (after optional filterBaseLayers). */
  baseLayers: MapLayer[]
  /** Capability-blocked enabled layers from the catalog. */
  disabledLayers: DisabledLayer[]
  /** True when an automatic session fallback overrode the requested external layer. */
  isFallbackActive: boolean
}

export interface UseBaseMapStyleMergedResult extends UseBaseMapStyleResult {
  systemBase: MapLayer[]
  systemOverlay: MapLayer[]
}

function useResolveBaseMapStyle(
  layersResult: UseMapLayersResult,
  options?: UseBaseMapStyleOptions,
): UseBaseMapStyleResult {
  const { data: caps, isLoading: capsLoading } = useCapabilities()
  const { theme } = useTheme()
  const { i18n } = useTranslation()
  const flavor = theme === 'dark' ? 'dark' : 'light'
  const lang = normalizeBasemapLang(i18n.language)
  const filterFn = options?.filterBaseLayers
  const rawBase = layersResult.base ?? []
  const disabledLayers = layersResult.disabled ?? []

  const baseLayers = useMemo(() => (filterFn ? filterFn(rawBase) : rawBase), [filterFn, rawBase])

  // Wait for both map layers and capabilities before returning a style so maps
  // never initialize on the wrong layer during a cold-load race.
  const isLoading = Boolean(layersResult.isLoading || layersResult.capabilitiesLoading || capsLoading)

  const requestedKey = options?.selectedKey ?? loadDefaultBaseStyle()

  const layer = useMemo<MapLayer | null>(() => {
    if (isLoading || baseLayers.length === 0) return null
    return baseLayers.find(l => l.key === requestedKey) ?? baseLayers[0] ?? null
  }, [isLoading, baseLayers, requestedKey])

  const styleKey = layer
    ? layer.source_kind === 'protomaps_offline'
      ? `${layer.key}:${flavor}:${lang}`
      : layer.key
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
    isFallbackActive: false,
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
