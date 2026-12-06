import { render } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'

const mockState = vi.hoisted(() => ({
  style: { version: 8, sources: {}, layers: [] } as unknown,
  styleKey: 'offline:light:de',
  instances: [] as Array<{
    sources: Set<string>
    layers: Set<string>
    handlers: Record<string, Array<() => void>>
    setStyle: ReturnType<typeof vi.fn>
    emit: (event: string) => void
  }>,
}))

vi.mock('@/hooks/useBaseMapStyle', () => ({
  useBaseMapStyle: () => ({
    isLoading: false,
    layer: { key: 'offline' },
    style: mockState.style,
    styleKey: mockState.styleKey,
    baseLayers: [],
    disabledLayers: [],
    isFallbackActive: false,
  }),
}))

vi.mock('@/lib/maplibre', () => {
  class LngLatBounds {
    extend() {
      return this
    }
  }
  class MapMock {
    sources = new Set<string>()
    layers = new Set<string>()
    handlers: Record<string, Array<() => void>> = {}
    setStyle = vi.fn(() => {
      // Simulate MapLibre wiping all custom sources and layers on setStyle(),
      // then firing 'style.load'.
      this.sources.clear()
      this.layers.clear()
      this.emit('style.load')
    })
    constructor() {
      mockState.instances.push(this)
    }
    on(event: string, cb: () => void) {
      if (!this.handlers[event]) this.handlers[event] = []
      this.handlers[event].push(cb)
    }
    emit(event: string) {
      for (const cb of this.handlers[event] ?? []) cb()
    }
    getSource(id: string) {
      return this.sources.has(id) ? { id } : undefined
    }
    addSource(id: string) {
      this.sources.add(id)
    }
    getLayer(id: string) {
      return this.layers.has(id) ? { id } : undefined
    }
    addLayer(spec: { id: string }) {
      this.layers.add(spec.id)
    }
    fitBounds = vi.fn()
    remove = vi.fn()
  }
  return { Map: MapMock, LngLatBounds }
})

import { MapPreview } from '@/components/segment-editor/MapPreview'

describe('MapPreview overlay preservation on style change', () => {
  beforeEach(() => {
    mockState.instances = []
    mockState.style = { version: 8, sources: {}, layers: [] }
    mockState.styleKey = 'offline:light:de'
  })

  it('re-adds track source and layers when styleKey changes (e.g. theme toggle)', () => {
    const geojson = JSON.stringify({
      type: 'LineString',
      coordinates: [
        [6.1, 49.6],
        [6.2, 49.7],
      ],
    })
    const { rerender } = render(<MapPreview geojsonTrack={geojson} />)
    expect(mockState.instances).toHaveLength(1)
    const map = mockState.instances[0]

    map.emit('style.load')
    expect(map.sources.has('track')).toBe(true)
    expect(map.layers.has('track-line-casing')).toBe(true)
    expect(map.layers.has('track-line')).toBe(true)

    // Switch theme flavor -> styleKey changes -> setStyle() wipes overlays -> style.load restores them.
    mockState.style = { version: 8, sources: { dark: {} }, layers: [] }
    mockState.styleKey = 'offline:dark:de'
    rerender(<MapPreview geojsonTrack={geojson} />)

    expect(map.setStyle).toHaveBeenCalledTimes(1)
    expect(map.sources.has('track')).toBe(true)
    expect(map.layers.has('track-line-casing')).toBe(true)
    expect(map.layers.has('track-line')).toBe(true)
  })
})
