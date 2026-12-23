import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import type { LayerSpecification, SourceSpecification, StyleSpecification } from 'maplibre-gl'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { ToastProvider } from '@/lib/toast'
import SegmentEditorModal, { type SegmentEditorModalProps } from './SegmentEditorModal'

type MapEvent = { lngLat: { lng: number; lat: number } }
type Listener = (event: MapEvent) => void

const baseMap = vi.hoisted(() => ({ style: null as StyleSpecification | null }))
const style: StyleSpecification = { version: 8, sources: {}, layers: [] }
const createCheckpointCourse = vi.hoisted(() => vi.fn(async () => ({ id: 'course-test', name: 'Test course' })))

const maps: TestMap[] = []

class TestDraw {
  features: GeoJSON.FeatureCollection = { type: 'FeatureCollection', features: [] }
  render: (features: GeoJSON.FeatureCollection) => void = () => {}
  getAll = () => this.features
  set = (features: GeoJSON.FeatureCollection) => {
    this.features = features
    this.render(features)
  }
  deleteAll = () => this.set({ type: 'FeatureCollection', features: [] })
}

class TestMap {
  controls = new Set<TestDraw>()
  draw: TestDraw | undefined
  private canvas = document.createElement('canvas')
  private listeners = new Map<string, Set<Listener>>()
  private sources = new Map<string, { data: GeoJSON.GeoJSON | undefined; setData(data: GeoJSON.GeoJSON): void }>()
  private layers = new Map<string, LayerSpecification>()

  constructor({ style }: { style: StyleSpecification }) {
    this.loadStyle(style)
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
  getCenter = () => ({ lng: 12, lat: 47 })
  getZoom = () => 12
  jumpTo = vi.fn()
  private loadStyle(style: StyleSpecification) {
    for (const [id, source] of Object.entries(style.sources)) this.addSource(id, source)
    for (const layer of style.layers) this.addLayer(layer)
  }
  setStyle = vi.fn((style: StyleSpecification) => {
    this.sources.clear()
    this.layers.clear()
    this.loadStyle(style)
  })
  addControl(draw: TestDraw) {
    this.draw = draw
    this.controls.add(draw)
    // Reattaching the drawing control creates a new, empty feature store.
    draw.set({ type: 'FeatureCollection', features: [] })
    this.addSource('mapbox-gl-draw-cold', { data: draw.getAll() })
    draw.render = features => this.getSource('mapbox-gl-draw-cold')?.setData(features)
  }
  removeControl(draw: TestDraw) {
    this.controls.delete(draw)
    draw.render = () => {}
    this.draw = undefined
    draw.deleteAll()
    this.sources.delete('mapbox-gl-draw-cold')
  }
  remove = () => this.listeners.clear()
  removeLayer = (id: string) => this.layers.delete(id)
  removeSource = (id: string) => {
    if ([...this.layers.values()].some(layer => 'source' in layer && layer.source === id)) {
      throw new Error(`Source "${id}" is still used by a layer.`)
    }
    this.sources.delete(id)
  }
  addLayer(layer: LayerSpecification, before?: string) {
    if (this.layers.has(layer.id)) throw new Error(`Layer "${layer.id}" already exists.`)
    const entries = [...this.layers]
    const index = entries.findIndex(([id]) => id === before)
    if (before !== undefined && index < 0) throw new Error(`Layer "${before}" does not exist.`)
    entries.splice(index < 0 ? entries.length : index, 0, [layer.id, layer])
    this.layers = new Map(entries)
  }

  addSource(id: string, source: SourceSpecification | { data: GeoJSON.GeoJSON }) {
    const data = 'data' in source && typeof source.data !== 'string' ? source.data : undefined
    if (this.sources.has(id)) throw new Error(`Source "${id}" already exists.`)
    this.sources.set(id, {
      data,
      setData(next) {
        this.data = next
      },
    })
  }
}

vi.mock('maplibre-gl-draw', () => ({
  default: function () {
    return new TestDraw()
  },
}))
vi.mock('@/lib/maplibre', () => ({
  Map: function (options: { style: StyleSpecification }) {
    return new TestMap(options)
  },
}))
vi.mock('@/hooks/useBaseMapStyle', () => ({
  useBaseMapStyle: () => ({
    baseLayers: [],
    style: baseMap.style,
    styleKey: baseMap.style ? (baseMap.style.name ?? 'test') : null,
    isLoading: !baseMap.style,
  }),
}))
vi.mock('@/api/segments', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/segments')>()),
  createCheckpointCourse,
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

function openWithDeferredStyle(
  mode: SegmentEditorModalProps['mode'],
  options: Pick<SegmentEditorModalProps, 'sourceActivityId'> &
    Partial<Pick<SegmentEditorModalProps, 'onSuccess' | 'onClose' | 'trackPoints'>> = {},
  mapStyle: StyleSpecification = style,
) {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  queryClient.setQueryData(['me'], { user_id: 'test-user' })
  const editor = () => (
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <ToastProvider>
          <SegmentEditorModal
            mode={mode}
            trackPoints={options.trackPoints ?? (mode === 'checkpoint' ? undefined : points)}
            sourceActivityId={options.sourceActivityId}
            onSuccess={options.onSuccess ?? vi.fn()}
            onClose={options.onClose ?? vi.fn()}
          />
        </ToastProvider>
      </QueryClientProvider>
    </MemoryRouter>
  )
  const { rerender } = render(editor())
  expect(maps).toHaveLength(0)

  baseMap.style = mapStyle
  rerender(editor())
  expect(maps).toHaveLength(1)
  const map = maps[0]
  // These are separate events: effects may run after style.load, before load.
  act(() => map.emit('style.load'))
  act(() => map.emit('load'))
  return {
    map,
    changeStyle(nextStyle: StyleSpecification = mapStyle) {
      baseMap.style = { ...nextStyle, name: 'replacement' }
      rerender(editor())
      expect(map.getSource('activity-track')).toBeUndefined()
      expect(map.getSource('mapbox-gl-draw-cold')).toBeUndefined()
      act(() => map.emit('style.load'))
    },
  }
}

describe('SegmentEditorModal with a deferred basemap', () => {
  beforeEach(() => {
    maps.length = 0
    createCheckpointCourse.mockClear()
    baseMap.style = null
  })

  it('lets a map click add a checkpoint after the basemap loads', () => {
    const { map } = openWithDeferredStyle('checkpoint')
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
    const { map } = openWithDeferredStyle('track')
    expect(map.getSource('activity-track')?.data).toMatchObject({
      geometry: {
        type: 'LineString',
        coordinates: [
          [12, 47],
          [12.01, 47],
          [12, 47],
        ],
      },
    })
    expect(map.getLayer('activity-track-line')).toMatchObject({ type: 'line', source: 'activity-track' })
    expect(map.getStyle().layers.filter(layer => layer.id === 'activity-track-line')).toHaveLength(1)
    expect(map.getCanvas().style.cursor).toBe('crosshair')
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

  it('restores the activity line and selected preview after replacing the style', () => {
    const { map, changeStyle } = openWithDeferredStyle('track')
    act(() => map.emit('click', 12.01, 47))

    changeStyle()

    expect(maps).toHaveLength(1)
    expect(map.getSource('activity-track')?.data).toMatchObject({
      geometry: {
        type: 'LineString',
        coordinates: [
          [12, 47],
          [12.01, 47],
          [12, 47],
        ],
      },
    })
    expect(map.getLayer('activity-track-line')).toMatchObject({ type: 'line', source: 'activity-track' })
    expect(map.getSource('segment-preview')?.data).toMatchObject({
      geometry: {
        type: 'LineString',
        coordinates: [
          [12.01, 47],
          [12, 47],
        ],
      },
    })
    act(() => map.emit('click', 12, 47))
    expect(map.getSource('segment-preview')?.data).toMatchObject({
      geometry: {
        type: 'LineString',
        coordinates: [
          [12, 47],
          [12.01, 47],
          [12, 47],
        ],
      },
    })
  })

  it('keeps drawn points editable after replacing the style', () => {
    const { map, changeStyle } = openWithDeferredStyle('draw')
    expect(map.controls.size).toBe(1)
    const draw = [...map.controls][0]
    act(() => {
      draw.set({
        type: 'FeatureCollection',
        features: [
          {
            type: 'Feature',
            properties: {},
            geometry: {
              type: 'LineString',
              coordinates: [
                [12, 47],
                [12.01, 47],
              ],
            },
          },
        ],
      })
      map.emit('draw.create')
    })
    expect(screen.getByText('2 Punkte')).toBeVisible()

    changeStyle()

    expect(map.controls.size).toBe(1)
    expect(map.getSource('mapbox-gl-draw-cold')?.data).toMatchObject({
      features: [
        {
          geometry: {
            type: 'LineString',
            coordinates: [
              [12, 47],
              [12.01, 47],
            ],
          },
        },
      ],
    })
    act(() => {
      draw.set({ type: 'FeatureCollection', features: [] })
      map.emit('draw.delete')
    })
    expect(screen.getByText('0 Punkte')).toBeVisible()
  })

  it.each([{ trackPoints: [] }, { trackPoints: [points[0]] }])(
    'ignores track clicks with fewer than two points ($trackPoints.length)',
    ({ trackPoints }) => {
      const onClose = vi.fn()
      const { map } = openWithDeferredStyle('track', { trackPoints, onClose })

      expect(() => act(() => map.emit('click', 12, 47))).not.toThrow()
      expect(map.getSource('segment-preview')).toBeUndefined()

      fireEvent.keyDown(window, { key: 'Escape' })
      expect(onClose).toHaveBeenCalledTimes(1)
      expect(screen.queryByRole('dialog', { name: 'Änderungen verwerfen?' })).toBeNull()
    },
  )

  it('lets a map click pick a lap finish after the basemap loads', () => {
    const { map } = openWithDeferredStyle('lap')
    expect(screen.getByRole('button', { name: 'Speichern' })).toBeDisabled()

    act(() => map.emit('click'))

    expect(screen.getByText('1 Runde erkannt')).toBeVisible()
    expect(screen.getByRole('button', { name: 'Speichern' })).toBeEnabled()
  })

  it('removes all lap overlays on reset and can detect laps again after a style change', () => {
    const { map, changeStyle } = openWithDeferredStyle('lap', {
      trackPoints: [...points, points[1], points[0]],
    })
    act(() => map.emit('click', 12, 47))
    expect(screen.getByText('2 Runden erkannt')).toBeVisible()
    for (const index of [1, 2]) {
      expect(map.getLayer(`lap-segment-${index}`)).toBeDefined()
      expect(map.getSource(`lap-seg-${index}`)?.data).toMatchObject({
        geometry: {
          type: 'LineString',
          coordinates: [
            [12, 47],
            [12.01, 47],
            [12, 47],
          ],
        },
      })
    }

    fireEvent.click(screen.getByRole('button', { name: 'Zurück' }))
    expect(screen.getByRole('button', { name: 'Speichern' })).toBeDisabled()
    for (const index of [1, 2]) {
      expect(map.getLayer(`lap-segment-${index}`)).toBeUndefined()
      expect(map.getSource(`lap-seg-${index}`)).toBeUndefined()
    }

    changeStyle()
    expect(map.getLayer('lap-segment-1')).toBeUndefined()
    expect(map.getSource('lap-seg-1')).toBeUndefined()
    act(() => map.emit('click', 12, 47))
    expect(screen.getByText('2 Runden erkannt')).toBeVisible()
    expect(map.getSource('lap-seg-2')).toBeDefined()
    expect(screen.getByRole('button', { name: 'Speichern' })).toBeEnabled()
  })

  it('snapshots remaining source references once when clearing multiple laps', () => {
    const { map } = openWithDeferredStyle('lap', {
      trackPoints: [...points, points[1], points[0]],
    })
    act(() => map.emit('click'))
    expect(screen.getByText('2 Runden erkannt')).toBeVisible()
    const retainedSource = map.getSource('lap-seg-1')
    map.addLayer({ id: 'external-lap-reference', type: 'line', source: 'lap-seg-1' })
    const getStyle = vi.spyOn(map, 'getStyle')

    fireEvent.click(screen.getByRole('button', { name: 'Zurück' }))

    expect(getStyle).toHaveBeenCalledTimes(1)
    expect(map.getLayer('lap-segment-1')).toBeUndefined()
    expect(map.getLayer('lap-segment-2')).toBeUndefined()
    expect(map.getSource('lap-seg-2')).toBeUndefined()
    expect(map.getSource('lap-seg-1')).toBe(retainedSource)
    expect(map.getLayer('external-lap-reference')).toMatchObject({ source: 'lap-seg-1' })
    getStyle.mockRestore()
  })

  it('preserves similarly named basemap layers while selecting and clearing laps', () => {
    const baseLayer: LayerSpecification = { id: 'lap-segment-labels', type: 'background' }
    const { map, changeStyle } = openWithDeferredStyle('lap', {}, { ...style, layers: [baseLayer] })
    expect(map.getLayer('lap-segment-labels')).toEqual(baseLayer)

    act(() => map.emit('click'))
    expect(map.getLayer('lap-segment-1')).toBeDefined()
    expect(map.getLayer('lap-segment-labels')).toEqual(baseLayer)

    changeStyle()
    expect(map.getLayer('lap-segment-1')).toBeDefined()
    expect(map.getLayer('lap-segment-labels')).toEqual(baseLayer)

    fireEvent.click(screen.getByRole('button', { name: 'Zurück' }))
    expect(map.getLayer('lap-segment-1')).toBeUndefined()
    expect(map.getSource('lap-seg-1')).toBeUndefined()
    expect(map.getLayer('lap-segment-labels')).toEqual(baseLayer)

    act(() => map.emit('click'))
    expect(map.getSource('lap-seg-1')).toBeDefined()
    expect(map.getLayer('lap-segment-labels')).toEqual(baseLayer)
  })

  it.each(['lap-segment-1', 'lap-seg-1'])(
    'keeps the custom raster %s and visible laps through selection, style replacement and reset',
    baseId => {
      const rasterStyle = (id: string): StyleSpecification => ({
        version: 8,
        sources: { [id]: { type: 'raster', tiles: ['/tiles/{z}/{x}/{y}.png'] } },
        layers: [{ id, type: 'raster', source: id }],
      })
      const { map, changeStyle } = openWithDeferredStyle('lap', {}, rasterStyle(baseId))
      const addLayer = map.addLayer.bind(map)
      const layerErrors: string[] = []
      vi.spyOn(map, 'addLayer').mockImplementation(layer => {
        if (map.getLayer(layer.id)) {
          layerErrors.push(layer.id)
          return
        }
        addLayer(layer)
      })
      const baseLayer = map.getLayer(baseId)
      const baseSource = map.getSource(baseId)
      const lapLayers = () => map.getStyle().layers.filter(layer => layer.type === 'line')

      act(() => map.emit('click'))
      expect(layerErrors).toEqual([])
      expect(map.getLayer(baseId)).toBe(baseLayer)
      expect(map.getSource(baseId)).toBe(baseSource)
      expect(lapLayers()).toHaveLength(1)
      const oldLap = lapLayers()[0]
      expect(oldLap).toMatchObject({ type: 'line' })
      expect('source' in oldLap && map.getSource(oldLap.source as string)?.data).toMatchObject({
        geometry: {
          type: 'LineString',
          coordinates: [
            [12, 47],
            [12.01, 47],
            [12, 47],
          ],
        },
      })

      // The next base style can reuse a previously editor-owned ID.
      const replacementId = baseId === 'lap-seg-1' && 'source' in oldLap ? (oldLap.source as string) : oldLap.id
      changeStyle(rasterStyle(replacementId))
      const replacementBase = map.getLayer(replacementId)
      const replacementSource = map.getSource(replacementId)
      expect(layerErrors).toEqual([])
      expect(replacementBase).toMatchObject({ type: 'raster', source: replacementId })
      expect(replacementSource).toBeDefined()
      expect(lapLayers()).toHaveLength(1)
      const replacementLap = lapLayers()[0]
      expect(replacementLap.id).not.toBe(replacementId)

      fireEvent.click(screen.getByRole('button', { name: 'Zurück' }))
      expect(lapLayers()).toHaveLength(0)
      expect(map.getLayer(replacementId)).toBe(replacementBase)
      expect(map.getSource(replacementId)).toBe(replacementSource)
      expect('source' in replacementLap && map.getSource(replacementLap.source as string)).toBeUndefined()

      act(() => map.emit('click'))
      expect(lapLayers()).toHaveLength(1)
      expect(map.getLayer(replacementId)).toBe(replacementBase)
      expect(map.getSource(replacementId)).toBe(replacementSource)
    },
  )

  it('removes its unused lap source when the layer cannot be added', () => {
    const { map } = openWithDeferredStyle('lap')
    const addLayer = vi.spyOn(map, 'addLayer').mockImplementationOnce(() => {})

    act(() => map.emit('click'))
    expect(map.getLayer('lap-segment-1')).toBeUndefined()
    expect(map.getSource('lap-seg-1')).toBeUndefined()

    addLayer.mockRestore()
    fireEvent.click(screen.getByRole('button', { name: 'Zurück' }))
    act(() => map.emit('click'))
    expect(map.getLayer('lap-segment-1')).toBeDefined()
    expect(map.getSource('lap-seg-1')).toBeDefined()
  })

  it('restores camera and drawn features on the same map after switching styles', () => {
    const { map, changeStyle } = openWithDeferredStyle('draw')
    const draw = map.draw
    expect(draw).toBeDefined()
    const features: GeoJSON.FeatureCollection = {
      type: 'FeatureCollection',
      features: [
        {
          type: 'Feature',
          geometry: {
            type: 'LineString',
            coordinates: [
              [11, 48],
              [11.01, 48],
            ],
          },
          properties: {},
        },
      ],
    }
    draw?.set(features)
    act(() => map.emit('draw.create'))

    vi.spyOn(map, 'getCenter').mockReturnValue({ lng: 11, lat: 48 })
    vi.spyOn(map, 'getZoom').mockReturnValue(10)

    changeStyle()

    expect(maps).toHaveLength(1)
    expect(map.setStyle).toHaveBeenCalledWith({ ...style, name: 'replacement' })
    expect(map.jumpTo).toHaveBeenCalledWith({ center: { lng: 11, lat: 48 }, zoom: 10 })
    expect(map.draw).toBe(draw)
    expect(map.draw?.getAll()).toEqual(features)
    expect(screen.getByRole('button', { name: 'Speichern' })).toBeEnabled()
  })

  it.each(['track', 'draw', 'lap', 'checkpoint'] as const)('starts a new %s segment as private', mode => {
    openWithDeferredStyle(mode)
    expect(screen.getByRole('option', { name: 'Privat', selected: true })).toBeInTheDocument()
  })

  it('submits activity-derived checkpoints publicly only after confirmation', async () => {
    const onSuccess = vi.fn()
    const { map } = openWithDeferredStyle('checkpoint', { sourceActivityId: 'activity-test', onSuccess })
    act(() => {
      map.emit('click', 12, 47)
      map.emit('click', 12.01, 47)
    })
    fireEvent.change(screen.getByPlaceholderText('Segmentname'), { target: { value: 'Test course' } })
    const visibility = screen.getAllByRole('combobox').find(element => {
      return (element as HTMLSelectElement).querySelector('option[value="public"]') !== null
    })
    expect(visibility).toBeDefined()
    if (!visibility) throw new Error('Expected the visibility control')
    fireEvent.change(visibility, { target: { value: 'public' } })
    fireEvent.click(screen.getByRole('button', { name: 'Speichern' }))

    const confirmation = screen.getByRole('dialog', { name: 'Exakte Geometrie veröffentlichen?' })
    expect(createCheckpointCourse).not.toHaveBeenCalled()
    fireEvent.click(within(confirmation).getByRole('button', { name: 'Veröffentlichen' }))
    await waitFor(() => expect(onSuccess).toHaveBeenCalledWith(expect.objectContaining({ id: 'course-test' })))
    expect(createCheckpointCourse).toHaveBeenCalledWith(
      expect.objectContaining({
        name: 'Test course',
        visibility: 'public',
        source_activity_id: 'activity-test',
        source_activity_publish_confirmed: true,
        controls: [
          expect.objectContaining({ sequence_index: 0, role: 'start' }),
          expect.objectContaining({ sequence_index: 1, role: 'finish' }),
        ],
      }),
    )
  })

  it('requires discard confirmation before Escape closes an edited course', () => {
    const onClose = vi.fn()
    const { map } = openWithDeferredStyle('checkpoint', { onClose })
    act(() => map.emit('click'))

    fireEvent.keyDown(window, { key: 'Escape' })
    const confirmation = screen.getByRole('dialog', { name: 'Änderungen verwerfen?' })
    expect(onClose).not.toHaveBeenCalled()

    fireEvent.click(within(confirmation).getByRole('button', { name: 'Abbrechen' }))
    expect(screen.queryByRole('dialog', { name: 'Änderungen verwerfen?' })).toBeNull()

    fireEvent.keyDown(window, { key: 'Escape' })
    fireEvent.click(screen.getByRole('button', { name: 'Änderungen verwerfen' }))
    expect(onClose).toHaveBeenCalledTimes(1)
  })
})
