import { EventEmitter } from 'node:events'
import type { ReactNode } from 'react'
import { focusManager, onlineManager, QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { act, renderHook, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { MapLayer, UserMapLayer } from '@/api/mapLayers'
import { areaFields } from '@/lib/mapLayerArea'
import { ModalProvider } from '@/lib/modal'
import type { FailedTile } from '@/lib/tileRetry'
import type { TimeStep } from '@/lib/wmsTime'
import * as protocol from '@/lib/radar/protocol'
import { useUncoveredOverlays } from './useUncoveredOverlays'
import { useMapOverlays } from './useMapOverlays'
import { LONGEST_WAIT_MS, planOverlay, RENEW_MS, RETRY_MS, type ShownOverlay } from './drawOverlays'
import { reconcileMapLayerOrder } from './mapLayerOrder'
import type { MapRef } from './mapRef'
import { useLayerPanel } from './useLayerPanel'

vi.mock('@/lib/maplibre', () => ({}))

interface Layer {
  id: string
  type: string
  source: string
  layout: { visibility?: string }
  paint: Record<string, unknown>
}

/** A map that keeps its layers in order and refuses broken sources and layers. */
function fakeMap() {
  const sources = new Map<string, object>()
  const loading = new Set<string>()
  const unasked = new Set<string>()
  const events = new EventEmitter()
  const camera = { lng: 11, zoom: 9 }
  let layers: Layer[] = []
  const byId = (id: string) => layers.find(layer => layer.id === id)
  const insert = (layer: Layer, before?: string) => {
    const at = before ? layers.findIndex(({ id }) => id === before) : layers.length
    if (at < 0) throw new Error(`no layer ${before}`)
    layers.splice(at, 0, layer)
  }
  const map = {
    getLayersOrder: () => layers.map(({ id }) => id),
    getStyle: () => ({ layers }),
    getLayer: byId,
    addLayer: vi.fn((layer: Layer, before?: string) => {
      if (!('broken' in layer.paint)) insert({ ...layer }, before)
    }),
    removeLayer: (id: string) => {
      layers = layers.filter(layer => layer.id !== id)
    },
    moveLayer: (id: string, before?: string) => {
      const layer = byId(id)!
      layers = layers.filter(other => other !== layer)
      insert(layer, before)
    },
    setLayoutProperty: (id: string, _: string, visibility: string) => {
      const { layout, source } = byId(id)!
      layout.visibility = visibility
      if (visibility === 'none') return
      // The map asks for the images of a hidden layer with its next frame.
      unasked.add(source)
      requestAnimationFrame(() => unasked.delete(source))
    },
    getLayoutProperty: (id: string) => byId(id)!.layout.visibility,
    setPaintProperty: (id: string, name: string, value: unknown) => {
      byId(id)!.paint[name] = value
    },
    getSource: (id: string) => sources.get(id),
    getCenter: () => ({ lng: camera.lng, lat: 48 }),
    getZoom: () => camera.zoom,
    isSourceLoaded: (id: string) => unasked.has(id) || !loading.has(id),
    on: (event: string, listener: () => void) => events.on(event, listener),
    off: (event: string, listener: () => void) => events.off(event, listener),
    addSource: vi.fn((id: string, source: object) => {
      if ('broken' in source) return
      sources.set(id, source)
      if ('tiles' in source) loading.add(id)
    }),
    removeSource: (id: string) => {
      if (layers.some(layer => layer.source === id)) throw new Error('source in use')
      sources.delete(id)
      // The map sends this event before it returns.
      events.emit('sourcedata')
    },
  }
  return {
    map,
    sources,
    byId,
    order: () => layers.map(({ id }) => id),
    /** The last image of a source arrives, and the map draws again. */
    finish: async (id: string) => {
      loading.delete(id)
      await act(() => new Promise<void>(resolve => requestAnimationFrame(() => resolve())))
    },
    /** An image of a source cannot be loaded. The map keeps an own listener for errors. */
    fail: (sourceId: string, tile: Partial<FailedTile> = {}) => {
      const failed = { state: 'errored', uses: 1, ...tile }
      events.emit('error', { sourceId, tile: failed })
      return failed
    },
    /** Moves the map to a longitude. */
    moveTo: (lng: number) => {
      camera.lng = lng
      events.emit('moveend')
    },
    zoomTo: (zoom: number) => {
      camera.zoom = zoom
      events.emit('zoomend')
    },
    /** The map has drawn everything it needs. */
    rest: () => events.emit('idle'),
    /** A new base map: everything else is gone. */
    reset: (...ids: string[]) => {
      sources.clear()
      layers = ids.map(id => ({ id, type: 'line', source: 'base', layout: {}, paint: {} }))
    },
  }
}

const instance = (id: number, extra: Partial<MapLayer> = {}): MapLayer => ({
  id,
  key: `style-${id}`,
  role: 'overlay',
  name: `Style ${id}`,
  source_kind: 'vector_style',
  style_url: `https://maps.example.org/${id}.json`,
  default_opacity: 100,
  scope: 'instance',
  is_system: false,
  enabled: true,
  sort_order: id,
  proxy_through_backend: false,
  labels_peaks: false,
  created_at: '',
  updated_at: '',
  ...extra,
})
const own = (id: number, extra: Partial<UserMapLayer> = {}) => instance(id, extra) as unknown as UserMapLayer

const line = (id: string, paint = {}) => ({ id, type: 'line', source: 'data', 'source-layer': id, paint })
const styleOf = (name: string, layers: object[]) => ({
  version: 8,
  sources: { data: { type: 'vector', url: `https://tiles.example.org/${name}.json` } },
  layers,
})

describe('overlays on the main map', () => {
  let answers: Record<string, () => Response | Promise<Response>>
  beforeEach(() => {
    localStorage.clear()
    const json = (value: object) => () => new Response(JSON.stringify(value))
    answers = {
      1: json(styleOf('one', [line('a', { 'line-opacity': 0.5 }), line('b')])),
      2: json(styleOf('two', [line('a')])),
    }
    vi.stubGlobal(
      'fetch',
      vi.fn(async (url: string) => answers[/(\d+)\.json$/.exec(url)![1]]()),
    )
  })
  afterEach(() => {
    onlineManager.setOnline(true)
    focusManager.setFocused(undefined)
    vi.unstubAllGlobals()
  })

  function setup({
    catalog = [],
    mine = [],
    caps = {},
  }: {
    catalog?: MapLayer[]
    mine?: UserMapLayer[]
    caps?: object
  }) {
    const client = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity } } })
    // The cache tells the page of a change with a delay.
    const change = (key: string[], value: unknown) =>
      act(async () => {
        client.setQueryData(key, value)
        await new Promise(resolve => setTimeout(resolve))
      })
    const setLayers = (layers: MapLayer[]) => change(['map-layers'], { layers, system_visibility: {} })
    const setOwn = (layers: UserMapLayer[]) => change(['user-map-layers', 'anon'], layers)
    client.setQueryData(['capabilities'], caps)
    client.setQueryData(['map-layers'], { layers: catalog, system_visibility: {} })
    client.setQueryData(['user-map-layers', 'anon'], mine)
    const fake = fakeMap()
    fake.reset('land', 'heatmap-lines')
    const mapRef = { current: fake.map } as unknown as MapRef
    const { result, rerender } = renderHook(version => useLayerPanel(mapRef, version), {
      initialProps: 1,
      wrapper: ({ children }: { children: ReactNode }) => (
        <QueryClientProvider client={client}>
          <MemoryRouter>
            <ModalProvider>{children}</ModalProvider>
          </MemoryRouter>
        </QueryClientProvider>
      ),
    })
    const panel = () => result.current.panel
    const times = () => result.current.times
    const arrange = () => reconcileMapLayerOrder(mapRef.current!, result.current.applyOrder)
    /** How often a layer with a coverage map was added. */
    const addedCoverage = () => fake.map.addLayer.mock.calls.filter(([{ id }]) => id.startsWith('coverage-')).length
    return { ...fake, addedCoverage, client, panel, times, rerender, setLayers, setOwn, arrange }
  }

  const A1 = 'user-user-overlay-1:a'
  const B1 = 'user-user-overlay-1:b'
  const A2 = 'user-user-overlay-2:a'

  it('keeps two styles with the same names apart and removes one without a trace', async () => {
    const { sources, order, setOwn } = setup({ mine: [own(1), own(2)] })
    await waitFor(() => expect(order()).toHaveLength(5))
    expect([...sources]).toEqual([
      ['user-user-overlay-1:data', { type: 'vector', url: 'https://tiles.example.org/one.json' }],
      ['user-user-overlay-2:data', { type: 'vector', url: 'https://tiles.example.org/two.json' }],
    ])
    await setOwn([own(2)])
    expect(order()).not.toContain(A1)
    expect(order()).not.toContain(B1)
    expect([...sources.keys()]).toEqual(['user-user-overlay-2:data'])
    await setOwn([own(2, { enabled: false })])
    expect(order()).toEqual(['land', 'heatmap-lines'])
    expect(sources.size).toBe(0)
  })

  it('names the layers that show nothing until the map is closer', async () => {
    const raster = { source_kind: 'raster_tiles', url_template: 'https://tiles.example.org/{z}/{x}/{y}.png' } as const
    const near = { ...raster, min_zoom: 12 }
    const { sources, panel, zoomTo, setOwn } = setup({
      catalog: [instance(3, near)],
      mine: [own(1, near), own(2, { ...raster, min_zoom: 5 }), own(4, { ...near, enabled: false })],
    })
    await waitFor(() => expect(sources.size).toBe(3))
    // The map library fills in the size of the images.
    for (const source of sources.values()) Object.assign(source, { roundZoom: true })
    act(() => zoomTo(8))
    expect([...panel().tooFarOut]).toEqual(['user-1'])
    await act(async () => panel().onToggleSystemOverlay('style-3', true))
    act(() => zoomTo(10))
    expect([...panel().tooFarOut]).toEqual(['user-1', 'instance-style-3'])
    const before = panel().tooFarOut
    act(() => zoomTo(10.4))
    expect(panel().tooFarOut).toBe(before)
    act(() => zoomTo(10.5))
    expect(panel().tooFarOut.size).toBe(0)
    act(() => zoomTo(8))
    await setOwn([])
    act(() => zoomTo(9))
    expect([...panel().tooFarOut]).toEqual(['instance-style-3'])
  })

  it('names a group of coverage maps that shows nothing until the map is closer', async () => {
    const { panel, zoomTo } = setup({ caps: { coverage_tiles: true } })
    act(() => panel().onCoverageUpdate('nature', { enabled: true }))
    act(() => zoomTo(6))
    expect([...panel().tooFarOut]).toEqual(['coverage-nature'])
    act(() => zoomTo(8))
    expect(panel().tooFarOut.size).toBe(0)
  })

  it('moves all layers of an own overlay together', async () => {
    const { order, panel, arrange } = setup({ mine: [own(1), own(2)] })
    await waitFor(() => expect(order()).toEqual(['land', A2, A1, B1, 'heatmap-lines']))
    act(() => panel().onMoveTo('user-2', 'user-1'))
    arrange()
    expect(order()).toEqual(['land', A1, B1, A2, 'heatmap-lines'])
    act(() => panel().onMoveTo('user-1', null, 'above'))
    arrange()
    expect(order()).toEqual(['land', A2, 'heatmap-lines', A1, B1])
  })

  it('keeps the order of the lower zone when the user has put places of Skadia into it', async () => {
    const { map, order, panel, arrange } = setup({ mine: [own(2)] })
    await waitFor(() => expect(order()).toContain(A2))
    map.addLayer({ id: 'pois-layer', type: 'circle', source: 'base', layout: {}, paint: {} })
    act(() => panel().onMoveTo('amenities', null, 'below'))
    act(() => panel().onMoveTo('user-2', 'amenities'))
    for (const _ of ['first', 'again']) {
      arrange()
      expect(order()).toEqual(['land', 'pois-layer', A2, 'heatmap-lines'])
    }
  })

  it('keeps the order of the lower zone when newer coverage maps are loaded', async () => {
    const { map, order, panel, arrange, client, addedCoverage } = setup({ caps: { coverage_tiles: true } })
    act(() => panel().onMoveTo('amenities', null, 'below'))
    map.addLayer({ id: 'pois-layer', type: 'circle', source: 'base', layout: {}, paint: {} })
    arrange()
    const before = order()
    expect(before[1]).toBe('pois-layer')
    const added = addedCoverage()
    act(() => client.setQueryData(['coverage-info'], { buildTimestamp: '2031-05-01T00:00:00Z' }))
    await waitFor(() => expect(addedCoverage()).toBeGreaterThan(added))
    expect(order()).toEqual(before)
  })

  it('multiplies the opacity of the style with the one of the user', async () => {
    const { byId, map, panel, setOwn } = setup({ mine: [own(1, { default_opacity: 80 })] })
    await waitFor(() => expect(byId(A1)?.paint).toEqual({ 'line-opacity': 0.4 }))
    expect(byId(B1)?.paint).toEqual({ 'line-opacity': 0.8 })
    act(() => panel().onLiveOpacityPreview(1, 50))
    await waitFor(() => expect(byId(A1)?.paint).toEqual({ 'line-opacity': 0.25 }))
    await setOwn([own(1, { default_opacity: 100 })])
    expect(byId(B1)?.paint).toEqual({ 'line-opacity': 1 })
    expect(map.addSource).toHaveBeenCalledTimes(1)
  })

  it('leaves the map alone when only the name of an overlay changes', async () => {
    const { map, order, setOwn } = setup({ mine: [own(1)] })
    await waitFor(() => expect(order()).toContain(A1))
    map.addLayer.mockClear()
    await setOwn([own(1, { name: 'New name' })])
    expect(map.addLayer).not.toHaveBeenCalled()
  })

  it('names the overlays with times that have no data in the middle of the map', async () => {
    const timed = {
      source_kind: 'raster_tiles',
      style_url: undefined,
      url_template: 'https://maps.example.org/wms?LAYERS=rain&BBOX={bbox-epsg-3857}&TIME={time}',
      time_mode: 'wms',
    } as const
    const { times, moveTo, setOwn } = setup({
      mine: [own(1, { ...timed, ...areaFields([1, 45, 19, 56]) }), own(2, timed)],
    })
    await waitFor(() => expect(times().layers).toHaveLength(2))
    expect(times().uncovered).toEqual([])
    act(() => moveTo(20))
    expect(times().uncovered).toEqual(['user-user-overlay-1'])
    const before = times().uncovered
    act(() => moveTo(30))
    expect(times().uncovered).toBe(before)
    act(() => moveTo(371))
    expect(times().uncovered).toEqual([])
    act(() => moveTo(20))
    await setOwn([own(2, timed)])
    expect(times().uncovered).toEqual([])
  })

  it('keeps canonical weather map names and only shows times for visible overlays', async () => {
    const radar = instance(1, {
      key: 'dwd_rain_radar',
      name: 'Rain radar',
      is_system: true,
      source_kind: 'raster_tiles',
      style_url: undefined,
      url_template: 'https://maps.example.org/wms?LAYERS=rain&BBOX={bbox-epsg-3857}&TIME={time}',
      time_mode: 'wms',
    })
    const { byId, panel, times } = setup({ catalog: [radar] })
    expect(panel().systemOverlays.map(({ name }) => name)).toEqual(['Rain radar'])
    // The map loads nothing for a hidden layer.
    const visible = () => byId('instance-dwd_rain_radar')?.layout.visibility
    expect(visible()).toBe('none')
    expect(times().layers).toEqual([])
    act(() => panel().onToggleSystemOverlay('dwd_rain_radar', true))
    await waitFor(() => expect(visible()).toBe('visible'))
    expect(times().layers.map(({ name }) => name)).toEqual(['Rain radar'])
    const timed = times().layers
    act(() => panel().onSetSystemOverlayOpacity('dwd_rain_radar', 80))
    expect(times().layers).toBe(timed)
    act(() => times().onSetTime('instance-dwd_rain_radar', { value: '2031-05-01T12:10:00Z', at: 0, precision: 'time' }))
    expect(times().layers).toBe(timed)
    act(() => times().onSetTime('instance-dwd_rain_radar', null))
    act(() => panel().onToggleSystemOverlay('dwd_rain_radar', false))
    expect([visible(), times().layers]).toEqual(['none', []])
    expect(fetch).not.toHaveBeenCalled()
  })

  it('loads an overlay of the instance once it is switched on and keeps it for the session', async () => {
    const { byId, order, panel } = setup({ catalog: [instance(1), instance(2)] })
    expect(fetch).not.toHaveBeenCalled()
    act(() => panel().onToggleSystemOverlay('style-1', true))
    expect(panel().overlayStatus['instance-style-1'].loading).toBe(true)
    await waitFor(() => expect(byId('instance-style-1:a')?.layout.visibility).toBe('visible'))
    act(() => panel().onSetSystemOverlayOpacity('style-1', 50))
    expect(byId('instance-style-1:a')?.paint).toEqual({ 'line-opacity': 0.25 })
    act(() => panel().onToggleSystemOverlay('style-1', false))
    expect(byId('instance-style-1:b')?.layout.visibility).toBe('none')
    act(() => panel().onToggleSystemOverlay('style-1', true))
    expect(byId('instance-style-1:b')?.layout.visibility).toBe('visible')
    expect(fetch).toHaveBeenCalledTimes(1)
    expect(order()).toEqual(['land', 'instance-style-1:a', 'instance-style-1:b', 'heatmap-lines'])
  })

  it('keeps the overlays of the instance in their order below all others, whichever loads first', async () => {
    const raster = instance(3, { source_kind: 'raster_tiles', url_template: 'https://t.example.org/{z}/{x}/{y}.png' })
    const { order, panel, setLayers } = setup({ catalog: [instance(1), instance(2), raster], mine: [own(1)] })
    await waitFor(() => expect(order()).toEqual(['land', 'instance-style-3', A1, B1, 'heatmap-lines']))
    act(() => panel().onToggleSystemOverlay('style-2', true))
    await waitFor(() => expect(order()).toContain('instance-style-2:a'))
    act(() => panel().onToggleSystemOverlay('style-1', true))
    await waitFor(() => expect(order()).toContain('instance-style-1:a'))
    const [one, two, three] = [
      ['instance-style-1:a', 'instance-style-1:b'],
      ['instance-style-2:a'],
      ['instance-style-3'],
    ]
    expect(order()).toEqual(['land', ...one, ...two, ...three, A1, B1, 'heatmap-lines'])
    await setLayers([instance(2, { sort_order: 0 }), { ...raster, sort_order: 1 }, instance(1, { sort_order: 2 })])
    expect(order()).toEqual(['land', ...two, ...three, ...one, A1, B1, 'heatmap-lines'])
  })

  it('puts an overlay of the instance below the activities while a route is planned', async () => {
    const { order, panel, reset } = setup({ catalog: [instance(2)] })
    reset('land', 'heatmap-lines', 'route-planner-line-casing')
    act(() => panel().onToggleSystemOverlay('style-2', true))
    await waitFor(() =>
      expect(order()).toEqual(['land', 'instance-style-2:a', 'heatmap-lines', 'route-planner-line-casing']),
    )
  })

  it.each([
    ['without activities', []],
    ['below the fog', ['terra-fog-ring-0']],
  ])('keeps the own overlays in their order %s, whichever loads first', async (_, foreground) => {
    let answer: (response: Response) => void = () => {}
    answers[1] = () => new Promise(resolve => (answer = resolve))
    const { order, reset, panel, arrange } = setup({ mine: [own(1), own(2)] })
    reset('land', ...foreground)
    await waitFor(() => expect(order()).toContain(A2))
    answer(new Response(JSON.stringify(styleOf('one', [line('a')]))))
    await waitFor(() => expect(order()).toEqual(['land', A2, A1, ...foreground]))
    act(() => panel().onMoveTo('user-2', 'user-1'))
    arrange()
    expect(order()).toEqual(['land', A1, A2, ...foreground])
  })

  it('changes a raster overlay in place and replaces it only for another address', async () => {
    const raster = (extra: Partial<UserMapLayer>) =>
      own(1, { source_kind: 'raster_tiles', url_template: 'https://t.example.org/{z}/{x}/{y}.png', ...extra })
    const { byId, map, order, setOwn, sources } = setup({ mine: [raster({})] })
    const id = 'user-user-overlay-1'
    await waitFor(() => expect(order()).toContain(id))
    await setOwn([raster({ default_opacity: 50 })])
    expect(byId(id)?.paint).toEqual({ 'raster-opacity': 0.5 })
    expect(map.addSource).toHaveBeenCalledTimes(1)
    await setOwn([raster({ url_template: 'https://new.example.org/{z}/{x}/{y}.png' })])
    expect(sources.get(id)).toMatchObject({ tiles: ['https://new.example.org/{z}/{x}/{y}.png'] })
    expect(order().filter(layer => layer === id)).toHaveLength(1)
    await setOwn([raster({ min_zoom: 9, max_zoom: 8 })])
    expect(order()).not.toContain(id)
    expect(sources.size).toBe(0)
  })

  it('hides an overlay at no opacity', async () => {
    const { byId, panel } = setup({ mine: [own(1)] })
    await waitFor(() => expect(byId(A1)?.layout.visibility).toBe('visible'))
    act(() => panel().onLiveOpacityPreview(1, 0))
    await waitFor(() => expect(byId(A1)?.layout.visibility).toBe('none'))
    act(() => panel().onLiveOpacityPreview(1, 5))
    await waitFor(() => expect(byId(A1)?.layout.visibility).toBe('visible'))
  })

  it('names the reason when the map refuses everything, and does not try again on its own', async () => {
    const broken = { ...styleOf('one', [line('a')]), sources: { data: { type: 'vector', tiles: ['/t'], broken: 1 } } }
    answers[1] = () => new Response(JSON.stringify(broken))
    const { map, panel, setOwn } = setup({ mine: [own(1)] })
    const status = () => panel().overlayStatus['user-user-overlay-1']
    await waitFor(() => expect(status().problem).toBe('nothing_left'))
    act(() => panel().onLiveOpacityPreview(1, 50))
    await setOwn([own(1, { default_opacity: 40 })])
    expect(map.addSource).toHaveBeenCalledTimes(1)
    // The count belongs to the old address.
    answers[2] = () => new Response('', { status: 403 })
    await setOwn([own(1, { style_url: 'https://maps.example.org/2.json' })])
    await waitFor(() => expect(status()).toMatchObject({ problem: 'refused', otherLayers: 0 }))
  })

  it('says at once that a style cannot be loaded and tries again when the network is back', async () => {
    onlineManager.setOnline(false)
    answers[1] = () => Promise.reject(new TypeError('Failed to fetch'))
    const { order, panel } = setup({ mine: [own(1)] })
    await waitFor(() => expect(panel().overlayStatus['user-user-overlay-1'].problem).toBe('unreachable'))
    act(() => focusManager.setFocused(false))
    act(() => focusManager.setFocused(true))
    expect(fetch).toHaveBeenCalledTimes(1)
    answers[1] = answers[2]
    act(() => onlineManager.setOnline(true))
    await waitFor(() => expect(order()).toContain(A1))
  })

  describe('with a choice of times', () => {
    const rain = {
      source_kind: 'raster_tiles',
      style_url: undefined,
      time_mode: 'wms',
      url_template: 'https://maps.example.org/wms?TIME={time}&BBOX={bbox-epsg-3857}',
      default_opacity: 80,
    } as const
    const RAIN = 'user-user-overlay-1'
    const at = (time: string) => `${RAIN}:${time}`

    async function rainMap() {
      const page = setup({ catalog: [instance(3, rain)], mine: [own(1, rain)] })
      await waitFor(() => expect(page.order()).toEqual(['land', 'instance-style-3', RAIN, 'heatmap-lines']))
      await page.finish(RAIN)
      const choose = (time: string | null) =>
        act(() => page.times().onSetTime(RAIN, time === null ? null : { value: time, at: 0, precision: 'time' }))
      /** The layers of the overlay with their opacity. */
      const shown = () =>
        page
          .order()
          .filter(id => id.startsWith(RAIN))
          .map(id => [id, page.byId(id)!.paint['raster-opacity']])
      return { ...page, choose, shown }
    }

    describe('when the browser knows the current observation', () => {
      const id = 'instance-style-1'
      const second = id + ':current'
      const first: TimeStep = { value: '10:00', at: Date.UTC(2031, 0, 1, 10), precision: 'time' }
      const newer = { ...first, value: '10:05', at: first.at + RENEW_MS }

      beforeEach(() => {
        vi.useFakeTimers({ toFake: ['Date', 'setInterval', 'clearInterval'], now: first.at })
      })
      afterEach(() => vi.useRealTimers())

      // The refresh interval is simulated. Poll on the real clock without
      // advancing the observation time or the five-minute boundary.
      const until = (check: () => void) => vi.waitFor(check, { interval: 0 })

      function boundMap(latest: NonNullable<ShownOverlay['latest']>, visible = true) {
        const fake = fakeMap()
        const mapRef = { current: fake.map } as unknown as MapRef
        const order = { current: () => {} }
        const client = new QueryClient()
        const entry: ShownOverlay = { layer: instance(1, rain), visible, opacity: 80, time: null, latest }
        const { result, rerender } = renderHook((shown: ShownOverlay[]) => useMapOverlays(mapRef, 1, shown, order), {
          initialProps: [entry],
          wrapper: ({ children }: { children: ReactNode }) => (
            <QueryClientProvider client={client}>{children}</QueryClientProvider>
          ),
        })
        return {
          ...fake,
          change: (props: Partial<ShownOverlay>) => rerender([{ ...entry, ...props }]),
          progress: () => result.current.progress,
          pass: async (ms = RENEW_MS) =>
            act(async () => {
              await vi.advanceTimersByTimeAsync(ms)
            }),
        }
      }

      it('plans only visible current sources and keeps the displayed image during a lookup', () => {
        const entry: ShownOverlay = {
          layer: instance(1, rain),
          latest: async () => first,
          visible: true,
          opacity: 80,
          time: null,
        }
        const lookup = { image: first, checkedAt: first.at, missing: false }
        expect(planOverlay({ ...entry, visible: false }, undefined, lookup)).toBeUndefined()
        expect(planOverlay(entry)).toBeUndefined()
        const current = planOverlay(entry, undefined, lookup)!
        const choice = planOverlay({ ...entry, time: '09:55' })!
        const drawing = { overlay: choice.overlay, time: choice.time, since: first.at, failed: new Set<FailedTile>() }
        const former = { ...drawing, overlay: current.overlay, time: null }
        const pending = planOverlay(entry, { ...choice, drawing, former })
        expect(pending?.time).toBeNull()
        expect(pending?.overlay).toBe(current.overlay)
      })

      it('shows the same slow indicator during the first listing as for tiles', async () => {
        let now = 0
        const clock = vi.spyOn(performance, 'now').mockImplementation(() => (now += 600))
        try {
          const { progress, change } = boundMap(() => new Promise(() => {}))
          expect(progress().slow).toEqual([])
          await until(() => expect(progress().slow).toEqual([id]))
          change({ visible: false })
          await until(() => expect(progress().slow).toEqual([]))
        } finally {
          clock.mockRestore()
        }
      })

      it('keeps the visible coverage key while changing times and when going back before the tiles arrive', async () => {
        const latest = vi
          .fn()
          .mockResolvedValueOnce(first)
          .mockImplementation(() => new Promise(() => {}))
        const { change, progress, finish, sources, map } = boundMap(latest)
        await until(() => expect(sources.has(id)).toBe(true))
        await finish(id)
        const coverage = vi.spyOn(protocol, 'radarUncovered').mockImplementation(key => key !== '09:50')
        const layers = [instance(1, { source_kind: 'radar_composite' })]
        const ref = { current: map } as unknown as MapRef
        const check = renderHook(() => useUncoveredOverlays(ref, 1, layers, progress()))
        expect(check.result.current).toEqual([id])
        expect(progress().displayed[id]).toBe(first.value)
        change({ time: '09:55' })
        await until(() => expect(progress().current).toEqual({}))
        expect(progress().displayed[id]).toBe(first.value)
        check.rerender()
        expect(check.result.current).toEqual([id])
        change({ time: null })
        await until(() => expect(latest).toHaveBeenCalledTimes(2))
        await until(() => expect(progress().current[id]?.image).toEqual(first))
        expect([...sources.keys()]).toEqual([id])
        change({ time: '09:55' })
        await finish(id + ':09:55')
        change({ time: '09:50' })
        await until(() => expect(progress().inView).toEqual({}))
        expect(progress().displayed[id]).toBe('09:55')
        check.rerender()
        expect(check.result.current).toEqual([id])
        expect(coverage).toHaveBeenLastCalledWith('09:55', expect.anything())
        await finish(id + ':09:50')
        check.rerender()
        expect(check.result.current).toEqual([])
        coverage.mockRestore()
        expect(progress().displayed[id]).toBe('09:50')
      })

      it('does not pass a chosen time off as the current state while that cannot be found', async () => {
        let now = 0
        const clock = vi.spyOn(performance, 'now').mockImplementation(() => (now += 600))
        let fail = (_: Error) => {}
        const latest = vi.fn(() => new Promise<TimeStep>((_, reject) => (fail = reject)))
        try {
          const { change, finish, pass, progress, sources } = boundMap(latest)
          change({ time: '09:55' })
          await finish(id + ':09:55')
          expect(progress().inView).toEqual({ [id]: '09:55' })
          change({ time: null })
          // The chosen time stays in view while the listing loads, and the panel says so.
          await until(() => expect(progress().slow).toEqual([id]))
          expect([...sources.keys()]).toEqual([id + ':09:55'])
          const calls = latest.mock.calls.length
          await act(async () => fail(new Error('unreachable')))
          await until(() => expect(progress().incomplete).toEqual([id]))
          expect(sources.size).toBe(0)
          expect(progress().displayed).toEqual({})
          // The message stays during the next attempt.
          await pass(RETRY_MS)
          await until(() => expect(latest.mock.calls.length).toBeGreaterThan(calls))
          expect(progress().incomplete).toEqual([id])
          expect(progress().slow).toEqual([])
        } finally {
          clock.mockRestore()
        }
      })

      it('starts the newest observation once a renewal releases its source', async () => {
        const last = { ...first, value: '10:10', at: newer.at + RENEW_MS }
        const latest = vi.fn().mockResolvedValueOnce(first).mockResolvedValueOnce(newer).mockResolvedValue(last)
        const { finish, pass, progress, sources } = boundMap(latest)
        await until(() => expect(sources.has(id)).toBe(true))
        await finish(id)
        await pass()
        await until(() => expect(sources.has(second)).toBe(true))
        await pass()
        await until(() => expect(latest).toHaveBeenCalledTimes(3))
        await finish(second)
        await until(() =>
          expect(sources.get(id)).toMatchObject({
            tiles: ['https://maps.example.org/wms?TIME=10:10&BBOX={bbox-epsg-3857}'],
          }),
        )
        expect(progress().displayed[id]).toBe(newer.value)
        await finish(id)
        expect(progress().current[id]?.image).toEqual(last)
      })

      it('keeps the image on camera moves and switches its timestamp together with its tiles', async () => {
        const latest = vi.fn().mockResolvedValueOnce(first).mockResolvedValue(newer)
        const { change, moveTo, rest, finish, pass, progress, sources, byId } = boundMap(latest, false)
        expect(latest).not.toHaveBeenCalled()
        change({ visible: true })
        await until(() => expect(sources.has(id)).toBe(true))
        expect(progress().current).toEqual({})
        await finish(id)
        expect(progress().current[id]?.image).toEqual(first)
        act(() => {
          moveTo(13)
          rest()
        })
        await pass(RENEW_MS - 1)
        expect(latest).toHaveBeenCalledTimes(1)
        expect(sources.get(id)).toMatchObject({
          tiles: ['https://maps.example.org/wms?TIME=10:00&BBOX={bbox-epsg-3857}'],
        })
        await pass(1)
        await until(() => expect(sources.has(second)).toBe(true))
        expect(byId(second)?.paint['raster-opacity']).toBe(0)
        expect(progress().current[id]?.image).toEqual(first)
        expect(sources.get(second)).toMatchObject({
          tiles: ['https://maps.example.org/wms?TIME=10:05&BBOX={bbox-epsg-3857}'],
        })
        await finish(second)
        expect(sources.has(id)).toBe(false)
        expect(progress().current[id]?.image).toEqual(newer)
        expect(byId(second)?.paint['raster-opacity']).toBe(0.8)
      })

      it.each([first, newer])('only fills gaps when the list has no image newer than $value', async image => {
        const latest = vi.fn().mockResolvedValueOnce(image).mockResolvedValue(first)
        const { finish, fail, pass, progress, map, sources } = boundMap(latest)
        await until(() => expect(sources.has(id)).toBe(true))
        await finish(id)
        await pass()
        await until(() => expect(latest).toHaveBeenCalledTimes(2))
        expect(map.addSource).toHaveBeenCalledTimes(1)
        fail(id)
        await until(() => expect(progress().incomplete).toEqual([id]))
        await pass()
        await until(() => expect(sources.has(second)).toBe(true))
        expect(progress().incomplete).toEqual([id])
        expect(sources.get(second)).toMatchObject({
          tiles: [`https://maps.example.org/wms?TIME=${image.value}&BBOX={bbox-epsg-3857}`],
        })
        await finish(second)
        expect(progress().incomplete).toEqual([])
        expect(progress().current[id]?.image).toEqual(image)
      })

      it('reports an initial listing failure, retains a previous image and ages it by observation time', async () => {
        const latest = vi
          .fn()
          .mockResolvedValueOnce(undefined)
          .mockResolvedValueOnce(first)
          .mockRejectedValue(new Error('offline'))
        const { finish, pass, progress, sources } = boundMap(latest)
        await until(() => expect(progress().incomplete).toEqual([id]))
        expect(sources.size).toBe(0)
        await pass(RETRY_MS - 1)
        expect(latest).toHaveBeenCalledTimes(1)
        await pass(1)
        await until(() => expect(sources.has(id)).toBe(true))
        await finish(id)
        await pass(6 * RENEW_MS - RETRY_MS)
        expect(progress().current[id]?.ageMinutes).toBeUndefined()
        await pass(60000)
        await until(() => expect(progress().current[id]).toEqual({ image: first, ageMinutes: 31 }))
        expect(progress()).toMatchObject({ incomplete: [], outdated: {} })
        expect([...sources.keys()]).toEqual([id])
      })

      it('drops the chosen time from the current label and cancels outstanding lookups when switched off', async () => {
        const latest = vi.fn((_signal: AbortSignal) => new Promise<TimeStep>(() => {})).mockResolvedValueOnce(first)
        const { change, finish, progress, sources } = boundMap(latest)
        await until(() => expect(sources.has(id)).toBe(true))
        await finish(id)
        change({ time: '09:55' })
        await finish(id + ':09:55')
        expect(progress().current).toEqual({})
        change({ time: null })
        await until(() => expect(latest).toHaveBeenCalledTimes(2))
        expect(progress().current).toEqual({})
        expect(sources.has(id + ':09:55')).toBe(true)
        change({ visible: false })
        expect(latest.mock.calls[1][0].aborted).toBe(true)
        expect(sources.size).toBe(0)
      })
    })

    it('shows a time when all of it is there, in the same place', async () => {
      const { byId, choose, shown, finish, order, sources } = await rainMap()
      expect(sources.get(RAIN)).toMatchObject({ tiles: ['https://maps.example.org/wms?BBOX={bbox-epsg-3857}'] })
      choose('10:00')
      expect(sources.get(at('10:00'))).toMatchObject({
        tiles: ['https://maps.example.org/wms?TIME=10:00&BBOX={bbox-epsg-3857}'],
      })
      expect(shown()).toEqual([
        [at('10:00'), 0],
        [RAIN, 0.8],
      ])
      await finish(at('10:00'))
      expect(shown()).toEqual([[at('10:00'), 0.8]])
      // Fading in would show the map below for a moment.
      expect(byId(at('10:00'))!.paint['raster-opacity-transition']).toEqual({ duration: 0 })
      expect(order()).toEqual(['land', 'instance-style-3', at('10:00'), 'heatmap-lines'])
      expect(sources.has(RAIN)).toBe(false)
      choose(null)
      await finish(RAIN)
      expect(shown()).toEqual([[RAIN, 0.8]])
    })

    it('says that images are missing until the map shows another place', async () => {
      const { fail, rest, times } = await rainMap()
      const tile = fail(RAIN)
      await waitFor(() => expect(times().incomplete).toEqual([RAIN]))
      tile.uses = 0
      rest()
      await waitFor(() => expect(times().incomplete).toEqual([]))
    })

    it('stops loading a time that was passed', async () => {
      const { choose, shown, finish, sources } = await rainMap()
      choose('10:00')
      choose('11:00')
      expect(sources.has(at('10:00'))).toBe(false)
      expect(shown()).toEqual([
        [at('11:00'), 0],
        [RAIN, 0.8],
      ])
      choose('12:00')
      expect(shown()).toEqual([
        [at('12:00'), 0],
        [RAIN, 0.8],
      ])
      // Back to what is still shown.
      choose(null)
      expect(shown()).toEqual([[RAIN, 0.8]])
      await finish(RAIN)
      expect(shown()).toEqual([[RAIN, 0.8]])
    })

    it('says when a time takes long and shows what is there in the end', async () => {
      const { choose, shown, finish, times } = await rainMap()
      let now = 0
      let frame = 0
      const clock = vi.spyOn(performance, 'now').mockImplementation(() => (now += frame))
      choose('10:00')
      expect(times().slow).toEqual([])
      expect(times().inView).toEqual({})
      // Time without frames, as in a tab in the background, does not count.
      now += 10 * LONGEST_WAIT_MS
      frame = 600
      await waitFor(() => expect(times().slow).toEqual([RAIN]))
      expect(shown()).toContainEqual([RAIN, 0.8])
      // Some images take longer.
      await waitFor(() => expect(shown()).toEqual([[at('10:00'), 0.8]]))
      expect(times().inView).toEqual({})
      expect(now).toBeGreaterThan(11 * LONGEST_WAIT_MS - 1000)
      expect(times().slow).toEqual([RAIN])
      await finish(at('10:00'))
      await waitFor(() => expect(times().slow).toEqual([]))
      expect(times().inView).toEqual({ [RAIN]: '10:00' })
      expect(shown()).toEqual([[at('10:00'), 0.8]])
      clock.mockRestore()
    })

    it('says when the current state takes long after it was switched on', async () => {
      const { finish, setOwn, times } = await rainMap()
      let now = 0
      const clock = vi.spyOn(performance, 'now').mockImplementation(() => (now += 600))
      expect(times().slow).toEqual([])
      await setOwn([own(1, rain), own(2, rain)])
      await waitFor(() => expect(times().slow).toEqual(['user-user-overlay-2']))
      await finish('user-user-overlay-2')
      await waitFor(() => expect(times().slow).toEqual([]))
      clock.mockRestore()
    })

    it('also when an overlay of the instance is shown that the map knew but had not loaded', async () => {
      const { finish, panel, times } = await rainMap()
      let now = 0
      const clock = vi.spyOn(performance, 'now').mockImplementation(() => (now += 600))
      act(() => panel().onToggleSystemOverlay('style-3', true))
      await waitFor(() => expect(times().slow).toEqual(['instance-style-3']))
      await finish('instance-style-3')
      await waitFor(() => expect(times().slow).toEqual([]))
      clock.mockRestore()
    })

    describe('renews the current state', () => {
      const AGAIN = at('current')
      let visibility: ReturnType<typeof vi.spyOn>
      beforeEach(() => {
        visibility = vi.spyOn(document, 'visibilityState', 'get').mockReturnValue('visible')
        vi.useFakeTimers({ toFake: ['Date'] })
      })
      afterEach(() => {
        vi.useRealTimers()
        visibility.mockRestore()
      })
      /** The page looks every now and then, and when the user returns to it. */
      const pass = (ms: number) => {
        vi.setSystemTime(Date.now() + ms)
        act(() => void document.dispatchEvent(new Event('visibilitychange')))
      }

      it('every few minutes, and keeps the former images until all new ones are there', async () => {
        const { choose, finish, shown, times } = await rainMap()
        vi.useFakeTimers({ toFake: ['Date', 'setInterval', 'clearInterval'] })
        // The page begins to look with this change.
        choose('10:00')
        choose(null)
        await finish(RAIN)
        act(() => void vi.advanceTimersByTime(RENEW_MS - 30_000))
        expect(shown()).toEqual([[RAIN, 0.8]])
        act(() => void vi.advanceTimersByTime(30_000))
        expect(shown()).toEqual([
          [AGAIN, 0],
          [RAIN, 0.8],
        ])
        // It takes as long as it takes, and that is no reason for a message yet.
        pass(LONGEST_WAIT_MS)
        expect(shown()).toHaveLength(2)
        expect(times()).toMatchObject({ slow: [], outdated: {}, current: {} })
        await finish(AGAIN)
        expect(shown()).toEqual([[AGAIN, 0.8]])
        pass(RENEW_MS)
        expect(shown()).toEqual([
          [RAIN, 0],
          [AGAIN, 0.8],
        ])
        await finish(RAIN)
        expect(shown()).toEqual([[RAIN, 0.8]])
      })

      it('only when the user has not chosen a time and sees the page', async () => {
        const { choose, finish, shown, sources } = await rainMap()
        pass(RENEW_MS)
        // The request for the current state ends with the choice of a time.
        choose('10:00')
        expect(sources.has(AGAIN)).toBe(false)
        await finish(at('10:00'))
        pass(3 * RENEW_MS)
        expect(shown()).toEqual([[at('10:00'), 0.8]])
        choose(null)
        await finish(RAIN)
        visibility.mockReturnValue('hidden')
        pass(3 * RENEW_MS)
        expect(shown()).toEqual([[RAIN, 0.8]])
        visibility.mockReturnValue('visible')
        pass(0)
        expect(shown()).toHaveLength(2)
      })

      it('when the network is back', async () => {
        const { shown } = await rainMap()
        act(() => onlineManager.setOnline(false))
        pass(RENEW_MS)
        expect(shown()).toHaveLength(1)
        act(() => onlineManager.setOnline(true))
        expect(shown()).toHaveLength(2)
      })

      it('but keeps the images it has when new ones fail, says how old they are and tries again', async () => {
        const { fail, finish, shown, times } = await rainMap()
        const loadedAt = Date.now()
        for (const wait of [RENEW_MS, RETRY_MS]) {
          pass(wait)
          expect(shown()).toHaveLength(2)
          fail(AGAIN)
          await finish(AGAIN)
          expect(shown()).toEqual([[RAIN, 0.8]])
        }
        expect(times().outdated).toEqual({})
        // It does not go on that often.
        pass(RETRY_MS)
        expect(shown()).toHaveLength(1)
        act(() => onlineManager.setOnline(false))
        pass(RENEW_MS)
        expect(times().outdated).toEqual({ [RAIN]: expect.closeTo(loadedAt, -3) })
        act(() => onlineManager.setOnline(true))
        await finish(AGAIN)
        expect(shown()).toEqual([[AGAIN, 0.8]])
        await waitFor(() => expect(times().outdated).toEqual({}))
      })

      it('also when some images always fail', async () => {
        const { fail, finish, shown } = await rainMap()
        fail(RAIN)
        pass(RENEW_MS)
        fail(AGAIN)
        await finish(AGAIN)
        expect(shown()).toEqual([[AGAIN, 0.8]])
      })

      it('but not with more gaps than there are, whatever has failed before', async () => {
        const { fail, finish, shown } = await rainMap()
        const before = Array.from({ length: 5 }, () => fail(RAIN))
        // The map was moved, or has loaded them meanwhile.
        for (const [i, tile] of before.entries()) Object.assign(tile, i < 3 ? { uses: 0 } : { state: 'loaded' })
        pass(RENEW_MS)
        fail(AGAIN)
        await finish(AGAIN)
        expect(shown()).toEqual([[RAIN, 0.8]])
      })

      it('and keeps an image that the map itself could not renew', async () => {
        const { fail, shown, times } = await rainMap()
        const tile = fail(RAIN, { texture: {} })
        expect(tile.state).toBe('loaded')
        pass(0)
        expect(times().incomplete).toEqual([])
        // One of an overlay without times stays as it is.
        expect(fail('land', { texture: {} }).state).toBe('errored')
        expect(shown()).toEqual([[RAIN, 0.8]])
      })

      it('and says meanwhile what the images it still shows lack', async () => {
        const { fail, finish, shown, times } = await rainMap()
        act(() => onlineManager.setOnline(false))
        fail(RAIN)
        // At once, not with the next look for old images.
        await waitFor(() => expect(times().incomplete).toEqual([RAIN]))
        act(() => onlineManager.setOnline(true))
        expect(shown()).toHaveLength(2)
        expect(times().incomplete).toEqual([RAIN])
        await finish(AGAIN)
        await waitFor(() => expect(times().incomplete).toEqual([]))
        pass(RENEW_MS)
        fail(RAIN)
        pass(0)
        expect(shown()).toHaveLength(2)
        expect(times().incomplete).toEqual([])
      })

      it('at once when images are missing and the network is back', async () => {
        const { fail, finish, shown, times } = await rainMap()
        act(() => onlineManager.setOnline(false))
        fail(RAIN)
        pass(0)
        expect(times().incomplete).toEqual([RAIN])
        expect(shown()).toHaveLength(1)
        act(() => onlineManager.setOnline(true))
        await finish(AGAIN)
        expect(shown()).toEqual([[AGAIN, 0.8]])
        await waitFor(() => expect(times().incomplete).toEqual([]))
      })

      it('at once when an overlay is switched on again after a while', async () => {
        const { finish, order, panel, times } = await rainMap()
        const OF_INSTANCE = 'instance-style-3'
        const toggle = (on: boolean) => act(() => panel().onToggleSystemOverlay('style-3', on))
        const drawn = () => order().filter(id => id.startsWith(OF_INSTANCE))
        pass(2 * RENEW_MS + 1)
        // It has not been loaded before, so there is nothing to renew.
        toggle(true)
        await finish(OF_INSTANCE)
        expect(drawn()).toEqual([OF_INSTANCE])
        toggle(false)
        pass(2 * RENEW_MS + 1)
        expect(drawn()).toEqual([OF_INSTANCE])
        toggle(true)
        await waitFor(() => expect(drawn()).toEqual([`${OF_INSTANCE}:current`, OF_INSTANCE]))
        expect(times().outdated).toHaveProperty(OF_INSTANCE)
        // Switched off meanwhile, the map loads nothing.
        toggle(false)
        await waitFor(() => expect(drawn()).toEqual([OF_INSTANCE]))
      })

      it('of each overlay in its own time', async () => {
        const { choose, finish, order, panel } = await rainMap()
        pass(RENEW_MS / 2)
        act(() => panel().onToggleSystemOverlay('style-3', true))
        await finish('instance-style-3')
        const renewed = () => order().filter(id => id.endsWith(':current'))
        pass(RENEW_MS / 2)
        expect(renewed()).toEqual([AGAIN])
        await finish(AGAIN)
        // Changes to one do not put off the others.
        choose('10:00')
        await finish(at('10:00'))
        pass(RENEW_MS / 2)
        expect(renewed()).toEqual(['instance-style-3:current'])
      })
    })

    it('checks again whether there is data after the map was moved', async () => {
      const { client, moveTo } = await rainMap()
      const key = ['map-time-check', 'address', '10:00']
      client.setQueryData(key, 'no_data')
      const outdated = () => client.getQueryState(key)?.isInvalidated
      // A change of the size also ends with this event.
      act(() => moveTo(11))
      expect(outdated()).toBe(false)
      act(() => moveTo(12))
      expect(outdated()).toBe(true)
    })

    it('keeps opacity and visibility while a time is loading', async () => {
      const { choose, shown, finish, setOwn, sources, order } = await rainMap()
      choose('10:00')
      await setOwn([own(1, { ...rain, default_opacity: 50 })])
      expect(shown()).toEqual([
        [at('10:00'), 0],
        [RAIN, 0.5],
      ])
      await finish(at('10:00'))
      expect(shown()).toEqual([[at('10:00'), 0.5]])
      choose('11:00')
      // Nothing loads at no opacity, so there is nothing to wait for.
      await setOwn([own(1, { ...rain, default_opacity: 0 })])
      await waitFor(() => expect(order().filter(id => id.startsWith(RAIN))).toEqual([at('11:00')]))
      await setOwn([])
      expect([...sources.keys()]).toEqual(['instance-style-3'])
    })

    it('removes both times with the overlay and keeps the choice for a new base map', async () => {
      const { choose, shown, setOwn, sources, reset, rerender } = await rainMap()
      choose('10:00')
      reset('sea', 'heatmap-lines')
      rerender(2)
      await waitFor(() => expect(shown()).toEqual([[at('10:00'), 0.8]]))
      choose('11:00')
      await setOwn([])
      expect([...sources.keys()]).toEqual(['instance-style-3'])
    })
  })

  it('puts the overlays back after a change of the base map without loading the style again', async () => {
    const { order, reset, rerender, sources } = setup({ catalog: [instance(2)], mine: [own(1)] })
    await waitFor(() => expect(order()).toContain(A1))
    reset('sea', 'heatmap-lines')
    rerender(2)
    await waitFor(() => expect(order()).toEqual(['sea', A1, B1, 'heatmap-lines']))
    expect([...sources.keys()]).toEqual(['user-user-overlay-1:data'])
    expect(fetch).toHaveBeenCalledTimes(1)
  })

  it('draws the new style after a change of its address', async () => {
    const { order, setOwn, sources } = setup({ mine: [own(1)] })
    await waitFor(() => expect(order()).toContain(B1))
    await setOwn([own(1, { style_url: 'https://maps.example.org/2.json' })])
    await waitFor(() => expect(order()).toEqual(['land', A1, 'heatmap-lines']))
    expect([...sources.values()]).toEqual([{ type: 'vector', url: 'https://tiles.example.org/two.json' }])
  })

  it('reports what is missing, and a style that fails does not affect the others', async () => {
    answers[1] = () => new Response('', { status: 403 })
    const layers = [line('a'), line('b', { broken: true }), { ...line('names'), type: 'symbol' }]
    answers[2] = () => new Response(JSON.stringify(styleOf('two', layers)))
    const { order, panel, setOwn } = setup({ mine: [own(1), own(2)] })
    await waitFor(() => expect(order()).toEqual(['land', A2, 'heatmap-lines']))
    expect(panel().overlayStatus).toEqual({
      'user-user-overlay-1': { loading: false, problem: 'refused', missing: [], otherLayers: 0 },
      // The map itself refuses the layer with the error.
      'user-user-overlay-2': { loading: false, problem: null, missing: ['labels'], otherLayers: 1 },
    })
    // Switching it off and on tries again.
    answers[1] = () => new Response(JSON.stringify(styleOf('one', [line('a')])))
    await setOwn([own(1, { enabled: false }), own(2)])
    await setOwn([own(1), own(2)])
    await waitFor(() => expect(order()).toEqual(['land', A2, A1, 'heatmap-lines']))
  })
})
