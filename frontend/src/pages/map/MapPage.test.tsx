import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { afterEach, expect, it, vi } from 'vitest'
import { apiClient } from '@/api/client'
import { getMe } from '@/api/auth'
import { fetchTrackPreviews, type TrackPreviewsResponse } from '@/api/heatmap'
import { assignActivitiesToTag, syncTagLocation } from '@/api/tags'
import { i18n } from '@/i18n/i18n'
import { GlobalSportSettingsProvider } from '@/lib/globalSportSettings'
import { ModalProvider } from '@/lib/modal'
import { ToastProvider } from '@/lib/toast'
import { ToastContainer } from '@/components/Toast'
import { updateMeasurementAccount } from '@/lib/measurementSession'
import { resetAuthSession } from '@/lib/authSession'
import type { StoredViewport } from '@/lib/mapViewport'
import { UserProvider } from '@/providers/UserProvider'
import MapPage from '../MapPage'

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
    on(event: string, handler: string | ((event: unknown) => void)) {
      if (typeof handler === 'string') return
      if (!handlers.has(event)) handlers.set(event, new Set())
      handlers.get(event)!.add(handler)
    },
    off(event: string, handler: string | ((event: unknown) => void)) {
      if (typeof handler !== 'string') handlers.get(event)?.delete(handler)
    },
    emit(event: string, data = {}) {
      act(() => handlers.get(event)?.forEach(handler => handler(data)))
    },
    doubleClickZoom: { enable: vi.fn(), disable: vi.fn() },
    addControl: vi.fn(),
    setMissingStyleImageResolver: vi.fn(),
    isStyleLoaded: () => true,
    resize: vi.fn(),
    remove: vi.fn(),
    getCanvas: () => canvas,
    getCenter: () => ({ lng: 1, lat: 2 }),
    getZoom: vi.fn(() => 8),
    isMoving: () => false,
    jumpTo: vi.fn(),
    project: () => ({ x: 50, y: 50 }),
    unproject: vi.fn(() => ({ lng: 3, lat: 4 })),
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
vi.mock('@/lib/maplibre', async () => ({
  ...(await import('maplibre-gl')),
  Map: class {
    constructor(options: { container: HTMLElement }) {
      mapOptions = options
      map = makeMap()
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
async function renderPage({ retryProfile = false, withPin = false } = {}) {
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
  let serverViewport: StoredViewport = { center: [1, 2], zoom: 8, viewMode: 'tracks', baseStyle: 'first' }
  localStorage.setItem('skadia-map-overlays', JSON.stringify({ showWaters: true }))
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity, enabled: false } } })
  client.setQueryDefaults(['me'], { enabled: true })
  if (!retryProfile) client.setQueryData(['me'], profile)
  client.setQueryData(['capabilities'], { routing: true })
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
  client.setQueryData(['sport-type-stats'], [])
  client.setQueryData(['tags'], withPin ? [pin] : [])
  vi.mocked(apiClient).mockImplementation(async <T,>(path: string, options?: { method?: string; body?: unknown }) => {
    if (path === '/settings/map-viewport') {
      if (options?.method === 'PUT') serverViewport = options.body as StoredViewport
      return serverViewport as T
    }
    if (path === '/routing/profiles') return { profiles: [] } as T
    if (path === '/me') return profile as T
    if (path === '/tags' && options?.method === 'POST') return { id: 'new', name: 'New place' } as T
    if (path === '/tags' && withPin) return [pin] as T
    if (path === '/activities/four') return { tags: ['existing'] } as T
    return [] as T
  })
  if (retryProfile) vi.mocked(getMe).mockRejectedValueOnce(new Error('temporary error'))
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={['/map']}>
        <ToastProvider>
          <ToastContainer />
          <ModalProvider>
            <UserProvider>
              <GlobalSportSettingsProvider>
                <MapPage />
              </GlobalSportSettingsProvider>
            </UserProvider>
          </ModalProvider>
        </ToastProvider>
      </MemoryRouter>
    </QueryClientProvider>,
  )
  // The first page of a run also compiles its code. On a busy machine that alone can take longer than a second.
  await waitFor(() => expect(mapOptions).toMatchObject({ center: [1, 2], zoom: 8 }), { timeout: 4000 })
  return client
}

afterEach(() => {
  vi.useRealTimers()
  cleanup()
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
  expect(apiClient).toHaveBeenCalledWith('/activities/four', {
    method: 'PATCH',
    body: { tags: ['existing', 'New place'] },
  })
  expect(assignActivitiesToTag).toHaveBeenCalledTimes(2)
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
