import React from 'react'
import { renderHook, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { fetchUserMapLayers, type UserMapLayer } from '@/api/mapLayers'
import { useMapLayers, useMapLayersMerged } from './useMapLayers'

const userId = vi.hoisted(() => ({ current: 'user-1' }))
vi.mock('@/providers/UserProvider', () => ({
  ANONYMOUS_USER_ID: 'anon',
  useCurrentUserId: () => userId.current,
}))

vi.mock('@/api/mapLayers', () => ({
  fetchUserMapLayers: vi.fn(),
  fetchMapLayers: vi.fn().mockResolvedValue({
    layers: [
      {
        id: 1,
        key: 'osm',
        role: 'base',
        name: 'OSM',
        source_kind: 'raster_tiles',
        url_template: 'x',
        default_opacity: 100,
        is_system: true,
        enabled: true,
        sort_order: 1,
        proxy_through_backend: false,
        created_at: '',
        updated_at: '',
      },
      {
        id: 2,
        key: 'offline',
        role: 'base',
        name: 'Offline',
        source_kind: 'protomaps_offline',
        default_opacity: 100,
        is_system: true,
        enabled: true,
        sort_order: 7,
        proxy_through_backend: false,
        requires_capability: 'offline_map',
        created_at: '',
        updated_at: '',
      },
      {
        id: 3,
        key: 'hillshade',
        role: 'overlay',
        name: 'Hillshade',
        source_kind: 'raster_tiles',
        url_template: 'y',
        default_opacity: 80,
        is_system: true,
        enabled: true,
        sort_order: 1,
        proxy_through_backend: false,
        created_at: '',
        updated_at: '',
      },
    ],
    system_visibility: {},
  }),
}))

vi.mock('./useCapabilities', () => ({
  useCapabilities: vi.fn(),
}))

import { useCapabilities } from './useCapabilities'

const wrapper = ({ children }: { children: React.ReactNode }) => {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return <QueryClientProvider client={qc}>{children}</QueryClientProvider>
}

describe('useMapLayers', () => {
  it('filters layers by capability when caps loaded — offline absent when offline_map=false', async () => {
    ;(useCapabilities as ReturnType<typeof vi.fn>).mockReturnValue({
      data: { offline_map: false },
      isLoading: false,
    })
    const { result } = renderHook(() => useMapLayers(), { wrapper })
    await waitFor(() => expect(result.current.isLoading).toBe(false))
    expect(result.current.base.map(l => l.key)).toEqual(['osm'])
    expect(result.current.overlay.map(l => l.key)).toEqual(['hillshade'])
  })

  it('includes offline layer when offline_map=true', async () => {
    ;(useCapabilities as ReturnType<typeof vi.fn>).mockReturnValue({
      data: { offline_map: true },
      isLoading: false,
    })
    const { result } = renderHook(() => useMapLayers(), { wrapper })
    await waitFor(() => expect(result.current.isLoading).toBe(false))
    expect(result.current.base.map(l => l.key)).toContain('offline')
  })

  it('filters configured-but-unavailable feature-state layers', async () => {
    ;(useCapabilities as ReturnType<typeof vi.fn>).mockReturnValue({
      data: {
        features: {
          offline_map: { configured: true, available: false, reason: 'missing_artifacts' },
        },
      },
      isLoading: false,
    })
    const { result } = renderHook(() => useMapLayers(), { wrapper })
    await waitFor(() => expect(result.current.isLoading).toBe(false))
    expect(result.current.base.map(l => l.key)).toEqual(['osm'])
    expect(result.current.disabled.map(d => d.layer.key)).toEqual(['offline'])
  })

  it('filters out capability-gated layers while caps still loading (restrictive default)', async () => {
    ;(useCapabilities as ReturnType<typeof vi.fn>).mockReturnValue({
      data: undefined,
      isLoading: true,
    })
    const { result } = renderHook(() => useMapLayers(), { wrapper })
    // Wait until the map-layers query has resolved (osm + offline + hillshade in raw)
    await waitFor(() => expect(result.current.raw).toHaveLength(3))
    // capabilitiesLoading is still true (mock never resolves caps)
    expect(result.current.capabilitiesLoading).toBe(true)
    // osm has no requires_capability → passes; offline is filtered out because caps=undefined
    expect(result.current.base.map(l => l.key)).toEqual(['osm'])
    expect(result.current.overlay.map(l => l.key)).toEqual(['hillshade'])
  })

  it('raw includes all layers regardless of capability filter', async () => {
    ;(useCapabilities as ReturnType<typeof vi.fn>).mockReturnValue({
      data: { offline_map: false },
      isLoading: false,
    })
    const { result } = renderHook(() => useMapLayers(), { wrapper })
    await waitFor(() => expect(result.current.isLoading).toBe(false))
    expect(result.current.raw).toHaveLength(3)
  })

  it('disabled list contains capability-blocked layers with their missingCapability key', async () => {
    ;(useCapabilities as ReturnType<typeof vi.fn>).mockReturnValue({
      data: { offline_map: false },
      isLoading: false,
    })
    const { result } = renderHook(() => useMapLayers(), { wrapper })
    await waitFor(() => expect(result.current.isLoading).toBe(false))
    expect(result.current.disabled).toHaveLength(1)
    expect(result.current.disabled[0].layer.key).toBe('offline')
    expect(result.current.disabled[0].missingCapability).toBe('offline_map')
  })

  it('disabled list is empty while caps still loading', async () => {
    ;(useCapabilities as ReturnType<typeof vi.fn>).mockReturnValue({
      data: undefined,
      isLoading: true,
    })
    const { result } = renderHook(() => useMapLayers(), { wrapper })
    await waitFor(() => expect(result.current.raw).toHaveLength(3))
    expect(result.current.disabled).toHaveLength(0)
  })
})

describe('useMapLayersMerged', () => {
  const own: UserMapLayer = {
    id: 1,
    name: 'Own',
    role: 'base',
    source_kind: 'raster_tiles',
    url_template: 'https://own.example.test/{z}/{x}/{y}.png',
    default_opacity: 100,
    enabled: true,
    sort_order: 0,
    proxy_through_backend: false,
    created_at: '',
    updated_at: '',
  }

  beforeEach(() => {
    userId.current = 'user-1'
    vi.mocked(fetchUserMapLayers).mockReset()
    ;(useCapabilities as ReturnType<typeof vi.fn>).mockReturnValue({ data: {}, isLoading: false })
  })

  it('lists own maps after those of the instance and keeps the instance overlays apart', async () => {
    vi.mocked(fetchUserMapLayers).mockResolvedValue([
      own,
      { ...own, id: 2, enabled: false },
      { ...own, id: 3, role: 'overlay' },
      { ...own, id: 4, role: 'overlay', source_kind: 'vector_style' },
    ])
    const { result } = renderHook(() => useMapLayersMerged(), { wrapper })
    await waitFor(() => expect(result.current.userLayersLoaded && result.current.isLoaded).toBe(true))
    expect(result.current.base.map(l => l.key)).toEqual(['osm', 'user-base-1'])
    expect(result.current.overlay.map(l => l.key)).toEqual(['hillshade', 'user-overlay-3', 'user-overlay-4'])
  })

  it('offers the instance maps while own maps are still loading', async () => {
    vi.mocked(fetchUserMapLayers).mockReturnValue(new Promise(() => {}))
    const { result } = renderHook(() => useMapLayersMerged(), { wrapper })
    await waitFor(() => expect(result.current.isLoaded).toBe(true))
    expect(result.current.isLoading).toBe(false)
    expect(result.current.userLayersLoading).toBe(true)
    expect(result.current.userLayersLoaded).toBe(false)
    expect(result.current.base.map(l => l.key)).toEqual(['osm'])
  })

  it('stops waiting at the first failure although the request is retried', async () => {
    vi.mocked(fetchUserMapLayers).mockRejectedValue(new Error('unavailable'))
    const client = new QueryClient({ defaultOptions: { queries: { retry: 1, retryDelay: 60_000 } } })
    const { result } = renderHook(() => useMapLayersMerged(), {
      wrapper: ({ children }: { children: React.ReactNode }) => (
        <QueryClientProvider client={client}>{children}</QueryClientProvider>
      ),
    })
    expect(result.current.userLayersLoading).toBe(true)
    await waitFor(() => expect(result.current.userLayersLoading).toBe(false))
    expect(fetchUserMapLayers).toHaveBeenCalledTimes(1)
    expect(result.current.userLayersLoaded).toBe(false)
  })

  it('does not ask for own maps without a user', async () => {
    userId.current = 'anon'
    const { result } = renderHook(() => useMapLayersMerged(), { wrapper })
    await waitFor(() => expect(result.current.isLoaded).toBe(true))
    expect(fetchUserMapLayers).not.toHaveBeenCalled()
    expect(result.current.userLayersLoading).toBe(false)
    expect(result.current.userLayersLoaded).toBe(false)
  })
})
