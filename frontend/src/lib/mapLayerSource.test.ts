import { describe, expect, it } from 'vitest'
import type { MapLayer } from '@/api/mapLayers'
import { buildRasterSource, layerTileTemplate, renderFingerprint } from './mapLayerSource'

const layer: MapLayer = {
  id: 1,
  key: 'sample',
  role: 'base',
  name: 'Sample',
  source_kind: 'raster_tiles',
  url_template: 'https://{switch:a,b}.example.org/{z}/{x}/{y}.png',
  default_opacity: 100,
  scope: 'instance',
  is_system: true,
  enabled: true,
  sort_order: 0,
  proxy_through_backend: false,
  created_at: '',
  updated_at: '',
}

describe('buildRasterSource', () => {
  it('lists every server and leaves out missing zoom limits', () => {
    expect(buildRasterSource(layer)).toEqual({
      type: 'raster',
      tiles: ['https://a.example.org/{z}/{x}/{y}.png', 'https://b.example.org/{z}/{x}/{y}.png'],
      tileSize: 256,
      attribution: '',
    })
  })

  it('counts rows from the bottom for {-y}', () => {
    expect(buildRasterSource({ ...layer, url_template: 'https://tiles.example.org/{z}/{x}/{-y}.png' })).toMatchObject({
      tiles: ['https://tiles.example.org/{z}/{x}/{y}.png'],
      scheme: 'tms',
    })
  })

  it('passes attribution and zoom limits on, including zoom 0', () => {
    expect(buildRasterSource({ ...layer, attribution: 'Sample data', min_zoom: 0, max_zoom: 17 })).toMatchObject({
      attribution: 'Sample data',
      minzoom: 0,
      maxzoom: 17,
    })
  })
})

describe('buildRasterSource with tile size and area', () => {
  const area = { bounds_west: 10.5, bounds_south: 0, bounds_east: 12, bounds_north: 48.25 }

  it('passes both on, including a side at 0', () => {
    expect(buildRasterSource({ ...layer, ...area, tile_size: 512 })).toMatchObject({
      tileSize: 512,
      bounds: [10.5, 0, 12, 48.25],
    })
  })

  it('asks a map service for images of that size', () => {
    const url_template = 'https://maps.example.org/wms?bbox={bbox-epsg-3857}&w={width}&h={height}'
    expect(buildRasterSource({ ...layer, url_template, tile_size: 512 })?.tiles).toEqual([
      'https://maps.example.org/wms?bbox={bbox-epsg-3857}&w=512&h=512',
    ])
  })
})

describe('buildRasterSource with a quadkey', () => {
  it('does not construct a source for an empty range', () => {
    expect(
      buildRasterSource({ ...layer, url_template: 'https://tiles.example.org/{quadkey}.png', max_zoom: 0 }),
    ).toBeNull()
    expect(buildRasterSource({ ...layer, min_zoom: 5, max_zoom: 4 })).toBeNull()
    expect(buildRasterSource({ ...layer, min_zoom: 0, max_zoom: 0 })).toMatchObject({ minzoom: 0, maxzoom: 0 })
  })

  const quadkeyLayer = { ...layer, url_template: 'https://tiles.example.org/{quadkey}.png' }
  it.each([
    [undefined, 1],
    [0, 1],
    [5, 5],
  ])('starts at zoom 1 at the earliest (min_zoom %s)', (min_zoom, minzoom) => {
    expect(buildRasterSource({ ...quadkeyLayer, min_zoom })).toMatchObject({ minzoom })
  })
})

describe('buildRasterSource of a layer whose tiles the Skadia server loads', () => {
  // The list for all users names neither the server nor how it counts rows.
  const proxied: MapLayer = {
    ...layer,
    id: 7,
    url_template: undefined,
    proxy_through_backend: true,
    tile_version: 'v+1',
    min_zoom: 1,
  }
  const address = `${window.location.origin}/api/v1/map-layers/7/tiles/{z}/{x}/{y}?tv=v%2B1`

  it('asks the Skadia server and keeps everything else', () => {
    expect(buildRasterSource({ ...proxied, tile_size: 512, max_zoom: 14, attribution: 'Sample data' })).toEqual({
      type: 'raster',
      tiles: [address],
      tileSize: 512,
      attribution: 'Sample data',
      minzoom: 1,
      maxzoom: 14,
    })
  })

  it('asks for the tiles of an own map on their own route', () => {
    expect(layerTileTemplate({ ...proxied, scope: 'user' })).toBe(address.replace('/map-layers/', '/map-layers/user/'))
  })

  it('does not use the address that administrators see', () => {
    const url_template = 'http://maps.example.org/{z}/{x}/{-y}.png'
    expect(layerTileTemplate({ ...proxied, url_template })).toBe(address)
    expect(buildRasterSource({ ...proxied, url_template })).not.toHaveProperty('scheme')
  })
})

describe('renderFingerprint', () => {
  it.each<Partial<MapLayer>>([
    { source_kind: 'vector_style' },
    { url_template: 'https://other.example.org/{z}/{x}/{y}.png' },
    { attribution: 'Other source' },
    { min_zoom: 0 },
    { max_zoom: 12 },
    { tile_size: 512 },
    { bounds_west: 10 },
    { bounds_south: 47 },
    { bounds_east: 12 },
    { bounds_north: 48 },
    { proxy_through_backend: true },
    { tile_version: 'other' },
  ])('changes with %o', change => {
    expect(renderFingerprint({ ...layer, ...change })).not.toBe(renderFingerprint(layer))
  })

  it.each<Partial<MapLayer>>([
    { name: 'Renamed' },
    { sort_order: 9 },
    { default_opacity: 40 },
    { enabled: false },
    { updated_at: '2030-01-01T00:00:00Z' },
  ])('ignores %o', change => {
    expect(renderFingerprint({ ...layer, ...change })).toBe(renderFingerprint(layer))
  })

  it('covers only what a vector style and the offline map take from the layer', () => {
    const style: MapLayer = { ...layer, source_kind: 'vector_style', style_url: 'https://maps.example.org/style.json' }
    expect(renderFingerprint({ ...style, attribution: 'Other source', max_zoom: 12 })).toBe(renderFingerprint(style))
    expect(renderFingerprint({ ...style, style_url: '/api/v1/other.json' })).not.toBe(renderFingerprint(style))

    const offline: MapLayer = { ...layer, source_kind: 'protomaps_offline' }
    expect(renderFingerprint({ ...offline, max_zoom: 12 })).toBe(renderFingerprint(offline))
    expect(renderFingerprint({ ...offline, attribution: 'Other source' })).not.toBe(renderFingerprint(offline))
  })

  it('accepts a kind of a newer server', () => {
    const newer = { ...layer, source_kind: 'other' } as unknown as MapLayer
    expect(renderFingerprint(newer)).not.toBe(renderFingerprint(layer))
  })

  it('treats null and a missing field alike', () => {
    const fromServer = { ...layer, attribution: null, min_zoom: null, style_url: null } as unknown as MapLayer
    expect(renderFingerprint(fromServer)).toBe(renderFingerprint(layer))
  })
})
