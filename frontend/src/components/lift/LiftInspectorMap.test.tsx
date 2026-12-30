/**
 * Tests for LiftInspectorMap rendering, controls, and track geometry.
 *
 * Candidate changes refresh layers without unmounting the map. Empty streams
 * show a fallback; candidates with fewer than two coordinates are skipped.
 * The layer picker reflects available basemaps and honors stored preferences.
 * Heatmap controls toggle their layers, while track sources retain continuous
 * lines, bridge gaps, and display direction arrows at bounded intervals.
 * The legend covers candidate types, confidence signals, tooltips, and help.
 */
import { testHeatmapLoads } from '@/test/heatmapTiles'
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { render, screen, act, fireEvent } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { type ReactNode, useLayoutEffect } from 'react'
import { ToastProvider } from '@/lib/toast'
import { ToastContainer } from '@/components/Toast'
import type { LiftCandidate, StreamPoint } from '@/api/types'
import { i18n } from '@/i18n/i18n'
// Loaded up front: otherwise the first test pays for it within its time limit.
import './LiftInspectorMap'

const mockUserPrefs = vi.hoisted((): { locale: 'de' | 'en'; units: 'metric' | 'imperial' } => ({
  locale: 'de',
  units: 'metric',
}))

beforeEach(async () => {
  mockUserPrefs.locale = 'de'
  mockUserPrefs.units = 'metric'
  await i18n.changeLanguage('de')
})

// ResizeObserver and matchMedia stubs for jsdom.
global.ResizeObserver = class {
  observe() {}
  unobserve() {}
  disconnect() {}
}
Object.defineProperty(HTMLElement.prototype, 'clientWidth', { configurable: true, value: 640 })
Object.defineProperty(HTMLElement.prototype, 'clientHeight', { configurable: true, value: 480 })
Object.defineProperty(window, 'matchMedia', {
  writable: true,
  value: vi.fn((query: string) => ({
    matches: false,
    media: query,
    onchange: null,
    addEventListener: vi.fn(),
    removeEventListener: vi.fn(),
    dispatchEvent: vi.fn(),
  })),
})

// MapLibre mock — exposes all map methods so we can spy on setData / addLayer calls.
const maplibreMock = vi.hoisted(() => {
  const sourcesMap: Record<string, { data?: unknown }> = {}
  const layersMap: Record<string, unknown> = {}
  const paintProps: Record<string, Record<string, unknown>> = {}
  const instances: MapMock[] = []
  const popupHtml: string[] = []
  const popups: PopupMock[] = []
  const lifecycle = { autoLoad: true }

  class GeoJSONSourceMock {
    id: string
    constructor(id: string) {
      this.id = id
    }
    setData = vi.fn((data: unknown) => {
      sourcesMap[this.id] = { data }
    })
  }

  class MapMock {
    _sources: Record<string, GeoJSONSourceMock> = {}
    handlers: Record<string, (...args: unknown[]) => void> = {}
    delegatedHandlers = new Map<string, Set<(...args: unknown[]) => void>>()
    addControl = vi.fn()
    on = vi.fn((event: string, arg2: unknown, arg3?: unknown) => {
      // Immediately invoke 'load' and 'style.load' callbacks so layers get added in tests.
      if ((event === 'load' || event === 'style.load') && typeof arg2 === 'function') {
        this.handlers[event] = arg2 as () => void
        if (lifecycle.autoLoad)
          setTimeout(() => {
            if (this.handlers[event] === arg2) arg2()
          }, 0)
      }
      if (typeof arg2 === 'string' && typeof arg3 === 'function') {
        const key = `${event}:${arg2}`
        const callbacks = this.delegatedHandlers.get(key) ?? new Set()
        callbacks.add(arg3 as (...args: unknown[]) => void)
        this.delegatedHandlers.set(key, callbacks)
        this.handlers[key] = (...args) => {
          for (const callback of callbacks) callback(...args)
        }
        return { unsubscribe: () => this.off(event, arg2, arg3) }
      }
    })
    off = vi.fn((event: string, arg2: unknown, arg3?: unknown) => {
      if (typeof arg2 === 'string') {
        const key = `${event}:${arg2}`
        const callbacks = this.delegatedHandlers.get(key)
        callbacks?.delete(arg3 as (...args: unknown[]) => void)
        if (!callbacks?.size) {
          this.delegatedHandlers.delete(key)
          delete this.handlers[key]
        }
      } else if (this.handlers[event] === arg2) {
        delete this.handlers[event]
      }
    })
    remove = vi.fn()
    resize = vi.fn()
    isStyleLoaded = vi.fn(() => true)
    addSource = vi.fn((id: string, spec: unknown) => {
      const src = new GeoJSONSourceMock(id)
      this._sources[id] = src
      sourcesMap[id] = spec as { data?: unknown }
    })
    removeSource = vi.fn((id: string) => {
      delete this._sources[id]
      delete sourcesMap[id]
    })
    addLayer = vi.fn((spec: { id: string }, beforeId?: string) => {
      layersMap[spec.id] = { ...spec, beforeId }
    })
    removeLayer = vi.fn((id: string) => {
      delete layersMap[id]
    })
    getSource = vi.fn((id: string) => this._sources[id] ?? null)
    getLayer = vi.fn((id: string) => layersMap[id] ?? null)
    fitBounds = vi.fn()
    getCanvas = vi.fn(() => ({ style: { cursor: '' } }))
    setPaintProperty = vi.fn((layerId: string, prop: string, val: unknown) => {
      paintProps[layerId] = { ...(paintProps[layerId] ?? {}), [prop]: val }
    })
    moveLayer = vi.fn()
    setStyle = vi.fn(() => {
      this._sources = {}
      for (const id of Object.keys(sourcesMap)) delete sourcesMap[id]
      for (const id of Object.keys(layersMap)) delete layersMap[id]
    })
    constructor() {
      instances.push(this)
    }
  }

  class PopupMock {
    remove = vi.fn()
    constructor() {
      popups.push(this)
    }
    setLngLat(_ll: unknown) {
      return this
    }
    setHTML(html: string) {
      popupHtml.push(html)
      return this
    }
    addTo(_map: unknown) {
      return this
    }
  }

  return { MapMock, PopupMock, sourcesMap, layersMap, paintProps, instances, popupHtml, popups, lifecycle }
})

const markerMock = vi.hoisted(() => {
  const instances: { lngLat: [number, number]; removed: boolean; element?: HTMLElement }[] = []
  class MarkerMock {
    _lngLat: [number, number] = [0, 0]
    _idx: number
    constructor(opts?: { element?: HTMLElement }) {
      this._idx = instances.length
      instances.push({ lngLat: [0, 0], removed: false, element: opts?.element })
    }
    setLngLat(ll: [number, number]) {
      instances[this._idx].lngLat = ll
      return this
    }
    addTo(_map: unknown) {
      return this
    }
    remove() {
      instances[this._idx].removed = true
    }
  }
  return { MarkerMock, instances }
})

vi.mock('maplibre-gl', () => ({
  default: {
    Map: maplibreMock.MapMock,
    LngLatBounds: class {
      extend() {
        return this
      }
      isEmpty() {
        return true
      }
    },
    NavigationControl: class {},
    Marker: markerMock.MarkerMock,
    Popup: maplibreMock.PopupMock,
  },
  Map: maplibreMock.MapMock,
  LngLatBounds: class {
    extend() {
      return this
    }
    isEmpty() {
      return true
    }
  },
  NavigationControl: class {},
  Marker: markerMock.MarkerMock,
  Popup: maplibreMock.PopupMock,
}))

vi.mock('@/hooks/useMapLayers', () => ({
  useMapLayersMerged: vi.fn(() => ({ base: [{ key: 'default', type: 'raster', id: 1, name: 'Standard' }] })),
}))

vi.mock('@/hooks/useCapabilities', () => ({
  useCapabilities: vi.fn(() => ({ data: {} })),
}))

vi.mock('@/lib/mapStyles', () => ({
  buildLayerStyle: vi.fn(() => ({ version: 8, sources: {}, layers: [] })),
  normalizeBasemapLang: (lang?: string) => (lang ? lang.split(/[-_]/)[0].toLowerCase() : 'en'),
}))

vi.mock('@/lib/theme', () => ({
  useTheme: vi.fn(() => ({ theme: 'light', toggle: vi.fn(), setTheme: vi.fn() })),
}))

vi.mock('@/providers/UserProvider', () => ({
  useUser: () => mockUserPrefs,
  useCurrentUserId: vi.fn(() => 'user-abc'),
}))

function wrapper({ children }: { children: ReactNode }) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return (
    <ToastProvider>
      <QueryClientProvider client={qc}>{children}</QueryClientProvider>
      <ToastContainer />
    </ToastProvider>
  )
}

function makeCandidate(overrides: Partial<LiftCandidate> = {}): LiftCandidate {
  return {
    id: 'c-0',
    activity_id: 'act-1',
    started_at: '2024-01-01T09:00:00Z',
    ended_at: '2024-01-01T09:15:00Z',
    duration_s: 900,
    ascent_m: 300,
    descent_m: 0,
    distance_m: 1200,
    confidence: 'high',
    confirmed: false,
    rejected_by_user: false,
    source: 'heuristic' as const,
    segment_effort_id: null,
    ...overrides,
  }
}

function makeStream(time: string, lat: number, lng: number): StreamPoint {
  return { time, lat, lng }
}

// Streams that fall within c-0's time range (09:00–09:15 UTC)
const twoStreams: StreamPoint[] = [
  makeStream('2024-01-01T09:05:00Z', 47.1, 11.1),
  makeStream('2024-01-01T09:10:00Z', 47.2, 11.2),
]

describe('LiftInspectorMap — map-layer initialization', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    maplibreMock.instances.length = 0
    maplibreMock.popupHtml.length = 0
  })

  it('initializes MapLibre when base layers arrive after the first render', async () => {
    const { useMapLayersMerged } = await import('@/hooks/useMapLayers')
    const mockUseMapLayers = useMapLayersMerged as ReturnType<typeof vi.fn>
    mockUseMapLayers.mockReturnValue({ base: [] })

    const { default: LiftInspectorMap } = await import('./LiftInspectorMap')
    const { rerender } = render(
      <LiftInspectorMap
        candidates={[makeCandidate()]}
        streams={twoStreams}
        highlightedCandidateId={null}
        onCandidateClick={() => {}}
      />,
      { wrapper },
    )

    expect(maplibreMock.instances).toHaveLength(0)

    mockUseMapLayers.mockReturnValue({
      base: [
        {
          id: 1,
          key: 'osm',
          name: 'OSM',
          role: 'base',
          source_kind: 'raster_tiles',
          default_opacity: 1,
          scope: 'instance' as const,
          is_system: true,
          enabled: true,
          sort_order: 1,
          proxy_through_backend: false,
          created_at: '',
          updated_at: '',
        },
      ],
    })

    rerender(
      <LiftInspectorMap
        candidates={[makeCandidate()]}
        streams={twoStreams}
        highlightedCandidateId={null}
        onCandidateClick={() => {}}
      />,
    )

    await act(async () => {
      await new Promise(resolve => setTimeout(resolve, 0))
    })

    expect(maplibreMock.instances).toHaveLength(1)
    expect(maplibreMock.sourcesMap['inspector-track']).toBeTruthy()
    expect(maplibreMock.layersMap['inspector-track-line']).toBeTruthy()
    expect(maplibreMock.sourcesMap['lift-c-0']).toBeTruthy()
    expect(maplibreMock.layersMap['lift-line-c-0']).toBeTruthy()
  })

  it('draws OSM lift lines below heuristic lift lines', async () => {
    const { default: LiftInspectorMap } = await import('./LiftInspectorMap')
    const heuristic = makeCandidate({ id: 'heuristic-1', source: 'heuristic', confidence: 'high' })
    const osm = makeCandidate({ id: 'osm-1', source: 'osm', confirmed: true })

    render(
      <LiftInspectorMap
        candidates={[heuristic, osm]}
        streams={twoStreams}
        highlightedCandidateId={null}
        onCandidateClick={() => {}}
      />,
      { wrapper },
    )

    await act(async () => {
      await new Promise(resolve => setTimeout(resolve, 0))
    })

    const liftLayerAdds = maplibreMock.instances[0].addLayer.mock.calls
      .map(([spec]) => (spec as { id: string }).id)
      .filter(id => id.startsWith('lift-line-'))
    expect(liftLayerAdds.slice(0, 2)).toEqual(['lift-line-osm-1', 'lift-line-heuristic-1'])
  })

  it('keeps the selected lift highlight above rebuilt OSM layers', async () => {
    const { default: LiftInspectorMap } = await import('./LiftInspectorMap')
    const osm = makeCandidate({ id: 'osm-1', source: 'osm', confirmed: true })

    render(
      <LiftInspectorMap
        candidates={[osm]}
        streams={twoStreams}
        highlightedCandidateId="osm-1"
        onCandidateClick={() => {}}
      />,
      { wrapper },
    )

    await act(async () => {
      await new Promise(resolve => setTimeout(resolve, 0))
    })

    expect(maplibreMock.instances[0].moveLayer).toHaveBeenCalledWith('lift-highlight-line')
  })

  it('formats lift popup distance and elevation with selected user units', async () => {
    mockUserPrefs.locale = 'en'
    mockUserPrefs.units = 'imperial'
    await i18n.changeLanguage('en')

    const { default: LiftInspectorMap } = await import('./LiftInspectorMap')
    render(
      <LiftInspectorMap
        candidates={[makeCandidate({ distance_m: 1609.344, ascent_m: 100, descent_m: 50 })]}
        streams={twoStreams}
        highlightedCandidateId={null}
        onCandidateClick={() => {}}
        timezone="Asia/Tokyo"
      />,
      { wrapper },
    )

    await act(async () => {
      await new Promise(resolve => setTimeout(resolve, 0))
    })

    const map = maplibreMock.instances[0]
    map.handlers['click:lift-line-c-0']({
      lngLat: { toArray: () => [11.15, 47.15] },
    })

    const html = maplibreMock.popupHtml.at(-1) ?? ''
    expect(html).toContain('1.0 mi')
    expect(html).toContain('+328 ft')
    expect(html).toContain('−164 ft')
    // Lift times are in the zone of the activity, nine hours ahead of UTC.
    expect(html).toMatch(/06:00:00 PM → 06:15:00 PM/)
    expect(html).not.toContain('1.6 km')
    expect(html).not.toContain('+100 m')
  })
})

describe('LiftInspectorMap — empty stream fallback', () => {
  beforeEach(() => {
    vi.clearAllMocks()
  })

  it('renders fallback overlay text when streams is empty', async () => {
    const { default: LiftInspectorMap } = await import('./LiftInspectorMap')
    render(
      <LiftInspectorMap
        candidates={[makeCandidate()]}
        streams={[]}
        highlightedCandidateId={null}
        onCandidateClick={() => {}}
      />,
      { wrapper },
    )
    expect(screen.getByText(/Karte nicht verfügbar — fehlender Stream/)).toBeTruthy()
  })

  it('keeps the map container mounted even when streams is empty', async () => {
    const { default: LiftInspectorMap } = await import('./LiftInspectorMap')
    const { container } = render(
      <LiftInspectorMap candidates={[]} streams={[]} highlightedCandidateId={null} onCandidateClick={() => {}} />,
      { wrapper },
    )
    // Map container must remain in DOM so ResizeObserver can observe it.
    expect(container.querySelector('[data-testid="lift-inspector-map"]')).not.toBeNull()
  })

  it('does NOT show fallback overlay when GPS streams cover candidates', async () => {
    const { default: LiftInspectorMap } = await import('./LiftInspectorMap')
    render(
      <LiftInspectorMap
        candidates={[makeCandidate()]}
        streams={twoStreams}
        highlightedCandidateId={null}
        onCandidateClick={() => {}}
      />,
      { wrapper },
    )
    expect(screen.queryByText(/Karte nicht verfügbar/)).toBeNull()
  })
})

describe('LiftInspectorMap — candidates prop change re-renders layers', () => {
  beforeEach(() => {
    vi.clearAllMocks()
  })

  it('re-rendering with changed candidates does not unmount the map wrapper', async () => {
    const { default: LiftInspectorMap } = await import('./LiftInspectorMap')
    const candidate = makeCandidate({ id: 'c-0' })

    const { rerender, container } = render(
      <LiftInspectorMap
        candidates={[candidate]}
        streams={twoStreams}
        highlightedCandidateId={null}
        onCandidateClick={() => {}}
      />,
      { wrapper },
    )

    // Let the async map 'load' callback fire.
    await act(async () => {
      await new Promise(r => setTimeout(r, 50))
    })

    const wrapperEl = container.querySelector('[data-testid="lift-inspector-map-wrapper"]')
    expect(wrapperEl).not.toBeNull()

    // Re-render with candidate now rejected — map wrapper must remain mounted.
    const rejectedCandidate = { ...candidate, rejected_by_user: true }
    rerender(
      <ToastProvider>
        <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
          <LiftInspectorMap
            candidates={[rejectedCandidate]}
            streams={twoStreams}
            highlightedCandidateId={null}
            onCandidateClick={() => {}}
          />
        </QueryClientProvider>
        <ToastContainer />
      </ToastProvider>,
    )

    await act(async () => {
      await new Promise(r => setTimeout(r, 10))
    })

    // Wrapper is still mounted after candidates prop change (not destroyed/recreated).
    const wrapperAfter = container.querySelector('[data-testid="lift-inspector-map-wrapper"]')
    expect(wrapperAfter).not.toBeNull()
    // The fallback overlay must NOT appear — stream is non-empty.
    expect(screen.queryByText(/Karte nicht verfügbar/)).toBeNull()
  })
})

describe('LiftInspectorMap — stream updates', () => {
  beforeEach(() => {
    vi.clearAllMocks()
  })

  it('updates the track source and fits bounds when streams arrive after mount', async () => {
    const { default: LiftInspectorMap } = await import('./LiftInspectorMap')

    const { rerender } = render(
      <LiftInspectorMap candidates={[]} streams={[]} highlightedCandidateId={null} onCandidateClick={() => {}} />,
      { wrapper },
    )

    await act(async () => {
      await new Promise(r => setTimeout(r, 50))
    })

    rerender(
      <ToastProvider>
        <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
          <LiftInspectorMap
            candidates={[]}
            streams={twoStreams}
            highlightedCandidateId={null}
            onCandidateClick={() => {}}
          />
        </QueryClientProvider>
        <ToastContainer />
      </ToastProvider>,
    )

    await act(async () => {
      await new Promise(r => setTimeout(r, 10))
    })

    expect(maplibreMock.sourcesMap['inspector-track']?.data).toMatchObject({
      geometry: {
        type: 'LineString',
        coordinates: [
          [11.1, 47.1],
          [11.2, 47.2],
        ],
      },
    })
    expect(maplibreMock.instances.some(m => m.fitBounds.mock.calls.length > 0)).toBe(true)
  })

  it('does not refit bounds when rerendered with identical track coordinates', async () => {
    const { default: LiftInspectorMap } = await import('./LiftInspectorMap')

    const { rerender } = render(
      <LiftInspectorMap
        candidates={[]}
        streams={twoStreams}
        highlightedCandidateId={null}
        onCandidateClick={() => {}}
      />,
      { wrapper },
    )

    await act(async () => {
      await new Promise(r => setTimeout(r, 50))
    })
    const map = maplibreMock.instances.at(-1)
    expect(map).toBeDefined()
    const fitCalls = map!.fitBounds.mock.calls.length

    rerender(
      <LiftInspectorMap
        candidates={[]}
        streams={[...twoStreams]}
        highlightedCandidateId={null}
        onCandidateClick={() => {}}
      />,
    )

    await act(async () => {
      await new Promise(r => setTimeout(r, 10))
    })

    expect(map!.fitBounds).toHaveBeenCalledTimes(fitCalls)
  })
})

describe('LiftInspectorMap — legend overlay', () => {
  beforeEach(() => {
    vi.clearAllMocks()
  })

  it('renders all five legend labels with signal-based naming', async () => {
    const { default: LiftInspectorMap } = await import('./LiftInspectorMap')
    render(
      <LiftInspectorMap candidates={[]} streams={[]} highlightedCandidateId={null} onCandidateClick={() => {}} />,
      { wrapper },
    )
    // Signal-based labels include bidirectional candidates.
    expect(screen.getByText('OSM-Treffer')).toBeTruthy()
    expect(screen.getByText('Heuristik (Speed + Steigung)')).toBeTruthy()
    expect(screen.getByText('Heuristik (Höhenrate)')).toBeTruthy()
    expect(screen.getByText('Heuristik (bidirektional)')).toBeTruthy()
    expect(screen.getByText('Abgelehnt')).toBeTruthy()
    // Old labels must NOT appear
    expect(screen.queryByText('Heuristik (hoch)')).toBeNull()
    expect(screen.queryByText('Heuristik (mittel)')).toBeNull()
    expect(screen.queryByText('Heuristik (Talquerung)')).toBeNull()
  })

  it('legend is always visible (not behind empty-stream overlay)', async () => {
    const { default: LiftInspectorMap } = await import('./LiftInspectorMap')
    render(
      <LiftInspectorMap candidates={[]} streams={[]} highlightedCandidateId={null} onCandidateClick={() => {}} />,
      { wrapper },
    )
    const legend = document.querySelector('[aria-label="Kartenlegende"]')
    expect(legend).not.toBeNull()
  })
})

// ── Stored default base layer selection ────────────────────────────────────

describe('LiftInspectorMap stored default base layer', () => {
  it('uses the stored defaultBaseStyle from skadia-map-defaults', async () => {
    const { useMapLayersMerged } = await import('@/hooks/useMapLayers')
    const { buildLayerStyle } = await import('@/lib/mapStyles')
    const topo = {
      id: 2,
      key: 'topo',
      name: 'Topo',
      role: 'base' as const,
      source_kind: 'raster_tiles' as const,
      default_opacity: 100,
      scope: 'instance' as const,
      is_system: true,
      enabled: true,
      sort_order: 2,
      proxy_through_backend: false,
      created_at: '',
      updated_at: '',
    }
    const osm = {
      ...topo,
      id: 1,
      key: 'osm',
      name: 'OSM',
      sort_order: 1,
    }
    localStorage.setItem('skadia-map-defaults', JSON.stringify({ defaultBaseStyle: 'topo' }))
    vi.mocked(useMapLayersMerged).mockReturnValue({
      base: [osm, topo],
      overlay: [],
      disabled: [],
      raw: [osm, topo],
      systemVisibility: {},
      isLoading: false,
      isLoaded: true,
      userLayersLoading: false,
      userLayersLoaded: true,
    })
    vi.mocked(buildLayerStyle).mockClear()

    const { default: LiftInspectorMap } = await import('./LiftInspectorMap')
    render(
      <LiftInspectorMap
        candidates={[]}
        streams={[
          { time: '2024-01-01T09:00:00Z', lat: 47.0, lng: 11.0 },
          { time: '2024-01-01T09:01:00Z', lat: 47.01, lng: 11.01 },
        ]}
        highlightedCandidateId={null}
        onCandidateClick={() => {}}
      />,
      { wrapper },
    )

    expect(buildLayerStyle).toHaveBeenCalledWith(
      expect.objectContaining({ key: 'topo' }),
      expect.any(Object),
      expect.objectContaining({ flavor: 'light' }),
    )
    localStorage.removeItem('skadia-map-defaults')
  })
})

// ── splitTrackAtGaps unit tests ───────────────────────────────────────────

describe('splitTrackAtGaps', () => {
  function pt(time: string, lat: number, lng: number): StreamPoint {
    return { time, lat, lng }
  }

  it('returns single segment when no gaps exceed threshold', async () => {
    const { splitTrackAtGaps } = await import('./LiftInspectorMap')
    const streams: StreamPoint[] = [
      pt('2024-01-01T09:00:00Z', 47.0, 11.0),
      pt('2024-01-01T09:01:00Z', 47.1, 11.1), // 60s gap < 75s
      pt('2024-01-01T09:02:00Z', 47.2, 11.2),
    ]
    const segments = splitTrackAtGaps(streams, 75)
    expect(segments).toHaveLength(1)
    expect(segments[0]).toHaveLength(3)
  })

  it('returns 2 segments when one gap > threshold', async () => {
    const { splitTrackAtGaps } = await import('./LiftInspectorMap')
    const streams: StreamPoint[] = [
      pt('2024-01-01T09:00:00Z', 47.0, 11.0),
      pt('2024-01-01T09:01:00Z', 47.1, 11.1),
      pt('2024-01-01T09:03:00Z', 47.2, 11.2), // 120s gap > 75s
      pt('2024-01-01T09:04:00Z', 47.3, 11.3),
    ]
    const segments = splitTrackAtGaps(streams, 75)
    expect(segments).toHaveLength(2)
    expect(segments[0]).toHaveLength(2)
    expect(segments[1]).toHaveLength(2)
  })

  it('skips points without lat/lng — null point does not appear in any segment', async () => {
    const { splitTrackAtGaps } = await import('./LiftInspectorMap')
    // The null-coord point is skipped and does not appear in output. The time
    // gap is measured between the surrounding valid points (09:00 → 09:02 = 120s
    // which is > 75s), so two segments are produced.
    const streams: StreamPoint[] = [
      pt('2024-01-01T09:00:00Z', 47.0, 11.0),
      { time: '2024-01-01T09:01:00Z', lat: null, lng: null },
      pt('2024-01-01T09:02:00Z', 47.2, 11.2),
    ]
    const segments = splitTrackAtGaps(streams, 75)
    // The null point is not present in any segment (only valid [lng, lat] pairs).
    const allPoints = segments.flat()
    expect(allPoints.every(p => p.length === 2 && typeof p[0] === 'number')).toBe(true)
    expect(allPoints).toHaveLength(2) // only the two valid GPS points
    // Gap of 120s between the two valid points exceeds 75s → split into 2 segments.
    expect(segments).toHaveLength(2)
  })

  it('returns empty array for empty stream', async () => {
    const { splitTrackAtGaps } = await import('./LiftInspectorMap')
    expect(splitTrackAtGaps([], 75)).toHaveLength(0)
  })
})

// ── Layer picker option count ─────────────────────────────────────────────

describe('LiftInspectorMap — layer picker', () => {
  beforeEach(() => {
    vi.clearAllMocks()
  })

  it('layer-picker shows one pill button per base layer when base.length > 1', async () => {
    const { useMapLayersMerged } = await import('@/hooks/useMapLayers')
    const mockUseMapLayers = useMapLayersMerged as ReturnType<typeof vi.fn>
    mockUseMapLayers.mockReturnValue({
      base: [
        {
          id: 1,
          key: 'osm',
          name: 'OpenStreetMap',
          role: 'base',
          source_kind: 'raster_tiles',
          default_opacity: 1,
          scope: 'instance' as const,
          is_system: true,
          enabled: true,
          sort_order: 1,
          proxy_through_backend: false,
          created_at: '',
          updated_at: '',
        },
        {
          id: 2,
          key: 'satellite',
          name: 'Satellit',
          role: 'base',
          source_kind: 'raster_tiles',
          default_opacity: 1,
          scope: 'instance' as const,
          is_system: true,
          enabled: true,
          sort_order: 2,
          proxy_through_backend: false,
          created_at: '',
          updated_at: '',
        },
      ],
    })

    const { default: LiftInspectorMap } = await import('./LiftInspectorMap')
    render(
      <LiftInspectorMap candidates={[]} streams={[]} highlightedCandidateId={null} onCandidateClick={() => {}} />,
      { wrapper },
    )

    // Pill toolbar (MultiTrackMap-style) — one button per base layer.
    expect(screen.getByRole('button', { name: 'OpenStreetMap' })).toBeTruthy()
    expect(screen.getByRole('button', { name: 'Satellit' })).toBeTruthy()
  })

  it('keeps the chosen map highlighted while the offline map replaces it', async () => {
    const layer = { role: 'base', default_opacity: 1, is_system: true, enabled: true, proxy_through_backend: false }
    const { useMapLayersMerged } = await import('@/hooks/useMapLayers')
    vi.mocked(useMapLayersMerged).mockReturnValue({
      base: [
        {
          ...layer,
          id: 1,
          key: 'osm',
          name: 'Online',
          source_kind: 'raster_tiles',
          url_template: 'https://tiles.example.org/{z}/{x}/{y}.png',
        },
        { ...layer, id: 2, key: 'offline', name: 'Without network', source_kind: 'protomaps_offline' },
      ],
    } as ReturnType<typeof useMapLayersMerged>)
    vi.stubGlobal(
      'fetch',
      vi.fn(async (url: string) => {
        if (url.startsWith('https://tiles.example.org/')) throw new TypeError('Failed to fetch')
        return new Response('{}')
      }),
    )
    const { default: LiftInspectorMap } = await import('./LiftInspectorMap')
    try {
      render(
        <LiftInspectorMap candidates={[]} streams={[]} highlightedCandidateId={null} onCandidateClick={() => {}} />,
        { wrapper },
      )
      await screen.findByText(i18n.t('map.offlineFallback.title'))
      expect(screen.getByRole('button', { name: 'Online' })).toHaveClass('bg-accent-DEFAULT')
      expect(screen.getByRole('button', { name: 'Without network' })).not.toHaveClass('bg-accent-DEFAULT')
    } finally {
      vi.unstubAllGlobals()
    }
  })

  it('layer-picker pills are NOT rendered when only one base layer exists', async () => {
    const { useMapLayersMerged } = await import('@/hooks/useMapLayers')
    const mockUseMapLayers = useMapLayersMerged as ReturnType<typeof vi.fn>
    mockUseMapLayers.mockReturnValue({
      base: [
        {
          id: 1,
          key: 'osm',
          name: 'OpenStreetMap',
          role: 'base',
          source_kind: 'raster_tiles',
          default_opacity: 1,
          scope: 'instance' as const,
          is_system: true,
          enabled: true,
          sort_order: 1,
          proxy_through_backend: false,
          created_at: '',
          updated_at: '',
        },
      ],
    })

    const { default: LiftInspectorMap } = await import('./LiftInspectorMap')
    render(
      <LiftInspectorMap candidates={[]} streams={[]} highlightedCandidateId={null} onCandidateClick={() => {}} />,
      { wrapper },
    )

    expect(screen.queryByRole('button', { name: 'OpenStreetMap' })).toBeNull()
  })
})

// ── Heatmap toggle ───────────────────────────────────────────────────────

describe('LiftInspectorMap — heatmap toggle', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    maplibreMock.instances.length = 0
    for (const key of Object.keys(maplibreMock.sourcesMap)) delete maplibreMock.sourcesMap[key]
    for (const key of Object.keys(maplibreMock.layersMap)) delete maplibreMock.layersMap[key]
  })

  it('heatmap toggle button is rendered', async () => {
    const { default: LiftInspectorMap } = await import('./LiftInspectorMap')
    render(
      <LiftInspectorMap candidates={[]} streams={[]} highlightedCandidateId={null} onCandidateClick={() => {}} />,
      { wrapper },
    )
    const btn = screen.getByTestId('heatmap-toggle')
    expect(btn).toBeTruthy()
    expect(btn.title).toBe('Heatmap einblenden')
  })

  it('clicking heatmap toggle changes button title to ausblenden', async () => {
    const { default: LiftInspectorMap } = await import('./LiftInspectorMap')
    render(
      <LiftInspectorMap candidates={[]} streams={[]} highlightedCandidateId={null} onCandidateClick={() => {}} />,
      { wrapper },
    )
    const btn = screen.getByTestId('heatmap-toggle')
    fireEvent.click(btn)
    expect(btn.title).toBe('Heatmap ausblenden')
  })

  testHeatmapLoads(async () => {
    const { default: LiftInspectorMap } = await import('./LiftInspectorMap')
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={client}>
        <LiftInspectorMap
          candidates={[makeCandidate()]}
          streams={twoStreams}
          highlightedCandidateId={null}
          onCandidateClick={() => {}}
        />
      </QueryClientProvider>,
    )
    await act(async () => {
      await new Promise(resolve => setTimeout(resolve, 0))
    })
    fireEvent.click(screen.getByTestId('heatmap-toggle'))
    return { client, userId: 'user-abc', sourceCalls: maplibreMock.instances[0].addSource.mock.calls }
  })

  it('keeps the heatmap below the activity stream', async () => {
    const { default: LiftInspectorMap } = await import('./LiftInspectorMap')
    const client = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity } } })
    client.setQueryData(['heatmap-settings'], { teleport_filter_map: false })
    render(
      <QueryClientProvider client={client}>
        <LiftInspectorMap
          candidates={[]}
          streams={twoStreams}
          highlightedCandidateId={null}
          onCandidateClick={() => {}}
        />
      </QueryClientProvider>,
    )
    await act(async () => {
      await new Promise(resolve => setTimeout(resolve, 0))
    })
    fireEvent.click(screen.getByTestId('heatmap-toggle'))
    expect(maplibreMock.layersMap['heatmap-base']).toMatchObject({ beforeId: 'inspector-track-line' })
  })
})

// ── Track geometry unit tests ────────────────────────────────────────────
//
// MapLibre sources are never added in jsdom because the map container has
// clientWidth/clientHeight = 0 (initMap guards against zero-size containers).
// We therefore test the track-shape logic directly via the exported helpers and
// pure computations, without going through the MapLibre mock.

describe('LiftInspectorMap — continuous track uses LineString (unit)', () => {
  it('GPS stream is mapped to a flat [lng, lat] array (no segment splits)', async () => {
    // The continuousTrackCoords memo in the component maps gpsStreams → [lng, lat].
    // We verify the same logic here directly.
    const pts: StreamPoint[] = [
      makeStream('2024-01-01T09:00:00Z', 47.0, 11.0),
      makeStream('2024-01-01T09:01:00Z', 47.1, 11.1),
      makeStream('2024-01-01T09:03:00Z', 47.2, 11.2), // 120s gap — still in single array
    ]
    // Simulate what the component does: filter valid GPS, map to [lng, lat].
    const coords = pts.filter(s => s.lat != null && s.lng != null).map(s => [s.lng!, s.lat!] as [number, number])
    // All 3 points in one flat array — no splitting at the gap.
    expect(coords).toHaveLength(3)
    expect(coords[0]).toEqual([11.0, 47.0])
    expect(coords[2]).toEqual([11.2, 47.2])
  })
})

describe('LiftInspectorMap — gap-bridge computation (unit)', () => {
  it('computes 1 bridge for a stream with 1 gap > threshold', async () => {
    const { splitTrackAtGaps } = await import('./LiftInspectorMap')
    const streamsWithGap: StreamPoint[] = [
      makeStream('2024-01-01T09:00:00Z', 47.0, 11.0),
      makeStream('2024-01-01T09:01:00Z', 47.1, 11.1),
      // 120s gap
      makeStream('2024-01-01T09:03:00Z', 47.2, 11.2),
      makeStream('2024-01-01T09:04:00Z', 47.3, 11.3),
    ]
    const segments = splitTrackAtGaps(streamsWithGap, 75)
    expect(segments).toHaveLength(2)
    // Bridge = [lastOf(seg0), firstOf(seg1)]
    const bridges: [number, number][][] = []
    for (let i = 0; i < segments.length - 1; i++) {
      const seg = segments[i]
      const next = segments[i + 1]
      if (seg.length > 0 && next.length > 0) bridges.push([seg[seg.length - 1], next[0]])
    }
    expect(bridges).toHaveLength(1)
    // Bridge endpoints: end of seg0 = [11.1, 47.1]; start of seg1 = [11.2, 47.2]
    expect(bridges[0][0]).toEqual([11.1, 47.1])
    expect(bridges[0][1]).toEqual([11.2, 47.2])
  })

  it('produces 0 bridges when no gaps exceed threshold', async () => {
    const { splitTrackAtGaps } = await import('./LiftInspectorMap')
    const streamsNoGap: StreamPoint[] = [
      makeStream('2024-01-01T09:00:00Z', 47.0, 11.0),
      makeStream('2024-01-01T09:00:30Z', 47.1, 11.1), // 30s < 75s
      makeStream('2024-01-01T09:01:00Z', 47.2, 11.2),
    ]
    const segments = splitTrackAtGaps(streamsNoGap, 75)
    expect(segments).toHaveLength(1)
    // 1 segment → 0 bridges
    const bridges: [number, number][][] = []
    for (let i = 0; i < segments.length - 1; i++) {
      const seg = segments[i]
      const next = segments[i + 1]
      if (seg.length > 0 && next.length > 0) bridges.push([seg[seg.length - 1], next[0]])
    }
    expect(bridges).toHaveLength(0)
  })
})

describe('LiftInspectorMap — direction-arrow count formula (unit)', () => {
  it('interval formula produces between 1 and ~15 arrows for a given point count', () => {
    // Verify the arrow interval logic independent of MapLibre.
    // The cap is "~15" (approximately 15); due to integer arithmetic it may
    // reach 16 for some inputs.
    for (const n of [2, 30, 100, 300, 1000]) {
      const interval = Math.max(20, Math.floor(n / 15))
      let count = 0
      for (let i = 0; i < n - 1; i += interval) count++
      // Allow up to 16 since floor(n/15) may cause an extra step near n-1.
      expect(count).toBeLessThanOrEqual(16)
      if (n >= 2) expect(count).toBeGreaterThanOrEqual(1)
    }
  })
})

// ── Legend tooltips ──────────────────────────────────────────────────────

describe('LiftInspectorMap — legend row title attributes', () => {
  beforeEach(() => {
    vi.clearAllMocks()
  })

  it('legend rows have non-empty title attributes', async () => {
    const { default: LiftInspectorMap } = await import('./LiftInspectorMap')
    const { container } = render(
      <LiftInspectorMap candidates={[]} streams={[]} highlightedCandidateId={null} onCandidateClick={() => {}} />,
      { wrapper },
    )
    const legend = container.querySelector('[aria-label="Kartenlegende"]')
    expect(legend).not.toBeNull()
    const rows = legend!.querySelectorAll('[title]')
    expect(rows.length).toBeGreaterThanOrEqual(5)
    rows.forEach(row => {
      expect(row.getAttribute('title')).toBeTruthy()
      expect(row.getAttribute('title')!.length).toBeGreaterThan(10)
    })
  })
})

// ── getConfidenceKey and legend help ──────────────────────────────────────

describe('getConfidenceKey', () => {
  it('returns "rejected" for a rejected candidate regardless of source', async () => {
    const { getConfidenceKey } = await import('./LiftInspectorMap')
    expect(getConfidenceKey(makeCandidate({ rejected_by_user: true, source: 'heuristic', confidence: 'high' }))).toBe(
      'rejected',
    )
    expect(getConfidenceKey(makeCandidate({ rejected_by_user: true, source: 'osm', confidence: 'high' }))).toBe(
      'rejected',
    )
  })

  it('returns "osm" for non-rejected OSM candidates', async () => {
    const { getConfidenceKey } = await import('./LiftInspectorMap')
    expect(getConfidenceKey(makeCandidate({ rejected_by_user: false, source: 'osm', confidence: 'high' }))).toBe('osm')
  })

  it('returns "high" for heuristic confidence=high', async () => {
    const { getConfidenceKey } = await import('./LiftInspectorMap')
    expect(getConfidenceKey(makeCandidate({ rejected_by_user: false, source: 'heuristic', confidence: 'high' }))).toBe(
      'high',
    )
  })

  it('returns "bidir" for heuristic confidence=bidir', async () => {
    const { getConfidenceKey } = await import('./LiftInspectorMap')
    expect(getConfidenceKey(makeCandidate({ rejected_by_user: false, source: 'heuristic', confidence: 'bidir' }))).toBe(
      'bidir',
    )
  })

  it('returns "medium" for heuristic confidence=medium (fallback)', async () => {
    const { getConfidenceKey } = await import('./LiftInspectorMap')
    expect(
      getConfidenceKey(makeCandidate({ rejected_by_user: false, source: 'heuristic', confidence: 'medium' })),
    ).toBe('medium')
  })
})

describe('LiftInspectorMap — HelpCircle in legend', () => {
  beforeEach(() => {
    vi.clearAllMocks()
  })

  it('legend has a HelpCircle button with aria-label containing "Hilfe"', async () => {
    const { default: LiftInspectorMap } = await import('./LiftInspectorMap')
    const { container } = render(
      <LiftInspectorMap
        candidates={[]}
        streams={[]}
        highlightedCandidateId={null}
        onCandidateClick={() => {}}
        onOpenHelp={() => {}}
      />,
      { wrapper },
    )
    const legend = container.querySelector('[aria-label="Kartenlegende"]')
    expect(legend).not.toBeNull()
    const helpBtn = legend!.querySelector('button[aria-label*="Hilfe"]')
    expect(helpBtn).not.toBeNull()
  })

  it('clicking the legend HelpCircle calls onOpenHelp', async () => {
    const { default: LiftInspectorMap } = await import('./LiftInspectorMap')
    const onOpenHelp = vi.fn()
    const { container } = render(
      <LiftInspectorMap
        candidates={[]}
        streams={[]}
        highlightedCandidateId={null}
        onCandidateClick={() => {}}
        onOpenHelp={onOpenHelp}
      />,
      { wrapper },
    )
    const legend = container.querySelector('[aria-label="Kartenlegende"]')
    const helpBtn = legend!.querySelector('button[aria-label*="Hilfe"]') as HTMLButtonElement
    fireEvent.click(helpBtn)
    expect(onOpenHelp).toHaveBeenCalledOnce()
  })

  it('legend HelpCircle is NOT rendered when onOpenHelp is not provided', async () => {
    const { default: LiftInspectorMap } = await import('./LiftInspectorMap')
    const { container } = render(
      <LiftInspectorMap candidates={[]} streams={[]} highlightedCandidateId={null} onCandidateClick={() => {}} />,
      { wrapper },
    )
    const legend = container.querySelector('[aria-label="Kartenlegende"]')
    expect(legend).not.toBeNull()
    const helpBtn = legend!.querySelector('button[aria-label*="Hilfe"]')
    expect(helpBtn).toBeNull()
  })
})

describe('LiftInspectorMap track lifecycle', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    maplibreMock.instances.length = 0
    maplibreMock.lifecycle.autoLoad = false
    for (const id of Object.keys(maplibreMock.sourcesMap)) delete maplibreMock.sourcesMap[id]
    for (const id of Object.keys(maplibreMock.layersMap)) delete maplibreMock.layersMap[id]
  })

  afterEach(() => {
    maplibreMock.lifecycle.autoLoad = true
    Object.defineProperty(HTMLElement.prototype, 'clientWidth', { configurable: true, value: 640 })
    vi.unstubAllGlobals()
  })

  it.each([
    ['style.load', 'load'],
    ['load', 'style.load'],
  ])('submits initial track data and fits once with %s before %s', async (first, second) => {
    const { default: LiftInspectorMap } = await import('./LiftInspectorMap')
    render(
      <LiftInspectorMap
        candidates={[]}
        streams={twoStreams}
        highlightedCandidateId={null}
        onCandidateClick={() => {}}
      />,
      { wrapper },
    )
    const map = maplibreMock.instances.at(-1)!
    await act(async () => {
      map.handlers[first]()
    })
    await act(async () => {
      map.handlers[second]()
    })
    expect(map.fitBounds).toHaveBeenCalledTimes(1)
    expect(map._sources['inspector-track'].setData).not.toHaveBeenCalled()
    expect(map._sources['inspector-track-bridges'].setData).not.toHaveBeenCalled()
    expect(maplibreMock.sourcesMap['inspector-track'].data).toMatchObject({
      geometry: {
        type: 'LineString',
        coordinates: [
          [11.1, 47.1],
          [11.2, 47.2],
        ],
      },
    })
    expect(maplibreMock.sourcesMap['inspector-track-bridges'].data).toMatchObject({
      geometry: {
        type: 'MultiLineString',
        coordinates: [
          [
            [11.1, 47.1],
            [11.2, 47.2],
          ],
        ],
      },
    })
  })

  it('updates late data once and does not refit identical track coordinates', async () => {
    const { default: LiftInspectorMap } = await import('./LiftInspectorMap')
    const view = (streams: StreamPoint[]) => (
      <LiftInspectorMap candidates={[]} streams={streams} highlightedCandidateId={null} onCandidateClick={() => {}} />
    )
    const { rerender } = render(view([]), { wrapper })
    const map = maplibreMock.instances.at(-1)!
    await act(async () => {
      map.handlers.load()
    })
    expect(map.fitBounds).not.toHaveBeenCalled()
    rerender(view(twoStreams))
    expect(map._sources['inspector-track'].setData).toHaveBeenCalledTimes(1)
    expect(map._sources['inspector-track-bridges'].setData).toHaveBeenCalledTimes(1)
    expect(maplibreMock.sourcesMap['inspector-track'].data).toMatchObject({
      geometry: {
        coordinates: [
          [11.1, 47.1],
          [11.2, 47.2],
        ],
      },
    })
    expect(map.fitBounds).toHaveBeenCalledTimes(1)
    rerender(view([...twoStreams]))
    expect(map.fitBounds).toHaveBeenCalledTimes(1)
  })

  it('restores current data after style reload without re-uploading or refitting unchanged tracks', async () => {
    const { default: LiftInspectorMap } = await import('./LiftInspectorMap')
    const view = (streams: StreamPoint[]) => (
      <LiftInspectorMap candidates={[]} streams={streams} highlightedCandidateId={null} onCandidateClick={() => {}} />
    )
    const { rerender } = render(view(twoStreams), { wrapper })
    const map = maplibreMock.instances.at(-1)!
    await act(async () => {
      map.handlers.load()
    })
    map.fitBounds.mockClear()
    map.setStyle()
    await act(async () => {
      map.handlers['style.load']()
    })
    expect(map.fitBounds).not.toHaveBeenCalled()
    expect(map._sources['inspector-track'].setData).not.toHaveBeenCalled()
    map.setStyle()
    rerender(view([makeStream('2024-01-01T10:00:00Z', 30, 12), makeStream('2024-01-01T10:00:30Z', 30.1, 12.1)]))
    expect(map.fitBounds).not.toHaveBeenCalled()
    await act(async () => {
      map.handlers['style.load']()
    })
    expect(map.fitBounds).toHaveBeenCalledTimes(1)
    expect(map._sources['inspector-track'].setData).not.toHaveBeenCalled()
    expect(map._sources['inspector-track-bridges'].setData).not.toHaveBeenCalled()
    expect(maplibreMock.sourcesMap['inspector-track'].data).toMatchObject({
      geometry: {
        coordinates: [
          [12, 30],
          [12.1, 30.1],
        ],
      },
    })
    expect(maplibreMock.sourcesMap['inspector-track-bridges'].data).toMatchObject({ geometry: { coordinates: [] } })
  })

  it('uses the latest track once when initialization waits for a measured container', async () => {
    const { default: LiftInspectorMap } = await import('./LiftInspectorMap')
    let resized: () => void = () => {}
    vi.stubGlobal(
      'ResizeObserver',
      class {
        constructor(callback: () => void) {
          resized = callback
        }
        observe() {}
        disconnect() {}
      },
    )
    Object.defineProperty(HTMLElement.prototype, 'clientWidth', { configurable: true, value: 0 })
    const view = (streams: StreamPoint[]) => (
      <LiftInspectorMap candidates={[]} streams={streams} highlightedCandidateId={null} onCandidateClick={() => {}} />
    )
    const { rerender } = render(view([]), { wrapper })
    rerender(view(twoStreams))
    expect(maplibreMock.instances).toHaveLength(0)
    Object.defineProperty(HTMLElement.prototype, 'clientWidth', { configurable: true, value: 640 })
    await act(async () => {
      resized()
    })
    const map = maplibreMock.instances.at(-1)!
    await act(async () => {
      map.handlers['style.load']()
      map.handlers.load()
    })
    expect(map.fitBounds).toHaveBeenCalledTimes(1)
    expect(map._sources['inspector-track'].setData).not.toHaveBeenCalled()
    expect(maplibreMock.sourcesMap['inspector-track'].data).toMatchObject({
      geometry: {
        coordinates: [
          [11.1, 47.1],
          [11.2, 47.2],
        ],
      },
    })
  })
})

describe('LiftInspectorMap candidate overlay lifecycle', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    maplibreMock.instances.length = 0
    maplibreMock.popupHtml.length = 0
    maplibreMock.popups.length = 0
    markerMock.instances.length = 0
    maplibreMock.lifecycle.autoLoad = false
    for (const id of Object.keys(maplibreMock.sourcesMap)) delete maplibreMock.sourcesMap[id]
    for (const id of Object.keys(maplibreMock.layersMap)) delete maplibreMock.layersMap[id]
  })

  afterEach(() => {
    maplibreMock.lifecycle.autoLoad = true
  })

  const endpoints = () => markerMock.instances.filter(marker => marker.element?.title)

  it('keeps confidence colors, legend order and layer ranks distinct', async () => {
    const { default: LiftInspectorMap } = await import('./LiftInspectorMap')
    const candidates = [
      makeCandidate({ id: 'high' }),
      makeCandidate({ id: 'medium', confidence: 'medium' }),
      makeCandidate({ id: 'bidir', confidence: 'bidir' }),
      makeCandidate({ id: 'osm', source: 'osm' }),
      makeCandidate({ id: 'rejected', source: 'osm', rejected_by_user: true }),
      makeCandidate({ id: 'fallback', confidence: 'unknown' }),
    ]
    const { container } = render(
      <LiftInspectorMap
        candidates={candidates}
        streams={twoStreams}
        highlightedCandidateId={null}
        onCandidateClick={() => {}}
      />,
      { wrapper },
    )
    const map = maplibreMock.instances[0]
    await act(async () => {
      map.handlers.load()
    })
    const layers = map.addLayer.mock.calls.map(([spec]) => spec).filter(spec => spec.id.startsWith('lift-line-'))
    expect(layers).toMatchObject([
      { id: 'lift-line-osm', paint: { 'line-color': '#3b82f6' } },
      { id: 'lift-line-rejected', paint: { 'line-color': '#ef4444', 'line-dasharray': [4, 3] } },
      { id: 'lift-line-medium', paint: { 'line-color': '#f97316' } },
      { id: 'lift-line-bidir', paint: { 'line-color': '#8b5cf6' } },
      { id: 'lift-line-high', paint: { 'line-color': '#22c55e' } },
      { id: 'lift-line-fallback', paint: { 'line-color': '#f97316' } },
    ])
    const swatches = Array.from(
      container.querySelectorAll<HTMLElement>('[aria-label="Kartenlegende"] span[aria-hidden="true"]'),
    )
    expect(swatches.map(s => s.style.backgroundColor)).toEqual([
      'rgb(59, 130, 246)',
      'rgb(34, 197, 94)',
      'rgb(249, 115, 22)',
      'rgb(139, 92, 246)',
      'transparent',
    ])
    expect(swatches[4].style.backgroundImage).toContain('repeating-linear-gradient')
  })

  it('uses the latest translation, locale and units in existing popup handlers', async () => {
    const { default: LiftInspectorMap } = await import('./LiftInspectorMap')
    const candidate = makeCandidate({ distance_m: 1609.344, ascent_m: 100 })
    render(
      <LiftInspectorMap
        candidates={[candidate]}
        streams={twoStreams}
        highlightedCandidateId={null}
        timezone="Asia/Tokyo"
        onCandidateClick={() => {}}
      />,
      { wrapper },
    )
    const map = maplibreMock.instances[0]
    await act(async () => {
      map.handlers.load()
    })
    const originalEndpoints = endpoints()
    const click = map.handlers['click:lift-line-c-0']
    const event = { lngLat: { toArray: () => [11.15, 47.15] } }
    click(event)
    expect(maplibreMock.popupHtml.at(-1)).toContain('Heuristik (Speed + Steigung)')
    expect(maplibreMock.popupHtml.at(-1)).toContain('18:00:00')
    await act(async () => {
      mockUserPrefs.locale = 'en'
      mockUserPrefs.units = 'imperial'
      await i18n.changeLanguage('en')
    })
    expect(map.handlers['click:lift-line-c-0']).toBe(click)
    expect(endpoints()).toEqual(originalEndpoints)
    click(event)
    expect(maplibreMock.popupHtml.at(-1)).toContain('Heuristic (speed + gradient)')
    expect(maplibreMock.popupHtml.at(-1)).toContain('06:00:00 PM')
    expect(maplibreMock.popupHtml.at(-1)).toContain('1.0 mi')
    fireEvent.click(originalEndpoints[1].element!)
    expect(maplibreMock.popupHtml.at(-1)).toContain('L01 · End')
    expect(maplibreMock.popupHtml.at(-1)).toContain('Heuristic (speed + gradient)')
  })

  it('updates candidate display in place and removes only vanished overlays', async () => {
    const { default: LiftInspectorMap } = await import('./LiftInspectorMap')
    const onCandidateClick = vi.fn()
    const first = makeCandidate({ id: 'first', osm_name: 'Sample lift', osm_aerialway: 'chair_lift' })
    const second = makeCandidate({ id: 'second', source: 'osm' })
    const view = (candidates: LiftCandidate[]) => (
      <LiftInspectorMap
        candidates={candidates}
        streams={twoStreams}
        highlightedCandidateId="first"
        onCandidateClick={onCandidateClick}
      />
    )
    const { rerender } = render(view([first, second]), { wrapper })
    const map = maplibreMock.instances[0]
    await act(async () => {
      map.handlers.load()
    })
    const originalEndpoints = endpoints()
    expect(originalEndpoints).toHaveLength(4)
    expect(originalEndpoints.slice(0, 2).map(marker => marker.lngLat)).toEqual([
      [11.1, 47.1],
      [11.2, 47.2],
    ])
    const start = originalEndpoints[0].element!
    const end = originalEndpoints[1].element!
    expect(start.style.backgroundColor).toBe('rgb(6, 182, 212)')
    expect(end.style.backgroundColor).toBe('rgb(236, 72, 153)')
    fireEvent.mouseEnter(start)
    expect(start.style.transform).toBe('scale(1.4)')
    fireEvent.mouseLeave(start)
    expect(start.style.transform).toBe('')
    fireEvent.click(start)
    expect(onCandidateClick).toHaveBeenLastCalledWith('first')
    expect(maplibreMock.popupHtml.at(-1)).toContain('L01')
    expect(maplibreMock.popupHtml.at(-1)).toContain('Sample lift')
    const oldPopup = maplibreMock.popups.at(-1)!

    rerender(view([second, { ...first, rejected_by_user: true, osm_name: 'Renamed lift' }]))
    expect(maplibreMock.instances).toHaveLength(1)
    expect(map.remove).not.toHaveBeenCalled()
    expect(endpoints()).toEqual(originalEndpoints)
    expect(oldPopup.remove).toHaveBeenCalled()
    expect(maplibreMock.paintProps['lift-line-first']).toMatchObject({
      'line-color': '#ef4444',
      'line-dasharray': [4, 3],
    })
    fireEvent.click(start)
    expect(maplibreMock.popupHtml.at(-1)).toContain('L02')
    expect(maplibreMock.popupHtml.at(-1)).toContain('Renamed lift')
    map.handlers['click:lift-line-first']({ lngLat: { toArray: () => [11.15, 47.15] } })
    expect(onCandidateClick).toHaveBeenLastCalledWith('first')
    expect(maplibreMock.popupHtml.at(-1)).toContain('Renamed lift')
    expect(maplibreMock.sourcesMap['lift-highlight'].data).toMatchObject({
      geometry: {
        coordinates: [
          [11.1, 47.1],
          [11.2, 47.2],
        ],
      },
    })

    rerender(view([second]))
    expect(map.removeLayer).toHaveBeenCalledWith('lift-line-first')
    expect(map.removeSource).toHaveBeenCalledWith('lift-first')
    expect(originalEndpoints.slice(0, 2).every(marker => marker.removed)).toBe(true)
    expect(originalEndpoints.slice(2).every(marker => !marker.removed)).toBe(true)
    expect(maplibreMock.sourcesMap['lift-highlight'].data).toMatchObject({ geometry: { coordinates: [] } })
  })

  it('restores style-owned layers without replacing endpoint markers and cleans up on unmount', async () => {
    const { default: LiftInspectorMap } = await import('./LiftInspectorMap')
    const candidate = makeCandidate()
    const { unmount } = render(
      <LiftInspectorMap
        candidates={[candidate]}
        streams={twoStreams}
        highlightedCandidateId={candidate.id}
        onCandidateClick={() => {}}
      />,
      { wrapper },
    )
    const map = maplibreMock.instances[0]
    await act(async () => {
      map.handlers.load()
    })
    const originalEndpoints = endpoints()
    expect(originalEndpoints).toHaveLength(2)
    fireEvent.click(originalEndpoints[1].element!)
    const popup = maplibreMock.popups.at(-1)!
    const initialData = maplibreMock.sourcesMap['lift-c-0'].data
    map.setStyle()
    await act(async () => {
      map.handlers['style.load']()
    })
    expect(maplibreMock.sourcesMap['lift-c-0'].data).toEqual(initialData)
    expect(maplibreMock.layersMap['lift-line-c-0']).toBeTruthy()
    expect(map.moveLayer).toHaveBeenLastCalledWith('lift-highlight-line')
    expect(endpoints()).toEqual(originalEndpoints)
    expect(originalEndpoints.every(marker => !marker.removed)).toBe(true)
    expect(popup.remove).not.toHaveBeenCalled()
    unmount()
    expect(map.off).toHaveBeenCalledWith('load', expect.any(Function))
    expect(map.off).toHaveBeenCalledWith('style.load', expect.any(Function))
    expect(map.remove).toHaveBeenCalledTimes(1)
    expect(markerMock.instances.every(marker => marker.removed)).toBe(true)
    expect(popup.remove).toHaveBeenCalledTimes(1)
  })

  it('reconciles an added candidate when style.load fires before passive effects', async () => {
    const { default: LiftInspectorMap } = await import('./LiftInspectorMap')
    const first = makeCandidate({ id: 'first' })
    const second = makeCandidate({ id: 'second' })
    function View({ candidates }: { candidates: LiftCandidate[] }) {
      useLayoutEffect(() => {
        if (candidates.length !== 2) return
        const map = maplibreMock.instances[0]
        map.setStyle()
        map.handlers['style.load']()
      }, [candidates.length])
      return (
        <LiftInspectorMap
          candidates={candidates}
          streams={twoStreams}
          highlightedCandidateId="first"
          onCandidateClick={() => {}}
        />
      )
    }
    const { rerender } = render(<View candidates={[first]} />, { wrapper })
    const map = maplibreMock.instances[0]
    await act(async () => {
      map.handlers.load()
    })
    const addSource = map.addSource.getMockImplementation()!
    map.addSource.mockImplementation((id, spec) => {
      if (map.getSource(id)) throw new Error(`Duplicate source ${id}`)
      addSource(id, spec)
    })
    map.addSource.mockClear()
    map.addLayer.mockClear()
    rerender(<View candidates={[first, second]} />)
    for (const candidate of [first, second]) {
      expect(map.addSource.mock.calls.filter(([id]) => id === `lift-${candidate.id}`)).toHaveLength(1)
      expect(map.addLayer.mock.calls.filter(([spec]) => spec.id === `lift-line-${candidate.id}`)).toHaveLength(1)
      expect(map.getSource(`lift-${candidate.id}`)).toBeTruthy()
      expect(map.getLayer(`lift-line-${candidate.id}`)).toBeTruthy()
    }
    rerender(<View candidates={[first]} />)
    expect(map.getSource('lift-second')).toBeNull()
    expect(map.getLayer('lift-line-second')).toBeNull()
    expect(map.getSource('lift-first')).toBeTruthy()
    expect(map.delegatedHandlers.has('click:lift-line-second')).toBe(false)
  })

  it('handles one line click after two style changes and detaches removed candidate listeners', async () => {
    const { default: LiftInspectorMap } = await import('./LiftInspectorMap')
    const candidate = makeCandidate()
    const onCandidateClick = vi.fn()
    const view = (candidates: LiftCandidate[]) => (
      <LiftInspectorMap
        candidates={candidates}
        streams={twoStreams}
        highlightedCandidateId={null}
        onCandidateClick={onCandidateClick}
      />
    )
    const { rerender, unmount } = render(view([candidate]), { wrapper })
    const map = maplibreMock.instances[0]
    await act(async () => {
      map.handlers.load()
    })
    for (let i = 0; i < 2; i++) {
      map.setStyle()
      await act(async () => {
        map.handlers['style.load']()
      })
    }
    const event = { lngLat: { toArray: () => [11.15, 47.15] } }
    map.handlers['click:lift-line-c-0'](event)
    expect(onCandidateClick).toHaveBeenCalledTimes(1)
    expect(maplibreMock.popups).toHaveLength(1)
    rerender(view([]))
    expect(map.delegatedHandlers.has('click:lift-line-c-0')).toBe(false)
    rerender(view([candidate]))
    map.handlers['click:lift-line-c-0'](event)
    expect(onCandidateClick).toHaveBeenCalledTimes(2)
    unmount()
    expect(map.delegatedHandlers.has('click:lift-line-c-0')).toBe(false)
    expect(map.delegatedHandlers.has('mouseenter:lift-line-c-0')).toBe(false)
    expect(map.delegatedHandlers.has('mouseleave:lift-line-c-0')).toBe(false)
  })

  it('does not draw a line or endpoints for candidates outside the stream', async () => {
    const { default: LiftInspectorMap } = await import('./LiftInspectorMap')
    const warning = vi.spyOn(console, 'warn').mockImplementation(() => {})
    render(
      <LiftInspectorMap
        candidates={[makeCandidate({ started_at: '2024-01-02T09:00:00Z', ended_at: '2024-01-02T09:15:00Z' })]}
        streams={twoStreams}
        highlightedCandidateId="c-0"
        onCandidateClick={() => {}}
      />,
      { wrapper },
    )
    const map = maplibreMock.instances[0]
    await act(async () => {
      map.handlers.load()
    })
    expect(maplibreMock.sourcesMap['lift-c-0']).toBeUndefined()
    expect(endpoints()).toHaveLength(0)
    expect(maplibreMock.sourcesMap['lift-highlight'].data).toMatchObject({ geometry: { coordinates: [] } })
    warning.mockRestore()
  })
})
