import '@testing-library/jest-dom/vitest'
import { act, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { MultisportMap } from '../MultisportMap'
import type { MultisportSummitPoi } from '../highlightedPois'
import { i18n } from '@/i18n/i18n'
import { apiFetch } from '@/lib/auth'

const mapMocks = vi.hoisted(() => {
  const instances: FakeMap[] = []
  const popupSetHtml = vi.fn()
  const baseStyleState = {
    styleKey: 'osm',
    style: { version: 8, sources: {}, layers: [] } as Record<string, unknown>,
    layer: null as Record<string, unknown> | null,
  }
  class FakeBounds {
    extend = vi.fn(() => this)
    isEmpty = vi.fn(() => false)
  }
  type Handler = (event?: unknown) => void
  class FakeMap {
    options: Record<string, unknown>
    // Style parse state: false until style.load, false again during setStyle.
    style = { _loaded: false }
    sources = new Map<string, { data: unknown; setData: ReturnType<typeof vi.fn> }>()
    layerOrder: string[] = []
    layerSpecs = new Map<string, Record<string, unknown>>()
    handlers = new Map<string, Handler[]>()
    layerHandlers = new Map<string, Handler[]>()
    addControl = vi.fn()
    remove = vi.fn()
    isStyleLoaded = vi.fn(() => true)
    hasImage = vi.fn(() => false)
    setMissingStyleImageResolver = vi.fn()
    addImage = vi.fn()
    fitBounds = vi.fn()
    setStyle = vi.fn(() => {
      this.style = { _loaded: false }
      this.sources.clear()
      this.layerOrder = []
      this.layerSpecs.clear()
    })
    setLayoutProperty = vi.fn()
    setPaintProperty = vi.fn()
    getStyle = vi.fn(() => ({ version: 8 }))
    getCanvas = vi.fn(() => ({ style: { cursor: '' } }))
    on = vi.fn((event: string, layerOrCallback: string | Handler, maybeCallback?: Handler) => {
      if (typeof layerOrCallback === 'function') {
        this.handlers.set(event, [...(this.handlers.get(event) ?? []), layerOrCallback])
      } else if (maybeCallback) {
        const key = `${event}:${layerOrCallback}`
        this.layerHandlers.set(key, [...(this.layerHandlers.get(key) ?? []), maybeCallback])
      }
      return this
    })
    off = vi.fn((event: string, layer: string, callback: Handler) => {
      const key = `${event}:${layer}`
      this.layerHandlers.set(
        key,
        (this.layerHandlers.get(key) ?? []).filter(h => h !== callback),
      )
      return this
    })
    addSource = vi.fn((id: string, spec: { data: unknown }) => {
      if (!this.style._loaded) throw new Error('Style is not done loading.')
      const source = { data: spec.data, setData: vi.fn((data: unknown) => (source.data = data)) }
      this.sources.set(id, source)
    })
    getSource = vi.fn((id: string) => this.sources.get(id))
    addLayer = vi.fn((layer: { id: string }, beforeId?: string) => {
      const idx = beforeId ? this.layerOrder.indexOf(beforeId) : -1
      if (idx >= 0) this.layerOrder.splice(idx, 0, layer.id)
      else this.layerOrder.push(layer.id)
      this.layerSpecs.set(layer.id, layer)
    })
    getLayer = vi.fn((id: string) => (this.layerSpecs.has(id) ? this.layerSpecs.get(id) : undefined))
    constructor(options: Record<string, unknown>) {
      this.options = options
    }
    async trigger(event: string) {
      if (event === 'style.load') this.style._loaded = true
      for (const handler of this.handlers.get(event) ?? []) await handler()
    }
    triggerLayer(event: string, layer: string, properties: Record<string, unknown>) {
      for (const handler of this.layerHandlers.get(`${event}:${layer}`) ?? []) {
        handler({ features: [{ properties }], lngLat: { lng: 11, lat: 47 } })
      }
    }
  }
  return { instances, popupSetHtml, baseStyleState, FakeMap, FakeBounds }
})

vi.mock('maplibre-gl', () => {
  const api = {
    Map: class extends mapMocks.FakeMap {
      constructor(options: Record<string, unknown>) {
        super(options)
        mapMocks.instances.push(this)
      }
    },
    Marker: class {
      setLngLat = vi.fn(() => this)
      addTo = vi.fn(() => this)
      remove = vi.fn()
    },
    Popup: class {
      setLngLat = vi.fn(() => this)
      setHTML = mapMocks.popupSetHtml.mockImplementation(() => this)
      addTo = vi.fn(() => this)
      remove = vi.fn()
    },
    NavigationControl: class {},
    AttributionControl: class FakeAttributionControl {},
    LngLatBounds: mapMocks.FakeBounds,
  }
  return { ...api, default: api }
})

const combinedTrack = {
  type: 'FeatureCollection',
  features: ['child-1', 'child-2'].map((id, i) => ({
    type: 'Feature',
    geometry: {
      type: 'LineString',
      coordinates: [
        [11 + i, 47],
        [11.1 + i, 47.1],
      ],
    },
    properties: { activity_id: id, sport_type: i === 0 ? 'running' : 'cycling', title: id, child_index: i },
  })),
}

vi.mock('@/lib/auth', () => ({
  apiFetch: vi.fn(async () => ({ ok: true, json: async () => combinedTrack })),
}))

vi.mock('@/providers/UserProvider', () => ({
  useUser: () => ({ locale: 'en', units: 'metric' }),
}))

vi.mock('@/hooks/useBaseMapStyle', () => ({
  useBaseMapStyle: () => ({
    style: mapMocks.baseStyleState.style,
    styleKey: mapMocks.baseStyleState.styleKey,
    layerKey: mapMocks.baseStyleState.styleKey.split(':')[0],
    layer: mapMocks.baseStyleState.layer,
    flavor: 'light',
    isLoading: false,
    isFallbackActive: false,
    baseLayers: [],
    overlays: [],
    disabled: [],
  }),
}))

const SUMMIT_LAYER = 'multisport-summits-layer'
const SUMMIT_SOURCE = 'multisport-summits-source'

const summits: MultisportSummitPoi[] = [
  {
    id: 'summary-summit-a',
    category: 'summit',
    name: 'Synthetic Peak',
    lat: 47.05,
    lng: 11.05,
    trackPos: 0.5,
    distM: 30,
    eleM: 2100,
    activityIds: ['child-1'],
  },
  {
    id: 'summary-pass-b',
    category: 'pass',
    name: 'Synthetic Pass',
    lat: 47.05,
    lng: 12.05,
    trackPos: 0.5,
    distM: null,
    eleM: 1800,
    activityIds: ['child-2'],
  },
]

type FakeMapInstance = InstanceType<typeof mapMocks.FakeMap>

async function renderLoaded(props: Partial<Parameters<typeof MultisportMap>[0]> = {}) {
  mapMocks.instances.length = 0
  const view = render(<MultisportMap activityId="parent-1" summits={summits} {...props} />)
  const map = mapMocks.instances[0] as FakeMapInstance
  await act(async () => {
    await map.trigger('style.load')
    await map.trigger('load')
  })
  return { ...view, map }
}

function summitFeatures(map: FakeMapInstance) {
  const data = map.sources.get(SUMMIT_SOURCE)?.data as {
    features: Array<{ properties: Record<string, unknown> }>
  }
  return data.features.map(f => f.properties)
}

describe('MultisportMap summits', () => {
  beforeEach(async () => {
    vi.spyOn(HTMLCanvasElement.prototype, 'getContext').mockReturnValue(null)
    mapMocks.popupSetHtml.mockClear()
    vi.mocked(apiFetch).mockReset()
    vi.mocked(apiFetch).mockImplementation(async () => new Response(JSON.stringify(combinedTrack)))
    await i18n.changeLanguage('en')
  })

  afterEach(() => {
    vi.mocked(apiFetch).mockReset()
    vi.mocked(apiFetch).mockImplementation(async () => new Response(JSON.stringify(combinedTrack)))
    mapMocks.baseStyleState.styleKey = 'osm'
    mapMocks.baseStyleState.style = { version: 8, sources: {}, layers: [] }
    mapMocks.baseStyleState.layer = null
  })

  it.each(['http', 'network'] as const)('shows a track error for a generic %s failure', async failure => {
    if (failure === 'http') vi.mocked(apiFetch).mockResolvedValue(new Response('', { status: 500 }))
    else vi.mocked(apiFetch).mockRejectedValue(new Error('Network unavailable'))

    await renderLoaded()

    expect(screen.getByRole('alert')).toHaveTextContent('The combined track could not be loaded.')
  })

  it('does not turn a successfully loaded empty track into a load error', async () => {
    vi.mocked(apiFetch).mockResolvedValue(new Response(JSON.stringify({ type: 'FeatureCollection', features: [] })))

    await renderLoaded()

    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  })

  it('clears the previous track error when another activity is loaded', async () => {
    vi.mocked(apiFetch).mockResolvedValueOnce(new Response('', { status: 500 }))
    const { rerender } = await renderLoaded()
    expect(screen.getByRole('alert')).toBeInTheDocument()

    rerender(<MultisportMap activityId="parent-2" />)
    const nextMap = mapMocks.instances.at(-1) as FakeMapInstance
    await act(async () => {
      await nextMap.trigger('style.load')
      await nextMap.trigger('load')
    })

    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
    expect(nextMap.getSource('ms-track-0')).toBeDefined()
  })

  it('ignores a late failure after the activity changes', async () => {
    let rejectOld: (error: Error) => void = () => {}
    vi.mocked(apiFetch).mockImplementationOnce(
      () =>
        new Promise((_resolve, reject) => {
          rejectOld = reject
        }),
    )
    mapMocks.instances.length = 0
    const { rerender } = render(<MultisportMap activityId="parent-1" />)
    const oldMap = mapMocks.instances[0] as FakeMapInstance
    let oldLoad: Promise<void>
    act(() => {
      oldLoad = oldMap.trigger('load')
    })

    rerender(<MultisportMap activityId="parent-2" />)
    const nextMap = mapMocks.instances.at(-1) as FakeMapInstance
    await act(async () => {
      await nextMap.trigger('style.load')
      await nextMap.trigger('load')
      rejectOld(new Error('Network unavailable'))
      await oldLoad
    })

    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
    expect(nextMap.getSource('ms-track-0')).toBeDefined()
  })

  it('draws the summits of all sub-activities with the shared track marker look', async () => {
    const { map } = await renderLoaded()

    const layer = map.layerSpecs.get(SUMMIT_LAYER) as { layout: Record<string, unknown> }
    expect(layer).toBeDefined()
    expect(layer.layout['icon-image']).toEqual([
      'case',
      ['==', ['get', 'kind'], 'pass'],
      'pass-visited',
      'summit-visited',
    ])
    expect(layer.layout.visibility).toBe('visible')
    expect(map.setMissingStyleImageResolver).toHaveBeenCalled()
    expect(summitFeatures(map).map(p => [p.name, p.kind, p.ele, p.dimmed])).toEqual([
      ['Synthetic Peak', 'summit', 2100, false],
      ['Synthetic Pass', 'pass', 1800, false],
    ])
  })

  it('keeps the summit markers above the tracks', async () => {
    const { map } = await renderLoaded()

    const summitIdx = map.layerOrder.indexOf(SUMMIT_LAYER)
    expect(summitIdx).toBeGreaterThanOrEqual(0)
    for (const id of map.layerOrder.filter(l => l.startsWith('ms-track-'))) {
      expect(map.layerOrder.indexOf(id)).toBeLessThan(summitIdx)
    }
  })

  it('dims the summits of the other sub-activities while one is hovered', async () => {
    const { map, rerender } = await renderLoaded()

    rerender(<MultisportMap activityId="parent-1" summits={summits} hoveredActivityId="child-2" />)

    expect(summitFeatures(map).map(p => [p.name, p.dimmed])).toEqual([
      ['Synthetic Peak', true],
      ['Synthetic Pass', false],
    ])
  })

  it('shows name, kind and elevation in the popup', async () => {
    const { map } = await renderLoaded()

    map.triggerLayer('click', SUMMIT_LAYER, summitFeatures(map)[0])

    const html = mapMocks.popupSetHtml.mock.calls.at(-1)?.[0] as string
    expect(html).toContain('Synthetic Peak')
    expect(html).toContain(i18n.t('trackMap.poi.summit'))
    expect(html).toMatch(/2,100\s*m/)
  })

  it('offers a summit toggle that survives a base map switch', async () => {
    const { map, rerender } = await renderLoaded()

    fireEvent.click(screen.getByTitle(i18n.t('trackMap.hideSummits')))
    expect(map.setLayoutProperty).toHaveBeenCalledWith(SUMMIT_LAYER, 'visibility', 'none')

    mapMocks.baseStyleState.styleKey = 'topo'
    mapMocks.baseStyleState.style = { version: 8, sources: {}, layers: [], name: 'topo' }
    rerender(<MultisportMap activityId="parent-1" summits={summits} />)
    expect(map.setStyle).toHaveBeenCalled()
    map.setLayoutProperty.mockClear()
    await act(async () => {
      await map.trigger('style.load')
    })

    const relayer = map.layerSpecs.get(SUMMIT_LAYER) as { layout: Record<string, unknown> } | undefined
    const hidden =
      relayer?.layout.visibility === 'none' ||
      map.setLayoutProperty.mock.calls.some(c => c[0] === SUMMIT_LAYER && c[2] === 'none')
    expect(relayer).toBeDefined()
    expect(hidden).toBe(true)
    expect(screen.getByTitle(i18n.t('trackMap.showSummits'))).toHaveAttribute('aria-pressed', 'false')
  })

  it('keeps a summit shared by two sub-activities bright while either is hovered', async () => {
    const shared: MultisportSummitPoi[] = [{ ...summits[0], activityIds: ['child-1', 'child-2'] }]
    const { map, rerender } = await renderLoaded({ summits: shared })

    rerender(<MultisportMap activityId="parent-1" summits={shared} hoveredActivityId="child-2" />)

    expect(summitFeatures(map).map(p => p.dimmed)).toEqual([false])
  })

  it('keeps an open popup and the handlers while a sub-activity is hovered', async () => {
    const { map, rerender } = await renderLoaded()
    const clickHandlers = map.layerHandlers.get(`click:${SUMMIT_LAYER}`)

    rerender(<MultisportMap activityId="parent-1" summits={summits} hoveredActivityId="child-2" />)

    expect(map.layerHandlers.get(`click:${SUMMIT_LAYER}`)).toBe(clickHandlers)
    expect(map.off).not.toHaveBeenCalled()
  })

  it('waits for a new base map style before adding the summit layer again', async () => {
    const { map, rerender } = await renderLoaded()

    // A base switch changes the label rules together with the style.
    mapMocks.baseStyleState.styleKey = 'satellite'
    mapMocks.baseStyleState.style = { version: 8, sources: {}, layers: [], name: 'satellite' }
    mapMocks.baseStyleState.layer = { key: 'satellite', is_system: true, source_kind: 'raster', labels_peaks: false }
    rerender(<MultisportMap activityId="parent-1" summits={summits} />)
    // New data while the new style is still loading must not touch the style.
    rerender(<MultisportMap activityId="parent-1" summits={[summits[0]]} />)
    expect(map.layerSpecs.has(SUMMIT_LAYER)).toBe(false)

    await act(async () => {
      await map.trigger('style.load')
    })
    expect(map.layerSpecs.has(SUMMIT_LAYER)).toBe(true)
    expect(summitFeatures(map).map(p => p.name)).toEqual(['Synthetic Peak'])
  })

  it('labels every summit on a base map without its own summit names', async () => {
    mapMocks.baseStyleState.layer = { key: 'satellite', is_system: true, source_kind: 'raster', labels_peaks: false }
    const { map } = await renderLoaded()

    const layer = map.layerSpecs.get(SUMMIT_LAYER) as { layout: Record<string, unknown[]> }
    // 'all' mode: the label itself, no zoom step that blanks unvisited summits.
    expect(layer.layout['text-field'][0]).toBe('case')
  })

  it('leaves the names to the offline base map', async () => {
    mapMocks.baseStyleState.layer = {
      key: 'offline',
      is_system: true,
      source_kind: 'protomaps_offline',
      labels_peaks: false,
    }
    const { map } = await renderLoaded()

    const layer = map.layerSpecs.get(SUMMIT_LAYER) as { layout: Record<string, unknown[]> }
    expect(layer.layout['text-field'][0]).toBe('step')
  })

  it('shows no summit toggle when the activity has no summits', async () => {
    await renderLoaded({ summits: [] })

    expect(screen.queryByTitle(i18n.t('trackMap.hideSummits'))).not.toBeInTheDocument()
  })
})

describe('MultisportMap controls', () => {
  it('shows the map attribution once', async () => {
    const { map } = await renderLoaded()

    expect(map.options.attributionControl).toEqual({ compact: true })
    const attributionControls = map.addControl.mock.calls.filter(
      ([control]) => (control as object).constructor.name === 'FakeAttributionControl',
    )
    expect(attributionControls).toHaveLength(0)
  })
})

describe('MultisportMap track hover', () => {
  it('fades the other tracks even while tiles are still loading', async () => {
    const { map, rerender } = await renderLoaded()
    map.isStyleLoaded.mockReturnValue(false)
    map.setPaintProperty.mockClear()

    rerender(<MultisportMap activityId="parent-1" summits={summits} hoveredActivityId="child-2" />)

    expect(map.setPaintProperty).toHaveBeenCalledWith('ms-track-0-line', 'line-opacity', 0.15)
    expect(map.setPaintProperty).toHaveBeenCalledWith('ms-track-1-line', 'line-opacity', 1)
  })
})
