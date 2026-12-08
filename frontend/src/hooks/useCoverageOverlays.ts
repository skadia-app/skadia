import { useState, useEffect, useCallback, useRef } from 'react'
import { useQuery } from '@tanstack/react-query'
import type { Map as MaplibreMap } from 'maplibre-gl'
import { apiClient } from '@/api/client'
import { useCapabilities } from '@/hooks/useCapabilities'
import { GEODATA_VERSION_PARAM, parseGeodataVersion } from '@/lib/mapRequestTransform'
import { opacityPercentToFloat } from '@/lib/mapStyles'
import { useSystemLayerVisibility } from './useSystemLayerVisibility'

export interface CoverageCompositeState {
  enabled: boolean
  opacity: number
  layers: Record<string, boolean>
}

export interface CoverageOverlayState {
  nature: CoverageCompositeState
  noise: CoverageCompositeState
  trafficUrban: CoverageCompositeState
}

const COMPOSITE_LAYERS: Record<keyof CoverageOverlayState, string[]> = {
  nature: ['landuse', 'forest', 'water', 'river_proximity', 'protected'],
  noise: ['noise'],
  trafficUrban: ['urbanization', 'traffic'],
}

const LAYER_KEY_TO_API: Record<string, string> = {
  forest: 'forest',
  water: 'water',
  riverProximity: 'river_proximity',
  protected: 'protected',
  landuse: 'landuse',
  traffic: 'traffic',
  urbanization: 'urbanization',
}

const STORAGE_KEY = 'skadia-coverage-overlays'

const defaultState: CoverageOverlayState = {
  nature: {
    enabled: false,
    opacity: 50,
    layers: { forest: true, water: true, riverProximity: true, protected: true, landuse: false },
  },
  noise: {
    enabled: false,
    opacity: 50,
    layers: {},
  },
  trafficUrban: {
    enabled: false,
    opacity: 50,
    layers: { traffic: true, urbanization: true },
  },
}

function mergeComposite(
  defaults: CoverageCompositeState,
  saved?: Partial<CoverageCompositeState>,
): CoverageCompositeState {
  if (!saved) return defaults
  return {
    enabled: saved.enabled ?? defaults.enabled,
    opacity: saved.opacity ?? defaults.opacity,
    layers: { ...defaults.layers, ...saved.layers },
  }
}

function loadState(): CoverageOverlayState {
  try {
    const raw = localStorage.getItem(STORAGE_KEY)
    if (raw) {
      const saved = JSON.parse(raw)
      // Migrate: quiet → noise (renamed 2026-03-28)
      if (saved.quiet && !saved.noise) {
        saved.noise = saved.quiet
        delete saved.quiet
      }
      return {
        nature: mergeComposite(defaultState.nature, saved.nature),
        noise: mergeComposite(defaultState.noise, saved.noise),
        trafficUrban: mergeComposite(defaultState.trafficUrban, saved.trafficUrban),
      }
    }
  } catch {
    /* ignore */
  }
  return defaultState
}

function saveState(state: CoverageOverlayState) {
  localStorage.setItem(STORAGE_KEY, JSON.stringify(state))
}

async function fetchCoverageInfo(): Promise<{ buildTimestamp: string }> {
  return apiClient<{ buildTimestamp: string }>('/coverage/info')
}

/**
 * URL template of a coverage tile layer. The build timestamp and the geodata
 * version both act as cache keys: either one changes when the tiles do.
 */
export function coverageTileUrl(apiLayer: string, buildTimestamp: string, geodataVersion: number | null): string {
  const params = new URLSearchParams()
  if (buildTimestamp) params.set('b', buildTimestamp)
  if (geodataVersion !== null) params.set(GEODATA_VERSION_PARAM, String(geodataVersion))
  const query = params.toString()
  return `/api/v1/coverage/tiles/${apiLayer}/{z}/{x}/{y}.png${query ? `?${query}` : ''}`
}

function syncLayerVisibility(map: MaplibreMap, state: CoverageOverlayState, adminEnabled: (key: string) => boolean) {
  const compositeKeys = Object.keys(COMPOSITE_LAYERS) as (keyof CoverageOverlayState)[]
  for (const compositeKey of compositeKeys) {
    const compositeState = state[compositeKey]
    const apiLayers = COMPOSITE_LAYERS[compositeKey]
    for (const apiLayer of apiLayers) {
      const layerId = `coverage-${apiLayer}-layer`
      if (!map.getLayer(layerId)) continue

      const subLayerKey = Object.entries(LAYER_KEY_TO_API).find(([, v]) => v === apiLayer)?.[0]
      const subLayerEnabled = subLayerKey ? (compositeState.layers[subLayerKey] ?? true) : true
      // Respect admin system_layer_visibility: if the operator has disabled this
      // sublayer globally, force it off regardless of the user's composite toggle.
      const adminAllows = adminEnabled(`coverage_${apiLayer}`)
      const shouldShow = compositeState.enabled && subLayerEnabled && adminAllows

      map.setLayoutProperty(layerId, 'visibility', shouldShow ? 'visible' : 'none')
      if (shouldShow) {
        map.setPaintProperty(layerId, 'raster-opacity', opacityPercentToFloat(compositeState.opacity))
      }
    }
  }
}

export function useCoverageOverlays(mapInstance: MaplibreMap | null, styleVersion: number, enabled = true) {
  const [state, setState] = useState<CoverageOverlayState>(loadState)
  const stateRef = useRef(state)
  stateRef.current = state

  const { visibility } = useSystemLayerVisibility()
  // Stable predicate: returns true when the admin has not disabled a sublayer key.
  // Falls back to enabled=true for keys with no admin row (default-on).
  const adminEnabled = useCallback((key: string): boolean => visibility(key).enabled, [visibility])

  const { data: coverageInfo } = useQuery({
    queryKey: ['coverage-info'],
    queryFn: fetchCoverageInfo,
    enabled,
    staleTime: 5 * 60 * 1000,
    retry: false,
  })
  const buildTimestamp = coverageInfo?.buildTimestamp ?? ''
  const { data: caps } = useCapabilities()
  const geodataVersion = parseGeodataVersion(caps?.geodata_version)

  useEffect(() => {
    saveState(state)
  }, [state])

  // Effect 1: Manage sources — only re-create when a cache key or the style changes
  useEffect(() => {
    if (!enabled || !mapInstance || styleVersion === 0) return

    // Add all possible sources (one per API layer)
    const allApiLayers = [...new Set(Object.values(COMPOSITE_LAYERS).flat())]
    for (const apiLayer of allApiLayers) {
      const sourceId = `coverage-${apiLayer}`
      if (!mapInstance.getSource(sourceId)) {
        mapInstance.addSource(sourceId, {
          type: 'raster',
          tiles: [coverageTileUrl(apiLayer, buildTimestamp, geodataVersion)],
          tileSize: 256,
          minzoom: 8,
          maxzoom: 15,
        })
      }
      const layerId = `coverage-${apiLayer}-layer`
      if (!mapInstance.getLayer(layerId)) {
        const beforeId = findFirstVectorOverlayLayer(mapInstance)
        mapInstance.addLayer(
          {
            id: layerId,
            type: 'raster',
            source: sourceId,
            layout: { visibility: 'none' },
            paint: { 'raster-opacity': 0.5 },
          },
          beforeId,
        )
      }
    }

    // Apply current state
    syncLayerVisibility(mapInstance, stateRef.current, adminEnabled)

    return () => {
      if (!mapInstance) return
      for (const apiLayer of allApiLayers) {
        const layerId = `coverage-${apiLayer}-layer`
        const sourceId = `coverage-${apiLayer}`
        if (mapInstance.getLayer(layerId)) mapInstance.removeLayer(layerId)
        if (mapInstance.getSource(sourceId)) mapInstance.removeSource(sourceId)
      }
    }
  }, [enabled, mapInstance, styleVersion, buildTimestamp, geodataVersion, adminEnabled])

  // Effect 2: Sync visibility + opacity — no source/layer add/remove
  useEffect(() => {
    if (!enabled || !mapInstance || styleVersion === 0) return
    syncLayerVisibility(mapInstance, state, adminEnabled)
  }, [enabled, mapInstance, state, styleVersion, adminEnabled])

  const updateComposite = useCallback((key: keyof CoverageOverlayState, update: Partial<CoverageCompositeState>) => {
    setState(prev => ({
      ...prev,
      [key]: { ...prev[key], ...update },
    }))
  }, [])

  const toggleLayer = useCallback((composite: keyof CoverageOverlayState, layer: string, enabled: boolean) => {
    setState(prev => ({
      ...prev,
      [composite]: {
        ...prev[composite],
        layers: { ...prev[composite].layers, [layer]: enabled },
      },
    }))
  }, [])

  return { coverageState: state, updateComposite, toggleLayer }
}

export function findFirstVectorOverlayLayer(map: MaplibreMap): string | undefined {
  // Coverage raster overlays must sit below the route line so the route stays
  // clearly visible over the background.
  // route-planner-line-casing/-line are inserted by useRouteEditor via
  // style.load before this effect (style.load handler < styleVersion effect).
  if (map.getLayer('route-planner-line-casing')) return 'route-planner-line-casing'
  if (map.getLayer('route-planner-line')) return 'route-planner-line'

  const layers = map.getStyle()?.layers || []
  for (const l of layers) {
    if (
      l.id.startsWith('heatmap-') ||
      l.id.startsWith('activity-') ||
      l.id.startsWith('summit') ||
      l.id.startsWith('waters-') ||
      l.id.startsWith('forests-') ||
      l.id.startsWith('visited-pois-')
    ) {
      return l.id
    }
  }
  return undefined
}
