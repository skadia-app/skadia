import type { MapLayer, UserMapLayer } from '@/api/mapLayers'
import { mapLayerId } from '@/lib/mapLayerSource'

const USER_BASE_KEY_PREFIX = 'user-base-'

/** Layer key of a user's own map, unique next to the keys of instance maps. */
function userMapLayerKey(layer: Pick<UserMapLayer, 'id' | 'role'>): string {
  return layer.role === 'base' ? `${USER_BASE_KEY_PREFIX}${layer.id}` : `user-overlay-${layer.id}`
}

/**
 * True when a stored or picked key names one of the user's own base maps. An
 * older map of the instance may have such a key too, so the ones already
 * loaded are looked at first.
 */
export function isOwnBaseMapKey(key: string, instanceLayers: MapLayer[]): boolean {
  return key.startsWith(USER_BASE_KEY_PREFIX) && !instanceLayers.some(layer => layer.key === key)
}

/** True for a map the user added themselves, false for maps of the instance. */
export function isOwnMapLayer(layer: Pick<MapLayer, 'scope'>): boolean {
  return layer.scope === 'user'
}

/** Id of a user's own map among the sources and layers of a map. */
export const userMapLayerId = (layer: Pick<UserMapLayer, 'id' | 'role'>): string =>
  mapLayerId({ scope: 'user', key: userMapLayerKey(layer) })

const ENTRY_KEY_PREFIX = 'user-'

/** Key of an own overlay in the order of the layer list, which is stored in the browser. */
export const userLayerEntryKey = ({ id }: Pick<UserMapLayer, 'id'>): string => `${ENTRY_KEY_PREFIX}${id}`

/** True for the key of an own overlay in the order of the layer list, also of one that was deleted. */
export const isUserLayerEntryKey = (key: string): boolean => key.startsWith(ENTRY_KEY_PREFIX)

/** Converts a user's own map so it flows through the same code as instance maps. */
export function userLayerToMapLayer(ul: UserMapLayer): MapLayer {
  return {
    ...ul,
    key: userMapLayerKey(ul),
    scope: 'user',
    is_system: false,
    // User layers have no capability gate.
    requires_capability: undefined,
    labels_peaks: ul.labels_peaks ?? false,
  }
}
