import type { ReactNode } from 'react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { act, renderHook, waitFor } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import type { MapFilterState, ViewMode } from '@/lib/mapFilterState'
import { ModalProvider } from '@/lib/modal'
import type { RouteSuggestion } from '@/api/routes'
import type { MapLayer } from '@/api/mapLayers'
import { useSuggestionLayers } from './useSuggestionLayers'
import { useLayerPanel } from './useLayerPanel'
import type { MapRef } from './mapRef'
import { useActivityLayers } from './useActivityLayers'
import { useMapFilters } from './useMapFilters'
import { useSegmentLayer } from './useSegmentLayer'
import { useCustomMapMarkers } from './useCustomMapMarkers'

vi.mock('@/lib/maplibre', async () => ({
  LngLatBounds: (await import('maplibre-gl')).LngLatBounds,
  Popup: class {
    remove() {}
  },
}))

vi.mock('@/api/customMaps', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/customMaps')>()),
  listCustomMapMarkers: vi.fn(async () => [
    { id: 'marker-1', map_id: 'map-1', name: 'Sample', lat: 2, lng: 1, color: null },
  ]),
}))

function mapFixture() {
  const client = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity, retry: false } } })
  client.setQueryData(['heatmap-settings'], {
    teleport_filter_map: true,
    teleport_threshold_m: 600,
    sampling_interval_m: 30,
  })
  client.setQueryData(['terra-incognita'], { rings: [{ type: 'Polygon', coordinates: [] }], area_km2: 0 })
  const layers = new Set<string>()
  const sources = new Map<string, { tiles?: string[] }>()
  const canvas = document.createElement('canvas')
  const map = {
    getLayer: (id: string) => layers.has(id),
    getLayersOrder: () => [...layers],
    addLayer: vi.fn(({ id }: { id: string }) => layers.add(id)),
    setLayoutProperty: vi.fn(),
    getLayoutProperty: vi.fn(),
    moveLayer: vi.fn(),
    fitBounds: vi.fn(),
    removeLayer: (id: string) => layers.delete(id),
    getStyle: () => ({ layers: [...layers].map(id => ({ id })) }),
    getSource: (id: string) => sources.get(id),
    addSource: vi.fn((id: string, source: { tiles?: string[] }) => sources.set(id, source)),
    removeSource: (id: string) => sources.delete(id),
    setPaintProperty: vi.fn(),
    setFilter: vi.fn(),
    setFeatureState: vi.fn(),
    removeFeatureState: vi.fn(),
    getCanvas: () => canvas,
    getCenter: () => ({ lng: 2, lat: 3 }),
    getZoom: () => 9,
    getBounds: () => ({ getWest: () => 1, getSouth: () => 2, getEast: () => 3, getNorth: () => 4 }),
    on: vi.fn(),
    off: vi.fn(),
  }
  const mapRef = { current: map } as unknown as MapRef
  function wrapper({ children }: { children: ReactNode }) {
    return (
      <QueryClientProvider client={client}>
        <MemoryRouter>
          <ModalProvider>{children}</ModalProvider>
        </MemoryRouter>
      </QueryClientProvider>
    )
  }
  return { client, map, mapRef, layers, sources, wrapper }
}

describe('map page layers', () => {
  it('waits for the style and user, carries filters to the next mode and avoids tile reloads on highlight', () => {
    const { map, mapRef, layers, sources, wrapper } = mapFixture()
    const applyOrderRef = { current: vi.fn() }
    const globalSportColors = {}
    const selected: Partial<MapFilterState> = {
      sportTypes: new Set(['run']),
      dateFrom: '2025-01-02',
      dateTo: '2025-02-01',
      tagFilters: [{ id: 'one', name: 'A', state: 'include', color: '#ffffff' }],
      gearFilters: [{ id: 'two', name: 'B', state: 'exclude', type: 'shoe' }],
      countryCodes: ['DE', 'FR'],
      isCommute: false,
      isElectric: true,
    }
    const initialProps = {
      styleVersion: 0,
      currentUserId: '',
      viewMode: 'tracks' as ViewMode,
      highlightedTrackIds: [] as string[],
      selection: selected,
    }
    const { rerender } = renderHook(
      ({ selection, ...props }: typeof initialProps) => {
        const { filters } = useMapFilters()
        useActivityLayers({ ...props, filters: { ...filters, ...selection }, mapRef, applyOrderRef, globalSportColors })
      },
      { wrapper, initialProps },
    )
    rerender({ ...initialProps, currentUserId: 'first' })
    rerender({ ...initialProps, styleVersion: 1, viewMode: 'heatmap' })
    expect(map.addSource).not.toHaveBeenCalled()

    const active = { ...initialProps, styleVersion: 1, currentUserId: 'first' }
    rerender(active)
    expect(layers.has('heatmap-lines')).toBe(true)
    rerender({
      ...active,
      highlightedTrackIds: ['track', 'other'],
      selection: { ...selected, showLocationTags: false },
    })
    // Feature state only: a filter or data-driven paint change would parse every loaded tile again.
    const target = { source: 'heatmap', sourceLayer: 'heatmap_lines' }
    expect(map.addSource).toHaveBeenCalledWith(
      'heatmap',
      expect.objectContaining({ promoteId: { heatmap_lines: 'activity_id' } }),
    )
    expect(map.setFeatureState.mock.calls).toEqual([
      [{ ...target, id: 'track' }, { highlighted: true }],
      [{ ...target, id: 'other' }, { highlighted: true }],
    ])
    expect(map.addSource).toHaveBeenCalledTimes(1)
    expect(map.setFilter).not.toHaveBeenCalled()
    expect(map.setPaintProperty.mock.calls.slice(-2)).toEqual([
      ['heatmap-lines', 'line-opacity', expect.any(Number)],
      ['heatmap-tracks-glow', 'line-opacity', expect.any(Number)],
    ])
    expect(map.setPaintProperty.mock.calls.every(([, , value]) => typeof value === 'number')).toBe(true)

    rerender({ ...active, viewMode: 'heatmap', currentUserId: 'second' })
    expect(map.addSource).toHaveBeenCalledTimes(2)
    expect(layers.has('heatmap-lines')).toBe(false)
    expect(layers.has('heatmap-base')).toBe(true)
    const url = new URL(sources.get('heatmap')!.tiles![0])
    expect(url.origin).toBe(window.location.origin)
    expect(Object.fromEntries(url.searchParams)).toMatchObject({
      user_id: 'second',
      sport_type: 'run',
      date_from: selected.dateFrom,
      date_to: selected.dateTo,
      teleport_threshold_m: '600',
      sample_interval_m: '30',
      include_tags: 'one',
      exclude_gear: 'two',
      country_codes: 'DE,FR',
      is_commute: 'false',
      is_electric: 'true',
    })
    rerender({ ...active, selection: { sportTypes: new Set() } })
    expect(sources.size).toBe(0)
    rerender({ ...active, viewMode: 'terra_incognita' })
    expect(layers.has('terra-fog-ring-0')).toBe(true)
    rerender({ ...active, viewMode: 'off' })
    expect(layers.size).toBe(0)
    expect(sources.size).toBe(0)
    rerender(active)
    sources.clear()
    layers.clear()
    rerender({ ...active, styleVersion: 2 })
    expect(layers.has('heatmap-lines')).toBe(true)
  })

  it('switches the highlight by feature state only and keeps it on a rebuilt source', () => {
    const { map, mapRef, layers, wrapper } = mapFixture()
    const applyOrderRef = { current: vi.fn() }
    const uniform = { mode: 'uniform' as const, uniformColor: '#123456', colors: {} }
    const globalSportColors = {}
    const initialProps = { highlightedTrackIds: [] as string[], colorConfig: uniform }
    const { rerender } = renderHook(
      ({ highlightedTrackIds, colorConfig }: typeof initialProps) => {
        const { filters } = useMapFilters()
        useActivityLayers({
          mapRef,
          applyOrderRef,
          styleVersion: 1,
          currentUserId: 'first',
          viewMode: 'tracks',
          highlightedTrackIds,
          filters: { ...filters, colorConfig },
          globalSportColors,
        })
      },
      { wrapper, initialProps },
    )
    expect(layers.has('heatmap-track-highlight-line')).toBe(true)
    for (const id of ['heatmap-track-highlight-halo', 'heatmap-track-highlight-line']) {
      const [spec] = map.addLayer.mock.calls.find(([layer]) => layer.id === id)!
      expect(spec).not.toHaveProperty('filter')
      expect(JSON.stringify((spec as { paint?: unknown }).paint)).toContain('["feature-state","highlighted"]')
    }
    // One shared (default) layout keeps all tracks layers in one bucket per tile.
    expect(map.addLayer.mock.calls.map(([layer]) => (layer as { layout?: unknown }).layout)).toEqual([
      undefined,
      undefined,
      undefined,
      undefined,
    ])

    const target = { source: 'heatmap', sourceLayer: 'heatmap_lines' }
    rerender({ ...initialProps, highlightedTrackIds: ['one', 'two'] })
    map.setFeatureState.mockClear()
    rerender({ ...initialProps, highlightedTrackIds: ['two', 'three'] })
    // Only the difference: clearing the whole layer and setting again would keep ids set earlier in the same frame.
    expect(map.removeFeatureState.mock.calls).toEqual([[{ ...target, id: 'one' }]])
    expect(map.setFeatureState.mock.calls).toEqual([[{ ...target, id: 'three' }, { highlighted: true }]])

    map.setFeatureState.mockClear()
    rerender({ highlightedTrackIds: ['two', 'three'], colorConfig: { ...uniform, uniformColor: '#654321' } })
    expect(map.addSource).toHaveBeenCalledTimes(2)
    expect(map.setFeatureState.mock.calls).toEqual([
      [{ ...target, id: 'two' }, { highlighted: true }],
      [{ ...target, id: 'three' }, { highlighted: true }],
    ])
    expect(map.setFilter).not.toHaveBeenCalled()
  })

  it('detaches segment and custom marker handlers on toggles, style changes and unmount', () => {
    const { mapRef, map, client, wrapper } = mapFixture()
    const segments = [{ id: 'segment', name: 'Sample', segment_type_meta: { start_lat: 2, start_lng: 1 } }]
    for (const bbox of ['', '1.000000,2.000000,3.000000,4.000000']) {
      client.setQueryData(['map-segments', bbox], { segments })
    }
    client.setQueryData(['custom-maps'], [])
    const { rerender, unmount } = renderHook(
      ({ visible, version }) => {
        useCustomMapMarkers(mapRef, version, visible)
        useSegmentLayer(mapRef, version, visible)
      },
      { wrapper, initialProps: { visible: true, version: 1 } },
    )
    function hover(layer: string) {
      const enter = [...map.on.mock.calls].reverse().find(([event, id]) => event === 'mouseenter' && id === layer)
      expect(enter).toBeDefined()
      enter![2]({})
    }
    const { style } = map.getCanvas()
    hover('segments-lines')
    expect(style.cursor).toBe('pointer')
    rerender({ visible: false, version: 1 })
    expect(style.cursor).toBe('')
    expect(map.off.mock.calls).toHaveLength(map.on.mock.calls.length)
    rerender({ visible: true, version: 1 })
    hover('custom-markers-circles')
    expect(style.cursor).toBe('grab')
    rerender({ visible: true, version: 2 })
    expect(style.cursor).toBe('')
    hover('segments-lines')
    style.cursor = 'crosshair'
    unmount()
    expect(style.cursor).toBe('crosshair')
    expect(map.off.mock.calls).toHaveLength(map.on.mock.calls.length)
    for (const args of map.on.mock.calls) expect(map.off).toHaveBeenCalledWith(...args)
  })

  it('draws a marker without its own color in the current map color', async () => {
    const { mapRef, map, client, wrapper } = mapFixture()
    const customMap = { id: 'map-1', color: '#2244FF', is_visible: true }
    client.setQueryData(['custom-maps'], [customMap])
    renderHook(() => useCustomMapMarkers(mapRef, 1, true), { wrapper })
    const drawn = () => JSON.stringify(map.addSource.mock.calls.at(-1))
    await waitFor(() => expect(drawn()).toContain('"color":"#2244FF"'))

    act(() => {
      client.setQueryData(['custom-maps'], [{ ...customMap, color: '#00AA00' }])
    })
    await waitFor(() => expect(drawn()).toContain('"color":"#00AA00"'))
  })

  it('restores rasters of the user and the installation with the selected visibility and opacity after a style change', () => {
    const { mapRef, map, client, layers, sources, wrapper } = mapFixture()
    // Created by an administrator, with a key like the one of the user's overlay.
    const instance: MapLayer = {
      id: 1,
      key: 'user-overlay-2',
      role: 'overlay',
      name: 'Relief',
      source_kind: 'raster_tiles',
      url_template: '/tiles/{z}/{x}/{y}',
      default_opacity: 80,
      scope: 'instance',
      is_system: false,
      enabled: true,
      sort_order: 0,
      proxy_through_backend: false,
      created_at: '',
      updated_at: '',
    }
    const catalog = [instance]
    client.setQueryData(['capabilities'], {})
    client.setQueryData(['map-layers'], { layers: catalog, system_visibility: {} })
    client.setQueryData(['user-map-layers', 'anon'], [{ ...instance, id: 2, name: 'Mine' }])
    const { result, rerender } = renderHook(version => useLayerPanel(mapRef, version), {
      wrapper,
      initialProps: 1,
    })
    act(() => {
      result.current.panel.onToggleSystemOverlay('user-overlay-2', true)
      result.current.panel.onSetSystemOverlayOpacity('user-overlay-2', 25)
    })
    expect(map.addSource).toHaveBeenCalledTimes(2)
    expect(result.current.panel.systemOverlays.map(layer => layer.name)).toEqual(['Relief'])
    expect(result.current.panel.userOverlays.map(layer => layer.name)).toEqual(['Mine'])
    layers.clear()
    sources.clear()
    rerender(2)
    expect(layers.has('user-user-overlay-2')).toBe(true)
    expect(map.addLayer).toHaveBeenCalledWith(
      expect.objectContaining({
        id: 'instance-user-overlay-2',
        layout: { visibility: 'visible' },
        paint: { 'raster-opacity': 0.25 },
      }),
      undefined,
    )
    act(() => result.current.panel.onToggleSystemOverlay('user-overlay-2', false))
    layers.clear()
    sources.clear()
    rerender(3)
    expect(map.addLayer).toHaveBeenCalledWith(
      expect.objectContaining({
        id: 'instance-user-overlay-2',
        layout: { visibility: 'none' },
        paint: { 'raster-opacity': 0.25 },
      }),
      undefined,
    )
    expect(map.addSource).toHaveBeenCalledTimes(6)
  })

  it('keeps the stored place of an own overlay until the own layers are loaded', async () => {
    const { mapRef, client, wrapper } = mapFixture()
    const stored = (id: number) => ({ key: `user-${id}`, zone: 'above', maplibreIds: [`user-user-overlay-${id}`] })
    localStorage.setItem('skadia-layer-order', JSON.stringify([stored(2), stored(3)]))
    client.setQueryData(['capabilities'], {})
    client.setQueryData(['map-layers'], { layers: [], system_visibility: {} })
    // Public pages load no own layers; the test provides them later.
    const { result } = renderHook(() => useLayerPanel(mapRef, 1), { wrapper })
    const ownEntries = () => result.current.panel.layerEntries.filter(entry => entry.key.startsWith('user-'))
    expect(ownEntries()).toEqual([stored(2), stored(3)])
    act(() => {
      client.setQueryData(
        ['user-map-layers', 'anon'],
        [
          {
            id: 2,
            name: 'Mine',
            role: 'overlay',
            source_kind: 'raster_tiles',
            url_template: 'https://tiles.example.org/{z}/{x}/{y}.png',
            default_opacity: 100,
            enabled: true,
            sort_order: 0,
          },
        ],
      )
    })
    await waitFor(() => expect(ownEntries()).toEqual([stored(2)]))
  })

  it('restores suggested routes and their highlight without resetting the camera on a style change', () => {
    const { mapRef, map, layers, sources, wrapper } = mapFixture()
    const suggestions = [
      {
        geojson: {
          features: [
            {
              geometry: {
                coordinates: [
                  [1, 2],
                  [3, 4],
                ],
              },
            },
          ],
        },
      },
    ] as RouteSuggestion[]
    const initialProps: { version: number; routes: RouteSuggestion[] | null } = { version: 1, routes: suggestions }
    const { result, rerender, unmount } = renderHook(
      ({ version, routes }) => useSuggestionLayers(mapRef, routes, version),
      { wrapper, initialProps },
    )
    expect(map.fitBounds).toHaveBeenCalledTimes(1)
    act(() => result.current.setHoveredSuggestion(0))
    map.setPaintProperty.mockClear()
    sources.clear()
    layers.clear()
    rerender({ version: 2, routes: suggestions })
    expect(layers.has('suggestion-layer-0')).toBe(true)
    expect(map.setPaintProperty).toHaveBeenCalledWith('suggestion-layer-0', 'line-width', 6)
    expect(map.fitBounds).toHaveBeenCalledTimes(1)
    rerender({ version: 2, routes: null })
    expect(sources.size).toBe(0)
    rerender({ version: 2, routes: [...suggestions] })
    expect(result.current.hoveredSuggestion).toBeNull()
    expect(map.setPaintProperty).toHaveBeenLastCalledWith('suggestion-layer-0', 'line-width', 4)
    expect(map.fitBounds).toHaveBeenCalledTimes(2)
    unmount()
    expect(map.off.mock.calls).toHaveLength(map.on.mock.calls.length)
    expect(sources.size).toBe(0)
  })
})
