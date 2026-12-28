import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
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
    addControl: vi.fn(),
    setMissingStyleImageResolver: vi.fn(),
    isStyleLoaded: () => true,
    resize: vi.fn(),
    remove: vi.fn(),
    getCanvas: () => canvas,
    getCenter: () => ({ lng: 1, lat: 2 }),
    getZoom: () => 8,
    jumpTo: vi.fn(),
    project: () => ({ x: 50, y: 50 }),
    unproject: () => ({ lng: 3, lat: 4 }),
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
    constructor(options: unknown) {
      mapOptions = options
      map = makeMap()
      Object.assign(this, map)
    }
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
