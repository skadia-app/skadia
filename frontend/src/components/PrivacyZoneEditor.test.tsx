import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { PrivacyZone } from '@/api/privacy'
import type { StyleSpecification } from '@/lib/maplibre'
import PrivacyZoneEditor from './PrivacyZoneEditor'
import ZoneEditor from './ZoneEditor'
import { circlePolygon } from '@/lib/geoUtils'

type Handler = (event: { lngLat: { lng: number; lat: number }; preventDefault: () => void }) => void

const mocks = vi.hoisted(() => ({
  style: { version: 8, sources: {}, layers: [] } as StyleSpecification | null,
  key: 'base:first',
  apiClient: vi.fn(),
  listZones: vi.fn(),
  cutZones: vi.fn(),
  maps: [] as MapDouble[],
  markers: [] as MarkerDouble[],
}))

vi.mock('@/api/client', () => ({ apiClient: mocks.apiClient }))
vi.mock('@/hooks/useBaseMapStyle', () => ({ useBaseMapStyle: () => ({ style: mocks.style, styleKey: mocks.key }) }))
vi.mock('react-i18next', () => ({ useTranslation: () => ({ t: (key: string) => key }) }))
vi.mock('@/lib/toast', () => ({ useToast: () => ({ addToast: vi.fn() }) }))
vi.mock('@/providers/UserProvider', () => ({
  useUser: () => ({ locale: 'en', units: 'metric' }),
  useCurrentUserId: () => 'synthetic-user',
}))
vi.mock('@/api/settings', () => ({ getHeatmapSettings: () => Promise.resolve({}) }))
vi.mock('@/api/privacy', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/privacy')>()),
  listPrivacyZones: mocks.listZones,
}))
vi.mock('@/lib/zoneCutout', async importOriginal => {
  const original = await importOriginal<typeof import('@/lib/zoneCutout')>()
  return {
    ...original,
    createZoneCutout: () => ({ addTo: original.createZoneCutout().addTo, setZones: mocks.cutZones }),
  }
})
vi.mock('@/lib/maplibre', () => ({
  Map: vi.fn(function (options: { container: HTMLElement }) {
    return new MapDouble(options.container)
  }),
  Marker: vi.fn(function (options: { element?: HTMLElement }) {
    return new MarkerDouble(options.element)
  }),
  NavigationControl: class {},
  LngLatBounds: class {
    extend = vi.fn()
  },
}))

class MapDouble {
  handlers = new Map<string, Set<Handler>>()
  sources = new Map<string, { data: unknown; tiles?: string[]; setData: (data: unknown) => void }>()
  /** From bottom to top. */
  layers: string[] = []
  custom = new Set<string>()
  setProjection = vi.fn()
  setTerrain = vi.fn()
  canvas = document.createElement('canvas')
  loaded = false
  removed = false
  addControl = vi.fn()
  fitBounds = vi.fn()
  setPaintProperty = vi.fn()
  setLayoutProperty = vi.fn()
  setStyle = vi.fn(() => {
    this.loaded = false
    this.sources.clear()
    // Like the map library: custom layers stay, and the layers of the new style lie above them.
    this.layers = [...this.layers.filter(id => this.custom.has(id)), 'base']
  })
  remove = vi.fn(() => {
    this.removed = true
    this.handlers.clear()
  })
  constructor(readonly container: HTMLElement) {
    mocks.maps.push(this)
  }
  on(event: string, callback: Handler) {
    if (!this.handlers.has(event)) this.handlers.set(event, new Set())
    this.handlers.get(event)!.add(callback)
    return this
  }
  once(event: string, callback: Handler) {
    const once: Handler = args => {
      this.handlers.get(event)?.delete(once)
      callback(args)
    }
    return this.on(event, once)
  }
  emit(event: string, lng = 20, lat = 10, details: object = {}) {
    if (this.removed) return
    if (event === 'load' || event === 'style.load') this.loaded = true
    for (const callback of [...(this.handlers.get(event) ?? [])]) {
      callback({ lngLat: { lng, lat }, preventDefault: vi.fn(), ...details })
    }
  }
  getCanvas() {
    return this.canvas
  }
  isStyleLoaded() {
    return this.loaded
  }
  getSource(id: string) {
    return this.sources.get(id)
  }
  addSource(id: string, spec: { data?: unknown; tiles?: string[] }) {
    if (this.sources.has(id)) throw new Error(`Source already exists: ${id}`)
    const source = {
      data: spec.data,
      tiles: spec.tiles,
      setData: (data: unknown) => {
        source.data = data
      },
    }
    this.sources.set(id, source)
  }
  getLayer(id: string) {
    return this.layers.includes(id)
  }
  indexBefore(id?: string) {
    if (id && !this.layers.includes(id)) throw new Error(`No such layer: ${id}`)
    return id ? this.layers.indexOf(id) : this.layers.length
  }
  addLayer(layer: { id: string; type?: string }, before?: string) {
    if (this.layers.includes(layer.id)) throw new Error(`Layer already exists: ${layer.id}`)
    if (layer.type === 'custom') this.custom.add(layer.id)
    this.layers.splice(this.indexBefore(before), 0, layer.id)
  }
  moveLayer(id: string, before?: string) {
    this.removeLayer(id)
    this.layers.splice(this.indexBefore(before), 0, id)
  }
  removeLayer(id: string) {
    this.layers = this.layers.filter(layer => layer !== id)
  }
  removeSource(id: string) {
    this.sources.delete(id)
  }
  isSourceLoaded() {
    return this.tripsLoaded
  }
  tripsLoaded = true
  project([lng, lat]: [number, number]) {
    return { x: lng * 1000, y: lat * 1000 }
  }
}

class MarkerDouble {
  position: [number, number] = [0, 0]
  handlers = new Map<string, () => void>()
  remove = vi.fn()
  constructor(readonly element?: HTMLElement) {
    mocks.markers.push(this)
  }
  setLngLat(position: [number, number]) {
    this.position = position
    return this
  }
  getLngLat() {
    return { lng: this.position[0], lat: this.position[1] }
  }
  addTo() {
    return this
  }
  on(event: string, callback: () => void) {
    this.handlers.set(event, callback)
    return this
  }
}

const zone: PrivacyZone = {
  id: 'synthetic-zone',
  name: 'Example zone',
  lat: 10,
  lng: 20,
  radius_m: 300,
  color: '#123456',
  zone_type: 'circle',
  is_active: true,
  created_at: '2025-01-01T00:00:00Z',
}

function editor(initial: PrivacyZone | null = zone) {
  const onClose = vi.fn()
  const onSaved = vi.fn()
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  const ui = () => (
    <QueryClientProvider client={client}>
      <PrivacyZoneEditor zone={initial} onClose={onClose} onSaved={onSaved} />
    </QueryClientProvider>
  )
  const result = render(ui())
  return { ...result, client, onClose, onSaved, refresh: () => result.rerender(ui()) }
}

function map() {
  return mocks.maps.at(-1)!
}
function load() {
  act(() => map().emit('style.load'))
}
function clickMap(lng: number, lat: number) {
  act(() => map().emit('click', lng, lat))
}
function save() {
  fireEvent.click(screen.getByRole('button', { name: 'common.save' }))
}

beforeEach(() => {
  mocks.style = { version: 8, sources: {}, layers: [] }
  mocks.key = 'base:first'
  mocks.maps = []
  mocks.markers = []
  mocks.apiClient.mockReset().mockResolvedValue(zone)
  mocks.listZones.mockReset().mockResolvedValue([zone])
  mocks.cutZones.mockReset()
})

describe('PrivacyZoneEditor map styles', () => {
  it('waits for a style and reuses the map for changed style keys, restoring its overlays', () => {
    mocks.style = null
    const view = editor()
    expect(mocks.maps).toHaveLength(0)
    mocks.style = { version: 8, sources: {}, layers: [] }
    view.refresh()
    expect(mocks.maps).toHaveLength(1)
    const first = map()
    load()
    act(() => first.emit('load'))
    expect(mocks.markers).toHaveLength(1)
    expect(first.setStyle).not.toHaveBeenCalled()
    const marker = mocks.markers[0]
    const originalData = first.getSource('zone-circle')!.data
    mocks.style = { version: 8, sources: {}, layers: [] }
    view.refresh()
    expect(first.setStyle).not.toHaveBeenCalled()
    for (const key of ['base:second', 'base:third']) {
      mocks.key = key
      view.refresh()
      expect(first.sources.size).toBe(0)
      expect(first.layers).not.toContain('zone-others')
      load()
      load()
      act(() => first.emit('load'))
      expect(first.sources.size).toBe(3)
      expect(first.getSource('zone-circle')!.data).toEqual(originalData)
      expect(first.layers).toEqual([
        'base',
        'zone-cutout-backdrop',
        'zone-cutout',
        'zone-others',
        'zone-circle-border',
        'zone-polygon-line',
      ])
      expect(mocks.markers).toEqual([marker])
    }
    expect(first.setStyle).toHaveBeenCalledTimes(2)
    expect(mocks.maps).toHaveLength(1)
    expect(first.fitBounds).toHaveBeenCalledOnce()
    expect(mocks.apiClient).not.toHaveBeenCalled()
  })

  it('detaches canvas callbacks on close and starts a fresh applied key when reopened', () => {
    const firstView = editor()
    load()
    const first = map()
    fireEvent.mouseDown(first.canvas)
    expect(first.container).toHaveClass('pze-cursor-grabbing')
    firstView.unmount()
    expect(first.remove).toHaveBeenCalledOnce()
    fireEvent.mouseDown(first.canvas)
    expect(first.container).not.toHaveClass('pze-cursor-grabbing')
    const reopened = editor()
    const second = map()
    expect(second).not.toBe(first)
    expect(second.setStyle).not.toHaveBeenCalled()
    mocks.key = 'base:second'
    reopened.refresh()
    expect(second.setStyle).toHaveBeenCalledOnce()
    expect(first.setStyle).not.toHaveBeenCalled()
    expect(mocks.apiClient).not.toHaveBeenCalled()
  })

  it('keeps drawing and grabbing cursor policy local to the privacy editor', () => {
    editor()
    load()
    const instance = map()
    fireEvent.mouseMove(instance.canvas)
    expect(instance.container).not.toHaveClass('pze-cursor-crosshair')
    fireEvent.click(screen.getByRole('button', { name: 'privacyZones.editor.polygon' }))
    fireEvent.mouseMove(instance.canvas)
    expect(instance.container).toHaveClass('pze-cursor-crosshair')
    fireEvent.mouseDown(instance.canvas)
    fireEvent.mouseMove(instance.canvas)
    expect(instance.container).toHaveClass('pze-cursor-grabbing')
    expect(instance.container).not.toHaveClass('pze-cursor-crosshair')
    fireEvent.mouseUp(instance.canvas)
    expect(instance.container).toHaveClass('pze-cursor-crosshair')
    fireEvent.click(screen.getByRole('button', { name: 'privacyZones.editor.circle' }))
    fireEvent.mouseMove(instance.canvas)
    expect(instance.container).not.toHaveClass('pze-cursor-crosshair')
    expect(instance.container).not.toHaveClass('pze-cursor-grabbing')
    expect(mocks.apiClient).not.toHaveBeenCalled()
  })

  it('cancels without saving after a style change', () => {
    const view = editor()
    load()
    clickMap(21, 11)
    mocks.key = 'base:second'
    view.refresh()
    load()
    fireEvent.click(screen.getByRole('button', { name: 'common.cancel' }))
    expect(view.onClose).toHaveBeenCalledOnce()
    expect(mocks.apiClient).not.toHaveBeenCalled()
  })
})

describe('zone drawing on the map', () => {
  it.each(['zone', 'dialog'] as const)('draws and restores the circle and polygon in the %s editor', kind => {
    const prefix = kind === 'zone' ? 'ze' : 'zone'
    const corners = kind === 'zone' ? 64 : 32
    const label = kind === 'zone' ? 'zoneEditor' : 'privacyZones.editor'
    const onChange = vi.fn()
    const view =
      kind === 'zone'
        ? render(<ZoneEditor value={{ mode: 'circle', center: [20, 10], radiusM: 300 }} onChange={onChange} />)
        : editor()
    load()
    const instance = map()
    clickMap(21, 11)
    expect(instance.getSource(`${prefix}-circle`)?.data).toEqual(circlePolygon([21, 11], 300, corners))
    fireEvent.click(screen.getByRole('button', { name: `${label}.polygon` }))
    clickMap(20, 10)
    clickMap(21, 10)
    clickMap(21, 11)
    const ring = [
      [20, 10],
      [21, 10],
      [21, 11],
    ]
    const collection = (geometry: unknown) => ({
      type: 'FeatureCollection',
      features: [{ type: 'Feature', properties: {}, geometry }],
    })
    expect(instance.getSource(`${prefix}-polygon`)?.data).toEqual(collection({ type: 'LineString', coordinates: ring }))
    clickMap(20, 10)
    expect(instance.getSource(`${prefix}-polygon`)?.data).toEqual(
      collection({ type: 'Polygon', coordinates: [[...ring, ring[0]]] }),
    )
    const vertex = mocks.markers.find(
      marker =>
        marker.element && marker.position[0] === 21 && marker.position[1] === 10 && !marker.remove.mock.calls.length,
    )!
    const movedRing = [ring[0], [22, 10], ring[2], ring[0]]
    act(() => {
      vertex.handlers.get('dragstart')!()
      vertex.setLngLat([22, 10])
      vertex.handlers.get('drag')!()
    })
    expect(vertex.remove).not.toHaveBeenCalled()
    expect(instance.getSource(`${prefix}-polygon`)?.data).toEqual(
      collection({ type: 'Polygon', coordinates: [movedRing] }),
    )
    act(() => vertex.handlers.get('dragend')!())
    instance.sources.clear()
    instance.layers = []
    load()
    expect(instance.getSource(`${prefix}-polygon`)?.data).toEqual(
      collection({ type: 'Polygon', coordinates: [movedRing] }),
    )
    expect(instance.layers).toHaveLength(kind === 'zone' ? 6 : 5)
    expect(mocks.maps).toHaveLength(1)
    view.unmount()
    expect(instance.remove).toHaveBeenCalledOnce()
  })

  it.each(['zone', 'dialog'] as const)('follows changes in the %s editor while tiles are still loading', kind => {
    if (kind === 'zone') {
      render(<ZoneEditor value={{ mode: 'circle', center: [20, 10], radiusM: 300 }} onChange={vi.fn()} />)
    } else editor()
    load()
    const instance = map()
    instance.loaded = false
    const prefix = kind === 'zone' ? 'ze' : 'zone'
    const corners = kind === 'zone' ? 64 : 32
    fireEvent.change(screen.getByRole('slider'), { target: { value: '500' } })
    expect(instance.getSource(`${prefix}-circle`)?.data).toEqual(circlePolygon([20, 10], 500, corners))
    fireEvent.click(screen.getByRole('button', { name: /\.polygon$/ }))
    expect(instance.setLayoutProperty).toHaveBeenCalledWith(`${prefix}-circle-border`, 'visibility', 'none')
    clickMap(21, 11)
    expect(instance.getSource(`${prefix}-polygon`)?.data).toEqual({
      type: 'FeatureCollection',
      features: [{ type: 'Feature', properties: {}, geometry: { type: 'LineString', coordinates: [[21, 11]] } }],
    })
  })

  it('restores a drawn cutout together with the outer ring', () => {
    const ring = [
      [20, 10],
      [23, 10],
      [23, 13],
      [20, 10],
    ]
    const hole = [
      [21, 10.1],
      [22, 10.2],
      [22, 11],
      [21, 10.1],
    ]
    render(
      <ZoneEditor
        value={{ mode: 'polygon', polygon: { type: 'Polygon', coordinates: [ring] } }}
        onChange={vi.fn()}
        enableHoles
      />,
    )
    load()
    fireEvent.click(screen.getByRole('button', { name: 'zoneEditor.addHole' }))
    for (const [lng, lat] of hole.slice(0, -1)) clickMap(lng!, lat!)
    fireEvent.click(screen.getByRole('button', { name: 'zoneEditor.closeHole' }))
    const expectRings = () =>
      expect(map().getSource('ze-polygon')?.data).toEqual({
        type: 'FeatureCollection',
        features: [{ type: 'Feature', properties: {}, geometry: { type: 'Polygon', coordinates: [ring, hole] } }],
      })
    expectRings()
    map().sources.clear()
    map().layers = []
    load()
    expectRings()
    expect(map().getSource('ze-hole-preview')?.data).toEqual({ type: 'FeatureCollection', features: [] })
  })
})

describe('preview of what a private zone hides', () => {
  const note = (key: string) => screen.queryByText(new RegExp(`privacyZones\\.editor\\.preview\\.${key}( |$)`))
  const cut = () => mocks.cutZones.mock.lastCall![0]
  const circle = (lng: number, lat: number, radius = 300) =>
    circlePolygon([lng, lat], radius, 32).geometry.coordinates[0]!.slice(0, -1)
  const outline = (...points: [number, number][]) =>
    JSON.stringify({ type: 'Polygon', coordinates: [[...points, points[0]]] })
  const square: [number, number][] = [
    [20, 10],
    [22, 10],
    [22, 12],
    [20, 12],
  ]

  it('cuts the edited circle and follows its center while it is dragged', () => {
    editor()
    load()
    expect(cut()).toEqual([circle(20, 10)])
    const center = mocks.markers[0]!
    act(() => {
      center.setLngLat([20.01, 10.01])
      center.handlers.get('drag')!()
    })
    expect(cut()).toEqual([circle(20.01, 10.01)])
    fireEvent.change(screen.getByRole('slider'), { target: { value: '500' } })
    expect(cut()).toEqual([circle(20, 10, 500)])
  })

  it('cuts the zone and not the surroundings of an offset pin', () => {
    editor()
    load()
    fireEvent.click(screen.getByRole('switch', { name: 'privacyZones.editor.enableOffsetPin' }))
    const pin = mocks.markers.find(marker => marker.element?.title === 'privacyZones.editor.precisePinTitle')!
    act(() => {
      pin.setLngLat([20.001, 10.001])
      pin.handlers.get('dragend')!()
    })
    expect(cut()).toEqual([circle(20, 10)])
  })

  it('cuts a stored polygon by its outline when its pin is elsewhere', () => {
    editor({ ...zone, zone_type: 'polygon', polygon: outline(...square), lat: 11.9, lng: 21.9 })
    load()
    expect(cut()).toEqual([square])
  })

  it('cuts nothing while a polygon is open', () => {
    editor()
    load()
    fireEvent.click(screen.getByRole('button', { name: 'privacyZones.editor.polygon' }))
    for (const [lng, lat] of square) clickMap(lng, lat)
    expect(cut()).toEqual([])
    expect(note('open')).toBeVisible()
    expect(note('unsavedShape')).toBeVisible()
    fireEvent.click(screen.getByRole('button', { name: 'privacyZones.editor.closePolygon' }))
    expect(cut()).toEqual([square])
    expect(note('area')).toBeVisible()
    fireEvent.click(screen.getByRole('button', { name: 'privacyZones.editor.circle' }))
    expect(cut()).toEqual([circle(20, 10)])
  })

  it('explains an outline that crosses itself and does not cut it', () => {
    const bowTie: [number, number][] = [
      [20, 10],
      [22, 12],
      [22, 10],
      [20, 12],
    ]
    editor({ ...zone, zone_type: 'polygon', polygon: outline(...bowTie) })
    load()
    expect(cut()).toEqual([])
    expect(note('crossing')).toBeVisible()
  })

  it('keeps the gap above the base map and below the borders when the map changes', async () => {
    const view = editor()
    load()
    await waitFor(() => expect(map().layers).toContain('zone-trips'))
    const order = ['zone-cutout-backdrop', 'zone-trips', 'zone-cutout', 'zone-others']
    const drawn = () => map().layers.filter(id => id === 'base' || order.includes(id))
    expect(drawn()).toEqual(order)
    mocks.key = 'base:second'
    mocks.style = { version: 8, sources: {}, layers: [] }
    view.refresh()
    load()
    expect(drawn()).toEqual(['base', ...order])
    expect(map().setProjection).toHaveBeenLastCalledWith({ type: 'mercator' })
    expect(map().setTerrain).toHaveBeenLastCalledWith(null)
  })

  it('says until saving that a changed or new shape does not apply yet', async () => {
    const { unmount } = editor()
    load()
    expect(note('unsavedShape')).not.toBeInTheDocument()
    await waitFor(() => expect(map().getSource('zone-trips')).toBeDefined())
    const trips = map().getSource('zone-trips')
    clickMap(20.01, 10)
    expect(map().getSource('zone-trips')).toBe(trips)
    expect(note('unsavedShape')).toBeVisible()
    unmount()
    editor(null)
    expect(note('unsavedZone')).toBeVisible()
  })

  it('explains when another zone crosses itself and keeps what is stored after a failed update', async () => {
    const polygon = outline([20, 10], [22, 12], [22, 10], [20, 12])
    mocks.listZones.mockResolvedValue([{ ...zone, id: 'other', zone_type: 'polygon', polygon }])
    const { client } = editor()
    load()
    await waitFor(() => expect(note('otherCrossing')).toBeVisible())
    expect(cut()).toEqual([circle(20, 10)])
    mocks.listZones.mockRejectedValue(new Error('unavailable'))
    await act(() => client.refetchQueries({ queryKey: ['privacy-zones'] }))
    expect(client.getQueryState(['privacy-zones'])!.status).toBe('error')
    expect(screen.queryByText('privacyZones.editor.preview.zonesFailed')).not.toBeInTheDocument()
    expect(note('otherCrossing')).toBeVisible()
  })

  it('cuts the other active zones too, each with its own shape', async () => {
    mocks.listZones.mockResolvedValue([
      { ...zone, radius_m: 900 },
      { ...zone, id: 'other', lng: 25 },
      { ...zone, id: 'off', lng: 26, is_active: false },
    ])
    editor()
    load()
    await waitFor(() => expect(cut()).toHaveLength(2))
    expect(cut()).toEqual([[...circle(25, 10), circle(25, 10)[0]], circle(20, 10)])
    expect(map().getSource('zone-others')?.data).toMatchObject({ features: [{ properties: { color: '#123456' } }] })
  })

  it('hides the trips on request and keeps the gray area', async () => {
    editor()
    load()
    await waitFor(() => expect(map().layers).toContain('zone-trips'))
    expect(map().getSource('zone-trips')!.tiles![0]).toContain('user_id=synthetic-user')
    mocks.cutZones.mockClear()
    fireEvent.click(screen.getByRole('switch', { name: 'privacyZones.editor.preview.showTrips' }))
    expect(map().layers).not.toContain('zone-trips')
    expect(mocks.cutZones).not.toHaveBeenCalled()
    expect(note('trips')).not.toBeInTheDocument()
  })

  it('says when trips or the other zones are missing', async () => {
    mocks.listZones.mockRejectedValue(new Error('unavailable'))
    editor()
    load()
    await waitFor(() => expect(map().layers).toContain('zone-trips'))
    expect(await screen.findByText('privacyZones.editor.preview.zonesFailed')).toBeVisible()
    const instance = map()
    const tile = { state: 'errored', uses: 1 }
    instance.tripsLoaded = false
    act(() => instance.emit('sourcedataloading', 0, 0, { sourceId: 'zone-trips' }))
    expect(note('tripsLoading')).toBeVisible()
    // The map moved on before the tile arrived.
    instance.tripsLoaded = true
    act(() => instance.emit('sourcedataabort', 0, 0, { sourceId: 'zone-trips' }))
    expect(note('tripsLoading')).not.toBeInTheDocument()
    act(() => instance.emit('error', 0, 0, { sourceId: 'zone-trips', tile }))
    expect(note('tripsLoading')).not.toBeInTheDocument()
    expect(note('tripsIncomplete')).toBeVisible()
    tile.state = 'loaded'
    act(() => instance.emit('sourcedata', 0, 0, { sourceId: 'zone-trips' }))
    expect(note('tripsIncomplete')).not.toBeInTheDocument()
  })

  it('says that an inactive zone hides nothing yet', () => {
    editor({ ...zone, is_active: false })
    load()
    expect(note('inactive')).toBeVisible()
    expect(cut()).toEqual([circle(20, 10)])
  })
})

describe('PrivacyZoneEditor save requests', () => {
  it('puts a pin that is outside a newly drawn zone back to its center when saving', async () => {
    editor()
    load()
    fireEvent.click(screen.getByRole('switch', { name: 'privacyZones.editor.enableOffsetPin' }))
    fireEvent.click(screen.getByRole('button', { name: 'privacyZones.editor.polygon' }))
    clickMap(30, 10)
    clickMap(33, 10)
    clickMap(30, 13)
    clickMap(30, 10)
    expect(screen.getByText('privacyZones.editor.pinOutside')).toBeVisible()
    save()
    await waitFor(() => expect(mocks.apiClient).toHaveBeenCalledOnce())
    expect(mocks.apiClient.mock.lastCall![1].body).toMatchObject({ lng: 31, lat: 11, zone_type: 'polygon' })
  })

  it.each([false, true])('hands over the answer of the server when editing=%s', async editing => {
    const answer = { ...zone, hidden_segments: [{ id: 'segment-1', name: 'Example climb' }] }
    mocks.apiClient.mockResolvedValue(answer)
    const view = editor(editing ? zone : null)
    load()
    fireEvent.change(screen.getByPlaceholderText('privacyZones.editor.namePlaceholder'), {
      target: { value: 'Example zone' },
    })
    save()
    await waitFor(() => expect(view.onSaved).toHaveBeenCalledWith(answer))
    expect(view.onClose).not.toHaveBeenCalled()
  })

  it.each([false, true])('preserves ordinary circle payload when editing=%s', async editing => {
    editor(editing ? zone : null)
    load()
    fireEvent.change(screen.getByPlaceholderText('privacyZones.editor.namePlaceholder'), {
      target: { value: ' Circle ' },
    })
    clickMap(20, 10)
    fireEvent.change(screen.getByRole('slider'), { target: { value: '300' } })
    save()
    await waitFor(() => expect(mocks.apiClient).toHaveBeenCalledOnce())
    expect(mocks.apiClient).toHaveBeenCalledWith(editing ? '/privacy-zones/synthetic-zone' : '/privacy-zones', {
      method: editing ? 'PUT' : 'POST',
      body: {
        name: 'Circle',
        lat: 10,
        lng: 20,
        radius_m: 300,
        color: editing ? '#123456' : '#F97316',
        zone_type: 'circle',
        ...(editing ? { polygon: undefined } : {}),
      },
    })
  })

  it.each([false, true])('keeps an offset circle boundary independent from its pin when editing=%s', async editing => {
    const view = editor(editing ? zone : null)
    load()
    fireEvent.change(screen.getByPlaceholderText('privacyZones.editor.namePlaceholder'), {
      target: { value: ' Offset ' },
    })
    clickMap(20, 10)
    fireEvent.change(screen.getByRole('slider'), { target: { value: '300' } })
    fireEvent.click(screen.getByRole('switch', { name: 'privacyZones.editor.enableOffsetPin' }))
    const pin = mocks.markers.find(marker => marker.element?.title === 'privacyZones.editor.precisePinTitle')!
    act(() => {
      pin.setLngLat([20.001, 10.001])
      pin.handlers.get('dragend')!()
    })
    mocks.key = 'base:second'
    view.refresh()
    load()
    expect(mocks.apiClient).not.toHaveBeenCalled()
    save()
    await waitFor(() => expect(mocks.apiClient).toHaveBeenCalledOnce())
    const ring = Array.from({ length: 32 }, (_, i) => {
      const angle = (i * 2 * Math.PI) / 32
      return [
        20 + (300 * Math.cos(angle)) / (111320 * Math.cos((10 * Math.PI) / 180)),
        10 + (300 * Math.sin(angle)) / 111320,
      ]
    })
    ring.push(ring[0])
    expect(mocks.apiClient).toHaveBeenCalledWith(editing ? '/privacy-zones/synthetic-zone' : '/privacy-zones', {
      method: editing ? 'PUT' : 'POST',
      body: {
        name: 'Offset',
        lat: 10.001,
        lng: 20.001,
        radius_m: 300,
        color: editing ? '#123456' : '#F97316',
        zone_type: 'polygon',
        polygon: JSON.stringify({ type: 'Polygon', coordinates: [ring] }),
      },
    })
  })

  it('resets the point to the center when the offset pin is explicitly switched off', async () => {
    const polygon = JSON.stringify({
      type: 'Polygon',
      coordinates: [
        [
          [20, 10],
          [22, 10],
          [22, 12],
          [20, 12],
          [20, 10],
        ],
      ],
    })
    editor({ ...zone, zone_type: 'polygon', polygon, lat: 10.5, lng: 20.5 })
    load()
    const offsetPin = screen.getByRole('switch', { name: 'privacyZones.editor.enableOffsetPin' })
    fireEvent.click(offsetPin)
    expect(offsetPin).toBeChecked()
    fireEvent.click(offsetPin)
    expect(offsetPin).not.toBeChecked()
    save()
    await waitFor(() => expect(mocks.apiClient).toHaveBeenCalledOnce())
    expect(mocks.apiClient).toHaveBeenCalledWith('/privacy-zones/synthetic-zone', {
      method: 'PUT',
      body: { name: zone.name, color: zone.color, lat: 11, lng: 21 },
    })
  })

  it.each(['untouched', 'switched on'])(
    'keeps the stored point of a polygon whose outline changes, offset pin %s',
    async pin => {
      const ring = [
        [20, 10],
        [22, 10],
        [22, 12],
        [20, 12],
        [20, 10],
      ]
      const polygon = JSON.stringify({ type: 'Polygon', coordinates: [ring] })
      editor({ ...zone, zone_type: 'polygon', polygon, lat: 10.5, lng: 20.5 })
      load()
      if (pin === 'switched on') {
        fireEvent.click(screen.getByRole('switch', { name: 'privacyZones.editor.enableOffsetPin' }))
      }
      const corner = mocks.markers.at(pin === 'switched on' ? -2 : -1)!
      act(() => {
        corner.handlers.get('dragstart')!()
        corner.setLngLat([20, 13])
        corner.handlers.get('drag')!()
        corner.handlers.get('dragend')!()
      })
      save()
      await waitFor(() => expect(mocks.apiClient).toHaveBeenCalledOnce())
      expect(mocks.apiClient.mock.lastCall![1].body).toMatchObject({ lat: 10.5, lng: 20.5, zone_type: 'polygon' })
      expect(mocks.apiClient.mock.lastCall![1].body.polygon).toContain('[20,13]')
    },
  )

  it.each([false, true])('sends the polygon and centroid only when drawing a new shape (editing=%s)', async editing => {
    const ring = [
      [20, 10],
      [22, 10],
      [22, 12],
      [20, 12],
      [20, 10],
    ]
    const polygon = JSON.stringify({ type: 'Polygon', coordinates: [ring] })
    const view = editor(editing ? { ...zone, zone_type: 'polygon', polygon } : null)
    load()
    if (!editing) {
      fireEvent.click(screen.getByRole('button', { name: 'privacyZones.editor.polygon' }))
      for (const [lng, lat] of ring.slice(0, -1)) clickMap(lng, lat)
      fireEvent.click(screen.getByRole('button', { name: 'privacyZones.editor.closePolygon' }))
    }
    fireEvent.change(screen.getByPlaceholderText('privacyZones.editor.namePlaceholder'), {
      target: { value: ' Polygon ' },
    })
    mocks.key = 'base:second'
    view.refresh()
    load()
    save()
    await waitFor(() => expect(mocks.apiClient).toHaveBeenCalledOnce())
    expect(mocks.apiClient).toHaveBeenCalledWith(editing ? '/privacy-zones/synthetic-zone' : '/privacy-zones', {
      method: editing ? 'PUT' : 'POST',
      body: editing
        ? { name: 'Polygon', color: zone.color }
        : {
            name: 'Polygon',
            lat: 11,
            lng: 21,
            radius_m: 200,
            color: '#F97316',
            zone_type: 'polygon',
            polygon,
          },
    })
  })
})
