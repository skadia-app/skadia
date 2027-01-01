import { Point } from 'maplibre-gl'
import { updateCustomMapMarker } from '@/api/customMaps'
import * as sportSettings from '@/lib/globalSportSettings'
import * as settings from '@/api/settings'
import { countingRefreshInvalidation, invalidateAfterCountingEdit } from '@/lib/countingInvalidation'
import { allCounted } from '@/test/activityCounting'
import { testHeatmapLoads } from '@/test/heatmapTiles'
import type { ReactNode } from 'react'
import {
  Color,
  createPropertyExpression,
  latest,
  type StylePropertySpecification,
} from '@maplibre/maplibre-gl-style-spec'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { act, renderHook, waitFor } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import type { MapFilterState, ViewMode } from '@/lib/mapFilterState'
import { addHeatmapLayers, buildHeatmapTileUrl } from '@/lib/mapHeatmap'
import { useFullscreenMapState } from '@/components/mapFullscreen/useFullscreenMap'
import { useFullscreenOverlays } from '@/components/mapFullscreen/useFullscreenOverlays'
import { ModalProvider } from '@/lib/modal'
import type { RouteSuggestion } from '@/api/routes'
import type { MapLayer } from '@/api/mapLayers'
import { useSuggestionLayers } from './useSuggestionLayers'
import { useLayerPanel } from './useLayerPanel'
import type { MapRef } from './mapRef'
import { computeTracksOpacity } from './activityLayers'
import { useActivityLayers } from './useActivityLayers'
import { useMapFilters } from './useMapFilters'
import { useSegmentLayer } from './useSegmentLayer'
import { useCustomMapMarkers } from './useCustomMapMarkers'

vi.mock('@/lib/maplibre', async () => ({
  Point: (await import('maplibre-gl')).Point,
  LngLatBounds: (await import('maplibre-gl')).LngLatBounds,
  Popup: class {
    remove() {}
  },
}))

vi.mock('@/api/customMaps', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/customMaps')>()),
  updateCustomMapMarker: vi.fn(async () => ({})),
  listCustomMapMarkers: vi.fn(async () => [
    { id: 'marker-1', map_id: 'map-1', name: 'Sample', lat: 2, lng: 1, color: null },
  ]),
}))

function expectPaintAtZooms(
  property: 'line-width' | 'line-blur' | 'line-opacity',
  value: unknown,
  stops: readonly (readonly [zoom: number, expected: number])[],
) {
  const parsed = createPropertyExpression(value, property, latest.paint_line[property] as StylePropertySpecification)
  if (parsed.result !== 'success') throw new Error(JSON.stringify(parsed.value))
  expect(parsed.value.kind).toBe('camera')
  for (const [zoom, expected] of stops) {
    expect(parsed.value.evaluate({ zoom }), `${property} at zoom ${zoom}`).toBeCloseTo(expected, 8)
  }
}

function expectZoomPaint(
  property: 'line-width' | 'line-blur' | 'line-opacity',
  value: unknown,
  low: number,
  high: number,
) {
  expectPaintAtZooms(property, value, [
    [6, low],
    [8, low],
    [9.5, (low + high) / 2],
    [11, high],
    [16, high],
  ])
}

const noSportColors = {}

function mapFixture() {
  const client = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity, retry: false } } })
  client.setQueryData(['heatmap-settings'], {
    teleport_filter_map: true,
    teleport_threshold_m: 600,
  })
  client.setQueryData(['terra-incognita'], { rings: [{ type: 'Polygon', coordinates: [] }], area_km2: 0 })
  const layers = new Set<string>()
  const sources = new Map<string, { tiles?: string[] }>()
  const canvas = document.createElement('canvas')
  const map = {
    getLayer: (id: string) => layers.has(id),
    getLayersOrder: () => [...layers],
    addLayer: vi.fn(({ id }: { id: string; paint?: Record<string, unknown>; layout?: unknown }) => layers.add(id)),
    setLayoutProperty: vi.fn(),
    getLayoutProperty: vi.fn(),
    moveLayer: vi.fn(),
    fitBounds: vi.fn(),
    removeLayer: (id: string) => layers.delete(id),
    getStyle: () => ({ layers: [...layers].map(id => ({ id })) }),
    getSource: (id: string) => sources.get(id),
    addSource: vi.fn((id: string, source: { tiles?: string[] }) => sources.set(id, source)),
    removeSource: vi.fn((id: string) => sources.delete(id)),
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
  function linePaint(id: string) {
    return map.addLayer.mock.calls.find(([layer]) => layer.id === id)![0].paint!
  }
  return { client, map, mapRef, layers, sources, wrapper, linePaint }
}

describe('fullscreen heatmap', () => {
  function openFullscreen(cached = false) {
    const { client, map, mapRef, wrapper, layers } = mapFixture()
    if (!cached) client.removeQueries({ queryKey: ['heatmap-settings'] })
    client.setQueryData(['me'], { user_id: 'first' })
    layers.add('track-line')
    const unitOptions = { locale: 'en', units: 'metric' as const }
    const { result } = renderHook(
      () => {
        const state = useFullscreenMapState()
        return useFullscreenOverlays({
          mapState: { ...state, mapRef, styleVersion: 1 },
          resolvedBaseLayer: null,
          baseFlavor: 'light',
          unitOptions,
        })
      },
      { wrapper },
    )
    act(() => result.current.setShowHeatmap(true))
    return { client, userId: 'first', sourceCalls: map.addSource.mock.calls, map, result }
  }

  testHeatmapLoads(openFullscreen)

  it('discards the last page’s tiles even if the refresh completed while the app was closed', () => {
    const key = 'skadia-heatmap-revision-first'
    const pending = Date.now() - 60_000
    localStorage.setItem(key, String(pending))
    try {
      const { map } = openFullscreen(true)
      const loaded = map.getSource('heatmap')!.tiles![0]
      expect(loaded).not.toBe(buildHeatmapTileUrl('first', 600, undefined, pending))
      expect(loaded).not.toBe(buildHeatmapTileUrl('first', 600))
    } finally {
      localStorage.removeItem(key)
    }
  })

  it('replaces cached tiles on a virtual switch and again after the refresh for this account only', () => {
    const { client, map } = openFullscreen(true)
    const url = () => map.getSource('heatmap')!.tiles![0]
    const before = url()
    const original = { counting: allCounted, visibility: 'private' as const, is_virtual: false }
    try {
      act(() => invalidateAfterCountingEdit(client, original, { ...original, is_virtual: true }))
      const changed = url()
      expect(changed).not.toBe(before)
      act(() => countingRefreshInvalidation.now(client))
      const refreshed = url()
      expect(refreshed).not.toBe(changed)
      const other = new QueryClient()
      other.setQueryData(['me'], { user_id: 'second' })
      act(() => countingRefreshInvalidation.now(other))
      expect(url()).toBe(refreshed)
    } finally {
      countingRefreshInvalidation.reset()
      for (const user of ['first', 'second']) localStorage.removeItem(`skadia-heatmap-revision-${user}`)
    }
  })

  it('recolors the heatmap in place beneath the track', () => {
    const { map, result } = openFullscreen(true)
    expect(map.getLayer('heatmap-base')).toBe(true)
    expect(map.addLayer).toHaveBeenCalledWith(expect.objectContaining({ id: 'heatmap-base' }), 'track-line')
    map.addSource.mockClear()
    map.removeSource.mockClear()
    act(() => result.current.handleHeatmapColorChange('#123456'))
    expect(map.setPaintProperty).toHaveBeenCalledWith('heatmap-base', 'line-color', '#123456')
    expect(map.addSource).not.toHaveBeenCalled()
    expect(map.removeSource).not.toHaveBeenCalled()
    localStorage.removeItem('skadia-sport-colors')
  })
})

describe('map page layers', () => {
  function openHeatmap(retry = false) {
    const { client, map, mapRef, wrapper } = mapFixture()
    client.removeQueries({ queryKey: ['heatmap-settings'] })
    if (retry) client.setQueryDefaults(['heatmap-settings'], { retry: 1 })
    const applyOrderRef = { current: vi.fn() }
    const { result } = renderHook(
      () => {
        const { filters } = useMapFilters()
        return useActivityLayers({
          mapRef,
          applyOrderRef,
          filters,
          styleVersion: 1,
          currentUserId: 'first',
          viewMode: 'heatmap',
          highlightedTrackIds: [],
          globalSportColors: noSportColors,
        })
      },
      { wrapper },
    )
    return { client, userId: 'first', sourceCalls: map.addSource.mock.calls, result }
  }

  testHeatmapLoads(openHeatmap)

  it.each(['off', 'terra_incognita'] as const)(
    'loads the map jump limit without adding line tiles in %s',
    async viewMode => {
      const { client, map, mapRef, wrapper } = mapFixture()
      client.removeQueries({ queryKey: ['heatmap-settings'] })
      const get = vi.spyOn(settings, 'getHeatmapSettings').mockResolvedValue({
        teleport_filter_map: true,
        teleport_filter_activity: false,
        teleport_threshold_m: 350,
      })
      try {
        const { result, rerender } = renderHook(
          (searching: boolean) => {
            const { filters } = useMapFilters()
            return useActivityLayers({
              mapRef,
              filters,
              styleVersion: 1,
              currentUserId: 'first',
              viewMode,
              searching,
              highlightedTrackIds: [],
              globalSportColors: noSportColors,
            })
          },
          { wrapper, initialProps: false },
        )
        expect(get).not.toHaveBeenCalled()
        rerender(true)
        expect(result.current.searchSettings.pending).toBe(true)
        await waitFor(() => expect(result.current.teleportThresholdM).toBe(350))
        expect(result.current.searchSettings.pending).toBe(false)
        expect(map.getSource('heatmap')).toBeUndefined()
      } finally {
        get.mockRestore()
      }
    },
  )

  it('waits for the initial retry instead of loading the default tiles first', async () => {
    const get = vi
      .spyOn(settings, 'getHeatmapSettings')
      .mockRejectedValueOnce(new Error('try again'))
      .mockResolvedValueOnce({
        teleport_filter_map: true,
        teleport_filter_activity: false,
        teleport_threshold_m: 300,
      })
    try {
      const { sourceCalls, result } = openHeatmap(true)
      expect(result.current.waitingForTiles).toBe(true)
      await waitFor(() => expect(get).toHaveBeenCalledTimes(2))
      await waitFor(() => expect(sourceCalls).toHaveLength(1))
      expect(sourceCalls[0][1].tiles).toEqual([buildHeatmapTileUrl('first', 300)])
      expect(result.current.waitingForTiles).toBe(false)
    } finally {
      get.mockRestore()
    }
  })

  it('keeps the default address for a disabled, missing or high threshold', () => {
    const { client, map, mapRef, wrapper } = mapFixture()
    const applyOrderRef = { current: vi.fn() }
    const set = (enabled: boolean, meters?: number) =>
      client.setQueryData(['heatmap-settings'], {
        teleport_filter_map: enabled,
        teleport_threshold_m: meters,
      })
    set(false, 300)
    const { rerender } = renderHook(
      () => {
        const { filters } = useMapFilters()
        useActivityLayers({
          mapRef,
          applyOrderRef,
          filters,
          styleVersion: 1,
          currentUserId: 'first',
          viewMode: 'tracks',
          highlightedTrackIds: [],
          globalSportColors: noSportColors,
        })
      },
      { wrapper },
    )
    for (const threshold of [undefined, 2000, 5000]) {
      set(true, threshold)
      rerender()
      expect(map.getSource('heatmap')?.tiles).toEqual([buildHeatmapTileUrl('first')])
    }
    expect(map.addSource).toHaveBeenCalledTimes(1)
  })

  it.each(['heatmap', 'tracks'] as const)('updates %s paint like a fresh style without loading tiles', viewMode => {
    const { map, mapRef, wrapper } = mapFixture()
    const applyOrderRef = { current: vi.fn() }
    const initialProps = {
      styleVersion: 1,
      viewMode,
      opacity: 30,
      color: '#113355',
      bySport: false,
      sport: '#223344',
    }
    const { rerender } = renderHook(
      ({ styleVersion, viewMode, opacity, color, bySport, sport }) => {
        const { filters } = useMapFilters()
        useActivityLayers({
          mapRef,
          applyOrderRef,
          styleVersion,
          currentUserId: 'first',
          viewMode,
          highlightedTrackIds: ['sample'],
          globalSportColors: { running: sport },
          filters: {
            ...filters,
            opacity,
            heatmapColor: color,
            colorConfig: { mode: bySport ? 'per-type' : 'uniform', uniformColor: color },
          },
        })
      },
      { wrapper, initialProps },
    )

    const created = () => Object.fromEntries(map.addLayer.mock.calls.map(([layer]) => [layer.id, { ...layer.paint }]))
    const live = created()
    const changed = { ...initialProps, opacity: 100, color: '#3579ac' }
    rerender({ ...initialProps, opacity: 60 })
    rerender(changed)
    if (viewMode === 'tracks') {
      for (const id of ['heatmap-lines', 'heatmap-track-highlight-line']) {
        expect(map.setPaintProperty).toHaveBeenCalledWith(id, 'line-color', changed.color)
      }
    }
    const final = { ...changed, bySport: true, sport: '#775533' }
    rerender({ ...changed, bySport: true })
    rerender(final)
    expect(map.addSource).toHaveBeenCalledTimes(1)
    expect(map.removeSource).not.toHaveBeenCalled()
    expect(applyOrderRef.current).toHaveBeenCalledTimes(1)
    for (const [id, key, value] of map.setPaintProperty.mock.calls) live[id][key] = value

    if (viewMode === 'tracks') {
      expect(live['heatmap-lines']['line-color']).toContain(final.sport)
      expect(live['heatmap-track-highlight-line']['line-color']).toContain(final.sport)
    }
    map.addLayer.mockClear()
    rerender({ ...final, styleVersion: 2 })
    expect(live).toEqual(created())
    expect(applyOrderRef.current).toHaveBeenCalledTimes(2)
    rerender({ ...final, styleVersion: 2, viewMode: viewMode === 'tracks' ? 'heatmap' : 'tracks', opacity: 30 })
    map.addLayer.mockClear()
    rerender({ ...final, styleVersion: 2 })
    expect(created()).toEqual(live)
  })

  it('keeps the address when the same values are selected in another order', () => {
    const { wrapper } = mapFixture()
    const { result } = renderHook(() => useMapFilters().filters, { wrapper })
    const address = (values: string[]) =>
      buildHeatmapTileUrl('first', 0, {
        ...result.current,
        sportTypes: new Set(values),
        countryCodes: values,
        tagFilters: values.map(id => ({ id, name: id, color: '#123456', state: 'include' })),
        gearFilters: values.map(id => ({ id, name: id, type: 'bike', state: 'exclude' })),
      })
    expect(address(['b', 'c', 'a'])).toBe(address(['a', 'b', 'c']))
    expect(new URL(address(['b', 'a'])).searchParams.get('exclude_gear')).toBe('a,b')
  })

  it('blends all five heatmap layers from the far to the near style', () => {
    const { mapRef, linePaint } = mapFixture()
    addHeatmapLayers(mapRef.current!, buildHeatmapTileUrl('first'), '#123456')
    const expectBlend = (
      property: 'line-width' | 'line-blur' | 'line-opacity',
      value: unknown,
      [far, near]: readonly [number, number],
      lowFactor: number,
    ) =>
      expectPaintAtZooms(property, value, [
        [6, far * lowFactor],
        [8, far * lowFactor],
        [12, far],
        [13, (far + near) / 2],
        [14, near],
        [16, near],
      ])
    for (const [id, width, blur, opacity] of [
      ['heatmap-glow-outer', [13, 16], [6, 8], [0.08, 0.1]],
      ['heatmap-glow-mid', [7, 9], [3, 4], [0.18, 0.15]],
      ['heatmap-base', [3.2, 4], [0, 0], [0.42, 0.28]],
      ['heatmap-bright', [2.4, 2], [0, 0], [0.12, 0.2]],
      ['heatmap-hot', [1.6, 1], [0, 0], [0.1, 0.12]],
    ] as const) {
      const paint = linePaint(id)
      expectBlend('line-width', paint['line-width'], width, 0.75)
      expectBlend('line-blur', paint['line-blur'], blur, 0.75)
      expectBlend('line-opacity', paint['line-opacity'], opacity, 1.3)
    }
  })

  it('keeps more of the heatmap color in the shade when zoomed out', () => {
    const { mapRef, linePaint } = mapFixture()
    addHeatmapLayers(mapRef.current!, buildHeatmapTileUrl('first'), '#6496c8')
    const spec = latest.paint_line['line-color'] as StylePropertySpecification
    for (const [id, far, near] of [
      ['heatmap-glow-outer', '#192632', '#0f171e'],
      ['heatmap-glow-mid', '#37536e', '#233546'],
    ] as const) {
      const parsed = createPropertyExpression(linePaint(id)['line-color'], 'line-color', spec)
      if (parsed.result !== 'success') throw new Error(JSON.stringify(parsed.value))
      for (const [zoom, expected] of [
        [6, far],
        [12, far],
        [14, near],
        [16, near],
      ] as const) {
        expect(String(parsed.value.evaluate({ zoom })), `${id} at zoom ${zoom}`).toBe(String(Color.parse(expected)))
      }
    }
    expect(linePaint('heatmap-base')['line-color']).toBe('#6496c8')
  })

  it('caps track opacity at the low zoom stop before interpolating', () => {
    expectZoomPaint('line-opacity', computeTracksOpacity(100, false).lineOpacity, 1, 1)
    expectZoomPaint('line-opacity', computeTracksOpacity(90, false).lineOpacity, 1, 0.81)
  })

  it.each([
    { percent: 30, normal: 0.09, dimmed: 0.08 },
    { percent: 100, normal: 1, dimmed: 0.22 },
  ])(
    'keeps the same zoom curve on creation and highlight changes at $percent% opacity',
    ({ percent, normal, dimmed }) => {
      const { map, mapRef, wrapper, linePaint } = mapFixture()
      const applyOrderRef = { current: vi.fn() }
      const globalSportColors = {}
      const { rerender } = renderHook(
        ({ styleVersion, highlightedTrackIds }) => {
          const { filters } = useMapFilters()
          useActivityLayers({
            mapRef,
            applyOrderRef,
            globalSportColors,
            styleVersion,
            highlightedTrackIds,
            currentUserId: 'first',
            viewMode: 'tracks',
            filters: { ...filters, opacity: percent },
          })
        },
        { wrapper, initialProps: { styleVersion: 1, highlightedTrackIds: [] as string[] } },
      )

      function checkCreatedLayers(opacity: number) {
        const line = linePaint('heatmap-lines')
        const glow = linePaint('heatmap-tracks-glow')
        expectZoomPaint('line-width', line['line-width'], 1.5, 2)
        expectZoomPaint('line-width', glow['line-width'], 3.75, 5)
        expectZoomPaint('line-blur', glow['line-blur'], 1.5, 2)
        expectZoomPaint('line-opacity', line['line-opacity'], Math.min(1, opacity * 1.3), opacity)
        expectZoomPaint('line-opacity', glow['line-opacity'], opacity * 0.35 * 1.3, opacity * 0.35)
        return [
          ['heatmap-lines', 'line-opacity', line['line-opacity']],
          ['heatmap-tracks-glow', 'line-opacity', glow['line-opacity']],
        ]
      }

      const opacityCalls = () => map.setPaintProperty.mock.calls.filter(([, key]) => key === 'line-opacity')
      const initial = checkCreatedLayers(normal)
      expect(opacityCalls()).toEqual(initial)
      map.setPaintProperty.mockClear()
      rerender({ styleVersion: 1, highlightedTrackIds: ['track'] })
      const dimming = map.setPaintProperty.mock.calls.slice()
      expect(map.addSource).toHaveBeenCalledTimes(1)
      map.setPaintProperty.mockClear()
      map.addLayer.mockClear()
      rerender({ styleVersion: 2, highlightedTrackIds: ['track'] })
      expect(dimming).toEqual(checkCreatedLayers(dimmed))
      expect(opacityCalls()).toEqual(dimming)
      map.setPaintProperty.mockClear()
      rerender({ styleVersion: 2, highlightedTrackIds: [] })
      expect(opacityCalls()).toEqual(initial)
    },
  )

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
    const version = new URL(buildHeatmapTileUrl('first')).searchParams.get('_v')
    expect(version).toBeTruthy()
    expect(new URL(sources.get('heatmap')!.tiles![0]).searchParams.get('_v')).toBe(version)
    expect(sources.get('heatmap')).toMatchObject({ maxzoom: 16 })

    rerender({ ...active, viewMode: 'heatmap', currentUserId: 'second' })
    expect(map.addSource).toHaveBeenCalledTimes(2)
    expect(layers.has('heatmap-lines')).toBe(false)
    expect(layers.has('heatmap-base')).toBe(true)
    expect(sources.get('heatmap')).toMatchObject({ maxzoom: 16 })
    const url = new URL(sources.get('heatmap')!.tiles![0])
    expect(url.searchParams.has('sample_interval_m')).toBe(false)
    expect(url.origin).toBe(window.location.origin)
    expect(Object.fromEntries(url.searchParams)).toMatchObject({
      user_id: 'second',
      sport_type: 'run',
      date_from: selected.dateFrom,
      date_to: selected.dateTo,
      teleport_threshold_m: '600',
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
    const uniform = { mode: 'uniform' as const, uniformColor: '#123456' }
    const globalSportColors = {}
    const initialProps = { highlightedTrackIds: [] as string[], colorConfig: uniform, dateFrom: '' }
    const { rerender } = renderHook(
      ({ highlightedTrackIds, colorConfig, dateFrom }: typeof initialProps) => {
        const { filters } = useMapFilters()
        useActivityLayers({
          mapRef,
          applyOrderRef,
          styleVersion: 1,
          currentUserId: 'first',
          viewMode: 'tracks',
          highlightedTrackIds,
          filters: { ...filters, colorConfig, dateFrom },
          globalSportColors,
        })
      },
      { wrapper, initialProps },
    )
    expect(layers.has('heatmap-track-highlight-line')).toBe(true)
    for (const id of ['heatmap-track-highlight-halo', 'heatmap-track-highlight-line']) {
      const [spec] = map.addLayer.mock.calls.find(([layer]) => layer.id === id)!
      expect(spec).not.toHaveProperty('filter')
      expect(JSON.stringify(spec.paint)).toContain('["feature-state","highlighted"]')
    }
    // One shared (default) layout keeps all tracks layers in one bucket per tile.
    expect(map.addLayer.mock.calls.map(([layer]) => layer.layout)).toEqual([undefined, undefined, undefined, undefined])

    const target = { source: 'heatmap', sourceLayer: 'heatmap_lines' }
    rerender({ ...initialProps, highlightedTrackIds: ['one', 'two'] })
    map.setFeatureState.mockClear()
    rerender({ ...initialProps, highlightedTrackIds: ['two', 'three'] })
    // Only the difference: clearing the whole layer and setting again would keep ids set earlier in the same frame.
    expect(map.removeFeatureState.mock.calls).toEqual([[{ ...target, id: 'one' }]])
    expect(map.setFeatureState.mock.calls).toEqual([[{ ...target, id: 'three' }, { highlighted: true }]])

    map.setFeatureState.mockClear()
    const recolored = {
      ...initialProps,
      highlightedTrackIds: ['two', 'three'],
      colorConfig: { ...uniform, uniformColor: '#654321' },
    }
    rerender(recolored)
    expect(map.addSource).toHaveBeenCalledTimes(1)
    expect(map.setFeatureState).not.toHaveBeenCalled()
    rerender({ ...recolored, dateFrom: '2025-03-01' })
    expect(map.addSource).toHaveBeenCalledTimes(2)
    expect(map.setFeatureState.mock.calls).toEqual([
      [{ ...target, id: 'two' }, { highlighted: true }],
      [{ ...target, id: 'three' }, { highlighted: true }],
    ])
    expect(map.setFilter).not.toHaveBeenCalled()
  })

  it('recolors segment markers without replacing their sources or hover handlers', () => {
    const { mapRef, map, client, wrapper } = mapFixture()
    const segments = [{ id: 'sample', sport_group: 'bike', segment_type_meta: { start_lat: 2, start_lng: 1 } }]
    for (const bbox of ['', '1.000000,2.000000,3.000000,4.000000']) {
      client.setQueryData(['map-segments', bbox], { segments })
    }
    const palette = vi.spyOn(sportSettings, 'useSportColor').mockReturnValue((_, fallback) => fallback ?? '')
    try {
      const { rerender } = renderHook((interactive: boolean) => useSegmentLayer(mapRef, 1, true, interactive), {
        wrapper,
        initialProps: true,
      })
      map.addSource.mockClear()
      map.on.mockClear()
      map.setPaintProperty.mockClear()
      palette.mockReturnValue((sport, fallback) => (sport.sport_type === 'cycling' ? '#123456' : (fallback ?? '')))
      rerender(true)
      expect(map.setPaintProperty).toHaveBeenCalledWith(
        'segments-lines',
        'circle-color',
        expect.arrayContaining(['#123456']),
      )
      expect(map.addSource).not.toHaveBeenCalled()
      expect(map.on).not.toHaveBeenCalled()
      rerender(false)
      expect(map.off).toHaveBeenCalledWith('mouseenter', 'segments-lines', expect.any(Function))
      rerender(true)
      expect(map.on).toHaveBeenCalledWith('mouseenter', 'segments-lines', expect.any(Function))
      expect(map.addSource).not.toHaveBeenCalled()
    } finally {
      palette.mockRestore()
    }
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

  it('saves a custom marker once after a primary drag, never on a context click, jitter or cancellation', () => {
    const { mapRef, map, client, wrapper } = mapFixture()
    client.setQueryData(['custom-maps'], [{ id: 'm', is_visible: true }])
    client.setQueryData(['all-custom-map-markers', 'm'], [{ id: 'a', map_id: 'm', lng: 1, lat: 2 }])
    const setData = vi.fn()
    Object.assign(map, {
      getCanvasContainer: map.getCanvas,
      getSource: () => ({ setData }),
      queryRenderedFeatures: () => [{ properties: { id: 'a' } }],
      project: ([x, y]: number[]) => new Point(x, y),
      unproject: ({ x, y }: Point) => ({ lng: x, lat: y }),
    })
    const { unmount, rerender } = renderHook((enabled: boolean) => useCustomMapMarkers(mapRef, 1, true, enabled), {
      wrapper,
      initialProps: true,
    })
    const down = (button: number, target: HTMLElement = map.getCanvas()) => {
      const detached = new Set(map.off.mock.calls.map(([, handler]) => handler))
      const event = { originalEvent: { button, target }, point: new Point(2, 2), preventDefault: vi.fn() }
      for (const [name, handler] of map.on.mock.calls)
        if (name === 'mousedown' && !detached.has(handler)) handler(event)
    }
    const move = (x: number) =>
      window.dispatchEvent(new MouseEvent('mousemove', { buttons: 1, clientX: x, clientY: 2 }))
    const up = () => window.dispatchEvent(new MouseEvent('mouseup'))
    down(0, document.createElement('div'))
    move(10)
    up()
    expect(updateCustomMapMarker).not.toHaveBeenCalled()
    down(0)
    move(10)
    rerender(false)
    up()
    expect(updateCustomMapMarker).not.toHaveBeenCalled()
    rerender(true)
    down(2)
    move(10)
    up()
    down(0)
    move(6)
    up()
    down(0)
    move(7)
    window.dispatchEvent(new Event('blur'))
    up()
    expect(setData.mock.lastCall?.[0].features[0].geometry.coordinates).toEqual([1, 2])
    expect(updateCustomMapMarker).not.toHaveBeenCalled()
    down(0)
    move(7)
    up()
    up()
    expect(updateCustomMapMarker).toHaveBeenCalledExactlyOnceWith('m', 'a', { lng: 6, lat: 2 })
    unmount()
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
    const initialProps: { version: number; routes: RouteSuggestion[] | null; paused?: boolean } = {
      version: 1,
      routes: suggestions,
    }
    const { result, rerender, unmount } = renderHook(
      ({ version, routes, paused }) => useSuggestionLayers(mapRef, routes, version, paused),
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
    const pending = [...suggestions]
    rerender({ version: 0, routes: pending })
    rerender({ version: 0, routes: pending, paused: true })
    rerender({ version: 3, routes: pending, paused: true })
    expect(map.off.mock.calls).toHaveLength(map.on.mock.calls.length)
    expect(layers.has('suggestion-layer-0')).toBe(true)
    rerender({ version: 3, routes: pending })
    expect(map.fitBounds).toHaveBeenCalledTimes(2)
    unmount()
    expect(map.off.mock.calls).toHaveLength(map.on.mock.calls.length)
    expect(sources.size).toBe(0)
  })
})
