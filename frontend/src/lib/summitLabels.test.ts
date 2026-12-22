import {
  createPropertyExpression,
  featureFilter,
  latest,
  type StylePropertySpecification,
} from '@maplibre/maplibre-gl-style-spec'
import type { StyleSpecification } from 'maplibre-gl'
import { describe, expect, it, vi } from 'vitest'
import { buildLayerStyle } from './mapStyles'
import type { MapLayer, MapLayerSourceKind } from '@/api/mapLayers'
import {
  applyOfflinePeakVisibility,
  applySummitLabelStyle,
  offlinePoisFilters,
  SUMMIT_UNVISITED_MIN_ZOOM,
  shouldHideOfflinePeaks,
  shouldLabelSummit,
  summitLabelColors,
  summitLabelMode,
  summitTextField,
  type SummitLabelBase,
} from './summitLabels'

const metricDe = { units: 'metric' as const, locale: 'de-DE' }

function evaluateTextField(expr: unknown, zoom: number, properties: Record<string, unknown>): string {
  const spec = (latest as unknown as Record<string, Record<string, StylePropertySpecification>>).layout_symbol[
    'text-field'
  ]
  const parsed = createPropertyExpression(expr, 'text-field', spec)
  if (parsed.result !== 'success') throw new Error(JSON.stringify(parsed.value))
  // The evaluation context types are internal to the style spec.
  const evaluator = parsed.value as unknown as {
    evaluate: (globals: { zoom: number }, feature: { type: 'Point'; properties: Record<string, unknown> }) => unknown
  }
  const value = evaluator.evaluate({ zoom }, { type: 'Point', properties })
  return String(value)
}

function base(source_kind: MapLayerSourceKind, labels_peaks?: boolean, key = 'x', is_system = true): SummitLabelBase {
  return { source_kind, labels_peaks, key, is_system }
}

const peak = { name: 'Synthetic Peak', ele: 2345.4, kind: 'summit' }

describe('summit label rule matrix', () => {
  type Overlay = 'none' | 'all' | 'onlyVisited'
  const bases: Array<[string, SummitLabelBase]> = [
    ['raster labels_peaks', base('raster_tiles', true)],
    ['raster without labels', base('raster_tiles', false)],
    ['raster labels_peaks missing', base('raster_tiles')],
    ['vector labels_peaks', base('vector_style', true)],
    ['vector without labels', base('vector_style', false)],
    ['offline', base('protomaps_offline', false)],
    ['offline labels_peaks set', base('protomaps_offline', true)],
  ]
  const overlays: Overlay[] = ['none', 'all', 'onlyVisited']

  function expected(b: SummitLabelBase, overlay: Overlay, visited: boolean, zoom: number): boolean {
    if (visited && zoom < 12) return true // rule 2, every base map
    if (b.source_kind === 'protomaps_offline') return overlay === 'all' // rule 3
    return b.labels_peaks !== true // rule 1
  }

  for (const [label, b] of bases) {
    for (const overlay of overlays) {
      for (const visited of [false, true]) {
        for (const zoom of [7, 11.9, 12, 14]) {
          it(`${label}, overlay ${overlay}, ${visited ? 'visited' : 'unvisited'}, z${zoom}`, () => {
            const hide = shouldHideOfflinePeaks(b, {
              overlayVisible: overlay !== 'none',
              onlyVisited: overlay === 'onlyVisited',
            })
            const mode = summitLabelMode(b, hide)
            const want = expected(b, overlay, visited, zoom)
            expect(shouldLabelSummit(mode, visited, zoom)).toBe(want)
            const text = evaluateTextField(summitTextField(mode, metricDe), zoom, { ...peak, visited })
            expect(text !== '').toBe(want)
          })
        }
      }
    }
  }

  // Hand-written rows of the spec table, independent of expected() above.
  const literalRows: Array<[string, SummitLabelBase, Overlay, boolean, number, boolean]> = [
    ['raster labels_peaks, unvisited, z13', base('raster_tiles', true), 'all', false, 13, false],
    ['raster labels_peaks, visited, z10', base('raster_tiles', true), 'all', true, 10, true],
    ['raster labels_peaks, visited, z12', base('raster_tiles', true), 'all', true, 12, false],
    ['raster without labels, unvisited, z13', base('raster_tiles', false), 'none', false, 13, true],
    ['vector labels_peaks, unvisited, z14', base('vector_style', true), 'onlyVisited', false, 14, false],
    ['offline, overlay all, unvisited, z13', base('protomaps_offline', false), 'all', false, 13, true],
    ['offline, only visited, visited, z13', base('protomaps_offline', false), 'onlyVisited', true, 13, false],
    ['offline, overlay off, visited, z9', base('protomaps_offline', false), 'none', true, 9, true],
    ['offline, overlay off, unvisited, z14', base('protomaps_offline', false), 'none', false, 14, false],
  ]
  for (const [label, b, overlay, visited, zoom, want] of literalRows) {
    it(`literal row: ${label} → ${want ? 'label' : 'no label'}`, () => {
      const hide = shouldHideOfflinePeaks(b, {
        overlayVisible: overlay !== 'none',
        onlyVisited: overlay === 'onlyVisited',
      })
      const mode = summitLabelMode(b, hide)
      expect(shouldLabelSummit(mode, visited, zoom)).toBe(want)
      const text = evaluateTextField(summitTextField(mode, metricDe), zoom, { ...peak, visited })
      expect(text !== '').toBe(want)
    })
  }

  it('labels only visited summits at low zoom while the base is unresolved', () => {
    const mode = summitLabelMode(null, false)
    expect(shouldLabelSummit(mode, true, 9)).toBe(true)
    expect(shouldLabelSummit(mode, false, 9)).toBe(false)
    expect(shouldLabelSummit(mode, true, 13)).toBe(false)
  })

  it('hides offline peaks only on the offline base with the overlay showing all summits', () => {
    const offline = base('protomaps_offline')
    expect(shouldHideOfflinePeaks(offline, { overlayVisible: true, onlyVisited: false })).toBe(true)
    expect(shouldHideOfflinePeaks(offline, { overlayVisible: true, onlyVisited: true })).toBe(false)
    expect(shouldHideOfflinePeaks(offline, { overlayVisible: false, onlyVisited: false })).toBe(false)
    expect(shouldHideOfflinePeaks(base('raster_tiles'), { overlayVisible: true, onlyVisited: false })).toBe(false)
    expect(shouldHideOfflinePeaks(null, { overlayVisible: true, onlyVisited: false })).toBe(false)
  })
})

describe('summit label layout', () => {
  it('writes the elevation in metres with locale grouping on a second line', () => {
    expect(evaluateTextField(summitTextField('all', metricDe), 13, peak)).toBe('Synthetic Peak\n2.345 m')
    expect(
      evaluateTextField(summitTextField('all', { units: 'metric', locale: 'en-US' }), 13, { ...peak, ele: 4807.8 }),
    ).toBe('Synthetic Peak\n4,808 m')
  })

  it('converts to feet for imperial units', () => {
    expect(evaluateTextField(summitTextField('all', { units: 'imperial', locale: 'en-US' }), 13, peak)).toBe(
      'Synthetic Peak\n7,695 ft',
    )
    expect(evaluateTextField(summitTextField('all', { units: 'imperial', locale: 'de-DE' }), 13, peak)).toBe(
      'Synthetic Peak\n7.695 ft',
    )
  })

  it('leaves out the elevation line when the elevation is unknown', () => {
    expect(evaluateTextField(summitTextField('all', metricDe), 13, { name: 'Synthetic Pass', ele: null })).toBe(
      'Synthetic Pass',
    )
    expect(evaluateTextField(summitTextField('all', metricDe), 13, { name: 'Synthetic Pass' })).toBe('Synthetic Pass')
  })

  it('shows only the elevation for nameless summits', () => {
    expect(evaluateTextField(summitTextField('all', metricDe), 13, { ele: 1000 })).toBe('1.000 m')
  })

  it('updates text-field and colours of an existing layer', () => {
    const map = {
      getLayer: vi.fn((id: string) => (id === 'present' ? {} : undefined)),
      setLayoutProperty: vi.fn(),
      setPaintProperty: vi.fn(),
    }
    const colors = summitLabelColors(null)
    const field = summitTextField('all', metricDe)
    applySummitLabelStyle(map as never, 'missing', field, colors)
    expect(map.setLayoutProperty).not.toHaveBeenCalled()
    applySummitLabelStyle(map as never, 'present', field, colors)
    expect(map.setLayoutProperty).toHaveBeenCalledWith('present', 'text-field', field)
    expect(map.setPaintProperty).toHaveBeenCalledWith('present', 'text-color', colors['text-color'])
    expect(map.setPaintProperty).toHaveBeenCalledWith('present', 'text-halo-color', colors['text-halo-color'])
  })
})

describe('summit label colours', () => {
  it('keys the colours on the resolved base', () => {
    expect(summitLabelColors(base('raster_tiles', true, 'osm'))).toEqual({
      'text-color': '#374151',
      'text-halo-color': '#ffffff',
    })
    expect(summitLabelColors(base('vector_style', false, 'dark'))).toEqual({
      'text-color': '#e5e7eb',
      'text-halo-color': '#111827',
    })
    // A user layer is never the system dark base.
    expect(summitLabelColors(base('vector_style', false, 'dark', false))['text-color']).toBe('#374151')
    const light = summitLabelColors(base('protomaps_offline'), 'light')
    const dark = summitLabelColors(base('protomaps_offline'), 'dark')
    expect(light).not.toEqual(dark)
    expect(summitLabelColors(base('protomaps_offline'))).toEqual(light)
  })
})

describe('offline peaks filter', () => {
  const offlineLayer = {
    id: 1,
    key: 'offline',
    role: 'base',
    name: 'Offline',
    source_kind: 'protomaps_offline',
    default_opacity: 100,
    scope: 'instance',
    is_system: true,
    enabled: true,
    sort_order: 0,
    proxy_through_backend: false,
    created_at: '',
    updated_at: '',
  } satisfies MapLayer

  function builtStyle(flavor: 'light' | 'dark' = 'light'): StyleSpecification {
    return buildLayerStyle(offlineLayer, {}, { flavor, lang: 'en', origin: 'http://localhost' }) as StyleSpecification
  }

  function liveMap(style: StyleSpecification) {
    const filters = new Map<string, unknown>()
    for (const layer of style.layers) if ('filter' in layer) filters.set(layer.id, layer.filter)
    const live = {
      filters,
      getLayer: vi.fn((id: string) => (filters.has(id) ? {} : undefined)),
      setFilter: vi.fn((id: string, filter: unknown) => {
        filters.set(id, filter)
      }),
    }
    return live as typeof live & Parameters<typeof applyOfflinePeakVisibility>[0]
  }

  it('builds the peak-free filter from the built style', () => {
    const style = builtStyle()
    const filters = offlinePoisFilters(style)
    const original = style.layers.find(l => l.id === 'pois')
    expect(filters).not.toBeNull()
    expect(filters?.original).toEqual(original && 'filter' in original ? original.filter : undefined)
    expect(filters?.hidden).toEqual([
      'all',
      filters?.original,
      ['any', ['<', ['zoom'], SUMMIT_UNVISITED_MIN_ZOOM], ['!=', ['get', 'kind'], 'peak']],
    ])
    expect(offlinePoisFilters('https://example.com/style.json')).toBeNull()
    expect(offlinePoisFilters(null)).toBeNull()
  })

  it('hides the offline peaks only from the overlay zoom on', () => {
    expect(SUMMIT_UNVISITED_MIN_ZOOM).toBe(12)
    const style = builtStyle()
    const { hidden, original } = offlinePoisFilters(style)!
    const hiddenFilter = featureFilter(hidden, 'layers[pois].filter')
    expect(original).not.toBeNull()
    const originalFilter = featureFilter(original ?? undefined, 'layers[pois].filter')
    const visible = (f: typeof hiddenFilter, zoom: number, kind: string) =>
      f.filter({ zoom }, { type: 1, properties: { kind, min_zoom: 0 } } as never)
    for (const zoom of [11.99, 12, 15]) expect(visible(originalFilter, zoom, 'peak')).toBe(true)
    expect(visible(hiddenFilter, 11, 'peak')).toBe(true)
    expect(visible(hiddenFilter, 11.99, 'peak')).toBe(true)
    expect(visible(hiddenFilter, 12, 'peak')).toBe(false)
    expect(visible(hiddenFilter, 15, 'peak')).toBe(false)
    // Other POI kinds keep the original filter's verdict at every zoom.
    for (const zoom of [11, 12, 15]) {
      expect(visible(originalFilter, zoom, 'cafe')).toBe(true)
      expect(visible(hiddenFilter, zoom, 'cafe')).toBe(true)
    }
  })

  it('is idempotent when applied twice', () => {
    const style = builtStyle()
    const map = liveMap(style)
    const { hidden } = offlinePoisFilters(style)!
    applyOfflinePeakVisibility(map, style, true)
    applyOfflinePeakVisibility(map, style, true)
    expect(map.filters.get('pois')).toEqual(hidden)
  })

  it('restores the original filter when toggled back', () => {
    const style = builtStyle()
    const map = liveMap(style)
    const { original } = offlinePoisFilters(style)!
    applyOfflinePeakVisibility(map, style, true)
    applyOfflinePeakVisibility(map, style, false)
    expect(map.filters.get('pois')).toEqual(original)
  })

  it('derives the filter from the new style after a base change', () => {
    const lightStyle = builtStyle('light')
    const map = liveMap(lightStyle)
    applyOfflinePeakVisibility(map, lightStyle, true)
    // The new style replaces the live layers, then the effect re-applies.
    const darkStyle = builtStyle('dark')
    const fresh = liveMap(darkStyle)
    applyOfflinePeakVisibility(fresh, darkStyle, true)
    expect(fresh.filters.get('pois')).toEqual(offlinePoisFilters(darkStyle)!.hidden)
    applyOfflinePeakVisibility(fresh, darkStyle, false)
    expect(fresh.filters.get('pois')).toEqual(offlinePoisFilters(darkStyle)!.original)
  })

  it('does nothing on bases without the offline pois layer', () => {
    const raster = buildLayerStyle(
      {
        ...offlineLayer,
        key: 'osm',
        source_kind: 'raster_tiles',
        url_template: 'https://tiles.example/{z}/{x}/{y}.png',
      },
      {},
      { origin: 'http://localhost' },
    ) as StyleSpecification
    const map = liveMap(raster)
    applyOfflinePeakVisibility(map, raster, true)
    expect(map.setFilter).not.toHaveBeenCalled()
    // A raster style on the live map while an offline style is passed: no pois layer → no-op.
    applyOfflinePeakVisibility(map, builtStyle(), true)
    expect(map.setFilter).not.toHaveBeenCalled()
  })
})
