import { renderHook } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import type { Map as LibreMap } from '@/lib/maplibre'
import type { StreamPoint } from '@/api/types'
import { useFullscreenMapInteractions } from './useFullscreenMapInteractions'

const mocks = vi.hoisted(() => ({
  markers: [] as { setLngLat: ReturnType<typeof vi.fn>; remove: ReturnType<typeof vi.fn> }[],
}))
vi.mock('@/lib/maplibre', () => ({
  Marker: class {
    constructor() {
      mocks.markers.push(this)
    }
    setLngLat = vi.fn(() => this)
    addTo = vi.fn(() => this)
    remove = vi.fn()
  },
  LngLatBounds: class {
    extend = vi.fn(() => this)
  },
}))

const streams: StreamPoint[] = [
  { time: '2026-01-01T00:00:00Z', lat: 20, lng: 30, distance_m: 0 },
  { time: '2026-01-01T00:01:00Z', lat: 21, lng: 31, distance_m: 100 },
  { time: '2026-01-01T00:02:00Z', lat: null, lng: null, distance_m: 200 },
]
function setup(loaded = true) {
  const map = { isStyleLoaded: vi.fn(() => loaded), once: vi.fn(), fitBounds: vi.fn() }
  const result = renderHook(() =>
    useFullscreenMapInteractions({ current: map as unknown as LibreMap }, streams, [
      [30, 20],
      [31, 21],
    ]),
  )
  return { map, ...result }
}

describe('fullscreen map interactions', () => {
  it('reuses the hover marker and removes it for samples without coordinates', () => {
    const { result } = setup()
    result.current.moveMarker(0)
    const marker = mocks.markers.at(-1)!
    expect(marker.setLngLat).toHaveBeenLastCalledWith([30, 20])
    result.current.moveMarker(1)
    expect(mocks.markers.at(-1)).toBe(marker)
    expect(marker.setLngLat).toHaveBeenLastCalledWith([31, 21])
    result.current.moveMarker(2)
    expect(marker.remove).toHaveBeenCalledTimes(1)
    result.current.moveMarker(null)
    expect(marker.remove).toHaveBeenCalledTimes(1)
  })

  it('fits a selected segment only when enough positions exist', () => {
    const { map, result } = setup()
    result.current.highlightMapSegment(1, 2)
    expect(map.fitBounds).not.toHaveBeenCalled()
    result.current.highlightMapSegment(0, 1)
    expect(map.fitBounds).toHaveBeenCalledWith(expect.anything(), { padding: 50, maxZoom: 18, duration: 600 })
    result.current.clearMapHighlight()
    expect(map.fitBounds).toHaveBeenLastCalledWith(expect.anything(), { padding: 60, maxZoom: 15, duration: 600 })
  })

  it('defers fit operations until the map load event while style is unavailable', () => {
    const { map, result } = setup(false)
    result.current.highlightMapSegment(0, 1)
    expect(map.fitBounds).not.toHaveBeenCalled()
    expect(map.once).toHaveBeenCalledWith('load', expect.any(Function))
    map.once.mock.calls[0][1]()
    expect(map.fitBounds).toHaveBeenCalledTimes(1)
  })
})
