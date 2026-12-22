import { describe, expect, it } from 'vitest'
import type { MapLayerCategory } from '@/api/mapLayers'
import { i18n } from '@/i18n/i18n'
import { groupByCategory, MAP_LAYER_CATEGORIES } from './mapLayerCategory'

const layer = (name: string, category?: MapLayerCategory) => ({ name, category })

describe('groupByCategory', () => {
  it('keeps the order of the layers and lists the categories in the one of their first layers', () => {
    const groups = groupByCategory([
      layer('z', 'routes'),
      layer('b', 'topographic'),
      layer('old'),
      layer('a', 'topographic'),
      layer('c', 'routes'),
    ])
    expect(groups.map(({ category, layers }) => [category, layers.map(({ name }) => name)])).toEqual([
      ['routes', ['z', 'c']],
      ['topographic', ['b', 'a']],
      ['other', ['old']],
    ])
  })

  it('names no category when only one is used', () => {
    const layers = [layer('b', 'relief'), layer('a', 'relief')]
    expect(groupByCategory(layers)).toEqual([{ category: null, layers }])
    // A layer without a category belongs to the others.
    expect(groupByCategory([layer('old'), layer('new', 'other')])).toHaveLength(1)
    expect(groupByCategory([])).toEqual([])
  })

  it.each(['de', 'en', 'fr', 'it', 'es'])('has a name for every category (%s)', language => {
    const names = MAP_LAYER_CATEGORIES.map(category =>
      i18n.getResource(language, 'translation', `mapLayers.categories.${category}`),
    )
    expect(new Set(names).size).toBe(MAP_LAYER_CATEGORIES.length)
    expect(names.every(Boolean)).toBe(true)
  })
})
