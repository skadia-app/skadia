import { useMemo } from 'react'
import { type QueryClient, useQuery } from '@tanstack/react-query'
import {
  fetchAdminMapLayers,
  fetchMapLayers,
  type MapLayer,
  type MapLayerCatalog,
  type SystemLayerVisibility,
  type UserMapLayer,
} from '@/api/mapLayers'
import { useCapabilities } from './useCapabilities'
import { useUserMapLayers } from './useUserMapLayers'
import { featureAvailable, validateCapabilityKey } from '@/lib/deploymentCapabilities'
import { userLayerToMapLayer } from '@/lib/userMapLayer'
import { inOrder } from '@/lib/mapLayerPositions'

// Module-level set so capability-warning fires once per session per missing key.
const warnedCaps = new Set<string>()

/** A layer that is enabled but blocked by a missing capability. */
export interface DisabledLayer {
  layer: MapLayer
  missingCapability: string
}

export interface UseMapLayersResult {
  /** True while the layers or the capabilities they depend on are loading. */
  isLoading: boolean
  /** True once the layers and the capabilities they depend on were loaded successfully. */
  isLoaded: boolean
  /** role='base', enabled=true, capability-passing layers */
  base: MapLayer[]
  /** role='overlay', enabled=true, capability-passing layers */
  overlay: MapLayer[]
  /**
   * Enabled layers blocked by a missing capability — shown grayed-out in the
   * picker so users know the feature exists but requires a capability toggle.
   */
  disabled: DisabledLayer[]
  /** Unfiltered list — admin views need this to show grayed-out entries. */
  raw: MapLayer[]
  systemVisibility: Record<string, SystemLayerVisibility>
}

function buildResult(
  data: MapLayerCatalog | undefined,
  isLoading: boolean,
  isSuccess: boolean,
  caps: ReturnType<typeof useCapabilities>['data'],
  capsLoading: boolean,
): UseMapLayersResult {
  const passesCap = (l: MapLayer): boolean => {
    if (!l.requires_capability) return true
    if (!caps) return false
    if (!validateCapabilityKey(l.requires_capability)) {
      if (!warnedCaps.has(l.requires_capability)) {
        console.warn(
          `map_layers.${l.key}: requires_capability=${l.requires_capability} but capability is not exposed by /capabilities`,
        )
        warnedCaps.add(l.requires_capability)
      }
      return false
    }
    return featureAvailable(caps, l.requires_capability)
  }

  const enabledLayers = (data?.layers ?? []).filter(l => l.enabled)
  const filtered = enabledLayers.filter(l => passesCap(l))

  const disabled: DisabledLayer[] = caps
    ? enabledLayers
        .filter(l => !passesCap(l) && !!l.requires_capability)
        .map(l => ({ layer: l, missingCapability: l.requires_capability! }))
    : []

  return {
    isLoading: isLoading || capsLoading,
    isLoaded: isSuccess && caps !== undefined,
    base: filtered.filter(l => l.role === 'base'),
    overlay: filtered.filter(l => l.role === 'overlay'),
    disabled,
    raw: data?.layers ?? [],
    systemVisibility: data?.system_visibility ?? {},
  }
}

export function useMapLayers(): UseMapLayersResult {
  const { data: caps, isLoading: capsLoading } = useCapabilities()

  const { data, isLoading, isSuccess } = useQuery({
    queryKey: ['map-layers'],
    queryFn: fetchMapLayers,
    staleTime: 5 * 60_000,
    refetchOnWindowFocus: 'always',
  })

  return useMemo(
    () => buildResult(data, isLoading, isSuccess, caps, capsLoading),
    [data, isLoading, isSuccess, caps, capsLoading],
  )
}

export interface UseMapLayersMergedResult extends UseMapLayersResult {
  /** True until the first request for the user's own maps succeeded or failed. */
  userLayersLoading: boolean
  /** True once the user's own maps were loaded successfully. */
  userLayersLoaded: boolean
}

const NO_USER_LAYERS: UserMapLayer[] = []

/**
 * Extends useMapLayers() with user-owned custom layers merged into `base` and
 * `overlay`. Sort order: system layers first (by sort_order), user layers after
 * (by their own sort_order).
 *
 * `isLoading` and `isLoaded` describe the instance maps only: a slow or failing
 * request for the user's own maps must not hold those back.
 */
export function useMapLayersMerged(): UseMapLayersMergedResult {
  const systemResult = useMapLayers()
  const { data: userLayers = NO_USER_LAYERS, isLoading, failureCount, isSuccess: userLayersLoaded } = useUserMapLayers()
  // Stop waiting at the first failure; a successful retry still adds the maps.
  const userLayersLoading = isLoading && failureCount === 0

  return useMemo(() => {
    const own = inOrder(userLayers.filter(ul => ul.enabled).map(userLayerToMapLayer))
    return {
      ...systemResult,
      base: [...systemResult.base, ...own.filter(l => l.role === 'base')],
      overlay: [...systemResult.overlay, ...own.filter(l => l.role === 'overlay')],
      userLayersLoading,
      userLayersLoaded,
    }
  }, [systemResult, userLayers, userLayersLoading, userLayersLoaded])
}

/**
 * Admin variant of useMapLayers — calls GET /api/v1/admin/map-layers, which
 * includes layers with enabled=false. Use this in admin UIs that need to show
 * (and re-enable) disabled layers; the public hook would filter them out at the
 * backend before they ever reach the client.
 */
export function useAdminMapLayers(): UseMapLayersResult {
  const { data: caps, isLoading: capsLoading } = useCapabilities()

  const { data, isLoading, isSuccess } = useQuery({
    queryKey: ['admin-map-layers'],
    queryFn: fetchAdminMapLayers,
    staleTime: 5 * 60_000,
    refetchOnWindowFocus: 'always',
  })

  return useMemo(
    () => buildResult(data, isLoading, isSuccess, caps, capsLoading),
    [data, isLoading, isSuccess, caps, capsLoading],
  )
}

/** Reloads both lists of the maps of the installation: the one for all users and the one for administrators. */
export function invalidateMapLayers(queryClient: QueryClient): Promise<unknown> {
  return Promise.all([
    queryClient.invalidateQueries({ queryKey: ['map-layers'] }),
    queryClient.invalidateQueries({ queryKey: ['admin-map-layers'] }),
  ])
}
