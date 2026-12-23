import { describe, expect, it, vi } from 'vitest'
import { renderHook, act } from '@testing-library/react'

// Mock useMapLayers (used transitively via useSystemLayerVisibility)
vi.mock('./useMapLayers', () => ({
  useMapLayers: vi.fn(),
}))

// Mock useQuery so coverage-info fetch doesn't fire
vi.mock('@tanstack/react-query', async importOriginal => {
  const actual = await importOriginal<typeof import('@tanstack/react-query')>()
  return {
    ...actual,
    useQuery: vi.fn().mockReturnValue({ data: undefined }),
  }
})

import { useMapLayers } from './useMapLayers'
import { coverageTileUrl, findFirstVectorOverlayLayer, useCoverageOverlays } from './useCoverageOverlays'
import { useQuery } from '@tanstack/react-query'
import type { Map as MaplibreMap } from 'maplibre-gl'
import type { UseMapLayersResult } from './useMapLayers'
import type { SystemLayerVisibility } from '@/api/mapLayers'

function mockVisibility(keys: Record<string, { enabled: boolean }>) {
  const systemVisibility: Record<string, SystemLayerVisibility> = {}
  for (const [k, v] of Object.entries(keys)) {
    systemVisibility[k] = {
      layer_key: k,
      enabled: v.enabled,
      default_enabled_for_new_users: false,
      updated_at: '2026-04-26T00:00:00Z',
    }
  }
  ;(useMapLayers as ReturnType<typeof vi.fn>).mockReturnValue({
    isLoading: false,
    isLoaded: true,
    base: [],
    overlay: [],
    disabled: [],
    raw: [],
    systemVisibility,
    capabilitiesLoading: false,
  } satisfies UseMapLayersResult)
}

function makeMapMock(presentLayers: string[]) {
  const setLayoutProperty = vi.fn()
  const setPaintProperty = vi.fn()
  return {
    map: {
      getSource: vi.fn().mockReturnValue({ id: 'fake' }),
      getLayer: vi.fn((id: string) => (presentLayers.includes(id) ? { id } : null)),
      addSource: vi.fn(),
      addLayer: vi.fn(),
      removeLayer: vi.fn(),
      removeSource: vi.fn(),
      setLayoutProperty,
      setPaintProperty,
      getLayersOrder: () => [],
    },
    setLayoutProperty,
    setPaintProperty,
  }
}

describe('useCoverageOverlays — visibility filtering', () => {
  it('does not query or add coverage sources when disabled by capability', () => {
    mockVisibility({})
    const { map } = makeMapMock([])

    renderHook(() => useCoverageOverlays(map as unknown as MaplibreMap, 1, false))

    expect(useQuery).toHaveBeenCalledWith(expect.objectContaining({ enabled: false }))
    expect(map.addSource).not.toHaveBeenCalled()
    expect(map.addLayer).not.toHaveBeenCalled()
  })

  it('hides noise sublayer from MapLibre when admin disables coverage_noise', () => {
    // Admin disabled coverage_noise globally
    mockVisibility({ coverage_noise: { enabled: false } })

    const { map, setLayoutProperty } = makeMapMock(['coverage-noise-layer'])

    const { result } = renderHook(() => useCoverageOverlays(map as unknown as MaplibreMap, 1))

    // User enables the noise composite — without visibility gate this would call setLayoutProperty('visible')
    act(() => {
      result.current.updateComposite('noise', { enabled: true })
    })

    // The 'noise' sublayer should have been forced to 'none' (not 'visible')
    // because coverage_noise is admin-disabled
    const visibleCalls = setLayoutProperty.mock.calls.filter(
      args => args[0] === 'coverage-noise-layer' && args[2] === 'visible',
    )
    expect(visibleCalls).toHaveLength(0)
  })

  it('shows noise sublayer when admin has not disabled it (default enabled)', () => {
    // No override → defaults to enabled
    mockVisibility({})

    const { map, setLayoutProperty } = makeMapMock(['coverage-noise-layer'])

    const { result } = renderHook(() => useCoverageOverlays(map as unknown as MaplibreMap, 1))

    act(() => {
      result.current.updateComposite('noise', { enabled: true })
    })

    const visibleCalls = setLayoutProperty.mock.calls.filter(
      args => args[0] === 'coverage-noise-layer' && args[2] === 'visible',
    )
    expect(visibleCalls.length).toBeGreaterThan(0)
  })

  it('returns all three composite groups in state regardless of visibility', () => {
    mockVisibility({})
    const { result } = renderHook(() => useCoverageOverlays(null, 0))
    expect(result.current.coverageState).toHaveProperty('nature')
    expect(result.current.coverageState).toHaveProperty('noise')
    expect(result.current.coverageState).toHaveProperty('trafficUrban')
  })

  it('updateComposite and toggleLayer work as before', () => {
    mockVisibility({})
    const { result } = renderHook(() => useCoverageOverlays(null, 0))

    act(() => {
      result.current.updateComposite('nature', { enabled: true, opacity: 75 })
    })
    expect(result.current.coverageState.nature.enabled).toBe(true)
    expect(result.current.coverageState.nature.opacity).toBe(75)

    act(() => {
      result.current.toggleLayer('nature', 'forest', false)
    })
    expect(result.current.coverageState.nature.layers.forest).toBe(false)
  })

  it('keys coverage tile URLs by build timestamp and geodata version', () => {
    expect(coverageTileUrl('noise', '', null)).toBe('/api/v1/coverage/tiles/noise/{z}/{x}/{y}.png')
    expect(coverageTileUrl('noise', '1700000000', 9)).toBe(
      '/api/v1/coverage/tiles/noise/{z}/{x}/{y}.png?b=1700000000&v=9',
    )
  })

  it('adds coverage sources with the geodata version of the capabilities', () => {
    mockVisibility({})
    const mockedUseQuery = useQuery as ReturnType<typeof vi.fn>
    mockedUseQuery.mockImplementation((opts: { queryKey: readonly unknown[] }) =>
      opts.queryKey[0] === 'capabilities'
        ? { data: { geodata_version: 4 } }
        : { data: opts.queryKey[0] === 'coverage-info' ? { buildTimestamp: 'b1' } : undefined },
    )
    const { map } = makeMapMock([])
    map.getSource.mockReturnValue(undefined)

    renderHook(() => useCoverageOverlays(map as unknown as MaplibreMap, 1))

    expect(map.addSource).toHaveBeenCalledWith(
      'coverage-noise',
      expect.objectContaining({ tiles: ['/api/v1/coverage/tiles/noise/{z}/{x}/{y}.png?b=b1&v=4'] }),
    )
    mockedUseQuery.mockReset()
    mockedUseQuery.mockReturnValue({ data: undefined })
  })
})

describe('findFirstVectorOverlayLayer', () => {
  it.each([
    [
      'the activities, also while a route is planned',
      ['land', 'heatmap-lines', 'route-planner-line-casing'],
      'heatmap-lines',
    ],
    ['the planned route', ['land', 'route-planner-line-casing', 'route-planner-line'], 'route-planner-line-casing'],
    ['the fog of Terra incognita', ['land', 'terra-fog-ring-0'], 'terra-fog-ring-0'],
    ['nothing on a map without them', ['land', 'route-names'], undefined],
  ])('finds %s', (_, layers, expected) => {
    const map = { getLayersOrder: () => layers } as unknown as MaplibreMap
    expect(findFirstVectorOverlayLayer(map)).toBe(expected)
  })
})
