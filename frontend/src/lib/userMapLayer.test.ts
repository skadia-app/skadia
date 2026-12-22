import { describe, expect, it } from 'vitest'
import type { UserMapLayer } from '@/api/mapLayers'
import { isOwnBaseMapKey, isOwnMapLayer, userLayerToMapLayer } from './userMapLayer'

const own: UserMapLayer = {
  id: 7,
  name: 'Sample',
  role: 'base',
  source_kind: 'raster_tiles',
  url_template: 'https://t.example.org/{z}/{x}/{y}.png',
  attribution: 'Sample data',
  min_zoom: 2,
  max_zoom: 18,
  tile_size: 512,
  bounds_west: 10,
  bounds_south: 47,
  bounds_east: 12,
  bounds_north: 48,
  default_opacity: 80,
  enabled: true,
  sort_order: 3,
  proxy_through_backend: false,
  created_at: '',
  updated_at: '',
}

describe('userLayerToMapLayer', () => {
  it('keeps the source and marks it as an own map', () => {
    expect(userLayerToMapLayer(own)).toMatchObject({
      key: 'user-base-7',
      url_template: own.url_template,
      attribution: 'Sample data',
      min_zoom: 2,
      max_zoom: 18,
      tile_size: 512,
      bounds_west: 10,
      bounds_north: 48,
      default_opacity: 80,
      scope: 'user',
      labels_peaks: false,
    })
  })

  it('keeps who loads the tiles', () => {
    expect(userLayerToMapLayer({ ...own, proxy_through_backend: true, tile_version: 'v1' })).toMatchObject({
      proxy_through_backend: true,
      tile_version: 'v1',
    })
  })

  it('separates the keys of base maps and overlays', () => {
    expect(userLayerToMapLayer({ ...own, role: 'overlay' }).key).toBe('user-overlay-7')
  })
})

describe('own maps', () => {
  it('recognises a converted map and its key', () => {
    const layer = userLayerToMapLayer(own)
    expect(isOwnMapLayer(layer)).toBe(true)
    expect(isOwnMapLayer({ ...layer, scope: 'instance' })).toBe(false)
    expect(isOwnBaseMapKey(layer.key, [])).toBe(true)
    expect(isOwnBaseMapKey(layer.key, [{ ...layer, scope: 'instance' }])).toBe(false)
    expect(isOwnBaseMapKey('osm', [])).toBe(false)
  })
})
