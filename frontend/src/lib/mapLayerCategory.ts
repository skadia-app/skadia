import type { MapLayer, MapLayerCategory } from '@/api/mapLayers'

/** All categories of map layers, in the order in which the forms offer them. */
export const MAP_LAYER_CATEGORIES = [
  'topographic',
  'aerial',
  'relief',
  'nature',
  'hazards',
  'weather',
  'routes',
  'other',
] as const satisfies readonly MapLayerCategory[]

export interface MapLayerGroup<Layer> {
  /** Null when all layers have the same category, so that none needs to be named. */
  category: MapLayerCategory | null
  layers: Layer[]
}

/**
 * The layers of each category that is used. Like the layers, the categories keep
 * their order: the first layer of all comes first, which is also the map shown
 * when the chosen one is missing.
 */
export function groupByCategory<Layer extends Pick<MapLayer, 'category'>>(
  layers: readonly Layer[],
): MapLayerGroup<Layer>[] {
  const used = [...new Set(layers.map(({ category = 'other' }) => category))]
  if (used.length === 1) return [{ category: null, layers: [...layers] }]
  return used.map(category => ({
    category,
    layers: layers.filter(layer => (layer.category ?? 'other') === category),
  }))
}
