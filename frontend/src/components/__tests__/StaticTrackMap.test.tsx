import { render } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import type { MapLayer } from '@/api/mapLayers'
import { TILE_SIZE } from '@/lib/tileTemplate'

const useBaseMapStyleMock = vi.fn()

vi.mock('@/hooks/useBaseMapStyle', () => ({
  useBaseMapStyle: () => useBaseMapStyleMock(),
}))

import StaticTrackMap from '@/components/StaticTrackMap'

const sampleTrack = JSON.stringify({
  type: 'LineString',
  coordinates: [
    [6.1, 49.6],
    [6.15, 49.62],
    [6.2, 49.65],
  ],
})

function makeLayer(overrides: Partial<MapLayer>): MapLayer {
  return {
    id: 1,
    key: 'osm',
    role: 'base',
    name: 'OSM',
    source_kind: 'raster_tiles',
    url_template: 'https://tile.example.test/{z}/{x}/{y}.png',
    attribution: '&copy; <a href="https://example.test">Example</a>',
    default_opacity: 100,
    is_system: true,
    enabled: true,
    sort_order: 1,
    proxy_through_backend: false,
    created_at: '',
    updated_at: '',
    ...overrides,
  }
}

describe('StaticTrackMap', () => {
  it('renders raster tiles from the active raster base layer', () => {
    useBaseMapStyleMock.mockReturnValue({
      isLoading: false,
      layer: makeLayer({
        key: 'topo',
        url_template: 'https://{switch:a,b}.topo.example.test/{z}/{x}/{y}.png',
        attribution: '&copy; OpenTopoMap',
      }),
      style: null,
      styleKey: 'topo',
      baseLayers: [],
      disabledLayers: [],
      isFallbackActive: false,
    })

    const { container } = render(<StaticTrackMap geojsonStr={sampleTrack} color="#F97316" />)
    const images = container.querySelectorAll('image')
    expect(images.length).toBeGreaterThan(0)
    expect(images[0].getAttribute('href')).toMatch(/^https:\/\/[ab]\.topo\.example\.test\/\d+\/\d+\/\d+\.png$/)
    expect(container.textContent).toContain('© OpenTopoMap')
  })

  const drawLayer = (overrides: Partial<MapLayer>) => {
    useBaseMapStyleMock.mockReturnValue({ layer: makeLayer(overrides) })
    const { container } = render(<StaticTrackMap geojsonStr={sampleTrack} color="#F97316" />)
    expect(container.querySelectorAll('polyline')).toHaveLength(2)
    const images = [...container.querySelectorAll('image')]
    return { container, images, addresses: images.map(image => image.getAttribute('href') ?? '') }
  }

  it('enlarges the tiles of the largest zoom and keeps the size of the track', () => {
    const track = (container: HTMLElement) => container.querySelector('polyline')!.getAttribute('points')
    const unlimited = drawLayer({})
    const zoom = Number(unlimited.addresses[0].match(/\/(\d+)\/\d+\/\d+\.png$/)![1])
    const { container, images, addresses } = drawLayer({ max_zoom: 7 })
    expect(addresses.length).toBeGreaterThan(0)
    for (const address of addresses) expect(address).toMatch(/\/7\/\d+\/\d+\.png$/)
    expect(images[0].getAttribute('width')).toBe(String(256 * 2 ** (zoom - 7)))
    expect(track(container)).toBe(track(unlimited.container))

    // The enlarged tiles cover the whole preview.
    const box = container.querySelector('svg')!.getAttribute('viewBox')!.split(' ').map(Number)
    const edge = (image: Element, name: string) => Number(image.getAttribute(name))
    expect(Math.min(...images.map(i => edge(i, 'x')))).toBeLessThanOrEqual(box[0])
    expect(Math.max(...images.map(i => edge(i, 'x') + edge(i, 'width')))).toBeGreaterThanOrEqual(box[0] + box[2])
    expect(Math.min(...images.map(i => edge(i, 'y')))).toBeLessThanOrEqual(box[1])
    expect(Math.max(...images.map(i => edge(i, 'y') + edge(i, 'height')))).toBeGreaterThanOrEqual(box[1] + box[3])
  })

  it.each<Partial<MapLayer>>([
    { min_zoom: 16 },
    { url_template: 'https://tile.example.test/{quadkey}.png', min_zoom: 0, max_zoom: 0 },
    { url_template: 'https://tile.example.test/{z}/{x}/{unknown}.png' },
  ])('draws only the track when the layer has no usable tile (%o)', overrides => {
    const { container, addresses } = drawLayer(overrides)
    expect(addresses).toHaveLength(0)
    expect(container.textContent).toBe('')
  })

  it('counts rows from the bottom for {-y}', () => {
    const { images, addresses } = drawLayer({ url_template: 'https://maps.example.test/{z}/{x}/{-y}' })
    expect(images.length).toBeGreaterThan(0)
    images.forEach((image, i) => {
      const [zoom, , rowFromBottom] = addresses[i].split('/').slice(-3).map(Number)
      expect(rowFromBottom).toBe(2 ** zoom - 1 - Number(image.getAttribute('y')) / TILE_SIZE)
    })
  })

  it('fills extent and size of a map service', () => {
    const { addresses } = drawLayer({ url_template: 'https://maps.example.test/wms?bbox={bbox-epsg-3857}&w={width}' })
    expect(addresses.length).toBeGreaterThan(0)
    for (const address of addresses) expect(address).toMatch(/bbox=-?[\d.]+,-?[\d.]+,-?[\d.]+,-?[\d.]+&w=256$/)
  })

  it('draws only the track on a neutral background without tile requests for vector/offline layers', () => {
    useBaseMapStyleMock.mockReturnValue({
      isLoading: false,
      layer: makeLayer({
        key: 'offline',
        source_kind: 'protomaps_offline',
        url_template: undefined,
      }),
      style: null,
      styleKey: 'offline:light:de',
      baseLayers: [],
      disabledLayers: [],
      isFallbackActive: false,
    })

    const { container } = render(<StaticTrackMap geojsonStr={sampleTrack} color="#F97316" />)
    expect(container.querySelectorAll('image')).toHaveLength(0)
    expect(container.querySelectorAll('polyline').length).toBe(2)
  })
})
