import { renderHook } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { MapLayer } from '@/api/mapLayers'
import { MAP_DEFAULTS_STORAGE_KEY } from '@/lib/mapDefaults'

const useMapLayersMock = vi.fn()
const useMapLayersMergedMock = vi.fn()
const useCapabilitiesMock = vi.fn()

vi.mock('@/hooks/useMapLayers', () => ({
  useMapLayers: () => useMapLayersMock(),
  useMapLayersMerged: () => useMapLayersMergedMock(),
}))

vi.mock('@/hooks/useCapabilities', () => ({
  useCapabilities: () => useCapabilitiesMock(),
}))

import { useBaseMapStyle } from '@/hooks/useBaseMapStyle'

function makeLayer(key: string, overrides: Partial<MapLayer> = {}): MapLayer {
  return {
    id: key === 'osm' ? 1 : 2,
    key,
    role: 'base',
    name: key,
    source_kind: 'raster_tiles',
    url_template: `https://tiles.example.test/${key}/{z}/{x}/{y}.png`,
    attribution: 'Test',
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

describe('useBaseMapStyle', () => {
  const osmLayer = makeLayer('osm', { id: 1 })
  const topoLayer = makeLayer('topo', { id: 2 })

  beforeEach(() => {
    localStorage.clear()
    useMapLayersMock.mockReset()
    useMapLayersMergedMock.mockReset()
    useCapabilitiesMock.mockReset()
  })

  it('returns null style while map layers or capabilities are loading', () => {
    useMapLayersMock.mockReturnValue({
      isLoading: true,
      capabilitiesLoading: true,
      base: [osmLayer],
      overlay: [],
      disabled: [],
      raw: [osmLayer],
      systemVisibility: {},
    })
    useCapabilitiesMock.mockReturnValue({ data: undefined, isLoading: true })

    const { result } = renderHook(() => useBaseMapStyle())
    expect(result.current.isLoading).toBe(true)
    expect(result.current.layer).toBeNull()
    expect(result.current.style).toBeNull()
    expect(result.current.styleKey).toBeNull()
  })

  it('uses the stored defaultBaseStyle from skadia-map-defaults when no selectedKey is given', () => {
    localStorage.setItem(MAP_DEFAULTS_STORAGE_KEY, JSON.stringify({ defaultBaseStyle: 'topo' }))
    useMapLayersMock.mockReturnValue({
      isLoading: false,
      capabilitiesLoading: false,
      base: [osmLayer, topoLayer],
      overlay: [],
      disabled: [],
      raw: [osmLayer, topoLayer],
      systemVisibility: {},
    })
    useCapabilitiesMock.mockReturnValue({ data: {}, isLoading: false })

    const { result } = renderHook(() => useBaseMapStyle())
    expect(result.current.isLoading).toBe(false)
    expect(result.current.layer?.key).toBe('topo')
    expect(result.current.styleKey).toBe('topo')
    expect(result.current.style).not.toBeNull()
  })

  it('prefers an explicit selectedKey over the stored default', () => {
    localStorage.setItem(MAP_DEFAULTS_STORAGE_KEY, JSON.stringify({ defaultBaseStyle: 'topo' }))
    useMapLayersMock.mockReturnValue({
      isLoading: false,
      capabilitiesLoading: false,
      base: [osmLayer, topoLayer],
      overlay: [],
      disabled: [],
      raw: [osmLayer, topoLayer],
      systemVisibility: {},
    })
    useCapabilitiesMock.mockReturnValue({ data: {}, isLoading: false })

    const { result } = renderHook(() => useBaseMapStyle({ selectedKey: 'osm' }))
    expect(result.current.layer?.key).toBe('osm')
    expect(result.current.styleKey).toBe('osm')
  })

  it('falls back to base[0] without mutating localStorage when the stored key is absent', () => {
    localStorage.setItem(MAP_DEFAULTS_STORAGE_KEY, JSON.stringify({ defaultBaseStyle: 'local' }))
    useMapLayersMock.mockReturnValue({
      isLoading: false,
      capabilitiesLoading: false,
      base: [osmLayer, topoLayer],
      overlay: [],
      disabled: [],
      raw: [osmLayer, topoLayer],
      systemVisibility: {},
    })
    useCapabilitiesMock.mockReturnValue({ data: {}, isLoading: false })

    const { result } = renderHook(() => useBaseMapStyle())
    expect(result.current.layer?.key).toBe('osm')
    expect(JSON.parse(localStorage.getItem(MAP_DEFAULTS_STORAGE_KEY) ?? '{}')).toEqual({
      defaultBaseStyle: 'local',
    })
  })

  it('switches cleanly once capabilities finish loading and reveal a capability-gated default', () => {
    localStorage.setItem(MAP_DEFAULTS_STORAGE_KEY, JSON.stringify({ defaultBaseStyle: 'topo' }))
    useMapLayersMock.mockReturnValue({
      isLoading: true,
      capabilitiesLoading: true,
      base: [osmLayer],
      overlay: [],
      disabled: [],
      raw: [osmLayer, topoLayer],
      systemVisibility: {},
    })
    useCapabilitiesMock.mockReturnValue({ data: undefined, isLoading: true })

    const { result, rerender } = renderHook(() => useBaseMapStyle())
    expect(result.current.style).toBeNull()

    useMapLayersMock.mockReturnValue({
      isLoading: false,
      capabilitiesLoading: false,
      base: [osmLayer, topoLayer],
      overlay: [],
      disabled: [],
      raw: [osmLayer, topoLayer],
      systemVisibility: {},
    })
    useCapabilitiesMock.mockReturnValue({ data: {}, isLoading: false })

    rerender()
    expect(result.current.isLoading).toBe(false)
    expect(result.current.layer?.key).toBe('topo')
    expect(result.current.styleKey).toBe('topo')
  })
})
