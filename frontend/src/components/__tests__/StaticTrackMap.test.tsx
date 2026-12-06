import { render } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import type { MapLayer } from '@/api/mapLayers'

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
