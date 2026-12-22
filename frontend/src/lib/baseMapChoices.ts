import type { MapLayer } from '@/api/mapLayers'
import type { DisabledLayer } from '@/hooks/useMapLayers'

export interface BaseMapChoice extends MapLayer {
  /** Set when the map cannot be chosen, because the installation lacks this. */
  missingCapability?: string
}

/** The base maps to list, also those that lack something, so that users know they exist. */
export const baseMapChoices = (available: readonly MapLayer[], disabled: readonly DisabledLayer[]): BaseMapChoice[] => [
  ...available,
  ...disabled
    .filter(({ layer }) => layer.role === 'base')
    .map(({ layer, missingCapability }) => ({ ...layer, missingCapability })),
]
