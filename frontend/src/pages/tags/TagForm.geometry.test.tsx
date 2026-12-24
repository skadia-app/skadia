import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { updateTag, upsertTagZone, type Tag } from '@/api/tags'
import { i18n } from '@/i18n/i18n'
import { TagForm } from './TagForm'

const maps = vi.hoisted(() => {
  const instances: FakeMap[] = []
  class FakeMap {
    handlers = new Map<string, (event: any) => void>()
    canvas = document.createElement('canvas')
    sources = new Map<string, { setData: ReturnType<typeof vi.fn> }>()
    layers = new Set<string>()
    constructor(public options: { container: HTMLElement }) {
      instances.push(this)
      options.container.appendChild(this.canvas)
    }
    on(event: string, handler: (event: any) => void) {
      this.handlers.set(event, handler)
      return this
    }
    once = vi.fn()
    addControl = vi.fn()
    remove = vi.fn()
    setStyle = vi.fn()
    fitBounds = vi.fn()
    setLayoutProperty = vi.fn()
    getCanvas = () => this.canvas
    isStyleLoaded = () => true
    project = (point: number[]) => ({ x: point[0] * 100, y: point[1] * 100 })
    getBounds = () => ({ contains: () => true })
    getSource = (id: string) => this.sources.get(id)
    addSource = (id: string) => this.sources.set(id, { setData: vi.fn() })
    getLayer = (id: string) => this.layers.has(id)
    addLayer = (layer: { id: string }) => this.layers.add(layer.id)
    emit(lng: number, lat: number) {
      this.handlers.get('click')?.({ lngLat: { lng, lat } })
    }
  }
  const markers: FakeMarker[] = []
  class FakeMarker {
    point: number[] = [0, 0]
    handlers = new Map<string, () => void>()
    element: HTMLElement
    constructor(options: { element?: HTMLElement } = {}) {
      this.element = options.element ?? document.createElement('div')
      markers.push(this)
    }
    addTo(map: FakeMap) {
      map.options.container.appendChild(this.element)
      return this
    }
    setLngLat(point: number[]) {
      this.point = point
      return this
    }
    getLngLat = () => ({ lng: this.point[0], lat: this.point[1] })
    on(event: string, handler: () => void) {
      this.handlers.set(event, handler)
      return this
    }
    remove = () => this.element.remove()
    dragTo(point: number[]) {
      this.handlers.get('dragstart')?.()
      this.point = point
      this.handlers.get('drag')?.()
      this.handlers.get('dragend')?.()
    }
  }
  return { instances, markers, FakeMap, FakeMarker }
})
vi.mock('@/lib/maplibre', () => ({
  Map: maps.FakeMap,
  Marker: maps.FakeMarker,
  NavigationControl: class {},
  LngLatBounds: class {
    extend = vi.fn()
  },
}))
vi.mock('@/hooks/useBaseMapStyle', () => ({
  useBaseMapStyle: () => ({ style: { version: 8, sources: {}, layers: [] }, styleKey: 'synthetic' }),
}))
vi.mock('@/providers/UserProvider', () => ({ useUser: () => ({ locale: 'en', units: 'metric' }) }))
vi.mock('@/api/tags', () => ({
  createTag: vi.fn(),
  updateTag: vi.fn(),
  upsertTagZone: vi.fn(),
  deleteTagZone: vi.fn(),
}))

const polygon = {
  type: 'Polygon',
  coordinates: [
    [
      [4, 5],
      [6, 5],
      [4, 7],
      [4, 5],
    ],
  ],
}
function circleTag(): Tag {
  return {
    id: 'synthetic-tag',
    name: 'Synthetic zone',
    color: '#f97316',
    text_color: '#000000',
    category: 'custom',
    description: '',
    is_system: false,
    is_auto: false,
    conditions: null,
    conditions_logic: 'and',
    activity_count: 0,
    created_at: '2026-01-01T00:00:00Z',
    lat: 5,
    lng: 4,
    zone: {
      id: 'synthetic-zone',
      tag_id: 'synthetic-tag',
      zone_type: 'circle',
      center: [4, 5],
      radius_m: 350,
      created_at: '2026-01-01T00:00:00Z',
      updated_at: '2026-01-01T00:00:00Z',
    },
  }
}
function mount(tag: Tag) {
  vi.mocked(updateTag).mockResolvedValue(tag)
  const client = new QueryClient({ defaultOptions: { mutations: { retry: false } } })
  const result = render(
    <QueryClientProvider client={client}>
      <TagForm tag={tag} onSave={vi.fn()} onCancel={vi.fn()} />
    </QueryClientProvider>,
  )
  act(() => maps.instances.at(-1)!.handlers.get('load')?.({}))
  return result
}
function drawTriangle() {
  for (const [lng, lat] of polygon.coordinates[0].slice(0, -1)) act(() => maps.instances.at(-1)!.emit(lng, lat))
  fireEvent.click(screen.getByRole('button', { name: i18n.t('zoneEditor.closePolygon') }))
}

describe('TagForm real zone editor mode changes', () => {
  beforeEach(async () => {
    vi.clearAllMocks()
    maps.instances.length = 0
    maps.markers.length = 0
    await i18n.changeLanguage('en')
  })

  it('switches the real editor and preserves an unfinished polygon across radius mode', async () => {
    mount(circleTag())
    fireEvent.click(screen.getByRole('button', { name: 'Polygon' }))
    expect(screen.queryByRole('spinbutton')).toBeNull()
    act(() => maps.instances.at(-1)!.emit(4, 5))
    act(() => maps.instances.at(-1)!.emit(6, 5))
    fireEvent.click(screen.getByRole('button', { name: 'Radius' }))
    expect(screen.getByRole('spinbutton')).toHaveValue(350)
    fireEvent.click(screen.getByRole('button', { name: 'Polygon' }))
    const vertices = maps.markers.filter(marker => marker.element.isConnected)
    expect(vertices.map(marker => marker.point)).toEqual([
      [4, 5],
      [6, 5],
    ])
    act(() => vertices[1].dragTo([7, 5]))
    act(() => maps.instances.at(-1)!.emit(4, 7))
    fireEvent.click(screen.getByRole('button', { name: i18n.t('zoneEditor.closePolygon') }))
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() =>
      expect(upsertTagZone).toHaveBeenCalledWith(
        'synthetic-tag',
        expect.objectContaining({
          zone_type: 'polygon',
          polygon: JSON.stringify({
            type: 'Polygon',
            coordinates: [
              [
                [4, 5],
                [7, 5],
                [4, 7],
                [4, 5],
              ],
            ],
          }),
        }),
      ),
    )
  })

  it('keeps completed polygon and circle drafts when returning through point mode', async () => {
    const tag = circleTag()
    tag.zone = {
      ...tag.zone!,
      zone_type: 'polygon',
      polygon: JSON.stringify(polygon),
      center: undefined,
      radius_m: undefined,
    }
    mount(tag)
    fireEvent.click(screen.getByRole('button', { name: 'Radius' }))
    expect(screen.getByRole('spinbutton')).toBeInTheDocument()
    fireEvent.change(screen.getByRole('spinbutton'), { target: { value: '800' } })
    fireEvent.blur(screen.getByRole('spinbutton'))
    fireEvent.click(screen.getByRole('button', { name: 'Point' }))
    fireEvent.click(screen.getByRole('button', { name: 'Polygon' }))
    expect(screen.getByText(i18n.t('zoneEditor.polygonDone'))).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Radius' }))
    expect(screen.getByRole('spinbutton')).toHaveValue(800)
    fireEvent.click(screen.getByRole('button', { name: 'Polygon' }))
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() =>
      expect(upsertTagZone).toHaveBeenCalledWith(
        tag.id,
        expect.objectContaining({ zone_type: 'polygon', polygon: JSON.stringify(polygon) }),
      ),
    )
  })

  it('pauses an unfinished cutout while radius mode is active', async () => {
    mount(circleTag())
    fireEvent.click(screen.getByRole('button', { name: 'Polygon' }))
    drawTriangle()
    fireEvent.click(screen.getByRole('button', { name: i18n.t('zoneEditor.addHole') }))
    const hole = [
      [4.2, 5.2],
      [4.6, 5.2],
      [4.2, 5.6],
    ]
    const map = maps.instances.at(-1)!
    for (const [lng, lat] of hole) act(() => map.emit(lng, lat))
    fireEvent.click(screen.getByRole('button', { name: 'Radius' }))
    expect.soft(map.options.container).not.toHaveClass('ze-cursor-crosshair')
    fireEvent.mouseMove(map.canvas)
    expect.soft(map.options.container).not.toHaveClass('ze-cursor-crosshair')
    const preventDefault = vi.fn()
    act(() => map.handlers.get('dblclick')?.({ preventDefault }))
    expect.soft(preventDefault).toHaveBeenCalledOnce()
    fireEvent.click(screen.getByRole('button', { name: 'Polygon' }))
    expect.soft(map.options.container).toHaveClass('ze-cursor-crosshair')
    fireEvent.click(screen.getByRole('button', { name: i18n.t('zoneEditor.closeHole') }))
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() =>
      expect(upsertTagZone).toHaveBeenCalledWith(
        'synthetic-tag',
        expect.objectContaining({
          zone_type: 'polygon',
          polygon: JSON.stringify({ type: 'Polygon', coordinates: [polygon.coordinates[0], [...hole, hole[0]]] }),
        }),
      ),
    )
  })

  it.each([
    [4, 5],
    [0, 0],
  ])('uses the stored tag center %s/%s on the first polygon-to-radius switch', async (lng, lat) => {
    const tag = circleTag()
    tag.lat = lat
    tag.lng = lng
    tag.zone = {
      ...tag.zone!,
      zone_type: 'polygon',
      polygon: JSON.stringify(polygon),
      center: undefined,
      radius_m: undefined,
    }
    mount(tag)
    fireEvent.click(screen.getByRole('button', { name: 'Radius' }))
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() =>
      expect(upsertTagZone).toHaveBeenCalledWith(
        tag.id,
        expect.objectContaining({ zone_type: 'circle', center: [lng, lat] }),
      ),
    )
  })

  it('moves the stored point of an area to the middle of its corners when the tag is saved', async () => {
    const tag = circleTag()
    tag.zone = {
      ...tag.zone!,
      zone_type: 'polygon',
      polygon: JSON.stringify(polygon),
      center: undefined,
      radius_m: undefined,
    }
    mount(tag)
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() =>
      expect(updateTag).toHaveBeenCalledWith(tag.id, expect.objectContaining({ lat: 5.666667, lng: 4.666667 })),
    )
  })

  it('uses the polygon vertices rather than an unrelated default when no tag center exists', async () => {
    const tag = circleTag()
    tag.lat = null
    tag.lng = null
    tag.zone = {
      ...tag.zone!,
      zone_type: 'polygon',
      polygon: JSON.stringify(polygon),
      center: undefined,
      radius_m: undefined,
    }
    mount(tag)
    fireEvent.click(screen.getByRole('button', { name: 'Radius' }))
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() =>
      expect(upsertTagZone).toHaveBeenCalledWith(
        tag.id,
        expect.objectContaining({ zone_type: 'circle', center: [14 / 3, 17 / 3] }),
      ),
    )
  })

  it('persists a newly drawn polygon rather than the previous circle mode', async () => {
    mount(circleTag())
    fireEvent.click(screen.getByRole('button', { name: 'Polygon' }))
    drawTriangle()
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() =>
      expect(upsertTagZone).toHaveBeenCalledWith(
        'synthetic-tag',
        expect.objectContaining({ zone_type: 'polygon', polygon: JSON.stringify(polygon) }),
      ),
    )
  })
})
