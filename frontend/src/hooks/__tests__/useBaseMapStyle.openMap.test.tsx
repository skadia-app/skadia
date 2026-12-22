import { render } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { MapLayer } from '@/api/mapLayers'

interface MapInstance {
  options: { style: unknown }
  setStyle: ReturnType<typeof vi.fn>
  remove: ReturnType<typeof vi.fn>
}

const state = vi.hoisted(() => ({ base: [] as unknown[], maps: [] as unknown[] }))
const maps = state.maps as MapInstance[]

vi.mock('@/hooks/useMapLayers', () => {
  const layers = () => ({ isLoading: false, capabilitiesLoading: false, base: state.base, overlay: [], disabled: [] })
  return { useMapLayers: layers, useMapLayersMerged: layers }
})
vi.mock('@/hooks/useCapabilities', () => ({ useCapabilities: () => ({ data: {}, isLoading: false }) }))
vi.mock('@/lib/theme', () => ({ useTheme: () => ({ theme: 'light' }) }))
vi.mock('@/lib/maplibre', () => ({
  LngLatBounds: class {
    extend() {
      return this
    }
  },
  Map: class {
    setStyle = vi.fn()
    remove = vi.fn()
    on = vi.fn()
    options: unknown
    constructor(options: unknown) {
      this.options = options
      state.maps.push(this)
    }
  },
}))

import { MapPreview } from '@/components/segment-editor/MapPreview'

const layer: MapLayer = {
  id: 1,
  key: 'osm',
  role: 'base',
  name: 'Sample',
  source_kind: 'raster_tiles',
  url_template: 'https://tiles.example.test/v1/{z}/{x}/{y}.png',
  default_opacity: 100,
  is_system: true,
  enabled: true,
  sort_order: 1,
  proxy_through_backend: false,
  created_at: '',
  updated_at: '',
}
const track = JSON.stringify({
  type: 'LineString',
  coordinates: [
    [1, 2],
    [2, 3],
  ],
})

describe('an open map whose base layer is edited', () => {
  beforeEach(() => {
    localStorage.clear()
    maps.length = 0
    state.base = [layer]
  })

  it('loads the new address through setStyle on the same map and ignores a new name', () => {
    const { rerender } = render(<MapPreview geojsonTrack={track} />)
    expect(maps).toHaveLength(1)
    expect(JSON.stringify(maps[0].options.style)).toContain('/v1/')

    state.base = [{ ...layer, name: 'Renamed', updated_at: '2030-01-01T00:00:00Z' }]
    rerender(<MapPreview geojsonTrack={track} />)
    expect(maps[0].setStyle).not.toHaveBeenCalled()

    state.base = [{ ...layer, url_template: 'https://tiles.example.test/v2/{z}/{x}/{y}.png' }]
    rerender(<MapPreview geojsonTrack={track} />)
    expect(maps[0].setStyle).toHaveBeenCalledTimes(1)
    expect(JSON.stringify(maps[0].setStyle.mock.calls[0][0])).toContain('/v2/')
    expect(maps).toHaveLength(1)
    expect(maps[0].remove).not.toHaveBeenCalled()
  })
})
