import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { Fragment, StrictMode } from 'react'
import { BrowserRouter, MemoryRouter, Route, Routes } from 'react-router-dom'
import { afterEach, expect, it, vi } from 'vitest'
import { apiClient } from '@/api/client'
import { getMe } from '@/api/auth'
import { fetchTrackPreviews, type TrackPreviewsResponse } from '@/api/heatmap'
import { assignActivitiesToTag, syncTagLocation } from '@/api/tags'
import { buildGpxRoute } from '@/hooks/routePlanner/gpxRoute'
import { cumulativeDistancesM } from '@/lib/geoUtils'
import { i18n } from '@/i18n/i18n'
import { GlobalSportSettingsProvider } from '@/lib/globalSportSettings'
import {
  clearGpxHandoff,
  consumeGpxReturnSelection,
  peekGpxPlannerHandoff,
  stageGpxPlannerHandoff,
} from '@/lib/gpx/handoff'
import { initialSelection } from '@/lib/gpx/selection'
import { ModalProvider } from '@/lib/modal'
import { ToastProvider } from '@/lib/toast'
import { ToastContainer } from '@/components/Toast'
import { updateMeasurementAccount } from '@/lib/measurementSession'
import { resetAuthSession } from '@/lib/authSession'
import { localGpxReader, mixed, previewFile } from '@/test/gpxPreview'
import { GpxFileBoundary } from '@/components/GpxFileBoundary'
import { loadViewport, type StoredViewport } from '@/lib/mapViewport'
import { UserProvider } from '@/providers/UserProvider'
import { refreshHeatmapTiles } from '@/lib/heatmapRevision'
import ActivityDetailPage from '../ActivityDetailPage'
import { MapActivityRoutes } from './tourSearch/MapActivityRoutes'
import { page, detail, passage, passagePage } from '@/test/mapSearch'
import { makeRouteClosure, makeRouteClosures } from '@/test-utils/closureFixtures'
import type { MapSearch } from '@/api/mapSearch'
import MapPage from '../MapPage'

// jsdom provides no chart canvas. Keep the profile calculations and labels.
vi.mock('@/hooks/useECharts', () => ({ useECharts: () => ({ current: null }) }))

vi.mock('@/api/auth', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/auth')>()),
  getMe: vi.fn(),
}))
vi.mock('@/api/client', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/client')>()),
  apiClient: vi.fn(),
}))
vi.mock('@/api/heatmap', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/heatmap')>()),
  fetchTrackPreviews: vi.fn(),
}))
vi.mock('@/api/tags', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/tags')>()),
  assignActivitiesToTag: vi.fn(async () => {}),
  syncTagLocation: vi.fn(async () => ({ updated_count: 1 })),
}))

// Use the page's actual hooks, editor and panels. Only the map renderer and HTTP boundary are simulated.
function makeMap() {
  const handlers = new Map<string, Set<(event: unknown) => void>>()
  const canvas = document.createElement('canvas')
  canvas.tabIndex = 0
  canvas.getBoundingClientRect = () => new DOMRect(10, 20, 600, 400)
  const sources = new Map<string, { tiles?: string[]; setData: ReturnType<typeof vi.fn> }>()
  const layers = new Set<string>()
  const highlighted = new Set<string | number>()
  return {
    highlighted,
    on(event: string, target: string | ((event: unknown) => void), listener?: (event: unknown) => void) {
      const key = typeof target === 'string' ? `${event}:${target}` : event
      if (!handlers.has(key)) handlers.set(key, new Set())
      const callback = typeof target === 'string' ? listener! : target
      handlers.get(key)!.add(callback)
      return { unsubscribe: () => handlers.get(key)?.delete(callback) }
    },
    off(event: string, target: string | ((event: unknown) => void), listener?: (event: unknown) => void) {
      const key = typeof target === 'string' ? `${event}:${target}` : event
      handlers.get(key)?.delete(typeof target === 'string' ? listener! : target)
    },
    getBounds: vi.fn(() => ({
      getWest: (): number => 0,
      getSouth: (): number => 0,
      getEast: (): number => 4,
      getNorth: (): number => 4,
    })),
    emit(event: string, data = {}) {
      act(() => handlers.get(event)?.forEach(handler => handler(data)))
    },
    doubleClickZoom: { isEnabled: () => true, enable: vi.fn(), disable: vi.fn() },
    addControl: vi.fn(),
    setMissingStyleImageResolver: vi.fn(),
    isStyleLoaded: () => true,
    isSourceLoaded: () => true,
    resize: vi.fn(),
    remove: vi.fn(() => canvas.remove()),
    getContainer: () => ({ clientWidth: 600, clientHeight: 400 }),
    getPadding: () => ({ top: 20, left: 10, bottom: 0, right: 0 }),
    getVerticalFieldOfView: () => 37,
    getCanvas: () => canvas,
    getCanvasContainer: () => canvas.parentElement!,
    getCenter: () => ({ lng: 1, lat: 2 }),
    getZoom: vi.fn(() => 8),
    getBearing: () => 23,
    getPitch: () => 18,
    getRoll: () => 0,
    isMoving: () => false,
    stop: vi.fn(),
    jumpTo: vi.fn(),
    easeTo: vi.fn(),
    fitBounds: vi.fn(),
    project: () => ({ x: 50, y: 50 }),
    unproject: vi.fn(() => ({ lng: 3, lat: 4 })),
    getProjection: vi.fn((): { type: 'mercator' | 'globe' } | undefined => undefined),
    getTerrain: vi.fn((): { source: string } | null => null),
    getStyle: () => ({ layers: [...layers].map(id => ({ id })) }),
    setStyle: vi.fn(() => {
      sources.clear()
      layers.clear()
    }),
    getLayer: (id: string) => layers.has(id),
    getLayersOrder: () => [...layers.keys()],
    addLayer: ({ id }: { id: string }) => layers.add(id),
    removeLayer: (id: string) => layers.delete(id),
    moveLayer: vi.fn(),
    addSource: vi.fn((id: string, spec: { tiles?: string[] }) => sources.set(id, { ...spec, setData: vi.fn() })),
    getSource: (id: string) => sources.get(id),
    removeSource: (id: string) => sources.delete(id),
    setFilter: vi.fn(),
    hasImage: () => true,
    setLayoutProperty: vi.fn(),
    getLayoutProperty: vi.fn(),
    setPaintProperty: vi.fn(),
    setFeatureState: vi.fn(({ id }: { id: string | number }) => highlighted.add(id)),
    removeFeatureState: vi.fn(({ id }: { id: string | number }) => highlighted.delete(id)),
    queryRenderedFeatures: vi.fn((): { properties: { activity_id: string } }[] => []),
  }
}

let map: ReturnType<typeof makeMap>
let mapOptions: unknown
const renderedMaps: ReturnType<typeof makeMap>[] = []
vi.mock('@/lib/maplibre', async () => ({
  ...(await import('maplibre-gl')),
  Map: class {
    constructor(options: { container: HTMLElement }) {
      mapOptions = options
      map = makeMap()
      renderedMaps.push(map)
      options.container.appendChild(map.getCanvas())
      Object.assign(this, map)
    }
  },
  ScaleControl: class {
    onAdd() {
      return document.createElement('div')
    }
    onRemove() {}
    setUnit() {}
  },
  Marker: class {
    constructor(private options: { element: HTMLElement }) {}
    getElement() {
      return this.options.element
    }
    private coordinates = { lng: 0, lat: 0 }
    setLngLat([lng, lat]: number[]) {
      this.coordinates = { lng, lat }
      return this
    }
    getLngLat() {
      return this.coordinates
    }
    addTo() {
      Object.assign(this.getElement(), { marker: this })
      document.body.append(this.getElement())
      return this
    }
    on(name: string, handler: () => void) {
      this.getElement().addEventListener(name, handler)
      return this
    }
    remove() {
      this.getElement().remove()
    }
  },
}))

const profile = { user_id: 'example', locale: 'de', units: 'metric' }
const pin = { id: 'place', name: 'Place', lat: 2, lng: 1, color: '#ff0000', activity_count: 0 }
const searchButton = () => screen.getByText(i18n.t('map.tourSearch.title'), { selector: 'button' })
const exitSearch = () => screen.getByRole('button', { name: i18n.t('map.tourSearch.close') })
type SearchBody = MapSearch & {
  outing_id?: string
  passage_id?: string
  anchor_id?: string
}
const searchCalls = () =>
  vi
    .mocked(apiClient)
    .mock.calls.flatMap(([path, options]) =>
      path === '/activities/map-search' ? [{ body: options!.body as SearchBody, signal: options!.signal! }] : [],
    )
const listings = () =>
  searchCalls().flatMap(({ body, signal }) => (body.mode === 'area' && !body.outing_id ? [{ body, signal }] : []))
const searchBodies = () => searchCalls().map(({ body }) => body)
const passageRequests = () => searchBodies().filter(body => body.mode === 'passages' && !body.passage_id)

async function renderPage({
  withSearch = false,
  initialEntry = '/map',
  initialState = null as object | null,
  retryProfile = false,
  withPin = false,
  routing = true,
  summits = false,
  showSegmentsOverlay = false,
  showTrailClosures = false,
  heatmapSettings = Promise.resolve<unknown>({ teleport_filter_map: true, teleport_threshold_m: 350 }),
} = {}) {
  vi.stubGlobal(
    'ResizeObserver',
    class {
      observe() {}
      disconnect() {}
      unobserve() {}
    },
  )
  updateMeasurementAccount(profile.user_id, false)
  mapOptions = null
  renderedMaps.length = 0
  let serverViewport: StoredViewport = { center: [1, 2], zoom: 8, viewMode: 'tracks', baseStyle: 'first' }
  localStorage.setItem(
    'skadia-map-overlays',
    JSON.stringify({ showWaters: true, showSegmentsOverlay, showTrailClosures }),
  )
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity, enabled: false } } })
  client.setQueryDefaults(['me'], { enabled: true })
  if (!retryProfile) client.setQueryData(['me'], profile)
  client.setQueryData(['capabilities'], {
    routing,
    features: {
      routing: { configured: routing, available: routing },
      geo_poi_enrichment: { configured: summits, available: summits },
    },
  })
  client.setQueryData(['map-layers'], {
    layers: ['first', 'second'].map((key, i) => ({
      key,
      id: i + 1,
      name: key,
      enabled: true,
      is_system: true,
      source_kind: 'vector_style',
      style_url: location.origin + '/' + key + '.json',
      role: 'base',
    })),
    system_visibility: {},
  })
  client.setQueryData(['geo-notices', 'status'], {
    server_time: new Date().toISOString(),
    tile_state: 'state',
    sources: [],
    clockOffset: 0,
  })
  client.setQueryData(['sport-type-stats'], [])
  client.setQueryData(['tags'], withPin ? [pin] : [])
  vi.mocked(apiClient).mockImplementation(async <T,>(path: string, options?: { method?: string; body?: unknown }) => {
    if (path === '/settings/heatmap') return (await heatmapSettings) as T
    if (path === '/activities/map-search') {
      const { mode, outing_id, passage_id, direction } = options!.body as {
        mode: string
        outing_id?: string
        passage_id?: string
        direction?: 'forward' | 'reverse'
      }
      if (mode === 'passages')
        return (
          passage_id
            ? detail(passage_id)
            : passagePage([passage(1, direction), passage(2, direction)], { counts: { forward: 2, reverse: 2 } })
        ) as T
      return (outing_id ? detail(outing_id) : page(['first trip', 'missing'])) as T
    }
    if (path === '/settings/map-viewport') {
      if (options?.method === 'PUT') serverViewport = options.body as StoredViewport
      return serverViewport as T
    }
    if (path.startsWith('/segments?')) {
      const track_geojson = JSON.stringify({
        type: 'LineString',
        coordinates: [
          [1, 2],
          [2, 3],
        ],
      })
      return { segments: [{ id: 'one', name: 'Course', track_geojson }], has_more: false } as T
    }
    if (path === '/routing/profiles') return { profiles: [] } as T
    if (path === '/geo-notices/route-closures') return makeRouteClosures() as T
    if (path === '/routes/example') return { ...sampleRoute().draft, id: 'example' } as T
    if (path === '/me') return profile as T
    if (path === '/tags' && options?.method === 'POST') return { id: 'new', name: 'New place' } as T
    if (path === '/tags' && withPin) return [pin] as T
    if (/^\/activities\/[^/]+\/value-check$/.test(path)) return { value_check: null } as T
    return [] as T
  })
  if (retryProfile) vi.mocked(getMe).mockRejectedValueOnce(new Error('temporary error'))
  if (withSearch) history.replaceState({ idx: 0, usr: initialState }, '', initialEntry)
  const Router = withSearch ? BrowserRouter : MemoryRouter
  const Wrapper = withSearch ? StrictMode : Fragment
  render(
    <Wrapper>
      <QueryClientProvider client={client}>
        <Router initialEntries={[initialEntry]}>
          <ToastProvider>
            <ToastContainer />
            <ModalProvider>
              <UserProvider>
                <GlobalSportSettingsProvider>
                  <GpxFileBoundary onUnavailable={vi.fn()}>
                    <Routes>
                      <Route element={<MapActivityRoutes />}>
                        <Route path="/map" element={<MapPage />} />
                        <Route path="/activities/:id" element={<ActivityDetailPage />} />
                      </Route>
                      <Route path="/segments/:id" element={<div data-testid="segment-page" />} />
                      <Route path="/routes" element={<div data-testid="routes-return">routes</div>} />
                    </Routes>
                  </GpxFileBoundary>
                </GlobalSportSettingsProvider>
              </UserProvider>
            </ModalProvider>
          </ToastProvider>
        </Router>
      </QueryClientProvider>
    </Wrapper>,
  )
  // The first page of a run also compiles its code. On a busy machine that alone can take longer than a second.
  await waitFor(() => expect(mapOptions).toMatchObject({ center: [1, 2], zoom: 8 }), { timeout: 4000 })
  return client
}

async function renderOpenSearch() {
  const client = await renderPage({ withSearch: true })
  map.emit('style.load')
  fireEvent.click(searchButton())
  return client
}

afterEach(() => {
  vi.useRealTimers()
  cleanup()
  history.replaceState(null, '', '/')
  clearGpxHandoff()
  resetAuthSession()
  updateMeasurementAccount(null, true)
  sessionStorage.clear()
  localStorage.clear()
  vi.unstubAllGlobals()
  vi.resetAllMocks()
})

it('recovers the profile via the configured API and restores activity and geographic layers after a style change', async () => {
  await renderPage({ retryProfile: true })
  await waitFor(() => expect(getMe).toHaveBeenCalledTimes(1))
  await waitFor(() => expect(apiClient).toHaveBeenCalledWith('/me'))
  map.emit('style.load')
  await waitFor(() => expect(map.getLayer('heatmap-lines')).toBe(true))
  expect(new URL(map.getSource('heatmap')!.tiles![0]).searchParams.get('user_id')).toBe(profile.user_id)
  // The view is saved half a second after the last change, which must not use up the time to wait for it.
  vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] })
  fireEvent.click(screen.getByText(i18n.t('map.viewModes.heatmap')))
  expect(map.addSource.mock.calls.filter(([id]) => id === 'heatmap')).toHaveLength(2)
  fireEvent.click(screen.getByRole('button', { name: 'second' }))
  expect(map.setStyle).toHaveBeenCalledTimes(1)
  map.emit('style.load')
  expect(map.jumpTo).toHaveBeenCalledWith({ center: { lng: 1, lat: 2 }, zoom: 8 })
  expect(map.getLayer('waters-layer')).toBe(true)
  expect(map.getLayer('heatmap-base')).toBe(true)
  act(() => void vi.advanceTimersByTime(500))
  expect(apiClient).toHaveBeenCalledWith(
    '/settings/map-viewport',
    expect.objectContaining({
      method: 'PUT',
      body: expect.objectContaining({ baseStyle: 'second', viewMode: 'heatmap' }),
    }),
  )
  expect(localStorage.getItem('skadia-map-viewport')).toBeNull()
})

it('ignores a stale track preview and keeps the editor active while the planner sidebar is collapsed', async () => {
  await renderPage()
  map.emit('style.load')
  const point = { x: 20, y: 25 }
  const click = { point, lngLat: { lng: 1, lat: 2 }, originalEvent: { button: 0 } }
  let finish!: (data: TrackPreviewsResponse) => void
  vi.mocked(fetchTrackPreviews).mockReturnValueOnce(
    new Promise(resolve => {
      finish = resolve
    }),
  )
  map.queryRenderedFeatures.mockReturnValueOnce([{ properties: { activity_id: 'track' } }])
  map.emit('mousedown', click)
  map.emit('dragstart')
  map.emit('click', click)
  expect(fetchTrackPreviews).not.toHaveBeenCalled()
  map.emit('mousedown', click)
  map.emit('click', click)
  expect(fetchTrackPreviews).toHaveBeenCalledWith(['track'], { limit: 50, offset: 0 })
  expect([...map.highlighted]).toEqual(['track'])
  fireEvent.click(screen.getByTitle(i18n.t('map.routePlanner')))
  fireEvent.click(screen.getByTitle(i18n.t('map.hideRoutePlanner')))
  expect(localStorage.getItem('skadia-planner-panel-visible')).toBe('false')
  map.emit('click', click)
  expect(map.getSource('route-planner-waypoints-source')?.setData).toHaveBeenLastCalledWith(
    expect.objectContaining({
      features: [expect.objectContaining({ geometry: { type: 'Point', coordinates: [1, 2] } })],
    }),
  )
  fireEvent.click(screen.getByTitle(i18n.t('map.showRoutePlanner')))
  fireEvent.click(screen.getByTitle(i18n.t('routePlanner.panel.close')))
  fireEvent.click(screen.getByRole('button', { name: i18n.t('routePlanner.discard.confirm') }))
  expect(map.getLayer('route-planner-line')).toBe(false)
  await act(async () =>
    finish({ total: 1, items: [{ id: 'track', track_ids: ['track'] } as TrackPreviewsResponse['items'][number]] }),
  )
  expect(map.highlighted.size).toBe(0)
  // A highlight change must not touch layer filters: MapLibre would parse every loaded tile again.
  expect(map.setFilter).not.toHaveBeenCalledWith('heatmap-track-highlight-line', expect.anything())
  expect(map.setFilter).not.toHaveBeenCalledWith('heatmap-track-highlight-halo', expect.anything())
  expect(fetchTrackPreviews).toHaveBeenCalledTimes(1)
})

it('restores the saved position after cancelling a merge even when dragstart already reports a move', async () => {
  const client = await renderPage({ withPin: true })
  const other = { ...pin, id: 'other', lng: 1.01 }
  client.setQueryData(['tags'], [pin, other])
  await waitFor(() => expect(document.querySelector('[data-tag-id="other"]')).toBeTruthy())
  const element = document.querySelector('[data-tag-id="place"]') as HTMLElement & {
    marker: { setLngLat: (pair: number[]) => void; getLngLat: () => unknown }
  }
  element.marker.setLngLat([1.001, 2])
  fireEvent(element, new Event('dragstart'))
  element.marker.setLngLat([other.lng, other.lat])
  fireEvent(element, new Event('dragend'))
  fireEvent.click(screen.getByText(i18n.t('account.actions.cancel')))
  expect(element.marker.getLngLat()).toEqual({ lng: pin.lng, lat: pin.lat })
  expect(syncTagLocation).not.toHaveBeenCalled()
  // About 150 m from the other pin: a move, no merge.
  element.marker.setLngLat([1.00865, 2])
  fireEvent(element, new Event('dragend'))
  expect(screen.queryByText(i18n.t('map.locationTags.mergeTitle'))).toBeNull()
  await waitFor(() =>
    expect(apiClient).toHaveBeenCalledWith('/tags/place', expect.objectContaining({ body: { lat: 2, lng: 1.00865 } })),
  )
})

it('assigns direct and nearby drops exactly once, and asks before creating a distant location', async () => {
  const client = await renderPage({ withPin: true })
  client.setQueryData(['tag-activities', 'place'], [])
  map.emit('style.load')
  const canvas = map.getCanvas()
  const drop = (element: Element, x: number, ids: unknown) => {
    const event = new MouseEvent('drop', { clientX: x, clientY: 50, bubbles: true, cancelable: true })
    Object.defineProperty(event, 'dataTransfer', {
      value: { getData: (type: string) => (type === 'application/skadia-activities' ? JSON.stringify(ids) : '') },
    })
    fireEvent(element, event)
  }
  drop(canvas, 55, [123])
  expect(assignActivitiesToTag).not.toHaveBeenCalled()
  drop(document.querySelector('[data-tag-id="place"]')!, 50, ['one'])
  await waitFor(() => expect(syncTagLocation).toHaveBeenCalledTimes(1))
  expect(client.getQueryState(['tag-activities', 'place'])?.isInvalidated).toBe(true)
  drop(canvas, 55, ['two', 'three'])
  await waitFor(() => expect(syncTagLocation).toHaveBeenCalledTimes(2))
  expect(vi.mocked(assignActivitiesToTag).mock.calls).toEqual([
    ['place', ['one']],
    ['place', ['two', 'three']],
  ])
  drop(canvas, 300, ['four'])
  const name = screen.getByPlaceholderText(i18n.t('map.locationTags.locationNamePlaceholder'))
  expect(apiClient).not.toHaveBeenCalledWith('/tags', expect.objectContaining({ method: 'POST' }))
  fireEvent.change(name, { target: { value: ' New place ' } })
  fireEvent.click(screen.getByText(i18n.t('map.locationTags.createAndAssign')))
  await waitFor(() => expect(syncTagLocation).toHaveBeenCalledWith('new'))
  expect(apiClient).toHaveBeenCalledWith('/tags', {
    method: 'POST',
    body: expect.objectContaining({ name: 'New place', lng: 3, lat: 4 }),
  })
  expect(assignActivitiesToTag).toHaveBeenCalledTimes(3)
  expect(assignActivitiesToTag).toHaveBeenLastCalledWith('new', ['four'])
})

function contextMenu(x = 75, y = 100) {
  const canvas = map.getCanvas()
  fireEvent.mouseDown(canvas, { button: 2 })
  map.emit('contextmenu', { point: { x, y }, originalEvent: { target: canvas, button: 2 } })
}

it('uses one normalized location for copying, both editor links and creation without assignment', async () => {
  await renderPage()
  map.emit('style.load')
  map.getZoom.mockReturnValue(16)
  map.unproject.mockReturnValue({ lat: -0.0000001, lng: 360.12345678 })
  const writeText = vi.fn().mockRejectedValueOnce(new Error('blocked')).mockResolvedValue(undefined)
  const original = Object.getOwnPropertyDescriptor(navigator, 'clipboard')
  Object.defineProperty(navigator, 'clipboard', { configurable: true, value: { writeText } })
  try {
    contextMenu()
    const pair = '0.000000, 0.123457'
    const copy = screen.getByText(pair)
    expect(copy.closest('button')).toBe(document.activeElement)
    for (const [label, editor] of [
      ['edit', 'id'],
      ['remote', 'remote'],
    ]) {
      const link = screen.getByText(i18n.t('map.locationMenu.' + label)).closest('a')!
      expect(link.href).toBe('https://www.openstreetmap.org/edit?editor=' + editor + '#map=18/0.000000/0.123457')
      expect(link.rel).toBe('noopener noreferrer')
      expect(link.target).toBe('_blank')
    }
    fireEvent.click(copy)
    expect(await screen.findByDisplayValue(pair)).toBe(document.activeElement)
    expect(screen.queryByText(i18n.t('map.locationMenu.copied'))).toBeNull()
    fireEvent.keyDown(document.activeElement!, { key: 'Escape' })
    expect(document.activeElement).toBe(map.getCanvas())
    contextMenu()
    fireEvent.click(screen.getByText(pair))
    await screen.findByText(i18n.t('map.locationMenu.copied'))
    expect(writeText).toHaveBeenLastCalledWith(pair)
    contextMenu()
    fireEvent.click(screen.getByText(i18n.t('map.locationMenu.newTag')))
    map.emit('resize')
    fireEvent.change(screen.getByPlaceholderText(i18n.t('map.locationTags.locationNamePlaceholder')), {
      target: { value: ' New place ' },
    })
    fireEvent.click(screen.getByText(i18n.t('map.locationMenu.createTag')))
    await waitFor(() =>
      expect(apiClient).toHaveBeenCalledWith(
        '/tags',
        expect.objectContaining({
          method: 'POST',
          body: expect.objectContaining({ name: 'New place', lat: -0.0000001, lng: expect.closeTo(0.12345678, 8) }),
        }),
      ),
    )
    expect(assignActivitiesToTag).not.toHaveBeenCalled()
    expect(syncTagLocation).not.toHaveBeenCalled()
  } finally {
    if (original) Object.defineProperty(navigator, 'clipboard', original)
    else Reflect.deleteProperty(navigator, 'clipboard')
  }
})

const locationMenu = () => screen.queryByLabelText(i18n.t('map.locationMenu.title'))
// An open submenu is next to the panel of the menu.
const menuRow = (key: string) => within(locationMenu()!.parentElement!).getByRole('button', { name: i18n.t(key) })

it('compares maps or periods from the location menu and starts with maps from the toolbar', async () => {
  await renderPage()
  const button = (key: string) => screen.getByRole('button', { name: i18n.t('map.compare.' + key) })
  const closeComparison = () => {
    expect(button('close')).toHaveFocus()
    fireEvent.click(button('close'))
    map.emit('style.load')
    expect(map.getCanvas()).toHaveFocus()
    expect(locationMenu()).toBeNull()
  }
  map.emit('style.load')
  for (const view of ['periods', 'maps']) {
    contextMenu()
    expect(screen.queryByText(i18n.t('map.compare.' + view))).toBeNull()
    fireEvent.click(menuRow('map.compare.title'))
    fireEvent.click(menuRow('map.compare.' + view))
    expect(button(view)).toHaveAttribute('aria-pressed', 'true')
    closeComparison()
  }
  fireEvent.click(button('title'))
  expect(button('maps')).toHaveAttribute('aria-pressed', 'true')
  closeComparison()
})

it('disables the tools of the location menu while a file is being read', async () => {
  vi.stubGlobal(
    'Worker',
    class {
      postMessage() {}
      terminate() {}
    },
  )
  await renderPage({ summits: true })
  map.emit('style.load')
  dropPreview(map.getCanvas())
  contextMenu()
  for (const tool of ['map.compare.title', 'map.tourSearch.title', 'map.layers.summits.openCollection'])
    expect(menuRow(tool)).toBeDisabled()
  expect(menuRow('map.locationMenu.newTag')).toBeEnabled()
})

it('respects object hits, the keyboard anchor and a collapsed planner', async () => {
  await renderPage()
  map.emit('style.load')
  const menu = () => screen.queryByRole('dialog', { name: i18n.t('map.locationMenu.title') })
  const canvas = map.getCanvas()
  const atCenter = vi.fn().mockReturnValue(document.body)
  Object.defineProperty(document, 'elementFromPoint', { configurable: true, value: atCenter })
  try {
    canvas.focus()
    fireEvent.keyDown(canvas, { key: 'ContextMenu' })
    expect(menu()).toBeNull()
    atCenter.mockReturnValue(canvas)
    map.addLayer({ id: 'segments-lines' })
    map.queryRenderedFeatures.mockReturnValueOnce([{ properties: { activity_id: 'overlap' } }])
    contextMenu()
    expect(menu()).toBeNull()
    fireEvent.keyDown(canvas, { key: 'F10', shiftKey: true })
    expect(atCenter).toHaveBeenLastCalledWith(310, 220)
    expect(map.unproject).toHaveBeenLastCalledWith([300, 200])
    expect(menu()).toBeTruthy()
    expect(menu()?.querySelector('a[href]')).toBeNull()
    const activate = vi.fn()
    canvas.addEventListener('mousedown', activate)
    canvas.addEventListener('click', activate)
    fireEvent.mouseDown(canvas)
    fireEvent.keyDown(canvas, { key: 'Shift' })
    fireEvent.mouseUp(canvas)
    fireEvent.click(canvas)
    expect(activate).not.toHaveBeenCalled()
    expect(menu()).toBeNull()
    fireEvent.mouseDown(canvas)
    fireEvent.click(canvas)
    expect(activate).toHaveBeenCalledTimes(2)
    fireEvent.click(screen.getByTitle(i18n.t('map.routePlanner')))
    fireEvent.click(screen.getByTitle(i18n.t('map.hideRoutePlanner')))
    canvas.focus()
    fireEvent.keyDown(canvas, { key: 'ContextMenu' })
    expect(menu()).toBeNull()
  } finally {
    Reflect.deleteProperty(document, 'elementFromPoint')
  }
})

it('opens only at single-finger release, dismisses stale track details and preserves the next tap', async () => {
  await renderPage()
  map.emit('style.load')
  const canvas = map.getCanvas()
  const menu = () => screen.queryByRole('dialog', { name: i18n.t('map.locationMenu.title') })
  const touch = (type: string, time: number, x = 103, count = 1) => {
    const fingers = Array.from({ length: count }, (_, identifier) => ({ identifier, clientX: x, clientY: 120 }))
    const e = new Event(type, { bubbles: true, cancelable: true })
    Object.defineProperties(e, {
      timeStamp: { value: time },
      touches: { value: type === 'touchend' ? [] : fingers },
      changedTouches: { value: fingers },
    })
    fireEvent(canvas, e)
  }
  for (const cancel of [
    () => {
      touch('touchmove', 530, 108)
      touch('touchmove', 540)
    },
    () => {
      for (const clientX of [108, 103]) {
        const move = new MouseEvent('pointermove', { bubbles: true, clientX, clientY: 120 })
        Object.defineProperty(move, 'pointerType', { value: 'touch' })
        fireEvent(canvas, move)
      }
    },
    () => touch('touchstart', 530, 103, 2),
    () => touch('touchcancel', 530),
    () => map.emit('movestart'),
    () => map.emit('style.load'),
    () => fireEvent.blur(window),
  ]) {
    touch('touchstart', 10)
    map.emit('contextmenu', { point: { x: 1, y: 2 }, originalEvent: new MouseEvent('contextmenu') })
    expect(menu()).toBeNull()
    cancel()
    touch('touchend', 600)
    expect(menu()).toBeNull()
  }
  const track = { point: { x: 20, y: 25 }, originalEvent: { button: 0 } }
  let finish!: (data: TrackPreviewsResponse) => void
  vi.mocked(fetchTrackPreviews).mockReturnValueOnce(
    new Promise(resolve => {
      finish = resolve
    }),
  )
  map.queryRenderedFeatures.mockReturnValueOnce([{ properties: { activity_id: 'track' } }])
  map.emit('mousedown', track)
  map.emit('click', track)
  expect([...map.highlighted]).toEqual(['track'])
  touch('touchstart', 1000)
  touch('touchend', 1500, 105)
  expect(map.unproject).toHaveBeenLastCalledWith([93, 100])
  expect(menu()).toBeTruthy()
  expect([...map.highlighted]).toEqual([])
  await act(async () =>
    finish({ total: 1, items: [{ id: 'track', track_ids: ['track'] } as TrackPreviewsResponse['items'][number]] }),
  )
  expect([...map.highlighted]).toEqual([])
  fireEvent.click(canvas)
  expect(menu()).toBeTruthy()
  touch('touchstart', 1600)
  touch('touchend', 1620)
  expect(menu()).toBeNull()
  const tap = vi.fn()
  canvas.addEventListener('click', tap)
  const button = screen.getByTitle(i18n.t('map.routePlanner'))
  const activate = vi.fn()
  button.addEventListener('click', activate, { once: true })
  fireEvent.keyDown(button, { key: 'Enter' })
  fireEvent.click(button)
  expect(activate).toHaveBeenCalledOnce()
  fireEvent.click(button)
  touch('touchstart', 1700)
  touch('touchend', 1710)
  fireEvent.click(canvas)
  expect(tap).toHaveBeenCalledTimes(1)
})

function rulerPoints() {
  const data = map.getSource('ruler-confirmed')?.setData.mock.calls.at(-1)?.[0]
  return data?.features
    .filter((f: GeoJSON.Feature) => f.geometry.type === 'Point')
    .map((f: GeoJSON.Feature<GeoJSON.Point>) => f.geometry.coordinates)
}

function closeRuler() {
  const panel = screen.getByRole('region', { name: i18n.t('map.ruler.title') })
  fireEvent.click(within(panel).getByTitle(i18n.t('common.close')))
}

it('keeps planner and ruler keyboard history independent and leaves the measurement passive', async () => {
  await renderPage()
  map.emit('style.load')
  fireEvent.click(screen.getByTitle(i18n.t('map.routePlanner')))
  fireEvent.click(screen.getByTitle(i18n.t('map.hideRoutePlanner')))
  const click = { point: { x: 20, y: 25 }, lngLat: { lng: 1, lat: 2 }, originalEvent: { button: 0 } }
  map.emit('click', click)
  const waypoints = () => map.getSource('route-planner-waypoints-source')?.setData.mock.calls.at(-1)?.[0].features
  expect(waypoints()).toHaveLength(1)
  fireEvent.click(screen.getAllByTitle(i18n.t('map.ruler.title'))[0])
  const canvas = map.getCanvas()
  fireEvent.keyDown(canvas, { key: 'Enter' })
  map.unproject.mockReturnValue({ lng: 3, lat: 4.01 })
  fireEvent.keyDown(canvas, { key: 'Enter' })
  expect(rulerPoints()).toEqual([
    [3, 4],
    [3, 4.01],
  ])
  fireEvent.keyDown(canvas, { key: 'z', ctrlKey: true })
  expect(rulerPoints()).toEqual([[3, 4]])
  expect(waypoints()).toHaveLength(1)
  fireEvent.keyDown(canvas, { key: 'z', ctrlKey: true, shiftKey: true })
  closeRuler()
  expect(document.activeElement).toBe(canvas)
  fireEvent.keyDown(canvas, { key: 'z', ctrlKey: true })
  expect(waypoints()).toHaveLength(0)
  expect(rulerPoints()).toEqual([
    [3, 4],
    [3, 4.01],
  ])
  expect(localStorage.getItem('skadia-planner-panel-visible')).toBe('false')
})

it('keeps the storage warning with the passive measurement until the user clears it', async () => {
  await renderPage()
  map.emit('style.load')
  fireEvent.click(screen.getAllByTitle(i18n.t('map.ruler.title'))[0])
  const write = vi.spyOn(Storage.prototype, 'setItem').mockImplementationOnce(() => {
    throw new DOMException('', 'QuotaExceededError')
  })
  try {
    fireEvent.keyDown(map.getCanvas(), { key: 'Enter' })
  } finally {
    write.mockRestore()
  }
  const warning = i18n.t('map.ruler.storage')
  expect(screen.getByText(warning)).toBeTruthy()
  closeRuler()
  expect(screen.getByText(warning)).toBeTruthy()
  fireEvent.click(screen.getByTitle(i18n.t('map.ruler.clear')))
  expect(screen.queryByText(warning)).toBeNull()
})

it('routes only confirmed points, including when started from the location menu', async () => {
  const client = await renderPage()
  act(() => {
    client.setQueryData(['capabilities'], { routing: true, badrouter: true })
  })
  map.emit('style.load')
  contextMenu()
  fireEvent.click(screen.getByText(i18n.t('map.ruler.start')))
  expect(rulerPoints()).toEqual([[3, 4]])
  fireEvent.click(screen.getByText(i18n.t('map.ruler.ways')))
  fireEvent.click(screen.getByText(i18n.t('common.confirm')))
  const requests = () => vi.mocked(apiClient).mock.calls.filter(([path]) => path === '/routing/route-internal')
  map.unproject.mockReturnValue({ lng: 3.01, lat: 4.01 })
  fireEvent.keyDown(map.getCanvas(), { key: 'ArrowRight' })
  map.emit('move')
  expect(screen.getByText(i18n.t('map.ruler.preview'))).toBeTruthy()
  expect(requests()).toHaveLength(0)
  fireEvent.click(screen.getByText(i18n.t('map.ruler.set')))
  await waitFor(() => expect(requests()).toHaveLength(1))
  fireEvent.click(screen.getByText(i18n.t('map.ruler.finish')))
  expect(screen.getByText(i18n.t('map.ruler.directBearing'))).toBeTruthy()
  map.unproject.mockReturnValue({ lng: 3, lat: 5 })
  map.emit('move')
  expect(screen.queryByText(i18n.t('map.ruler.preview'))).toBeNull()
  expect(requests()).toHaveLength(1)
  closeRuler()
  contextMenu()
  fireEvent.click(screen.getByText(i18n.t('map.ruler.replace')))
  expect(rulerPoints()).toEqual([[3, 5]])
  fireEvent.keyDown(map.getCanvas(), { key: 'z', ctrlKey: true })
  expect(rulerPoints()).toHaveLength(2)
})

it('explains a refused return leg even while the next point is a valid preview', async () => {
  await renderPage()
  map.emit('style.load')
  fireEvent.click(screen.getAllByTitle(i18n.t('map.ruler.title'))[0])
  for (const [lat, lng] of [
    [80, 0],
    [0, 70],
    [80, 140],
  ]) {
    map.unproject.mockReturnValue({ lat, lng })
    fireEvent.keyDown(map.getCanvas(), { key: 'Enter' })
  }
  map.unproject.mockReturnValue({ lat: 50, lng: 140 })
  map.emit('move')
  expect(screen.getByText(i18n.t('map.ruler.preview'))).toBeTruthy()
  fireEvent.click(screen.getByText(i18n.t('map.ruler.closeRing')))
  expect(screen.getByText(i18n.t('map.ruler.problem.outside'))).toBeTruthy()
  expect(rulerPoints()).toHaveLength(3)
})

it('clears a rejected placement when the keyboard target changes', async () => {
  await renderPage()
  map.emit('style.load')
  fireEvent.click(screen.getAllByTitle(i18n.t('map.ruler.title'))[0])
  fireEvent.keyDown(map.getCanvas(), { key: 'Enter' })
  fireEvent.keyDown(map.getCanvas(), { key: 'Enter' })
  const duplicate = i18n.t('map.ruler.problem.duplicate')
  expect(screen.getByText(duplicate)).toBeTruthy()
  map.unproject.mockReturnValue({ lat: 4.01, lng: 3 })
  map.emit('move')
  expect(screen.queryByText(duplicate)).toBeNull()
  map.unproject.mockReturnValue({ lat: 89, lng: 3 })
  map.emit('move')
  expect(screen.getByText(i18n.t('map.ruler.problem.outside'))).toBeTruthy()
})

function dropPreview(target: Element, file = mixed) {
  return fireEvent.drop(target, { dataTransfer: { types: ['Files'], files: [file] } })
}

function closeGpxPreview(action: string) {
  const panel = screen.getByRole('complementary', { name: i18n.t('gpx.title') })
  fireEvent.click(within(panel).getByRole('button', { name: action }))
  expect(panel.isConnected).toBe(false)
}

const waypointsOnMap = () => map.getSource('route-planner-waypoints-source')?.setData.mock.lastCall?.[0].features
const previewFeatures = () => map.getSource('gpx-preview')?.setData.mock.lastCall?.[0].features

it('pauses track inspection and segment navigation only while choosing a GPX course', async () => {
  await renderPage({ showSegmentsOverlay: true })
  map.emit('style.load')
  localGpxReader()
  const track = { point: { x: 20, y: 25 }, originalEvent: { button: 0 } }
  const inspect = () => {
    map.emit('mousedown', track)
    map.emit('click', track)
  }
  const openSegment = () =>
    map.emit('click:segments-overlay-lines', { point: { x: 20, y: 25 }, features: [{ properties: { id: 'one' } }] })
  await waitFor(() => expect(map.getLayer('segments-overlay-lines')).toBe(true))
  map.queryRenderedFeatures.mockImplementation((_point?: unknown, options?: { layers: string[] }) =>
    options?.layers.includes('heatmap-lines') ? [{ properties: { activity_id: 'track' } }] : [],
  )
  vi.mocked(fetchTrackPreviews).mockImplementation(() => new Promise(() => {}))
  inspect()
  expect([...map.highlighted]).toEqual(['track'])
  dropPreview(map.getCanvas())
  await screen.findByRole('heading', { name: i18n.t('gpx.title') })
  await waitFor(() => expect([...map.highlighted]).toEqual([]))
  expect(map.getLayer('segments-overlay-lines')).toBe(true)
  inspect()
  expect(fetchTrackPreviews).toHaveBeenCalledTimes(1)
  openSegment()
  expect(screen.queryByTestId('segment-page')).toBeNull()
  fireEvent.keyDown(document.activeElement!, { key: 'Escape' })
  expect(map.getLayer('gpx-lines')).toBe(true)
  inspect()
  expect(fetchTrackPreviews).toHaveBeenCalledTimes(2)
  openSegment()
  expect(screen.getByTestId('segment-page')).toBeTruthy()
})

it('opens no segment while a tool takes the clicks', async () => {
  await renderPage({ showSegmentsOverlay: true })
  map.emit('style.load')
  const openSegment = () =>
    map.emit('click:segments-overlay-lines', { point: { x: 20, y: 25 }, features: [{ properties: { id: 'one' } }] })
  await waitFor(() => expect(map.getLayer('segments-overlay-lines')).toBe(true))
  const assignment = screen.getByText(i18n.t('map.assignment'), { selector: 'button' })
  fireEvent.click(assignment)
  openSegment()
  expect(screen.queryByTestId('segment-page')).toBeNull()
  fireEvent.click(assignment)
  openSegment()
  expect(screen.getByTestId('segment-page')).toBeTruthy()
})

it('opens the closed trail instead of the segment below its symbol', async () => {
  await renderPage({ showSegmentsOverlay: true, showTrailClosures: true })
  map.emit('style.load')
  await waitFor(() => expect(map.getLayer('trail-closure-symbols')).toBe(true))
  await waitFor(() => expect(map.getLayer('segments-overlay-lines')).toBe(true))
  const hit = { point: { x: 20, y: 25 }, originalEvent: { button: 0 }, features: [{ properties: { id: 'one' } }] }
  const clickOn = (layer: string) => {
    map.queryRenderedFeatures.mockImplementation((_point?: unknown, options?: { layers: string[] }) =>
      options?.layers.includes(layer)
        ? [{ properties: { id: 7, activity_id: 'track' }, geometry: { type: 'LineString' } }]
        : [],
    )
    map.emit('mousedown', hit)
    map.emit('click', hit)
  }
  clickOn('trail-closure-symbols')
  map.emit('click:segments-overlay-lines', hit)
  expect(screen.queryByTestId('segment-page')).toBeNull()
  expect(screen.getByRole('dialog', { name: i18n.t('map.closures.card') })).toBeTruthy()

  // A tour next to it closes the notice.
  vi.mocked(fetchTrackPreviews).mockImplementation(() => new Promise(() => {}))
  clickOn('heatmap-lines')
  expect(screen.queryByRole('dialog', { name: i18n.t('map.closures.card') })).toBeNull()
  expect([...map.highlighted]).toEqual(['track'])

  // A line of a closed trail comes before the tour below it.
  clickOn('trail-closures:lines')
  expect(screen.getByRole('dialog', { name: i18n.t('map.closures.card') })).toBeTruthy()
  expect([...map.highlighted]).toEqual([])

  // The ruler takes the clicks and closes the notice.
  fireEvent.click(screen.getByText(i18n.t('map.ruler.title'), { selector: 'button' }))
  expect(screen.queryByRole('dialog', { name: i18n.t('map.closures.card') })).toBeNull()
  clickOn('trail-closure-symbols')
  expect(screen.queryByRole('dialog', { name: i18n.t('map.closures.card') })).toBeNull()
  expect(map.getLayer('trail-closure-symbols')).toBe(true)
})

it('pauses a draft only after a successful read and resumes with its history and passive lines', async () => {
  await renderPage()
  map.emit('style.load')
  localGpxReader()
  fireEvent.click(screen.getByTitle(i18n.t('map.routePlanner')))
  const click = { point: { x: 20, y: 25 }, lngLat: { lng: 1, lat: 2 }, originalEvent: { button: 0 } }
  map.emit('click', click)
  expect(waypointsOnMap()).toHaveLength(1)
  const undo = () => fireEvent.keyDown(document.body, { key: 'z', ctrlKey: true })
  const canvas = map.getCanvas()
  dropPreview(canvas, previewFile(''))
  await screen.findByText(i18n.t('gpx.error.empty'))
  expect(map.fitBounds).not.toHaveBeenCalled()
  expect(waypointsOnMap()).toHaveLength(1)
  expect(dropPreview(canvas)).toBe(false)
  const title = await screen.findByRole('heading', { name: i18n.t('gpx.title') })
  expect(document.activeElement).toBe(title)
  expect(map.getLayer('route-planner-waypoints')).toBe(true)
  expect(map.getLayer('gpx-lines')).toBe(true)
  expect(previewFeatures()).toHaveLength(4)
  expect(previewFeatures()[0].geometry.coordinates).toEqual([
    [179, 0],
    [181, 1],
    [182, 2],
  ])
  expect(previewFeatures()[3]).toMatchObject({ geometry: { coordinates: [185, 4] }, properties: { name: '<Stop>' } })
  expect(map.fitBounds).toHaveBeenCalledWith([179, 0, 182, 2], expect.objectContaining({ animate: false }))
  map.emit('click', { ...click, point: { x: 200, y: 200 } })
  expect(undo()).toBe(true)
  expect(waypointsOnMap()).toHaveLength(1)
  const label = i18n.t('gpx.course', { number: 2 })
  fireEvent.click(screen.getByRole('button', { name: i18n.t('gpx.fitLine', { label }) }))
  expect(map.fitBounds).toHaveBeenLastCalledWith([179, 0, 181, 1], expect.anything())
  expect(previewFeatures()[1].properties.focus).toBe(1)
  fireEvent.click(screen.getByRole('button', { name: i18n.t('gpx.visible', { label }) }))
  expect(previewFeatures()).toHaveLength(3)
  const points = i18n.t('gpx.waypoints', { count: 1 })
  fireEvent.click(screen.getByRole('button', { name: i18n.t('gpx.visible', { label: points }) }))
  expect(previewFeatures()).toHaveLength(2)
  fireEvent.click(screen.getByRole('button', { name: i18n.t('map.layers.open') }))
  fireEvent.keyDown(document.activeElement!, { key: 'Escape' })
  expect(screen.queryByRole('region', { name: i18n.t('map.layers.title') })).toBeNull()
  expect(title.isConnected).toBe(true)
  fireEvent.click(screen.getByRole('button', { name: i18n.t('gpx.collapse') }))
  expect(screen.queryByText(i18n.t('gpx.noElevation'))).toBeNull()
  expect(undo()).toBe(true)
  fireEvent.keyDown(document.activeElement!, { key: 'Escape' })
  expect(screen.queryByRole('heading', { name: i18n.t('gpx.title') })).toBeNull()
  expect(previewFeatures()).toHaveLength(2)
  expect(undo()).toBe(false)
  expect(waypointsOnMap()).toHaveLength(0)
  const trigger = screen.getByRole('button', { name: i18n.t('gpx.open') })
  expect(document.activeElement).toBe(trigger)
  fireEvent.click(trigger)
  expect(screen.getByRole('button', { name: i18n.t('gpx.visible', { label }) }).getAttribute('aria-pressed')).toBe(
    'false',
  )
  expect(map.fitBounds).toHaveBeenCalledTimes(2)
  fireEvent.click(screen.getByRole('button', { name: i18n.t('gpx.remove') }))
  expect(map.getSource('gpx-preview')).toBeUndefined()
  expect(map.getLayer('gpx-lines')).toBe(false)
  fireEvent.keyDown(document.body, { key: 'z', ctrlKey: true, shiftKey: true })
  expect(waypointsOnMap()).toHaveLength(1)
})

it('leaves a measurement in control until closed and keeps it while previewing GPX', async () => {
  await renderPage()
  map.emit('style.load')
  const started = localGpxReader()
  const canvas = map.getCanvas()
  fireEvent.click(screen.getByTitle(i18n.t('map.ruler.title')))
  fireEvent.keyDown(canvas, { key: 'Enter' })
  expect(dropPreview(canvas)).toBe(false)
  expect(started).not.toHaveBeenCalled()
  closeRuler()
  dropPreview(canvas)
  await screen.findByRole('heading', { name: i18n.t('gpx.title') })
  expect(screen.queryByRole('button', { name: i18n.t('map.ruler.title') })).toBeNull()
  expect(rulerPoints()).toEqual([[3, 4]])
  closeGpxPreview(i18n.t('common.close'))
  fireEvent.click(screen.getByTitle(i18n.t('map.ruler.title')))
  expect(previewFeatures()).toHaveLength(4)
  fireEvent.keyDown(canvas, { key: 'z', ctrlKey: true })
  expect(rulerPoints()).toHaveLength(0)
})

it('reserves GPX drops during a marker drag and while a dialog owns the map', async () => {
  await renderPage({ withPin: true })
  map.emit('style.load')
  const started = localGpxReader()
  const pin = document.querySelector('[data-tag-id="place"]')!
  fireEvent(pin, new Event('dragstart'))
  expect(dropPreview(pin)).toBe(false)
  expect(screen.getByText(i18n.t('gpx.error.busy'))).toBeTruthy()
  expect(started).not.toHaveBeenCalled()
  fireEvent(pin, new Event('dragend'))
  contextMenu()
  expect(screen.getByRole('dialog', { name: i18n.t('map.locationMenu.title') })).toBeTruthy()
  expect(dropPreview(map.getCanvas())).toBe(false)
  expect(started).not.toHaveBeenCalled()
  expect(assignActivitiesToTag).not.toHaveBeenCalled()
})

it('fits standalone waypoints once and protects the saved camera through style changes, closing and removal', async () => {
  await renderPage()
  map.emit('style.load')
  localGpxReader()
  const initial = loadViewport()
  map.fitBounds.mockImplementation(() => {
    map.getZoom.mockReturnValue(13)
    map.emit('moveend')
  })
  fireEvent.change(document.querySelector('input[type=file]')!, {
    target: { files: [previewFile('<wpt lat="3" lon="4"><name>Point</name></wpt>')] },
  })
  await screen.findByText('Point')
  expect(map.fitBounds).toHaveBeenCalledWith([4, 3, 4, 3], expect.anything())
  expect(loadViewport()).toEqual(initial)
  fireEvent.click(screen.getByRole('button', { name: 'second' }))
  map.emit('style.load')
  expect(map.getLayer('gpx-waypoints')).toBe(true)
  expect(previewFeatures()).toHaveLength(1)
  fireEvent.keyDown(document.activeElement!, { key: 'Escape' })
  map.emit('movestart', { originalEvent: new MouseEvent('mousedown') })
  map.getZoom.mockReturnValue(15)
  map.emit('moveend')
  expect(loadViewport()).toEqual({ ...initial, baseStyle: 'second' })
  fireEvent.click(screen.getByRole('button', { name: i18n.t('gpx.open') }))
  fireEvent.click(screen.getByRole('button', { name: i18n.t('gpx.remove') }))
  map.getZoom.mockReturnValue(16)
  map.emit('moveend')
  expect(loadViewport()).toEqual({ ...initial, baseStyle: 'second' })
  expect(map.fitBounds).toHaveBeenCalledOnce()
  map.emit('movestart', { originalEvent: new MouseEvent('mousedown') })
  map.getZoom.mockReturnValue(17)
  map.emit('moveend')
  expect(loadViewport()?.zoom).toBe(17)
})

it('restores a focused comparison after changing styles and discards all local layers on page hide', async () => {
  await renderPage()
  map.emit('style.load')
  const started = localGpxReader()
  const canvas = map.getCanvas()
  dropPreview(canvas)
  await screen.findByText(i18n.t('gpx.found', { count: 3 }))
  fireEvent.click(screen.getByText('Return'))
  expect(previewFeatures()[2].properties.focus).toBe(1)
  fireEvent.click(screen.getByRole('button', { name: 'second' }))
  dropPreview(canvas)
  expect(started).toHaveBeenCalledOnce()
  map.emit('style.load')
  expect(previewFeatures()[2].properties.focus).toBe(1)
  expect(map.fitBounds).toHaveBeenCalledOnce()
  act(() => window.dispatchEvent(new PageTransitionEvent('pagehide', { persisted: true })))
  expect(map.getSource('gpx-preview')).toBeUndefined()
  expect(screen.queryByText('Return')).toBeNull()
  expect(JSON.stringify(vi.mocked(apiClient).mock.calls)).not.toContain('Test ridge')
  expect(JSON.stringify(localStorage)).not.toContain('Test ridge')
})

it('switches from a partial file profile to a line without heights without fetching an elevation', async () => {
  await renderPage()
  map.emit('style.load')
  localGpxReader()
  const file = previewFile(`
    <trk><trkseg><trkpt lat="0" lon="0"><ele>0</ele></trkpt>
    <trkpt lat="0" lon="1"><ele>10</ele></trkpt><trkpt lat="0" lon="2"/>
    <trkpt lat="0" lon="3"><ele>80</ele></trkpt><trkpt lat="0" lon="4"><ele>75</ele></trkpt></trkseg></trk>
    <rte><name>Flat</name><rtept lat="1" lon="2"/><rtept lat="2" lon="3"/></rte>`)
  vi.mocked(apiClient).mockClear()
  dropPreview(map.getCanvas(), file)
  await screen.findByText(i18n.t('counting.partial'))
  expect(screen.getByText('10 m')).toBeTruthy()
  expect(screen.getByText('5 m')).toBeTruthy()
  fireEvent.click(screen.getByText('Flat'))
  expect(screen.getByText(i18n.t('gpx.noElevation'))).toBeTruthy()
  expect(screen.queryByText(i18n.t('counting.partial'))).toBeNull()
  expect(map.fitBounds).toHaveBeenCalledOnce()
  expect(
    vi.mocked(apiClient).mock.calls.filter(([path]) => /elevation|routing|import|routes|activities/.test(path)),
  ).toEqual([])
})

it('places Open GPX directly to the right of Planner and adopts a course into the planner via protected switch', async () => {
  await renderPage()
  map.emit('style.load')
  localGpxReader()

  // Placement check: Open GPX is immediately to the right of Planner in the same group.
  const plannerBtn = screen.getByTitle(i18n.t('map.routePlanner'))
  const gpxBtn = screen.getByRole('button', { name: i18n.t('gpx.open') })
  expect(plannerBtn.nextElementSibling).toBe(gpxBtn)

  // Place a single waypoint in the planner so switching is protected.
  fireEvent.click(plannerBtn)
  map.emit('click', { point: { x: 20, y: 25 }, lngLat: { lng: 1, lat: 2 }, originalEvent: { button: 0 } })
  expect(waypointsOnMap()).toHaveLength(1)

  const file = previewFile(
    '<trk><name>Map GPX</name><type>hiking</type><trkseg><trkpt lat="47" lon="11"/><trkpt lat="47.01" lon="11.01"/></trkseg></trk>',
  )
  dropPreview(map.getCanvas(), file)
  await screen.findByRole('heading', { name: i18n.t('gpx.title') })

  fireEvent.click(screen.getByRole('button', { name: i18n.t('gpx.edit.action') }))
  const editDialog = within(screen.getByRole('dialog', { name: i18n.t('gpx.edit.title') }))
  fireEvent.click(editDialog.getByRole('button', { name: i18n.t('gpx.edit.confirm') }))

  // Protected 3-way switch dialog appears with Save disabled (single waypoint).
  const switchDialog = within(screen.getByRole('dialog', { name: i18n.t('routePlanner.discard.switchTitle') }))
  expect(
    (switchDialog.getByRole('button', { name: i18n.t('routePlanner.save.save') }) as HTMLButtonElement).disabled,
  ).toBe(true)
  // Cancelling returns to the GPX preview selection unchanged.
  fireEvent.click(switchDialog.getByRole('button', { name: i18n.t('common.cancel') }))
  expect(screen.getByRole('heading', { name: i18n.t('gpx.title') })).toBeTruthy()
  expect(waypointsOnMap()).toHaveLength(1)

  // Confirming again and choosing Discard replaces the draft and removes the GPX preview overlay.
  fireEvent.click(screen.getByRole('button', { name: i18n.t('gpx.edit.action') }))
  fireEvent.click(
    within(screen.getByRole('dialog', { name: i18n.t('gpx.edit.title') })).getByRole('button', {
      name: i18n.t('gpx.edit.confirm'),
    }),
  )
  fireEvent.click(
    within(screen.getByRole('dialog', { name: i18n.t('routePlanner.discard.switchTitle') })).getByRole('button', {
      name: i18n.t('routePlanner.discard.confirm'),
    }),
  )
  expect(screen.queryByRole('heading', { name: i18n.t('gpx.title') })).toBeNull()
  expect(map.getSource('gpx-preview')).toBeUndefined()
  expect(waypointsOnMap()).toHaveLength(2)
})

function sampleRoute() {
  const coords: [number, number][] = [
    [11, 47],
    [11.01, 47.01],
  ]
  const distances = cumulativeDistancesM(coords)
  const line = {
    id: 0,
    kind: 'trk' as const,
    source: 1,
    part: 1,
    parts: 1,
    name: 'Handoff Track',
    type: 'hiking',
    coordinates: coords,
    profile: distances.map(dist_m => ({ dist_m, ele_m: null })),
    distanceM: distances.at(-1)!,
  }
  const built = buildGpxRoute(line, {
    name: 'Handoff Track',
    sport_type: 'hiking',
    sub_type: null,
    is_electric: false,
  })
  if ('error' in built) throw new Error(built.error)
  const sel = initialSelection({ metadataName: '', lines: [line], waypoints: [], notices: [] })

  return { ...built, sel }
}

it('consumes a staged handoff from RoutesPage once, and returns with the selection when routing is unavailable', async () => {
  const built = sampleRoute()
  const { sel } = built
  // 1. Routing unavailable -> returns to /routes with selection staged for restoration.
  stageGpxPlannerHandoff({ userId: 'example', draft: built.draft, selection: sel })
  await renderPage({ routing: false })
  expect(await screen.findByTestId('routes-return')).toBeTruthy()
  expect(peekGpxPlannerHandoff('example')).toBeNull()
  const returned = consumeGpxReturnSelection('example')
  expect(returned).toMatchObject({ selection: sel, reason: 'unavailable' })

  // 2. Routing available -> consumes once and loads the draft into the planner.
  cleanup()
  stageGpxPlannerHandoff({ userId: 'example', draft: built.draft, selection: sel })
  await renderPage({ routing: true })
  map.emit('style.load')
  await waitFor(() => expect(waypointsOnMap()).toHaveLength(2))
  expect(peekGpxPlannerHandoff('example')).toBeNull()
  expect(consumeGpxReturnSelection('example')).toBeNull()
})

it('keeps a failed base source visible while other sources load until it recovers or is removed', async () => {
  await renderPage()
  map.emit('style.load')
  fireEvent.click(screen.getByRole('button', { name: i18n.t('map.compare.title') }))
  map.emit('style.load')
  map.addSource('base', {})
  map.addSource('labels', {})
  const warning = () => screen.queryByText(new RegExp(i18n.t('map.compare.incomplete')))
  map.emit('error', { sourceId: 'base' })
  map.emit('dataloading', { sourceId: 'heatmap' })
  map.emit('sourcedata', { sourceId: 'heatmap', sourceDataType: 'metadata' })
  map.emit('sourcedata', { sourceId: 'base', sourceDataType: 'idle' })
  map.emit('idle')
  expect(warning()).not.toBeNull()
  map.emit('error', { sourceId: 'labels' })
  map.emit('sourcedata', { sourceId: 'base', sourceDataType: 'metadata' })
  expect(warning()).not.toBeNull()
  map.removeSource('labels')
  map.emit('idle')
  expect(warning()).toBeNull()
})

it('compares periods on the same base and restores the original map without writing the comparison', async () => {
  await renderPage()
  map.emit('style.load')
  const original = map
  await waitFor(() => expect(original.getLayer('waters-layer')).toBe(true))
  const button = (key: string) => screen.getByRole('button', { name: i18n.t('map.compare.' + key) })
  fireEvent.click(button('title'))
  expect(original.remove).toHaveBeenCalledOnce()
  expect(renderedMaps).toHaveLength(2)
  const left = map
  left.emit('style.load')
  const gap = { state: 'errored', uses: 1 }
  left.emit('error', { tile: gap })
  const message = new RegExp(i18n.t('map.compare.incomplete'))
  expect(screen.queryByText(message)).not.toBeNull()
  gap.state = 'loaded'
  left.emit('idle')
  expect(screen.queryByText(message)).toBeNull()
  fireEvent.click(button('periods'))
  const right = map
  right.emit('style.load')
  expect(renderedMaps).toHaveLength(3)
  expect(right.getLayer('waters-layer')).toBe(false)
  const url = (m: typeof map) => new URL(m.getSource('heatmap')!.tiles![0]).searchParams
  await waitFor(() => expect(right.getLayer('heatmap-lines')).toBe(true))
  const rightYear = Number(url(right).get('date_from')!.slice(0, 4))
  expect(url(left).get('date_to')).toBe(rightYear - 1 + '-12-31')
  left.emit('move')
  expect(right.jumpTo).toHaveBeenCalledWith({ center: [1, 2], zoom: 8, pitch: 18, bearing: 23, roll: 0 })
  fireEvent.click(screen.getByRole('button', { name: new RegExp('^' + i18n.t('map.compare.left')) }))
  const year = screen.getByRole('spinbutton')
  fireEvent.change(year, { target: { value: '2020' } })
  expect(url(left).get('date_from')).toBe('2020-01-01')
  expect(url(right).get('date_from')).toBe(rightYear + '-01-01')
  const panel = within(screen.getByRole('dialog', { name: i18n.t('map.compare.left') }))
  const toggle = panel.getByRole('button', { name: i18n.t('map.filters.title') })
  fireEvent.click(toggle)
  fireEvent.change(panel.getByPlaceholderText('CH, IT'), { target: { value: 'IT' } })
  fireEvent.click(toggle)
  expect(url(left).get('country_codes')).toBe('IT')
  expect(url(right).has('country_codes')).toBe(false)
  expect(url(left).get('date_from')).toBe('2020-01-01')
  fireEvent.change(year, { target: { value: '' } })
  expect(left.getSource('heatmap')).toBeUndefined()
  fireEvent.change(screen.getByLabelText(i18n.t('map.compare.sharedBase')), { target: { value: 'second' } })
  expect(left.remove).toHaveBeenCalledOnce()
  expect(right.remove).toHaveBeenCalledOnce()
  expect(renderedMaps).toHaveLength(5)
  fireEvent.click(button('done'))
  fireEvent.click(button('close'))
  expect(mapOptions).toMatchObject({ style: location.origin + '/first.json' })
  map.emit('style.load')
  expect(map.jumpTo).toHaveBeenCalledWith({ center: [1, 2], zoom: 8, pitch: 18, bearing: 23, roll: 0 })
  expect(map.getLayer('waters-layer')).toBe(true)
  expect(url(map).has('date_from')).toBe(false)
  expect(apiClient).not.toHaveBeenCalledWith('/settings/map-viewport', expect.objectContaining({ method: 'PUT' }))
})

it('resumes a paused route with undo and a passive GPX preview on a fresh canvas', async () => {
  await renderPage()
  map.emit('style.load')
  localGpxReader()
  fireEvent.click(screen.getByTitle(i18n.t('map.routePlanner')))
  map.emit('click', { point: { x: 20, y: 25 }, lngLat: { lng: 1, lat: 2 }, originalEvent: { button: 0 } })
  expect(waypointsOnMap()).toHaveLength(1)
  dropPreview(map.getCanvas())
  await screen.findByRole('heading', { name: i18n.t('gpx.title') })
  closeGpxPreview(i18n.t('gpx.resume'))
  const before = map
  fireEvent.click(screen.getByRole('button', { name: i18n.t('map.compare.title') }))
  expect(map).not.toBe(before)
  map.emit('style.load')
  expect(map.getLayer('gpx-lines')).toBe(false)
  expect(map.getLayer('route-planner-waypoints')).toBe(false)
  fireEvent.keyDown(document.body, { key: 'z', ctrlKey: true })
  fireEvent.keyDown(document.body, { key: 'Escape' })
  map.emit('style.load')
  expect(previewFeatures()).toHaveLength(4)
  expect(map.fitBounds).not.toHaveBeenCalled()
  expect(waypointsOnMap()).toHaveLength(1)
  fireEvent.keyDown(document.body, { key: 'z', ctrlKey: true })
  expect(waypointsOnMap()).toHaveLength(0)
  fireEvent.click(screen.getByTitle(i18n.t('routePlanner.panel.close')))
  expect(map.getLayer('route-planner-waypoints')).toBe(false)
})

it('disposes of a pending style on pagehide and follows the restored segment viewport', async () => {
  await renderPage()
  map.emit('style.load')
  fireEvent.click(screen.getByRole('button', { name: i18n.t('map.segments') }))
  fireEvent.click(screen.getByRole('button', { name: i18n.t('map.compare.title') }))
  const pending = map
  expect(mapOptions).not.toHaveProperty('transformStyle')
  expect(pending.setStyle).toHaveBeenCalledWith(
    location.origin + '/first.json',
    expect.objectContaining({ transformStyle: expect.any(Function) }),
  )
  act(() => {
    window.dispatchEvent(new Event('pagehide'))
  })
  expect(pending.remove).toHaveBeenCalledOnce()
  expect(map).not.toBe(pending)
  map.emit('style.load')
  map.getBounds.mockReturnValue({ getWest: () => 3, getSouth: () => 1, getEast: () => 7, getNorth: () => 5 })
  map.emit('moveend')
  await waitFor(() => {
    const requests = vi.mocked(apiClient).mock.calls.filter(([url]) => url.startsWith('/segments?'))
    expect(
      requests.some(
        ([url]) => new URL(url, location.origin).searchParams.get('bbox') === '3.000000,1.000000,7.000000,5.000000',
      ),
    ).toBe(true)
  })
})

it('keeps an unsaved custom map name through comparison', async () => {
  await renderPage()
  map.emit('style.load')
  fireEvent.click(screen.getByRole('button', { name: i18n.t('map.customMaps.title') }))
  fireEvent.click(screen.getByText(i18n.t('map.customMapPanel.newMap')))
  const name = () => screen.getByPlaceholderText(i18n.t('map.customMapPanel.mapNamePlaceholder')) as HTMLInputElement
  fireEvent.change(name(), { target: { value: 'Draft' } })
  fireEvent.click(screen.getByRole('button', { name: i18n.t('map.compare.title') }))
  fireEvent.click(screen.getByRole('button', { name: i18n.t('map.compare.close') }))
  expect(name().value).toBe('Draft')
})

function searchFromMenu(tool: string) {
  contextMenu()
  fireEvent.click(menuRow('map.tourSearch.title'))
  fireEvent.click(menuRow('map.tourSearch.' + tool))
  expect(locationMenu()).toBeNull()
}
const searchToggle = (key: string) => screen.getByRole('button', { name: i18n.t('map.tourSearch.' + key) })

it('starts each tour search from the location menu with the focus where the tool needs it', async () => {
  await renderPage({ withSearch: true })
  map.emit('style.load')
  const canvas = map.getCanvas()
  for (const [tool, mode] of [
    ['passages.between', 'passages.between'],
    ['viewport', 'viewport'],
  ]) {
    searchFromMenu(tool)
    expect(searchToggle(mode)).toHaveAttribute('aria-pressed', 'true')
    expect(canvas).not.toHaveFocus()
    expect(document.body).not.toHaveFocus()
    fireEvent.click(exitSearch())
  }
  for (const shape of ['rectangle', 'circle']) {
    searchFromMenu(shape)
    expect(searchToggle(shape)).toHaveAttribute('aria-pressed', 'true')
    expect(screen.getByText(new RegExp(i18n.t('map.tourSearch.start')))).toBeVisible()
    expect(canvas).toHaveFocus()
    fireEvent.click(screen.getByText(i18n.t('common.cancel')))
    expect(searchToggle('viewport')).toHaveAttribute('aria-pressed', 'true')
    fireEvent.click(searchToggle('passages.between'))
    fireEvent.click(searchToggle('passages.area'))
    expect(searchToggle('viewport')).toHaveAttribute('aria-pressed', 'true')
    fireEvent.click(exitSearch())
  }
  fireEvent.click(searchButton())
  expect(searchToggle('viewport')).toHaveAttribute('aria-pressed', 'true')
  expect(searchToggle('passages.area')).toHaveAttribute('aria-pressed', 'true')
})

it('keeps the drawn area and the chosen mode of a search from the menu after an activity', async () => {
  await renderPage({ withSearch: true })
  map.emit('style.load')
  searchFromMenu('circle')
  await screen.findByText('first trip')
  map.emit('mousedown', {
    point: { x: 140, y: 150 },
    preventDefault: vi.fn(),
    originalEvent: { button: 0, target: map.getCanvas() },
  })
  fireEvent.mouseMove(window, { buttons: 1, clientX: 240, clientY: 180 })
  fireEvent.mouseUp(window, { clientX: 240, clientY: 180 })
  const drawn = listings().at(-1)!.body.area
  expect(drawn).toMatchObject({ radius_m: expect.any(Number) })
  await (await visitActivity())()
  await screen.findByTestId('track-preview-card')
  expect(screen.queryByText(i18n.t('map.tourSearch.confirm'))).toBeNull()
  expect(listings().at(-1)!.body.area).toEqual(drawn)
  fireEvent.click(exitSearch())

  searchFromMenu('passages.between')
  fireEvent.click(searchToggle('passages.area'))
  await (await visitActivity())()
  await screen.findByTestId('track-preview-card')
  expect(searchToggle('passages.area')).toHaveAttribute('aria-pressed', 'true')
  expect(searchToggle('viewport')).toHaveAttribute('aria-pressed', 'true')
})

it('disables the tour search in the location menu with the reason of the toolbar', async () => {
  await renderPage({ withSearch: true })
  map.getProjection.mockReturnValue({ type: 'globe' })
  map.emit('style.load')
  contextMenu()
  expect(menuRow('map.tourSearch.title')).toBeDisabled()
  expect(menuRow('map.tourSearch.title')).toHaveAccessibleDescription(i18n.t('map.tourSearch.unsupportedMap'))
  expect(menuRow('map.compare.title')).toBeEnabled()
})

const summitMap = () => screen.queryByRole('dialog', { name: i18n.t('summitCollection.title') })

function openSummitMap() {
  const before = map
  contextMenu()
  fireEvent.click(menuRow('map.layers.summits.openCollection'))
  expect(summitMap()).toHaveAttribute('aria-modal', 'true')
  expect(map).not.toBe(before)
  map.emit('style.load')
}

it('opens the summit collection at the section of the map and returns to it with Escape', async () => {
  await renderPage({ summits: true })
  map.emit('style.load')
  fireEvent.click(screen.getByRole('button', { name: 'second' }))
  map.emit('style.load')
  map.getZoom.mockReturnValue(15)
  const original = map
  fireEvent.click(screen.getByText(i18n.t('map.segments')))
  openSummitMap()
  expect(mapOptions).toMatchObject({
    style: location.origin + '/second.json',
    center: [1, 2],
    zoom: 12,
    bearing: 23,
    pitch: 18,
  })
  expect(original.remove).toHaveBeenCalledOnce()
  expect(summitMap()).toContainElement(document.activeElement as HTMLElement)
  contextMenu()
  expect(locationMenu()).toBeNull()
  const collection = map
  const page = vi.fn()
  window.addEventListener('keydown', page)
  fireEvent.keyDown(document.activeElement!, { key: 'Escape' })
  window.removeEventListener('keydown', page)
  expect(page).not.toHaveBeenCalled()
  expect(summitMap()).toBeNull()
  expect(collection.remove).toHaveBeenCalledOnce()
  map.emit('style.load')
  expect(map.jumpTo).toHaveBeenCalledWith({ center: [1, 2], zoom: 15, pitch: 18, bearing: 23, roll: 0 })
  expect(map.getCanvas()).toHaveFocus()
  expect(screen.getByText(i18n.t('map.segments'))).toHaveAttribute('aria-pressed', 'true')
  contextMenu()
  expect(locationMenu()).toBeVisible()
})

it('closes the summit collection when the page is hidden', async () => {
  await renderPage({ summits: true })
  map.emit('style.load')
  openSummitMap()
  const collection = map
  act(() => void window.dispatchEvent(new Event('pagehide')))
  expect(summitMap()).toBeNull()
  expect(collection.remove).toHaveBeenCalledOnce()
  expect(map).not.toBe(collection)
})

it('opens an activity from the summit collection and comes back to the plain map', async () => {
  const client = await renderPage({ summits: true, withSearch: true })
  const summit = { osm_type: 'N', osm_id: 1, category: 'summit', subtype: 'peak', name: 'Example Peak', lat: 2, lng: 1 }
  client.setQueryData(['summit-collection-all', profile.user_id], [{ ...summit, country_codes: [] }])
  client.setQueryData(
    ['summit-activities', 'N', 1, 'summit', summit.name, undefined],
    [{ activity_id: 'visit', title: 'Example visit', started_at: '2026-05-01T00:00:00Z', sport_type: 'hiking' }],
  )
  map.emit('style.load')
  openSummitMap()
  map.emit('click:summit-collection-points', { features: [{ properties: { key: 'summit:osm:N:1' } }] })
  fireEvent.click(screen.getByText('Example visit'))
  await waitFor(() => expect(location.pathname).toBe('/activities/visit'))
  expect(summitMap()).toBeNull()
  history.back()
  await screen.findByText(i18n.t('map.segments'))
  expect(summitMap()).toBeNull()
})

it('offers no summit collection where summits are not available', async () => {
  await renderPage()
  map.emit('style.load')
  contextMenu()
  expect(menuRow('map.compare.title')).toBeVisible()
  expect(screen.queryByText(i18n.t('map.layers.summits.openCollection'))).toBeNull()
})

async function pinTripInScrolledList(label: string | RegExp = 'missing') {
  const row = (await screen.findByText(label)).closest('button')!
  const list = row.parentElement!.parentElement!
  list.getBoundingClientRect = () => new DOMRect(0, 100, 300, 120)
  row.previousElementSibling!.getBoundingClientRect = () => new DOMRect(0, 88, 300, 60)
  row.getBoundingClientRect = () => new DOMRect(0, 148, 300, 60)
  fireEvent.click(row)
  await screen.findByTestId('track-preview-card')
}

async function visitActivity(label: string | RegExp = 'missing', id = 'missing') {
  const before = map
  await pinTripInScrolledList(label)
  const open = screen.getByText(i18n.t('map.trackInspector.openActivity'))
  expect(before.getLayer('tour-search-track')).toBe(true)
  fireEvent.click(open)
  await screen.findByText(i18n.t('activityDetail.notFound'))
  expect(location.pathname + location.search + location.hash).toBe('/activities/' + id)
  expect(history.state.usr).toBeNull()
  expect(before.remove).toHaveBeenCalledOnce()
  expect(screen.queryByText('first trip')).toBeNull()
  return async () => {
    history.back()
    await waitFor(() => expect(map).not.toBe(before))
    expect(location.pathname + location.search).toBe('/map')
    expect(history.state.usr).toBeFalsy()
    map.emit('style.load')
  }
}

// An unrelated consumer started a first read before the search opened.
// Resolve it even if the cache stops listening to it.
function startOlderRead(client: QueryClient, key: string, value: unknown) {
  const queryKey = [key]
  client.removeQueries({ queryKey, exact: true })
  let finish!: () => void
  const older = new Promise(resolve => {
    finish = () => resolve(value)
  })
  void client.prefetchQuery({ queryKey, queryFn: () => older })
  expect(client.getQueryState(queryKey)).toMatchObject({ status: 'pending', fetchStatus: 'fetching' })
  return finish
}

it('supersedes a pending initial settings read when first opening the search', async () => {
  const client = await renderPage({ withSearch: true })
  map.emit('style.load')
  const finishOlder = startOlderRead(client, 'heatmap-settings', {
    teleport_filter_map: true,
    teleport_threshold_m: 125,
  })
  fireEvent.click(searchButton())
  await screen.findByText('first trip')
  await act(async () => finishOlder())
  expect(listings().filter(read => !read.signal.aborted)).toHaveLength(1)
  for (const { body } of listings()) expect(body.filters.teleport_threshold_m).toBe('350')
})

it.each([350, 125])('checks the returning bookmark against a delayed %i m limit after cache eviction', async limit => {
  const client = await renderOpenSearch()
  const back = await visitActivity()
  const count = listings().length
  expect(listings().at(-1)!.body.filters.teleport_threshold_m).toBe('350')
  const finishOlder = startOlderRead(client, 'heatmap-settings', {
    teleport_filter_map: true,
    teleport_threshold_m: 350,
  })
  const original = vi.mocked(apiClient).getMockImplementation()!
  let finish!: () => void
  const settings = new Promise(resolve => {
    finish = () => resolve({ teleport_filter_map: true, teleport_threshold_m: limit })
  })
  vi.mocked(apiClient).mockImplementation((path, options) =>
    path === '/settings/heatmap' ? settings : original(path, options),
  )
  await back()
  await act(async () => finishOlder())
  expect(client.getQueryState(['heatmap-settings'])?.fetchStatus).toBe('fetching')
  expect(listings()).toHaveLength(count)
  expect(screen.queryByText('first trip')).toBeNull()
  expect(map.getLayer('tour-search-track')).toBe(false)
  await act(async () => finish())
  await screen.findByText('first trip')
  const resumed = listings().slice(count)
  expect(resumed.length).toBeGreaterThan(0)
  for (const { body } of resumed) {
    expect(body.filters.teleport_threshold_m).toBe(String(limit))
    expect(body.anchor_id).toBe(limit === 350 ? 'first trip' : undefined)
  }
  if (limit === 350) await screen.findByTestId('track-preview-card')
  else expect(screen.queryByTestId('track-preview-card')).toBeNull()
  expect(map.getLayer('tour-search-track')).toBe(limit === 350)
})

it('returns from an activity to a paused unsaved planner with its camera, filters and list bookmark', async () => {
  await renderPage({ withSearch: true })
  map.emit('style.load')
  fireEvent.click(screen.getByTitle(i18n.t('map.routePlanner')))
  fireEvent.click(screen.getByTitle(i18n.t('map.hideRoutePlanner')))
  const point = { point: { x: 20, y: 25 }, lngLat: { lng: 1, lat: 2 }, originalEvent: { button: 0 } }
  map.emit('click', point)
  expect(waypointsOnMap()).toHaveLength(1)
  fireEvent.click(searchButton())
  await screen.findByText('first trip')
  const original = listings().at(-1)!
  expect(original.body.area).toMatchObject({ polygon: expect.any(Array) })
  fireEvent.click(screen.getByText(i18n.t('map.tourSearch.circle')))
  map.emit('mousedown', {
    point: { x: 140, y: 150 },
    preventDefault: vi.fn(),
    originalEvent: { button: 0, target: map.getCanvas() },
  })
  fireEvent.mouseMove(window, { buttons: 1, clientX: 240, clientY: 180 })
  expect(original.signal.aborted).toBe(false)
  fireEvent.mouseUp(window, { clientX: 240, clientY: 180 })
  expect(original.signal.aborted).toBe(true)
  fireEvent.click(screen.getByText(i18n.t('map.filters.title')))
  fireEvent.change(screen.getByPlaceholderText('CH, IT'), { target: { value: 'IT' } })
  fireEvent.click(screen.getByText(i18n.t('map.compare.done')))
  const read = listings().at(-1)!
  expect(read.body.filters).toEqual({ country_codes: 'IT', teleport_threshold_m: '350' })
  expect(read.body.area).toMatchObject({ radius_m: expect.any(Number) })
  fireEvent.click(screen.getByText(i18n.t('map.viewModes.heatmap')))
  expect(read.signal.aborted).toBe(false)
  map.emit('click', point)
  const undo = () => fireEvent.keyDown(document.body, { key: 'z', ctrlKey: true })
  undo()
  expect(waypointsOnMap()).toHaveLength(1)
  const back = await visitActivity()
  expect(read.signal.aborted).toBe(true)
  const previous = listings().length
  await back()
  await screen.findByTestId('track-preview-card')
  const requests = listings().slice(previous)
  expect(requests.length).toBeGreaterThan(0)
  for (const request of requests) expect(request.body).toEqual({ ...read.body, anchor_id: 'first trip' })
  expect(map.getLayer('tour-search-track')).toBe(true)
  expect(map.jumpTo).toHaveBeenCalledWith({
    center: [1, 2],
    zoom: 8,
    pitch: 18,
    bearing: 23,
    roll: 0,
    padding: map.getPadding(),
  })
  expect(map.getLayer('heatmap-hot')).toBe(true)
  undo()
  expect(waypointsOnMap()).toHaveLength(1)
  fireEvent.click(exitSearch())
  expect(listings().at(-1)!.signal.aborted).toBe(true)
  expect(searchButton()).toHaveFocus()
  expect(screen.getByTitle(i18n.t('map.showRoutePlanner'))).toBeVisible()
  expect(map.fitBounds).not.toHaveBeenCalled()
  undo()
  expect(waypointsOnMap()).toHaveLength(0)
  // A second round trip with only redo history must keep that history too.
  fireEvent.click(searchButton())
  await screen.findByText('first trip')
  expect(listings().at(-1)!.body.anchor_id).toBeUndefined()
  const again = await visitActivity()
  await again()
  fireEvent.click(exitSearch())
  fireEvent.keyDown(document.body, { key: 'z', ctrlKey: true, shiftKey: true })
  expect(waypointsOnMap()).toHaveLength(1)
})

it.each(['address', 'state'])(
  'consumes a saved route from %s once across strict effects, cleanup and a detail visit',
  async source => {
    await renderPage({
      withSearch: true,
      ...(source === 'address'
        ? { initialEntry: '/map?planner=1&edit_route_id=example' }
        : { initialState: { editRouteId: 'example', activateSegmentsOverlay: true } }),
    })
    map.emit('style.load')
    await waitFor(() => expect(waypointsOnMap()).toHaveLength(2))
    fireEvent.click(searchButton())
    const back = await visitActivity()
    await back()
    fireEvent.click(exitSearch())
    expect(waypointsOnMap()).toHaveLength(2)
    expect(screen.getByTitle('Handoff Track')).toBeVisible()
    expect(map.getLayer('segments-overlay-lines')).toBe(source === 'state')
    expect(map.fitBounds).not.toHaveBeenCalled()
    expect(vi.mocked(apiClient).mock.calls.filter(([url]) => url === '/routes/example')).toHaveLength(1)
  },
)

it('warns of a closed trail on a saved route, marks it without the layer and opens its details', async () => {
  const path: [number, number][] = [
    [11.002, 47.002],
    [11.004, 47.004],
  ]
  const closure = makeRouteClosure({
    from: '2020-01-01T00:00:00Z',
    end_provisional: true,
    stretches: [{ line: 0, from_m: 300, to_m: 600, path }],
  })
  await renderPage({ withSearch: true, initialState: { editRouteId: 'example' } })
  const original = vi.mocked(apiClient).getMockImplementation()!
  vi.mocked(apiClient).mockImplementation((url, options) =>
    url === '/geo-notices/route-closures' ? Promise.resolve(makeRouteClosures([closure])) : original(url, options),
  )
  map.emit('style.load')
  const strip = within(
    await screen.findByRole('region', { name: i18n.t('map.routeClosures.title') }, { timeout: 4000 }),
  )
  await waitFor(() => expect(map.getLayer('route-closures-lines')).toBe(true))
  expect(map.getLayer('trail-closure-symbols')).toBe(false)
  expect(map.addSource).toHaveBeenCalledWith('route-closures', expect.objectContaining({ type: 'geojson' }))
  expect(waypointsOnMap()).toHaveLength(2)

  fireEvent.click(strip.getByRole('button', { name: /Erfundener Steig/ }))
  expect(map.fitBounds.mock.calls.at(-1)![0]).toEqual([11.002, 47.002, 11.004, 47.004])
  expect(screen.getByRole('dialog', { name: i18n.t('map.closures.card') })).toBeTruthy()

  // The style of another base map has none of it.
  map.setStyle()
  map.emit('style.load')
  await waitFor(() => expect(map.getLayer('route-closures-lines')).toBe(true))
})

it('removes results immediately on tab suspension and invalidation, and forgets bookmarks after filter changes', async () => {
  const client = await renderOpenSearch()
  fireEvent.click(await screen.findByText('missing'))
  await screen.findByTestId('track-preview-card')
  const first = listings().at(-1)!
  const hidden = vi.spyOn(document, 'hidden', 'get')
  try {
    hidden.mockReturnValue(true)
    fireEvent(document, new Event('visibilitychange'))
    expect(first.signal.aborted).toBe(true)
    expect(screen.queryByText('first trip')).toBeNull()
    expect(map.getLayer('tour-search-track')).toBe(false)
    hidden.mockReturnValue(false)
    fireEvent(document, new Event('visibilitychange'))
    await screen.findByTestId('track-preview-card')
    const second = listings().at(-1)!
    act(() => refreshHeatmapTiles(client))
    expect(second.signal.aborted).toBe(true)
    expect(map.getLayer('tour-search-track')).toBe(false)
    await screen.findByTestId('track-preview-card')
    fireEvent.click(screen.getByText(i18n.t('map.filters.title')))
    fireEvent.change(screen.getByPlaceholderText('CH, IT'), { target: { value: 'IT' } })
    expect(map.getLayer('tour-search-track')).toBe(false)
    await screen.findByText('first trip')
    expect(screen.queryByTestId('track-preview-card')).toBeNull()
  } finally {
    hidden.mockRestore()
  }
})

it.each(['account', 'session'])('discards the trip on %s change', async kind => {
  const client = await renderPage({ withSearch: true })
  map.emit('style.load')
  fireEvent.click(searchButton())
  const back = await visitActivity()
  if (kind === 'account') client.setQueryData(['me'], { ...profile, user_id: 'another' })
  else act(() => resetAuthSession())
  await waitFor(() => expect(screen.queryByLabelText(i18n.t('map.tourSearch.close'))).toBeNull())
  await back()
  expect(screen.queryByText('first trip')).toBeNull()
  expect(searchButton()).toBeVisible()
})

it('excludes the ruler, GPX import and inspection while the search owns map gestures', async () => {
  await renderPage({ withSearch: true })
  const button = searchButton()
  expect(button).toBeDisabled()
  map.emit('style.load')
  const started = localGpxReader()
  fireEvent.click(screen.getByTitle(i18n.t('map.ruler.title')))
  expect(button).toBeDisabled()
  closeRuler()
  const track = { point: { x: 20, y: 25 }, originalEvent: { button: 0 } }
  const inspect = () => {
    map.queryRenderedFeatures.mockReturnValueOnce([{ properties: { activity_id: 'track' } }])
    map.emit('mousedown', track)
    map.emit('click', track)
  }
  vi.mocked(fetchTrackPreviews).mockImplementation(() => new Promise(() => {}))
  inspect()
  expect([...map.highlighted]).toEqual(['track'])
  fireEvent.click(button)
  expect([...map.highlighted]).toEqual([])
  inspect()
  expect(fetchTrackPreviews).toHaveBeenCalledOnce()
  expect(screen.getByTitle(i18n.t('map.ruler.title'))).toBeDisabled()
  expect(screen.queryByRole('button', { name: i18n.t('map.compare.title') })).toBeNull()
  dropPreview(map.getCanvas())
  expect(started).not.toHaveBeenCalled()
  fireEvent.click(exitSearch())
  dropPreview(map.getCanvas())
  expect(button).toBeDisabled()
  await screen.findByRole('heading', { name: i18n.t('gpx.title') })
  expect(button).toBeDisabled()
})

it('holds the viewport through camera and appearance changes and dismisses a draft before a pin', async () => {
  await renderOpenSearch()
  await screen.findByText('first trip')
  const original = listings().at(-1)!
  for (const mode of ['off', 'terraIncognitaShort', 'heatmap']) {
    fireEvent.click(screen.getByText(i18n.t('map.viewModes.' + mode)))
  }
  map.getZoom.mockReturnValue(10)
  map.emit('move')
  fireEvent.click(screen.getByText(i18n.t('map.tourSearch.showArea')))
  expect(map.fitBounds).toHaveBeenCalledWith(expect.anything(), expect.objectContaining({ padding: expect.anything() }))
  expect(original.signal.aborted).toBe(false)
  fireEvent.click(screen.getByText(i18n.t('map.tourSearch.refresh')))
  expect(listings().at(-1)!.body.area).not.toEqual(original.body.area)
  fireEvent.click(await screen.findByText('missing'))
  await screen.findByTestId('track-preview-card')
  fireEvent.click(screen.getByText(i18n.t('map.tourSearch.rectangle')))
  const canvas = map.getCanvas()
  expect(canvas).toHaveFocus()
  fireEvent.keyDown(canvas, { key: 'Enter' })
  const read = listings().at(-1)!
  fireEvent.click(screen.getByText(i18n.t('map.filters.title')))
  fireEvent.change(screen.getByLabelText(i18n.t('map.layers.opacity')), { target: { value: '12' } })
  fireEvent.click(screen.getByText(i18n.t('map.compare.done')))
  expect(read.signal.aborted).toBe(false)
  expect(screen.getByText(i18n.t('map.tourSearch.confirm'))).toBeVisible()
  fireEvent.keyDown(canvas, { key: 'Escape' })
  expect(screen.queryByText(i18n.t('map.tourSearch.confirm'))).toBeNull()
  expect(screen.getByTestId('track-preview-card')).toBeVisible()
  fireEvent.pointerEnter(screen.getByText('first trip').closest('button')!, { pointerType: 'mouse' })
  await screen.findByTestId('track-preview-card')
  fireEvent.keyDown(canvas, { key: 'Escape' })
  await screen.findByTestId('track-preview-card')
  expect(screen.getByText('missing', { selector: 'button span' }).closest('button')).toHaveAttribute(
    'aria-pressed',
    'true',
  )
  fireEvent.keyDown(canvas, { key: 'Escape' })
  expect(screen.queryByTestId('track-preview-card')).toBeNull()
  expect(read.signal.aborted).toBe(false)
  fireEvent.keyDown(canvas, { key: 'Escape' })
  expect(read.signal.aborted).toBe(true)
  expect(searchButton()).toHaveFocus()
})

it.each(['tags', 'gear'])(
  'validates a saved exclusion against current %s before reading returning trips',
  async key => {
    const client = await renderPage({ withSearch: true, withPin: true })
    const bike = { id: 'bike', name: 'Road bike', type: 'bike' }
    const item = key === 'tags' ? pin : bike
    const field = key === 'tags' ? 'tagFilter.placeholder' : 'gearPages.filter.placeholder'
    const filter = key === 'tags' ? 'exclude_tags' : 'exclude_gear'
    client.setQueryData(['gear'], [bike])
    const original = vi.mocked(apiClient).getMockImplementation()!
    vi.mocked(apiClient).mockImplementation((path, options) =>
      path === '/gear' ? Promise.resolve([bike]) : original(path, options),
    )
    map.emit('style.load')
    fireEvent.click(searchButton())
    await screen.findByText('first trip')
    fireEvent.click(screen.getByText(i18n.t('map.filters.title')))
    fireEvent.focus(screen.getByPlaceholderText(i18n.t(field)))
    const option = within(screen.getByRole('dialog')).getByText(item.name).closest('button')!
    fireEvent.click(option)
    fireEvent.click(option)
    fireEvent.click(screen.getByText(i18n.t('map.compare.done')))
    await waitFor(() => expect(listings().at(-1)!.body.filters[filter]).toBe(item.id))
    const back = await visitActivity()
    const count = listings().length
    const finishOlder = startOlderRead(client, key, [item])
    let confirmDeletion!: () => void
    const catalog = new Promise<never[]>(resolve => {
      confirmDeletion = () => resolve([])
    })
    vi.mocked(apiClient).mockImplementation((path, options) => (path === `/${key}` ? catalog : original(path, options)))
    await back()
    await act(async () => finishOlder())
    expect(client.getQueryState([key])?.fetchStatus).toBe('fetching')
    expect(listings()).toHaveLength(count)
    await act(async () => confirmDeletion())
    expect(await screen.findByText(i18n.t('map.tourSearch.invalidFilters', { values: item.name }))).toBeVisible()
    expect(listings()).toHaveLength(count)
    expect(map.getLayer('tour-search-track')).toBe(false)
    fireEvent.click(screen.getByText(i18n.t('map.filters.title')))
    fireEvent.click(within(screen.getByRole('dialog')).getByText(item.name))
    await screen.findByText('first trip')
    expect(listings().at(-1)!.body.anchor_id).toBeUndefined()
    expect(listings().at(-1)!.body.filters[filter]).toBeUndefined()
  },
)

it.each(['resume', 'revision'])('confirms fresh exclusions and jump settings before any read on %s', async reason => {
  const client = await renderPage({ withSearch: true, withPin: true })
  const bike = { id: 'bike', name: 'Road bike', type: 'bike' }
  client.setQueryData(['gear'], [bike])
  const original = vi.mocked(apiClient).getMockImplementation()!
  vi.mocked(apiClient).mockImplementation((path, options) =>
    path === '/gear' ? Promise.resolve([bike]) : original(path, options),
  )
  map.emit('style.load')
  fireEvent.click(searchButton())
  await screen.findByText('first trip')
  fireEvent.click(screen.getByText(i18n.t('map.filters.title')))
  for (const [field, name] of [
    ['tagFilter.placeholder', pin.name],
    ['gearPages.filter.placeholder', bike.name],
  ]) {
    fireEvent.focus(screen.getByPlaceholderText(i18n.t(field)))
    const option = within(screen.getByRole('dialog')).getByText(name).closest('button')!
    fireEvent.click(option)
    fireEvent.click(option)
  }
  fireEvent.click(screen.getByText(i18n.t('map.compare.done')))
  fireEvent.click(await screen.findByText('missing'))
  await screen.findByTestId('track-preview-card')
  const count = listings().length
  expect(listings().at(-1)!.body.filters).toMatchObject({ exclude_tags: pin.id, exclude_gear: bike.id })
  const replies = new Map<string, (data: unknown) => void>()
  vi.mocked(apiClient).mockImplementation((path, options) => {
    if (['/tags', '/gear', '/settings/heatmap'].includes(path))
      return new Promise(resolve => replies.set(path, resolve))
    return original(path, options)
  })
  if (reason === 'resume') {
    const hidden = vi.spyOn(document, 'hidden', 'get')
    try {
      hidden.mockReturnValue(true)
      fireEvent(document, new Event('visibilitychange'))
      hidden.mockReturnValue(false)
      fireEvent(document, new Event('visibilitychange'))
    } finally {
      hidden.mockRestore()
    }
  } else act(() => refreshHeatmapTiles(client))
  expect(screen.queryByText('first trip')).toBeNull()
  expect(map.getLayer('tour-search-track')).toBe(false)
  await act(async () => replies.get('/settings/heatmap')!({ teleport_filter_map: true, teleport_threshold_m: 150 }))
  expect(listings()).toHaveLength(count)
  await act(async () => replies.get('/tags')!(reason === 'resume' ? [] : [pin]))
  expect(listings()).toHaveLength(count)
  await act(async () => replies.get('/gear')!(reason === 'revision' ? [] : [bike]))
  const removed = reason === 'resume' ? pin : bike
  expect(await screen.findByText(i18n.t('map.tourSearch.invalidFilters', { values: removed.name }))).toBeVisible()
  expect(listings()).toHaveLength(count)
  fireEvent.click(screen.getByText(i18n.t('map.filters.title')))
  fireEvent.click(within(screen.getByRole('dialog')).getByText(removed.name))
  await screen.findByText('first trip')
  expect(listings().at(-1)!.body.filters.teleport_threshold_m).toBe('150')
  expect(screen.queryByTestId('track-preview-card')).toBeNull()
})

it.each(['failure', 'cancellation'])('requires a new confirmation after settings %s', async reason => {
  const client = await renderOpenSearch()
  await pinTripInScrolledList()
  const count = listings().length
  const original = vi.mocked(apiClient).getMockImplementation()!
  let reject!: () => void
  const request = new Promise<never>((_, fail) => {
    reject = () => fail(new Error('unavailable'))
  })
  vi.mocked(apiClient).mockImplementation((path, options) =>
    path === '/settings/heatmap' ? request : original(path, options),
  )
  act(() => refreshHeatmapTiles(client))
  if (reason === 'cancellation') await act(() => client.cancelQueries({ queryKey: ['heatmap-settings'] }))
  await act(async () => reject())
  const retry = await screen.findByText(i18n.t('map.trackInspector.retry'))
  expect(listings()).toHaveLength(count)
  expect(map.getLayer('tour-search-track')).toBe(false)
  vi.mocked(apiClient).mockImplementation(original)
  fireEvent.click(retry)
  await screen.findByTestId('track-preview-card')
  expect(listings().at(-1)!.body.anchor_id).toBe('first trip')
})

it('waits for the newest jump limit and discards a bookmark only after the search changes', async () => {
  const client = await renderOpenSearch()
  await pinTripInScrolledList()
  const count = listings().length
  const replies: ((data: unknown) => void)[] = []
  const original = vi.mocked(apiClient).getMockImplementation()!
  vi.mocked(apiClient).mockImplementation((path, options) =>
    path === '/settings/heatmap' ? new Promise(resolve => replies.push(resolve)) : original(path, options),
  )
  act(() => refreshHeatmapTiles(client))
  act(() => refreshHeatmapTiles(client))
  expect(replies).toHaveLength(2)
  await act(async () => replies[0]({ teleport_filter_map: true, teleport_threshold_m: 100 }))
  expect(listings()).toHaveLength(count)
  await act(async () => replies[1]({ teleport_filter_map: true, teleport_threshold_m: 350 }))
  await screen.findByTestId('track-preview-card')
  const resumed = listings().slice(count)
  expect(resumed.filter(request => !request.signal.aborted)).toHaveLength(1)
  for (const { body } of resumed) {
    expect(body.anchor_id).toBe('first trip')
    expect(body.filters.teleport_threshold_m).toBe('350')
  }
  act(() => refreshHeatmapTiles(client))
  await act(async () => replies[2]({ teleport_filter_map: true, teleport_threshold_m: 125 }))
  await screen.findByText('first trip')
  const changed = listings().slice(count + resumed.length)
  expect(changed.filter(request => !request.signal.aborted)).toHaveLength(1)
  for (const { body } of changed) {
    expect(body.filters.teleport_threshold_m).toBe('125')
    expect(body.anchor_id).toBeUndefined()
  }
  expect(screen.queryByTestId('track-preview-card')).toBeNull()
})

it('clears both date limits from the keyboard and returns focus to the calendar button', async () => {
  const user = userEvent.setup()
  await renderOpenSearch()
  await screen.findByText('first trip')
  fireEvent.click(screen.getByText(i18n.t('map.filters.title')))
  const from = screen.getByLabelText(i18n.t('map.compare.from'))
  const to = screen.getByLabelText(i18n.t('map.compare.to'))
  fireEvent.change(from, { target: { value: '2025-01-01' } })
  fireEvent.change(to, { target: { value: '2026-03-15' } })
  const choose = screen.getByRole('button', { name: i18n.t('map.filters.chooseDateRange') })
  choose.focus()
  await user.tab()
  expect(screen.getByRole('button', { name: i18n.t('map.filters.clearDateRange') })).toHaveFocus()
  await user.keyboard('{Enter}')
  expect(from).toHaveValue('')
  expect(to).toHaveValue('')
  expect(choose).toHaveFocus()
  expect(choose).toHaveAttribute('aria-expanded', 'false')
  expect(listings().at(-1)!.body.filters).toEqual({ teleport_threshold_m: '350' })
})

function calendarDay(day: number) {
  const grid = screen.getAllByRole('grid')[0]
  return within(grid).getByText(String(day), { selector: 'button' })
}

it.each([false, true])('applies only the completed calendar range (area search: %s)', async searching => {
  await renderPage({ withSearch: true })
  map.emit('style.load')
  if (searching) {
    fireEvent.click(searchButton())
    await screen.findByText('first trip')
    fireEvent.click(screen.getByText(i18n.t('map.filters.title')))
  }
  const choose = screen.getByRole('button', { name: i18n.t('map.filters.chooseDateRange') })
  const from = screen.getByLabelText<HTMLInputElement>(i18n.t('map.compare.from'))
  const to = screen.getByLabelText<HTMLInputElement>(i18n.t('map.compare.to'))
  const count = listings().length
  fireEvent.click(choose)
  expect(screen.getAllByRole('grid')).toHaveLength(searching ? 1 : 2)
  fireEvent.click(calendarDay(20))
  expect(choose).toHaveAttribute('aria-expanded', 'true')
  expect(from).toHaveValue('')
  expect(to).toHaveValue('')
  expect(listings()).toHaveLength(count)
  fireEvent.click(calendarDay(15))
  expect(from.value).toMatch(/-15$/)
  expect(to.value).toMatch(/-20$/)
  expect(choose).toHaveFocus()
  expect(screen.queryByRole('grid')).toBeNull()
  if (searching) {
    expect(listings().at(-1)!.body.filters).toMatchObject({ date_from: from.value, date_to: to.value })
  }

  fireEvent.click(choose)
  fireEvent.click(calendarDay(5))
  expect(from.value).toMatch(/-15$/)
  expect(to.value).toMatch(/-20$/)
  fireEvent.click(calendarDay(5))
  expect(from.value).toMatch(/-05$/)
  expect(to.value).toBe(from.value)
  expect(choose).toHaveFocus()
  if (searching) await screen.findByText('first trip')
})

it('discards the unfinished calendar selection before closing the filters and keeps open date limits', async () => {
  await renderOpenSearch()
  await screen.findByText('first trip')
  fireEvent.click(screen.getByText(i18n.t('map.filters.title')))
  const choose = screen.getByRole('button', { name: i18n.t('map.filters.chooseDateRange') })
  const from = screen.getByLabelText(i18n.t('map.compare.from'))
  const to = screen.getByLabelText(i18n.t('map.compare.to'))
  fireEvent.change(from, { target: { value: '2025-01-01' } })
  expect(listings().at(-1)!.body.filters).toEqual({ date_from: '2025-01-01', teleport_threshold_m: '350' })
  const count = listings().length
  fireEvent.click(choose)
  fireEvent.click(calendarDay(8))
  fireEvent.keyDown(calendarDay(8), { key: 'Escape' })
  expect(screen.queryByRole('grid')).toBeNull()
  expect(screen.getByRole('dialog')).toBeVisible()
  expect(choose).toHaveFocus()
  expect(listings()).toHaveLength(count)
  fireEvent.click(choose)
  fireEvent.click(calendarDay(12))
  expect(choose).toHaveAttribute('aria-expanded', 'true')
  fireEvent.change(from, { target: { value: '' } })
  fireEvent.change(to, { target: { value: '2026-03-15' } })
  expect(screen.queryByRole('grid')).toBeNull()
  expect(listings().at(-1)!.body.filters).toEqual({ date_to: '2026-03-15', teleport_threshold_m: '350' })
  fireEvent.click(choose)
  fireEvent.click(calendarDay(10))
  fireEvent.click(screen.getByRole('button', { name: i18n.t('map.filters.clearDateRange') }))
  expect(choose).toHaveFocus()
  expect(screen.queryByRole('grid')).toBeNull()
  expect(listings().at(-1)!.body.filters).toEqual({ teleport_threshold_m: '350' })
  await screen.findByText('first trip')
})

it.each([
  { projection: undefined, terrain: null, supported: true },
  { projection: { type: 'mercator' as const }, terrain: null, supported: true },
  { projection: { type: 'globe' as const }, terrain: null, supported: false },
  { projection: { type: 'mercator' as const }, terrain: { source: 'elevation' }, supported: false },
])('limits area search to a flat map: $projection / $terrain', async ({ projection, terrain, supported }) => {
  await renderPage({ withSearch: true })
  map.getProjection.mockReturnValue(projection)
  map.getTerrain.mockReturnValue(terrain)
  map.emit('style.load')
  if (supported) {
    expect(searchButton()).toBeEnabled()
    fireEvent.click(searchButton())
    await screen.findByText('first trip')
  } else {
    expect(searchButton()).toBeDisabled()
    expect(searchButton()).toHaveAttribute('title', i18n.t('map.tourSearch.unsupportedMap'))
    fireEvent.click(searchButton())
    expect(listings()).toHaveLength(0)
    expect(screen.getByTitle(i18n.t('map.ruler.title'))).toBeEnabled()
  }
})

it.each(['style.load', 'styledata', 'projectiontransition', 'terrain'])(
  'closes area search and cancels pending results on an incompatible %s change',
  async event => {
    await renderPage({ withSearch: true })
    map.emit('style.load')
    const original = vi.mocked(apiClient).getMockImplementation()!
    vi.mocked(apiClient).mockImplementation((path, options) =>
      path === '/activities/map-search' ? new Promise(() => {}) : original(path, options),
    )
    fireEvent.click(searchButton())
    await waitFor(() => expect(listings().length).toBeGreaterThan(0))
    const request = listings().at(-1)!
    if (event === 'terrain') map.getTerrain.mockReturnValue({ source: 'elevation' })
    else map.getProjection.mockReturnValue({ type: 'globe' })
    map.emit(event)
    expect(request.signal.aborted).toBe(true)
    expect(map.getCanvas()).toHaveFocus()
    expect(screen.queryByRole('button', { name: i18n.t('map.tourSearch.close') })).toBeNull()
    expect(searchButton()).toBeVisible()
    expect(searchButton()).toBeDisabled()
    expect(searchButton()).toHaveAttribute('title', i18n.t('map.tourSearch.unsupportedMap'))
    expect(screen.getByTitle(i18n.t('map.ruler.title'))).toBeEnabled()
    map.getTerrain.mockReturnValue(null)
    map.getProjection.mockReturnValue({ type: 'mercator' })
    map.emit(event)
    vi.mocked(apiClient).mockImplementation(original)
    expect(searchButton()).toBeEnabled()
    fireEvent.click(searchButton())
    await screen.findByText('first trip')
  },
)

it('keeps area search and its request through compatible style and terrain-source changes', async () => {
  await renderOpenSearch()
  await screen.findByText('first trip')
  const request = listings().at(-1)!
  map.getProjection.mockReturnValue({ type: 'mercator' })
  map.addSource('elevation', {})
  map.addLayer({ id: 'hillshade' })
  map.emit('style.load')
  map.emit('styledata')
  map.emit('terrain')
  expect(exitSearch()).toBeVisible()
  expect(request.signal.aborted).toBe(false)
  expect(listings().at(-1)).toEqual(request)
})

it('rechecks the map projection when opening area search before a style event arrives', async () => {
  await renderPage({ withSearch: true })
  map.emit('style.load')
  expect(searchButton()).toBeEnabled()
  map.getProjection.mockReturnValue({ type: 'globe' })
  fireEvent.click(searchButton())
  expect(listings()).toHaveLength(0)
  expect(screen.queryByRole('button', { name: i18n.t('map.tourSearch.close') })).toBeNull()
})

function placePoint(x: number) {
  map.emit('mousedown', {
    point: { x, y: 150 },
    preventDefault: vi.fn(),
    originalEvent: { button: 0, target: map.getCanvas() },
  })
  fireEvent.mouseUp(window, { clientX: x + 10, clientY: 170 })
}

it('keeps only confirmed controls across modes and restores the exact sorted passage on Back', async () => {
  await renderOpenSearch()
  await screen.findByText('first trip')
  const original = listings().at(-1)!
  fireEvent.click(await screen.findByText('Zwischen A und B'))
  expect(original.signal.aborted).toBe(true)
  expect(screen.queryByText('first trip')).toBeNull()
  placePoint(140)
  expect(passageRequests()).toHaveLength(0)
  placePoint(340)
  await screen.findByText('2 Durchfahrten')
  const initial = passageRequests().at(-1)!
  expect(screen.getByRole('button', { name: 'A → B 2' })).toHaveAttribute('aria-pressed', 'true')
  expect(screen.getByRole('button', { name: 'B → A 2' })).toHaveAttribute('aria-pressed', 'false')
  expect(initial).toEqual({
    mode: 'passages',
    controls: [140, 340].map(() => ({ center: expect.any(Array), radius_m: 30 })),
    direction: 'forward',
    sort: 'date',
    order: 'desc',
    filters: original.body.filters,
  })
  const count = passageRequests().length
  map.emit('move')
  expect(passageRequests()).toHaveLength(count)
  fireEvent.click(screen.getByText('Punkte 2/20'))
  const radius = screen.getByLabelText('Radius von A in Metern')
  fireEvent.change(radius, { target: { value: '45' } })
  fireEvent.click(screen.getByText(i18n.t('map.filters.title')))
  fireEvent.change(screen.getByPlaceholderText('CH, IT'), { target: { value: 'IT' } })
  fireEvent.click(screen.getByText(i18n.t('map.compare.done')))
  expect(screen.getByLabelText('Radius von A in Metern')).toBe(radius)
  expect(radius).toHaveValue(45)
  expect(passageRequests().at(-1)).toEqual({ ...initial, filters: { ...original.body.filters, country_codes: 'IT' } })
  fireEvent.click(screen.getByText('Fläche'))
  await screen.findByText('first trip')
  expect(listings().at(-1)!.body.area).toEqual(original.body.area)
  fireEvent.click(screen.getByText('Zwischen A und B'))
  await screen.findByText('2 Durchfahrten')
  fireEvent.click(screen.getByText('B → A'))
  const sort = screen.getByLabelText('Sortieren nach')
  fireEvent.change(sort, { target: { value: 'duration' } })
  expect(passageRequests().at(-1)).toMatchObject({ direction: 'reverse', sort: 'duration', order: 'asc' })
  fireEvent.click(screen.getByLabelText('Absteigend sortieren'))
  expect(passageRequests().at(-1)).toMatchObject({ sort: 'duration', order: 'desc' })
  fireEvent.change(sort, { target: { value: 'distance' } })
  const sorted = passageRequests().at(-1)!
  expect(sorted).toEqual({
    ...initial,
    direction: 'reverse',
    sort: 'distance',
    order: 'asc',
    filters: { ...original.body.filters, country_codes: 'IT' },
  })
  const back = await visitActivity(/Durchfahrt 2 ·/, passage(2).outing_id)
  const previous = searchBodies().length
  await back()
  await screen.findByTestId('track-preview-card')
  const reads = searchBodies().slice(previous)
  expect(reads[0]).toEqual({ ...sorted, anchor_id: passage(1, 'reverse').id })
  const { id, outing_id, passage_revision } = passage(2, 'reverse')
  expect(reads.at(-1)).toEqual({ ...sorted, passage_id: id, outing_id, passage_revision })
  expect(screen.getByRole('button', { name: 'B → A 2' })).toHaveAttribute('aria-pressed', 'true')
  expect(map.fitBounds).not.toHaveBeenCalled()
})

it.each(['projectiontransition', 'terrain'])(
  'keeps a pending passage comparison across compatible styles and cancels it on incompatible %s',
  async event => {
    await renderPage({ withSearch: true })
    map.emit('style.load')
    fireEvent.click(searchButton())
    await screen.findByText('first trip')
    fireEvent.click(screen.getByText('Zwischen A und B'))
    const original = vi.mocked(apiClient).getMockImplementation()!
    vi.mocked(apiClient).mockImplementation((path, options) =>
      path === '/activities/map-search' ? new Promise(() => {}) : original(path, options),
    )
    placePoint(140)
    placePoint(340)
    const pending = () => searchCalls().filter(({ body, signal }) => body.mode === 'passages' && !signal.aborted)
    await waitFor(() => expect(pending()).toHaveLength(1))
    const [request] = pending()
    const count = passageRequests().length

    map.getProjection.mockReturnValue({ type: 'mercator' })
    map.emit('style.load')
    expect(screen.getByText('Punkte 2/20')).toBeVisible()
    expect(request.signal.aborted).toBe(false)
    expect(passageRequests()).toHaveLength(count)

    if (event === 'terrain') map.getTerrain.mockReturnValue({ source: 'elevation' })
    else map.getProjection.mockReturnValue({ type: 'globe' })
    map.emit(event)
    expect(request.signal.aborted).toBe(true)
    expect(screen.queryByRole('button', { name: i18n.t('map.tourSearch.close') })).toBeNull()
    expect(searchButton()).toBeDisabled()
    expect(searchButton()).toHaveAttribute('title', i18n.t('map.tourSearch.unsupportedMap'))
    expect(map.getCanvas()).toHaveFocus()
    vi.mocked(apiClient).mockImplementation(original)
  },
)

const heatmapButton = () => screen.getByRole('button', { name: new RegExp('^' + i18n.t('map.viewModes.heatmap')) })
const ownHeatmap = () => screen.queryByText(i18n.t('map.sharedView.stateOwn'))
const sharedHeatmap = () => screen.queryByText(i18n.t('map.sharedView.stateShared'))

const heatmapTiles = () => new URL(map.getSource('heatmap')!.tiles![0])

async function openSharedView(summary: () => Promise<unknown> = async () => ({ total: 1098, shared: 2 })) {
  const original = vi.mocked(apiClient).getMockImplementation()!
  vi.mocked(apiClient).mockImplementation((path, options) =>
    path.startsWith('/shared-map/summary') ? (summary() as never) : original(path, options),
  )
  if (!ownHeatmap()) fireEvent.click(heatmapButton())
  expect(screen.getByText(i18n.t('map.sharedView.own'))).toBeVisible()
  fireEvent.click(heatmapButton())
  expect(sharedHeatmap()).toBeInTheDocument()
}

it('changes only the lines of the heatmap between the own view and what others see', async () => {
  await renderPage({ withPin: true })
  map.emit('style.load')
  fireEvent.click(heatmapButton())
  await waitFor(() => expect(map.getSource('heatmap')).toBeDefined())
  expect(heatmapTiles().searchParams.has('user_id')).toBe(true)
  const own = map
  const layers = own.getLayersOrder().sort()
  expect(layers).toContain('waters-layer')
  const controls = screen.getAllByRole('button').map(button => button.title || button.getAttribute('aria-label'))
  const added = own.addSource.mock.calls.length
  await openSharedView()
  // No own line may stay for a moment.
  expect(heatmapTiles().pathname).toBe('/api/v1/shared-map/tiles/%7Bz%7D/%7Bx%7D/%7By%7D')
  expect(heatmapTiles().searchParams.has('user_id')).toBe(false)
  await screen.findByText('Heatmap: was andere sehen (2 von 1.098 Touren)')
  expect(screen.getByText(i18n.t('map.sharedView.otherLayers'))).toBeVisible()
  const unchanged = () => {
    expect(map).toBe(own)
    expect(own.remove).not.toHaveBeenCalled()
    expect(own.setStyle).not.toHaveBeenCalled()
    expect(own.jumpTo).not.toHaveBeenCalled()
    expect(own.getLayersOrder().sort()).toEqual(layers)
    expect(screen.getAllByRole('button').map(button => button.title || button.getAttribute('aria-label'))).toEqual(
      controls,
    )
    expect(document.querySelector('[inert]')).toBeNull()
  }
  unchanged()
  fireEvent.click(heatmapButton())
  expect(ownHeatmap()).toBeInTheDocument()
  expect(screen.queryByText(i18n.t('map.sharedView.otherLayers'))).toBeNull()
  expect(heatmapTiles().searchParams.has('user_id')).toBe(true)
  unchanged()
  expect(own.addSource.mock.calls.slice(added).map(([id]) => id)).toEqual(['heatmap', 'heatmap'])
})

it('counts anew each time it shows what others see', async () => {
  await renderPage()
  map.emit('style.load')
  let shared = 2
  await openSharedView(async () => ({ total: 1098, shared }))
  await screen.findByText(/was andere sehen \(2/)
  fireEvent.click(heatmapButton())
  shared = 1
  fireEvent.click(heatmapButton())
  expect(await screen.findByText(/was andere sehen \(1/)).toBeVisible()
})

it('asks again for what others see when the own trips change', async () => {
  await renderPage()
  map.emit('style.load')
  await openSharedView()
  await screen.findByText(/was andere sehen \(2/)
  const added = map.addSource.mock.calls.length
  const client = new QueryClient()
  client.setQueryData(['me'], profile)
  act(() => refreshHeatmapTiles(client))
  expect(map.addSource.mock.calls.slice(added).map(([id]) => id)).toEqual(['heatmap'])
  expect(heatmapTiles().searchParams.has('user_id')).toBe(false)
})

it.each(['tracks', 'off', 'terraIncognitaShort'])('leaves what others see for the own map with %s', async view => {
  await renderPage()
  map.emit('style.load')
  await openSharedView()
  const button = () => screen.getByRole('button', { name: i18n.t('map.viewModes.' + view) })
  fireEvent.click(button())
  expect(button()).toHaveAttribute('aria-pressed', 'true')
  expect(sharedHeatmap()).toBeNull()
  if (view === 'tracks') await waitFor(() => expect(heatmapTiles().searchParams.has('user_id')).toBe(true))
  else expect(map.getSource('heatmap')).toBeUndefined()
  // The heatmap starts with the own view again.
  fireEvent.click(heatmapButton())
  expect(ownHeatmap()).toBeInTheDocument()
})

it('applies the filters to the tiles and the count, also when they change', async () => {
  await renderPage()
  map.emit('style.load')
  const countries = () => screen.getByPlaceholderText('CH, IT')
  fireEvent.change(countries(), { target: { value: 'IT' } })
  await openSharedView()
  const asked = () => {
    const paths = vi.mocked(apiClient).mock.calls.map(([path]) => path)
    return new URL(paths.filter(path => path.startsWith('/shared-map/summary')).at(-1)!, location.origin).searchParams
  }
  await waitFor(() => expect(asked().get('country_codes')).toBe('IT'))
  expect(asked().get('teleport_threshold_m')).toBe('350')
  expect(heatmapTiles().searchParams.toString()).toBe(asked().toString())
  fireEvent.change(countries(), { target: { value: 'CH' } })
  await waitFor(() => expect(asked().get('country_codes')).toBe('CH'))
  expect(heatmapTiles().searchParams.toString()).toBe(asked().toString())
})

it.each([
  ['nothing is shared', async () => ({ total: 1098, shared: 0 }), 'Heatmap: was andere sehen (0 von 1.098 Touren)'],
  ['there are no trips', async () => ({ total: 0, shared: 0 }), 'map.sharedView.noTrips'],
  ['the count fails', () => Promise.reject(new Error('example')), 'map.sharedView.failed'],
])('keeps the text while %s', async (_, summary, text) => {
  await renderPage()
  map.emit('style.load')
  vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'], shouldAdvanceTime: true })
  await openSharedView(summary)
  expect(await screen.findByText(i18n.t(text))).toBeVisible()
  act(() => void vi.advanceTimersByTime(10_000))
  expect(screen.getByText(i18n.t(text))).toBeVisible()
})

it('says that the map is incomplete instead of a count when its tiles fail', async () => {
  await renderPage()
  map.emit('style.load')
  vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'], shouldAdvanceTime: true })
  await openSharedView()
  await screen.findByText(/was andere sehen \(2/)
  act(() => void vi.advanceTimersByTime(4000))
  expect(screen.queryByText(/was andere sehen \(2/)).toBeNull()
  map.emit('error', { tile: { state: 'errored', uses: 1 }, sourceId: 'heatmap' })
  expect(screen.getByText(i18n.t('map.sharedView.incomplete'))).toBeVisible()
  expect(screen.queryByText(/was andere sehen \(2/)).toBeNull()
})

it('keeps the planner usable while showing what others see', async () => {
  await renderPage()
  map.emit('style.load')
  fireEvent.click(screen.getByTitle(i18n.t('map.routePlanner')))
  await openSharedView()
  map.emit('click', { point: { x: 20, y: 25 }, lngLat: { lng: 1, lat: 2 }, originalEvent: { button: 0 } })
  expect(waypointsOnMap()).toHaveLength(1)
  expect(sharedHeatmap()).toBeInTheDocument()
  fireEvent.click(heatmapButton())
  expect(waypointsOnMap()).toHaveLength(1)
})

it('keeps the ruler usable while showing what others see', async () => {
  await renderPage()
  map.emit('style.load')
  await openSharedView()
  contextMenu()
  fireEvent.click(screen.getByText(i18n.t('map.ruler.start')))
  expect(rulerPoints()).toHaveLength(1)
  closeRuler()
  expect(sharedHeatmap()).toBeVisible()
  expect(rulerPoints()).toHaveLength(1)
})

it('draws only what others see again after another base map and after a comparison', async () => {
  await renderPage()
  map.emit('style.load')
  await openSharedView()
  await screen.findByText(/was andere sehen \(2/)
  const drawn = () => {
    expect(sharedHeatmap()).toBeVisible()
    expect(heatmapTiles().pathname).toContain('/shared-map/tiles/')
  }
  fireEvent.click(screen.getByRole('button', { name: 'second' }))
  expect(map.getSource('heatmap')).toBeUndefined()
  map.emit('style.load')
  drawn()
  fireEvent.click(screen.getByRole('button', { name: i18n.t('map.compare.title') }))
  fireEvent.click(screen.getByRole('button', { name: i18n.t('map.compare.close') }))
  expect(screen.queryByText(/was andere sehen \(\d/)).toBeNull()
  map.emit('style.load')
  drawn()
  expect(await screen.findByText(/was andere sehen \(2/)).toBeVisible()
})

it('draws nothing for others before the settings of the heatmap are known', async () => {
  let answer = (_: unknown) => {}
  await renderPage({ heatmapSettings: new Promise(resolve => (answer = resolve)) })
  map.emit('style.load')
  await openSharedView()
  expect(map.getSource('heatmap')).toBeUndefined()
  await act(async () => answer({ teleport_filter_map: true, teleport_threshold_m: 350 }))
  await waitFor(() => expect(heatmapTiles().searchParams.get('teleport_threshold_m')).toBe('350'))
  expect(heatmapTiles().pathname).toContain('/shared-map/tiles/')
})

it('keeps the count that belongs to the tiles when the window gets the focus again', async () => {
  await renderPage()
  map.emit('style.load')
  const summary = vi.fn(async () => ({ total: 1098, shared: 0 }))
  await openSharedView(summary)
  await screen.findByText(/was andere sehen \(0/)
  await act(async () => void window.dispatchEvent(new Event('visibilitychange')))
  expect(summary).toHaveBeenCalledOnce()
})

it('says that the filters leave nothing for a period that ends before it starts', async () => {
  await renderPage()
  map.emit('style.load')
  const [from, to] = document.querySelectorAll('input[type=date]')
  fireEvent.change(from, { target: { value: '2025-02-01' } })
  fireEvent.change(to, { target: { value: '2025-01-01' } })
  await openSharedView()
  expect(screen.getByText(i18n.t('map.sharedView.filteredOut'))).toBeVisible()
  expect(map.getSource('heatmap')).toBeUndefined()
  expect(vi.mocked(apiClient).mock.calls.some(([path]) => path.startsWith('/shared-map/summary'))).toBe(false)
})

it('shows what others see during a tour search, too', async () => {
  await renderPage({ withSearch: true })
  map.emit('style.load')
  fireEvent.click(heatmapButton())
  fireEvent.click(searchButton())
  const searched = map
  fireEvent.click(heatmapButton())
  expect(sharedHeatmap()).toBeInTheDocument()
  expect(map).toBe(searched)
  expect(exitSearch()).toBeVisible()
})
