import type { ReactNode } from 'react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { renderHook } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import type { MapFilterState, ViewMode } from '@/lib/mapFilterState'
import { ModalProvider } from '@/lib/modal'
import type { MapRef } from './mapRef'
import { useActivityLayers } from './useActivityLayers'
import { useMapFilters } from './useMapFilters'

vi.mock('@/lib/maplibre', () => ({
  Popup: class {
    remove() {}
  },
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
    addLayer: ({ id }: { id: string }) => layers.add(id),
    removeLayer: (id: string) => layers.delete(id),
    getStyle: () => ({ layers: [...layers].map(id => ({ id })) }),
    getSource: (id: string) => sources.get(id),
    addSource: vi.fn((id: string, source: { tiles?: string[] }) => sources.set(id, source)),
    removeSource: (id: string) => sources.delete(id),
    setPaintProperty: vi.fn(),
    setFilter: vi.fn(),
    getCanvas: () => canvas,
    getBounds: () => ({ getWest: () => 1, getSouth: () => 2, getEast: () => 3, getNorth: () => 4 }),
    on: vi.fn(),
    off: vi.fn(),
  }
  const mapRef = { current: map } as unknown as MapRef
  function wrapper({ children }: { children: ReactNode }) {
    return (
      <QueryClientProvider client={client}>
        <ModalProvider>{children}</ModalProvider>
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
      highlightedActivityId: null as string | null,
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
    rerender({ ...active, highlightedActivityId: 'track', selection: { ...selected, showLocationTags: false } })
    expect(map.setFilter).toHaveBeenCalledWith('heatmap-track-highlight-line', ['==', ['get', 'activity_id'], 'track'])
    expect(map.addSource).toHaveBeenCalledTimes(1)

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
})
