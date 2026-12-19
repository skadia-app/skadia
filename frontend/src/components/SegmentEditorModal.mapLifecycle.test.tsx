import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, fireEvent, render, screen } from '@testing-library/react'
import type { LayerSpecification, StyleSpecification } from 'maplibre-gl'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { ToastProvider } from '@/lib/toast'
import SegmentEditorModal, { type SegmentEditorModalProps } from './SegmentEditorModal'

type MapEvent = { lngLat: { lng: number; lat: number } }
type Listener = (event: MapEvent) => void

const baseMap = vi.hoisted(() => ({ style: null as StyleSpecification | null }))
const style: StyleSpecification = { version: 8, sources: {}, layers: [] }

const maps: TestMap[] = []

class TestMap {
  private canvas = document.createElement('canvas')
  private listeners = new Map<string, Set<Listener>>()
  private sources = new Map<string, { data: GeoJSON.GeoJSON; setData(data: GeoJSON.GeoJSON): void }>()
  private layers = new Map<string, LayerSpecification>()

  constructor() {
    maps.push(this)
  }

  on(event: string, handler: Listener) {
    const handlers = this.listeners.get(event) ?? new Set<Listener>()
    handlers.add(handler)
    this.listeners.set(event, handlers)
  }

  off(event: string, handler: Listener) {
    this.listeners.get(event)?.delete(handler)
  }

  emit(event: string, lng = 12, lat = 47) {
    for (const handler of this.listeners.get(event) ?? []) handler({ lngLat: { lng, lat } })
  }

  getSource = (id: string) => this.sources.get(id)
  getLayer = (id: string) => this.layers.get(id)
  getStyle = () => ({ layers: [...this.layers.values()] })
  getCanvas = () => this.canvas
  resize = () => {}
  fitBounds = () => {}
  remove = () => this.listeners.clear()
  removeLayer = (id: string) => this.layers.delete(id)
  removeSource = (id: string) => this.sources.delete(id)
  addLayer = (layer: LayerSpecification) => this.layers.set(layer.id, layer)

  addSource(id: string, { data }: { data: GeoJSON.GeoJSON }) {
    this.sources.set(id, {
      data,
      setData(next) {
        this.data = next
      },
    })
  }
}

vi.mock('@/lib/maplibre', () => ({
  Map: function () {
    return new TestMap()
  },
}))
vi.mock('@/hooks/useBaseMapStyle', () => ({
  useBaseMapStyle: () => ({
    baseLayers: [],
    style: baseMap.style,
    styleKey: baseMap.style ? 'test' : null,
    isLoading: !baseMap.style,
  }),
}))
vi.mock('@/hooks/useCapabilities', () => ({ useCapabilities: () => ({}) }))
vi.mock('@/providers/UserProvider', () => ({ useUser: () => ({ locale: 'de', units: 'metric' }) }))
// The track chart requires a canvas renderer; this test asserts the actual map preview instead.
vi.mock('./segment-editor/TrackModeBottomBar', () => ({ TrackModeBottomBar: () => null }))

const points = [
  { lng: 12, lat: 47 },
  { lng: 12.01, lat: 47 },
  { lng: 12, lat: 47 },
]

function openWithDeferredStyle(mode: SegmentEditorModalProps['mode']) {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  queryClient.setQueryData(['me'], { user_id: 'test-user' })
  const editor = () => (
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <ToastProvider>
          <SegmentEditorModal
            mode={mode}
            trackPoints={mode === 'checkpoint' ? undefined : points}
            onSuccess={vi.fn()}
            onClose={vi.fn()}
          />
        </ToastProvider>
      </QueryClientProvider>
    </MemoryRouter>
  )
  const { rerender } = render(editor())
  expect(maps).toHaveLength(0)

  baseMap.style = style
  rerender(editor())
  expect(maps).toHaveLength(1)
  const map = maps[0]
  act(() => {
    map.emit('style.load')
    map.emit('load')
  })
  return map
}

describe('SegmentEditorModal with a deferred basemap', () => {
  beforeEach(() => {
    maps.length = 0
    baseMap.style = null
  })

  it('lets a map click add a checkpoint after the basemap loads', () => {
    const map = openWithDeferredStyle('checkpoint')
    expect(screen.getByText('0 Checkpoints')).toBeVisible()

    act(() => map.emit('click'))

    expect(screen.getByText('1 Checkpoint')).toBeVisible()

    fireEvent.change(screen.getByRole('combobox', { name: 'Form' }), { target: { value: 'circle' } })
    act(() => map.emit('click', 12.01, 47))

    expect(screen.getByText('2 Checkpoints')).toBeVisible()
    const shapes = screen.getAllByRole('combobox', { name: 'Checkpoint-Form' })
    expect(shapes.map(input => (input as HTMLSelectElement).value)).toEqual(['point', 'circle'])
  })

  it('lets a map click change the selected track after the basemap loads', () => {
    const map = openWithDeferredStyle('track')
    expect(map.getSource('segment-preview')).toBeUndefined()

    act(() => map.emit('click', 12.01, 47))

    expect(map.getSource('segment-preview')?.data).toMatchObject({
      geometry: {
        type: 'LineString',
        coordinates: [
          [12.01, 47],
          [12, 47],
        ],
      },
    })
  })

  it('lets a map click pick a lap finish after the basemap loads', () => {
    const map = openWithDeferredStyle('lap')
    expect(screen.getByRole('button', { name: 'Speichern' })).toBeDisabled()

    act(() => map.emit('click'))

    expect(screen.getByText('1 Runde erkannt')).toBeVisible()
    expect(screen.getByRole('button', { name: 'Speichern' })).toBeEnabled()
  })
})
