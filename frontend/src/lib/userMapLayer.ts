import type { MapLayer, UserMapLayer } from '@/api/mapLayers'

const USER_BASE_KEY_PREFIX = 'user-base-'

/** Layer key of a user's own map, unique next to the keys of instance maps. */
export function userMapLayerKey(layer: Pick<UserMapLayer, 'id' | 'role'>): string {
  return layer.role === 'base' ? `${USER_BASE_KEY_PREFIX}${layer.id}` : `user-overlay-${layer.id}`
}

/** True when a stored or picked key names one of the user's own base maps. */
export function isOwnBaseMapKey(key: string): boolean {
  return key.startsWith(USER_BASE_KEY_PREFIX)
}

/** True for a map the user added themselves, false for maps of the instance. */
export function isOwnMapLayer(layer: Pick<MapLayer, 'is_system'>): boolean {
  return !layer.is_system
}

/** Converts a user's own map so it flows through the same code as instance maps. */
export function userLayerToMapLayer(ul: UserMapLayer): MapLayer {
  return {
    ...ul,
    key: userMapLayerKey(ul),
    is_system: false,
    proxy_through_backend: false,
    // User layers have no capability gate.
    requires_capability: undefined,
    labels_peaks: ul.labels_peaks ?? false,
  }
}
