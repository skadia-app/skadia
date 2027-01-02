import { testHeatmapLoads } from '@/test/heatmapTiles'
import { readFileSync } from 'node:fs'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { Point, type LayerSpecification, type SourceSpecification, type StyleSpecification } from 'maplibre-gl'
import { MemoryRouter } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, onTestFinished, vi } from 'vitest'
import { ApiError } from '@/api/client'
import type { LapPreview } from '@/api/segments'
import { ToastProvider } from '@/lib/toast'
import { ToastContainer } from './Toast'
import { COMPACT_QUERY } from './segment-editor/useDetailsSheet'
import SegmentEditorModal, { type SegmentEditorModalProps } from './SegmentEditorModal'
import * as client from '@/api/client'
import * as auth from '@/lib/auth'
import type { Segment } from '@/api/segments'
import { i18n } from '@/i18n/i18n'
import { ModalProvider } from '@/lib/modal'
import { ModalContainer } from './Modal'
import { CourseEditor } from './segment-editor/CourseEditor'

interface MapEvent {
  lngLat: { lng: number; lat: number; toArray: () => [number, number] }
  point: Point
  originalEvent: Partial<MouseEvent>
  preventDefault: () => void
}
type Listener = (event: MapEvent) => void

/** The test map shows 10 pixels per thousandth of a degree, with 12° E 47° N in its corner. */
const PX_PER_DEGREE = 10_000
const project = ([lng, lat]: [number, number]) => new Point((lng - 12) * PX_PER_DEGREE, (47 - lat) * PX_PER_DEGREE)
const unproject = (at: Point | [number, number]) => {
  const { x, y } = Point.convert(at)
  const [lng, lat] = [12 + x / PX_PER_DEGREE, 47 - y / PX_PER_DEGREE]
  return { lng, lat, toArray: (): [number, number] => [lng, lat] }
}

const baseMap = vi.hoisted(() => ({ style: null as StyleSpecification | null }))
const style: StyleSpecification = { version: 8, sources: {}, layers: [] }
const createCheckpointCourse = vi.hoisted(() => vi.fn(async () => ({ id: 'course-test', name: 'Test course' })))
const createSegment = vi.hoisted(() => vi.fn(async (_: unknown) => ({ id: 'segment-test', name: 'Test line' })))

const previewLapCourse = vi.hoisted(() => vi.fn())

const maps: TestMap[] = []

class TestMap {
  private canvas = document.createElement('canvas')
  private listeners = new Map<string, Set<Listener>>()
  private sources = new Map<string, { data: GeoJSON.GeoJSON | undefined; setData(data: GeoJSON.GeoJSON): void }>()
  private layers = new Map<string, LayerSpecification>()

  /** Like the library, which rejects sources and layers until the style is there. */
  private styleLoading = false

  constructor({ style }: { style: StyleSpecification }) {
    Object.defineProperties(this.canvas, { clientWidth: { value: 1000 }, clientHeight: { value: 800 } })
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

  private now = 0

  /** Events are a second apart unless they bring their own time. */
  emit(event: string, lng = 12, lat = 47, original: Partial<MouseEvent> = {}) {
    this.now += 1000
    const originalEvent = { button: 0, detail: 1, timeStamp: this.now, ...original }
    const point = project([lng, lat])
    if (event === 'style.load') this.styleLoading = false
    const mapEvent = { lngLat: unproject(point), point, originalEvent, preventDefault: vi.fn() }
    for (const handler of [...(this.listeners.get(event) ?? [])]) handler(mapEvent)
    return mapEvent
  }

  project = project
  unproject = unproject

  getSource = (id: string) => this.sources.get(id)
  getLayer = (id: string) => this.layers.get(id)
  getStyle = () => ({ layers: [...this.layers.values()] })
  setPaintProperty = (id: string, name: string, value: unknown) => {
    const layer = this.layers.get(id)!
    this.layers.set(id, { ...layer, paint: { ...layer.paint, [name]: value } } as LayerSpecification)
  }
  getCanvas = () => this.canvas
  getCanvasContainer = () => this.canvas
  hasImage = () => false
  addImage = () => {}
  resize = () => {}
  fitBounds = () => {}
  flyTo = vi.fn()
  getCenter = () => ({ lng: 12, lat: 47 })
  getZoom = () => 12
  jumpTo = vi.fn()
  zoomsOnDoubleClick = true
  doubleClickZoom = {
    enable: () => {
      this.zoomsOnDoubleClick = true
    },
    disable: () => {
      this.zoomsOnDoubleClick = false
    },
  }
  private loadStyle(style: StyleSpecification) {
    for (const [id, source] of Object.entries(style.sources)) this.addSource(id, source)
    for (const layer of style.layers) this.addLayer(layer)
    this.styleLoading = true
  }
  /**
   * How the library takes the next style: it builds it anew, applies the differences at once,
   * finds no difference, or fails to fetch it. The last two send no event.
   */
  nextStyle: 'rebuild' | 'differences' | 'no difference' | 'failure' = 'rebuild'
  setStyle = vi.fn((style: StyleSpecification) => {
    if (this.nextStyle === 'failure' || this.nextStyle === 'no difference') return
    this.styleLoading = false
    this.sources.clear()
    this.layers.clear()
    this.loadStyle(style)
    this.emit(this.nextStyle === 'differences' ? 'style.load' : 'styledataloading')
  })
  remove = () => this.listeners.clear()
  removeLayer = (id: string) => this.layers.delete(id)
  removeSource = (id: string) => {
    if ([...this.layers.values()].some(layer => 'source' in layer && layer.source === id)) {
      throw new Error(`Source "${id}" is still used by a layer.`)
    }
    this.sources.delete(id)
  }
  addLayer(layer: LayerSpecification, before?: string) {
    if (this.styleLoading) throw new Error('Style is not done loading.')
    if (this.layers.has(layer.id)) throw new Error(`Layer "${layer.id}" already exists.`)
    const entries = [...this.layers]
    const index = entries.findIndex(([id]) => id === before)
    if (before !== undefined && index < 0) throw new Error(`Layer "${before}" does not exist.`)
    entries.splice(index < 0 ? entries.length : index, 0, [layer.id, layer])
    this.layers = new Map(entries)
  }

  addSource(id: string, source: SourceSpecification | { data: GeoJSON.GeoJSON }) {
    const data = 'data' in source && typeof source.data !== 'string' ? source.data : undefined
    if (this.styleLoading) throw new Error('Style is not done loading.')
    if (this.sources.has(id)) throw new Error(`Source "${id}" already exists.`)
    this.sources.set(id, {
      data,
      setData(next) {
        this.data = next
      },
    })
  }
}

vi.mock('@/lib/maplibre', () => ({
  Point,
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
  createSegment,
  previewLapCourse,
}))
vi.mock('@/hooks/useCapabilities', () => ({ useCapabilities: () => ({}) }))
vi.mock('@/providers/UserProvider', () => ({
  ANONYMOUS_USER_ID: 'anon',
  useCurrentUserId: () => 'anon',
  useUser: () => ({ locale: 'de', units: 'metric' }),
}))
// The track chart requires a canvas renderer; this test asserts the actual map preview instead.
vi.mock('@/hooks/useECharts', () => ({ useECharts: () => null }))
vi.mock('./segment-editor/TrackModeBottomBar', async original => ({
  ...(await original<typeof import('./segment-editor/TrackModeBottomBar')>()),
  TrackModeBottomBar: (props: { onReverse: () => void; onResetAll: () => void; onSave: () => void }) => (
    <>
      <button onClick={props.onReverse}>reverse</button>
      <button onClick={props.onResetAll}>reset all</button>
      <button onClick={props.onSave}>save track</button>
    </>
  ),
}))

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
          <ToastContainer />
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
    queryClient,
    replaceStyle() {
      baseMap.style = { ...mapStyle, name: 'replacement' }
      rerender(editor())
      expect(map.setStyle).toHaveBeenCalledTimes(1)
    },
    changeStyle(nextStyle: StyleSpecification = mapStyle, whileLoading?: () => void) {
      baseMap.style = { ...nextStyle, name: 'replacement' }
      rerender(editor())
      expect(map.getSource('activity-track')).toBeUndefined()
      expect(map.getSource('drawn-line')).toBeUndefined()
      whileLoading?.()
      act(() => void map.emit('style.load'))
    },
  }
}

function mapData(map: TestMap, source: string) {
  return map.getSource(source)?.data
}

function coordinates(data: GeoJSON.GeoJSON | undefined) {
  return data?.type === 'Feature' && data.geometry.type === 'LineString' ? data.geometry.coordinates : []
}

/** The placed points in the order of the line, free of rounding from the conversion to pixels. */
function pointPositions(map: TestMap) {
  const data = mapData(map, 'drawn-points')
  if (data?.type !== 'FeatureCollection') return []
  return data.features.map(({ geometry }) =>
    geometry.type === 'Point' ? geometry.coordinates.map(value => Number(value.toFixed(6))) : [],
  )
}

/** Where the point is that is being dragged. */
function draggedPosition(map: TestMap) {
  const data = mapData(map, 'drawn-change')
  const point = data?.type === 'FeatureCollection' ? data.features.find(f => f.geometry.type === 'Point') : null
  return point ? (point.geometry as GeoJSON.Point).coordinates.map(value => Number(value.toFixed(6))) : null
}

function drawPoints(map: TestMap, ...positions: [number, number][]) {
  for (const [lng, lat] of positions) act(() => void map.emit('click', lng, lat))
}

function startDrag(map: TestMap, from: [number, number], to: [number, number]) {
  const { x, y } = project(to)
  act(() => void map.emit('mousedown', ...from))
  fireEvent.mouseMove(window, { clientX: x, clientY: y, buttons: 1 })
}

/** A short touch. The browser sends a click after it, which not every one counts for a second tap. */
function tap(map: TestMap, at: [number, number], timeStamp: number) {
  act(() => {
    map.emit('touchend', ...at, { timeStamp })
    map.emit('click', ...at, { timeStamp: timeStamp + 1 })
  })
}

/** jsdom has no layout. This one is as wide as a phone, or not. */
function setPhone(phone: boolean) {
  window.matchMedia = vi.fn(
    (query: string) =>
      ({
        matches: phone && query === COMPACT_QUERY,
        addEventListener: vi.fn(),
        removeEventListener: vi.fn(),
      }) as unknown as MediaQueryList,
  )
}

/** Like a browser, which sends a click after the button is released. */
function dragPoint(map: TestMap, from: [number, number], to: [number, number]) {
  startDrag(map, from, to)
  fireEvent.mouseUp(window)
  act(() => void map.emit('click', ...to))
}

/** The coordinates of the last saved segment. */
const savedLine = (): [number, number][] => {
  const { geojson_track } = createSegment.mock.lastCall![0] as { geojson_track: string }
  return JSON.parse(geojson_track).coordinates
}

/** Chooses a place in the search by keyboard, as someone does who then goes on working on the map. */
async function choosePlace(map: TestMap) {
  const found = { name: 'Synthetic Place', type: 'settlement', lat: 47, lng: 12, source: 'local' }
  const search = vi
    .spyOn(auth, 'apiFetch')
    .mockImplementation(async () => new Response(JSON.stringify({ results: [found] })))
  onTestFinished(() => search.mockRestore())
  const input = screen.getByPlaceholderText('Ort suchen...')
  // The test map's canvas is not part of the page by itself. It belongs where the map is, around the search.
  const canvas = map.getCanvas()
  canvas.tabIndex = 0
  input.closest('.top-3')!.parentElement!.append(canvas)
  // The pointer rests above the map.
  vi.spyOn(canvas, 'matches').mockImplementation(selector => selector === ':hover')

  act(() => input.focus())
  fireEvent.change(input, { target: { value: 'Synthetic' } })
  await screen.findByRole('option', { name: 'Synthetic Place' })
  // The field keeps the space bar while someone types.
  expect(fireEvent.keyDown(input, { key: ' ' })).toBe(true)
  fireEvent.keyDown(input, { key: 'ArrowDown' })
  fireEvent.keyDown(input, { key: 'Enter' })
  return canvas
}

const isDrawing = () => screen.queryByRole('button', { name: 'Fertig' }) !== null
const discardDialog = () => screen.queryByRole('dialog', { name: 'Änderungen verwerfen?' })
const pressEscape = () => fireEvent.keyDown(window, { key: 'Escape' })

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

  it('places one checkpoint with a double tap and does not zoom', () => {
    const { map } = openWithDeferredStyle('checkpoint')
    tap(map, [12, 47], 10_000)
    tap(map, [12, 47], 10_200)
    expect(screen.getByText('1 Checkpoint')).toBeVisible()
    expect(map.zoomsOnDoubleClick).toBe(false)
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

  it('keeps the drawn line, its points and the undo history after replacing the style', () => {
    const { map, changeStyle } = openWithDeferredStyle('draw')
    drawPoints(map, [12, 47], [12.01, 47], [12.01, 46.99])
    const line = mapData(map, 'drawn-line')
    const shownPoints = mapData(map, 'drawn-points')
    expect(coordinates(line)).toHaveLength(3)
    vi.spyOn(map, 'getCenter').mockReturnValue({ lng: 11, lat: 48 })
    vi.spyOn(map, 'getZoom').mockReturnValue(10)

    changeStyle()

    expect(maps).toHaveLength(1)
    expect(map.setStyle).toHaveBeenCalledWith({ ...style, name: 'replacement' })
    expect(map.jumpTo).toHaveBeenCalledWith({ center: { lng: 11, lat: 48 }, zoom: 10 })
    expect(mapData(map, 'drawn-line')).toEqual(line)
    expect(mapData(map, 'drawn-points')).toEqual(shownPoints)
    expect(screen.getByRole('button', { name: 'Speichern' })).toBeEnabled()

    // The listeners belong to the map, not to its style: one click, one point.
    act(() => map.emit('click', 12, 46.99))
    expect(screen.getByText(/^4 Punkte/)).toBeVisible()
    dragPoint(map, [12, 47], [12.002, 47.001])
    expect(pointPositions(map)[0]).toEqual([12.002, 47.001])
    for (let i = 0; i < 4; i++) fireEvent.click(screen.getByRole('button', { name: /^Rückgängig/ }))
    expect(pointPositions(map)).toEqual([[12, 47]])
  })

  it('reverses the track, its arrows and the selection, and counts that as a change', () => {
    const onClose = vi.fn()
    const trackPoints = [12, 12.01, 12.02, 12.03].map(lng => ({ lng, lat: 47 }))
    const { map, changeStyle } = openWithDeferredStyle('track', { trackPoints, onClose })
    const lngs = (source: string) => coordinates(mapData(map, source)).map(([lng]) => lng)
    act(() => void map.emit('click', 12.01, 47))
    expect(lngs('segment-preview')).toEqual([12.01, 12.02, 12.03])

    fireEvent.click(screen.getByRole('button', { name: 'reverse' }))
    expect(lngs('activity-track')).toEqual([12.03, 12.02, 12.01, 12])
    expect(lngs('segment-preview')).toEqual([12.03, 12.02, 12.01])
    changeStyle()
    expect(lngs('activity-track')).toEqual([12.03, 12.02, 12.01, 12])
    expect(map.getStyle().layers.map(layer => layer.id)).toEqual([
      'activity-track-line',
      'segment-preview-line-casing',
      'segment-preview-line',
    ])

    fireEvent.click(screen.getByRole('button', { name: 'reset all' }))
    expect(lngs('activity-track')).toEqual([12, 12.01, 12.02, 12.03])
    expect(lngs('segment-preview')).toEqual([])

    // The whole track in the other direction is a change too.
    fireEvent.click(screen.getByRole('button', { name: 'reverse' }))
    pressEscape()
    expect(discardDialog()).toBeVisible()
    pressEscape()
    fireEvent.click(screen.getByRole('button', { name: 'reset all' }))
    pressEscape()
    expect(onClose).toHaveBeenCalledTimes(1)
  })

  it('saves the selected section in the direction shown', async () => {
    createSegment.mockClear()
    const onSuccess = vi.fn()
    const trackPoints = [12, 12.01, 12.02, 12.03].map(lng => ({ lng, lat: 47 }))
    const { map } = openWithDeferredStyle('track', { trackPoints, onSuccess })
    act(() => void map.emit('click', 12.01, 47))
    fireEvent.click(screen.getByRole('button', { name: 'reverse' }))
    fireEvent.change(screen.getByPlaceholderText('Segmentname'), { target: { value: 'Test line' } })
    fireEvent.click(screen.getByRole('button', { name: 'save track' }))

    await waitFor(() => expect(onSuccess).toHaveBeenCalled())
    expect(savedLine().map(([lng]) => lng)).toEqual([12.03, 12.02, 12.01])
  })

  it('shows the selected section below the direction arrows', () => {
    const { map } = openWithDeferredStyle('track')
    // The arrows arrive once their image is loaded.
    map.addLayer({ id: 'activity-track-arrows', type: 'symbol', source: 'activity-track' })
    act(() => void map.emit('click', 12.01, 47))
    expect(map.getStyle().layers.map(layer => layer.id)).toEqual([
      'activity-track-line',
      'segment-preview-line-casing',
      'segment-preview-line',
      'activity-track-arrows',
    ])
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

  it.each(['track', 'draw', 'lap', 'checkpoint'] as const)('starts a new %s segment as private', mode => {
    openWithDeferredStyle(mode)
    expect(screen.getByRole('option', { name: 'Privat', selected: true })).toBeInTheDocument()
  })

  it('asks before saving a course in a privacy zone and repeats the request confirmed', async () => {
    const question = new ApiError(409, '', { title: 'Privacy Confirmation Required' })
    createCheckpointCourse.mockRejectedValueOnce(question).mockRejectedValueOnce(question)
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

    // Escape closes the question and nothing else.
    expect(await screen.findByRole('dialog', { name: 'In einer privaten Zone' })).toBeInTheDocument()
    pressEscape()
    expect(screen.queryByRole('dialog')).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'Speichern' }))

    const confirmation = await screen.findByRole('dialog', { name: 'In einer privaten Zone' })
    expect(onSuccess).not.toHaveBeenCalled()
    expect(createCheckpointCourse).toHaveBeenLastCalledWith(
      expect.objectContaining({ visibility: 'public', privacy_zone_confirmed: undefined }),
    )
    fireEvent.click(within(confirmation).getByRole('button', { name: 'Trotzdem freigeben' }))
    await waitFor(() => expect(onSuccess).toHaveBeenCalledWith(expect.objectContaining({ id: 'course-test' })))
    expect(createCheckpointCourse).toHaveBeenLastCalledWith(
      expect.objectContaining({
        name: 'Test course',
        visibility: 'public',
        source_activity_id: 'activity-test',
        privacy_zone_confirmed: true,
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

describe('Creating a lap course', () => {
  const lapLine: [number, number][] = [
    [12, 47],
    [12.01, 47],
    [12, 47],
  ]
  const lap = (startedAt: string, elapsed: number) => ({
    started_at: startedAt,
    elapsed_time_s: elapsed,
    distance_m: 1700,
    coordinates: lapLine,
  })
  const twoLaps: LapPreview = {
    track_geojson: '{"type":"LineString","coordinates":[[12,47],[12.01,47],[12,47]]}',
    length_m: 1520,
    laps: [lap('2026-05-20T12:00:00Z', 200), lap('2026-05-20T12:03:20Z', 190)],
  }
  const openLaps = (options: Partial<SegmentEditorModalProps> = {}) =>
    openWithDeferredStyle('lap', { sourceActivityId: 'activity-test', ...options })
  const lapFeatures = (map: TestMap) => {
    const data = mapData(map, 'editor:laps')
    return data?.type === 'FeatureCollection' ? data.features : []
  }
  const finishes = (map: TestMap) => {
    const data = mapData(map, 'editor:lap-finish')
    return data?.type === 'FeatureCollection' ? data.features : []
  }
  const save = () => screen.getByRole('button', { name: 'Speichern' })

  beforeEach(() => {
    maps.length = 0
    baseMap.style = null
    createSegment.mockClear()
    previewLapCourse.mockReset().mockResolvedValue(twoLaps)
  })
  afterEach(() => vi.unstubAllGlobals())

  it('shows the track before a finish is chosen', () => {
    const { map } = openLaps()
    expect(coordinates(mapData(map, 'activity-track'))).toEqual(lapLine)
    expect(screen.getByText(/Klicke auf deiner Spur/)).toBeInTheDocument()
    expect(screen.getByText(/Tippe auf deiner Spur/)).toBeInTheDocument()
    expect(save()).toBeDisabled()
    expect(previewLapCourse).not.toHaveBeenCalled()
  })

  it('shows the laps of the clicked finish with their times and saves the line of the preview', async () => {
    const { map } = openLaps()
    act(() => void map.emit('click', 12.0099, 47.0001))

    expect(await screen.findByText('2 Runden erkannt')).toBeVisible()
    // The finish is the closest point of the track, not the click.
    expect(previewLapCourse.mock.lastCall![0]).toMatchObject({ activity_id: 'activity-test', lat: 47, lng: 12.01 })
    expect(finishes(map)).toMatchObject([{ properties: { label: 'Z' }, geometry: { type: 'Point' } }])
    expect(screen.getAllByRole('listitem').map(item => item.textContent)).toEqual(['Runde 13:20', 'Runde 23:10'])
    expect(lapFeatures(map)).toHaveLength(2)
    expect(lapFeatures(map)[0].properties!.color).not.toBe(lapFeatures(map)[1].properties!.color)

    fireEvent.change(screen.getByRole('textbox', { name: /Name/ }), { target: { value: 'Testrunde' } })
    fireEvent.click(save())
    await waitFor(() => expect(createSegment).toHaveBeenCalled())
    expect(createSegment.mock.lastCall![0]).toMatchObject({
      segment_type: 'lap',
      bidirectional: false,
      geojson_track: twoLaps.track_geojson,
      source_activity_id: 'activity-test',
    })
  })

  it('ignores a click far from the track', () => {
    const { map } = openLaps()
    act(() => void map.emit('click', 12.005, 47.01))
    expect(previewLapCourse).not.toHaveBeenCalled()
    expect(finishes(map)).toEqual([])
  })

  it.each([
    ['no_second_pass', /kein zweites Mal/],
    ['not_closed', /zu weit auseinander/],
    ['too_short', /kürzer als 150 m/],
    ['sport_not_selected', /Sportart dieser Aktivität/],
    ['sport_unsupported', /keine Rundkurse/],
  ] as const)('says why a finish gives no laps: %s', async (reason, text) => {
    previewLapCourse.mockResolvedValue({ laps: [], reason })
    const { map } = openLaps()
    act(() => void map.emit('click'))
    expect(await screen.findByText(text)).toBeVisible()
    expect(finishes(map)).toHaveLength(1)
    expect(save()).toBeDisabled()
  })

  it('offers to try again when the laps could not be loaded', async () => {
    previewLapCourse.mockRejectedValueOnce(new Error('offline'))
    const { map } = openLaps()
    act(() => void map.emit('click'))
    expect(await screen.findByText('Die Runden konnten nicht geladen werden.')).toBeVisible()
    expect(save()).toBeDisabled()

    fireEvent.click(screen.getByRole('button', { name: 'Erneut versuchen' }))
    expect(await screen.findByText('2 Runden erkannt')).toBeVisible()
    expect(save()).toBeEnabled()
  })

  it('drops the laps of the old finish while it looks for those of a new one', async () => {
    const { map } = openLaps()
    act(() => void map.emit('click'))
    await screen.findByText('2 Runden erkannt')

    previewLapCourse.mockReturnValue(new Promise(() => {}))
    act(() => void map.emit('click', 12.01, 47))
    expect(await screen.findByText('Runden werden gesucht …')).toBeVisible()
    expect(lapFeatures(map)).toEqual([])
    expect(save()).toBeDisabled()
  })

  it('looks for the laps again when the sports change', async () => {
    const { map } = openLaps()
    act(() => void map.emit('click'))
    await screen.findByText('2 Runden erkannt')
    const before = previewLapCourse.mock.lastCall![0]

    fireEvent.click(screen.getByRole('checkbox', { name: /^Rad/ }))
    await waitFor(() => expect(previewLapCourse).toHaveBeenCalledTimes(2))
    const after = previewLapCourse.mock.lastCall![0]
    expect(after.allowed_predicates).not.toEqual(before.allowed_predicates)
    expect(after).toMatchObject({ lat: before.lat, lng: before.lng })
  })

  it('keeps finish, laps and track when the style changes, until the finish is removed', async () => {
    const { map, changeStyle } = openLaps()
    act(() => void map.emit('click'))
    await screen.findByText('2 Runden erkannt')

    changeStyle()
    expect(coordinates(mapData(map, 'activity-track'))).toEqual(lapLine)
    expect(finishes(map)).toHaveLength(1)
    expect(lapFeatures(map)).toHaveLength(2)
    fireEvent.click(screen.getByRole('button', { name: 'Ziel entfernen' }))
    expect(finishes(map)).toEqual([])
    expect(lapFeatures(map)).toEqual([])
    expect(screen.getByText(/Klicke auf deiner Spur/)).toBeInTheDocument()
  })

  it('shows the laps below the direction arrows and the finish above them', () => {
    const images: { onload?: () => void }[] = []
    vi.stubGlobal(
      'Image',
      class {
        onload?: () => void
        constructor() {
          images.push(this)
        }
      },
    )
    const { map } = openLaps()
    // The arrows arrive once their image is loaded.
    act(() => images[0].onload!())
    expect(map.getStyle().layers.map(layer => layer.id)).toEqual([
      'activity-track-line',
      'editor:laps-casing',
      'editor:laps',
      'activity-track-arrows',
      'editor:lap-finish',
      'editor:lap-finish-label',
    ])
  })

  it('waits with a new finish until a changed map style is there', () => {
    const { map, changeStyle } = openLaps()
    changeStyle(style, () => act(() => void map.emit('click')))
    expect(finishes(map)).toHaveLength(1)
  })

  it.each(['differences', 'no difference', 'failure'] as const)('draws after a style change: %s', outcome => {
    const { map, replaceStyle } = openLaps()
    map.nextStyle = outcome
    replaceStyle()
    act(() => void map.emit('click'))
    expect(finishes(map)).toHaveLength(1)
  })

  it('moves the finish to the start of the line that will be saved', async () => {
    previewLapCourse.mockResolvedValue({
      ...twoLaps,
      track_geojson: '{"type":"LineString","coordinates":[[12.0001,47.0001],[12.01,47],[12.0001,47.0001]]}',
    })
    const { map } = openLaps()
    act(() => void map.emit('click'))
    expect(finishes(map)).toMatchObject([{ geometry: { coordinates: [12, 47] } }])
    await screen.findByText('2 Runden erkannt')
    expect(screen.getByText(/^Rundkurs: 1,5/)).toBeInTheDocument()
    expect(finishes(map)).toMatchObject([{ geometry: { coordinates: [12.0001, 47.0001] } }])
    expect(previewLapCourse).toHaveBeenCalledTimes(1)
  })

  it('asks before closing once a finish is chosen', async () => {
    const onClose = vi.fn()
    const { map } = openLaps({ onClose })
    act(() => void map.emit('click'))
    await screen.findByText('2 Runden erkannt')
    pressEscape()
    expect(discardDialog()).toBeVisible()
    expect(onClose).not.toHaveBeenCalled()
  })

  it('offers no other type and no direction', () => {
    openLaps()
    expect(screen.getAllByRole('radio').map(type => type.textContent)).toEqual(['Rundkurs'])
    expect(screen.queryByText('In beide Richtungen matchen')).toBeNull()
  })

  it('does not offer lap courses for a section of the track', () => {
    openWithDeferredStyle('track')
    expect(screen.queryByRole('radio', { name: 'Rundkurs' })).toBeNull()
    expect(screen.getByRole('radio', { name: 'Trail' })).toBeInTheDocument()
  })
})

describe('Drawing a segment', () => {
  beforeEach(() => {
    maps.length = 0
    createSegment.mockClear()
    baseMap.style = null
  })

  const save = () => screen.getByRole('button', { name: 'Speichern' })
  const button = (name: string | RegExp) => screen.getByRole('button', { name })

  it('adds one point per click while drawing, also on a point and on the line itself', () => {
    const { map } = openWithDeferredStyle('draw')
    expect(screen.getByText(/^0 Punkte · 0/)).toBeVisible()
    drawPoints(map, [12, 47], [12.01, 47], [12.005, 47], [12, 47])

    expect(pointPositions(map)).toEqual([
      [12, 47],
      [12.01, 47],
      [12.005, 47],
      [12, 47],
    ])
    expect(screen.getByText(/^4 Punkte/)).toBeVisible()
  })

  it('ends drawing with a double click that places only one point', () => {
    const { map } = openWithDeferredStyle('draw')
    drawPoints(map, [12, 47], [12.01, 47])
    act(() => void map.emit('click', 12.01, 47, { button: 0, detail: 2, timeStamp: 0 }))
    let event: MapEvent | undefined
    act(() => {
      event = map.emit('dblclick', 12.01, 47)
    })

    expect(event?.preventDefault).toHaveBeenCalled()
    expect(screen.getByText(/^2 Punkte/)).toBeVisible()
    expect(isDrawing()).toBe(false)
    // Now the map can be clicked without adding to the line.
    act(() => void map.emit('click', 12.02, 46.98))
    expect(screen.getByText(/^2 Punkte/)).toBeVisible()
    // On empty ground a double click zooms again.
    act(() => {
      event = map.emit('dblclick', 12.02, 46.98)
    })
    expect(event?.preventDefault).not.toHaveBeenCalled()
  })

  it('inserts a point where the finished line is clicked and continues at its end', () => {
    const { map } = openWithDeferredStyle('draw')
    drawPoints(map, [12, 47], [12.01, 47])
    fireEvent.click(button('Fertig'))

    act(() => void map.emit('mousemove', 12.004, 47.0002))
    expect(mapData(map, 'drawn-next')).toMatchObject({ geometry: { type: 'Point' } })
    act(() => void map.emit('click', 12.004, 47.0002))
    expect(pointPositions(map)).toEqual([
      [12, 47],
      [12.004, 47],
      [12.01, 47],
    ])

    fireEvent.click(button('Weiterzeichnen'))
    act(() => void map.emit('click', 12.02, 47))
    expect(pointPositions(map).at(-1)).toEqual([12.02, 47])
  })

  it('keeps the drawn part when another point follows', () => {
    const { map } = openWithDeferredStyle('draw')
    drawPoints(map, [12, 47], [12.01, 47], [12.01, 46.99])
    const drawn = coordinates(mapData(map, 'drawn-line'))
    expect(drawn).toEqual(pointPositions(map).map(([lng, lat]) => [expect.closeTo(lng, 6), expect.closeTo(lat, 6)]))
    drawPoints(map, [12.02, 47.01])
    expect(coordinates(mapData(map, 'drawn-line')).slice(0, 3)).toEqual(drawn)
  })

  it('deletes the selected point and takes that back', () => {
    const { map } = openWithDeferredStyle('draw')
    drawPoints(map, [12, 47], [12.01, 47], [12.01, 46.99])
    const drawn = coordinates(mapData(map, 'drawn-line'))
    fireEvent.click(button('Fertig'))
    act(() => void map.emit('click', 12.01, 47))
    fireEvent.click(button('Punkt löschen'))
    expect(pointPositions(map)).toHaveLength(2)
    fireEvent.click(button('Rückgängig: Punkt gelöscht'))
    expect(coordinates(mapData(map, 'drawn-line'))).toEqual(drawn)
  })

  it('treats a press that hardly moves as a click', () => {
    const { map } = openWithDeferredStyle('draw')
    drawPoints(map, [12, 47], [12.01, 47])
    startDrag(map, [12, 47], [12.0004, 47])
    fireEvent.mouseUp(window)
    act(() => void map.emit('click', 12, 47))
    expect(pointPositions(map)).toHaveLength(3)
  })

  it('drags the point placed later when two lie on top of each other, also after reversing', () => {
    const { map } = openWithDeferredStyle('draw')
    drawPoints(map, [12, 47], [12.01, 47], [12, 47])
    fireEvent.click(button('Umkehren'))
    dragPoint(map, [12, 47], [12, 46.99])
    // The last placed point is the first one of the reversed line.
    expect(pointPositions(map)).toEqual([
      [12, 46.99],
      [12.01, 47],
      [12, 47],
    ])
  })

  it('does one thing per Escape: drag, drawing, selection, then the question', () => {
    const onClose = vi.fn()
    const { map } = openWithDeferredStyle('draw', { onClose })
    drawPoints(map, [12, 47], [12.01, 47])

    startDrag(map, [12.01, 47], [12.02, 46.98])
    expect(draggedPosition(map)).toEqual([12.02, 46.98])
    pressEscape()
    expect(pointPositions(map)[1]).toEqual([12.01, 47])
    expect(isDrawing()).toBe(true)
    expect(button(/^Rückgängig/)).toHaveAccessibleName('Rückgängig: Punkt gesetzt')
    // The button is still down; neither its movement nor its release count.
    fireEvent.mouseMove(window, { clientX: 300, clientY: 300, buttons: 1 })
    fireEvent.mouseUp(window)
    act(() => void map.emit('click', 12.02, 46.98))
    expect(pointPositions(map)).toHaveLength(2)

    pressEscape()
    expect(isDrawing()).toBe(false)
    expect(button('Punkt löschen')).toBeEnabled()
    pressEscape()
    expect(button('Punkt löschen')).toBeDisabled()
    expect(discardDialog()).toBeNull()
    pressEscape()
    expect(discardDialog()).toBeVisible()
    pressEscape()
    expect(discardDialog()).toBeNull()
    expect(pointPositions(map)).toHaveLength(2)
    expect(onClose).not.toHaveBeenCalled()
  })

  it('leaves Escape, Enter and undo to a text field', () => {
    const onClose = vi.fn()
    const { map } = openWithDeferredStyle('draw', { onClose })
    drawPoints(map, [12, 47], [12.01, 47])
    const name = screen.getByPlaceholderText('Segmentname')
    name.focus()
    for (const init of [{ key: 'Escape' }, { key: 'Enter' }, { key: 'z', ctrlKey: true }, { key: 'ArrowLeft' }]) {
      fireEvent.keyDown(name, init)
    }
    expect(isDrawing()).toBe(true)
    expect(pointPositions(map)).toEqual([
      [12, 47],
      [12.01, 47],
    ])
    expect(discardDialog()).toBeNull()
    expect(onClose).not.toHaveBeenCalled()
  })

  it('ends drawing with Enter, moves the selected point with arrow keys and undoes with the keyboard', () => {
    const { map } = openWithDeferredStyle('draw')
    drawPoints(map, [12, 47], [12.01, 47])
    fireEvent.keyDown(document.body, { key: 'Enter' })
    expect(isDrawing()).toBe(false)

    for (let i = 0; i < 5; i++) fireEvent.keyDown(document.body, { key: 'ArrowDown' })
    fireEvent.keyDown(document.body, { key: 'ArrowRight', shiftKey: true })
    expect(pointPositions(map)[1]).toEqual([12.011, 46.9995])

    fireEvent.keyDown(document.body, { key: 'z', ctrlKey: true })
    expect(pointPositions(map)[1]).toEqual([12.01, 47])
    fireEvent.keyDown(document.body, { key: 'z', ctrlKey: true, shiftKey: true })
    expect(pointPositions(map)[1]).toEqual([12.011, 46.9995])
  })

  it('asks before closing when all points were deleted or only the name changed', () => {
    const { map } = openWithDeferredStyle('draw')
    drawPoints(map, [12, 47])
    fireEvent.click(button('Alle löschen'))
    expect(screen.getByText(/^0 Punkte/)).toBeVisible()
    pressEscape()
    expect(discardDialog()).toBeVisible()
    fireEvent.click(within(discardDialog()!).getByRole('button', { name: 'Abbrechen' }))

    // Back at the empty line nothing is left to lose.
    fireEvent.click(button(/^Rückgängig/))
    fireEvent.click(button(/^Rückgängig/))
    fireEvent.change(screen.getByPlaceholderText('Segmentname'), { target: { value: 'Test line' } })
    pressEscape()
    expect(discardDialog()).toBeVisible()
  })

  it('closes without a question once every step is undone', () => {
    const onClose = vi.fn()
    const { map } = openWithDeferredStyle('draw', { onClose })
    drawPoints(map, [12, 47])
    fireEvent.click(button(/^Rückgängig/))
    pressEscape()
    expect(onClose).toHaveBeenCalledTimes(1)
  })

  it('refuses the 2001st point and says so', () => {
    const { map } = openWithDeferredStyle('draw')
    act(() => {
      for (let i = 0; i < 2000; i++) map.emit('click', 12 + i / 1000, 47)
    })
    expect(screen.getByText('Mehr als 2000 Punkte sind nicht möglich.')).toBeVisible()
    act(() => void map.emit('click', 13, 48))
    expect(screen.getByText(/^2000 Punkte/)).toBeVisible()
  })

  it('saves the drawn line with closely spaced points, because rides are compared only at its points', async () => {
    const onSuccess = vi.fn()
    const { map } = openWithDeferredStyle('draw', { onSuccess })
    drawPoints(map, [12, 47])
    expect(save()).toBeDisabled()
    drawPoints(map, [12.01, 47], [12.01, 46.99])
    fireEvent.change(screen.getByPlaceholderText('Segmentname'), { target: { value: 'Test line' } })
    fireEvent.click(save())

    await waitFor(() => expect(onSuccess).toHaveBeenCalled())
    const drawn = coordinates(mapData(map, 'drawn-line'))
    expect(drawn).toHaveLength(3)
    const saved = savedLine()
    const corner = saved.findIndex(([lng, lat]) => lng === drawn[1][0] && lat === drawn[1][1])
    expect([saved[0], saved[corner], saved.at(-1)]).toEqual(drawn)
    expect(saved.slice(0, corner).every(([, lat]) => Math.abs(lat - 47) < 1e-9)).toBe(true)
    expect(saved.slice(corner).every(([lng]) => Math.abs(lng - 12.01) < 1e-9)).toBe(true)
    // 760 m to the east and 1,110 m to the south
    expect(saved.length).toBeGreaterThan((760 + 1110) / 5)
  })

  it('asks for map data along the whole line, not only at the placed points', async () => {
    const request = vi.spyOn(client, 'apiClient').mockResolvedValue({ coverage_pct: 0, reason: 'low_coverage' })
    onTestFinished(() => request.mockRestore())
    const { map } = openWithDeferredStyle('draw')
    drawPoints(map, [12, 47], [12.01, 47])
    fireEvent.click(button(/OSM-Vorschlag/))
    await waitFor(() => expect(request).toHaveBeenCalledWith('/segments/enrichment-suggest', expect.anything()))
    const [, options] = request.mock.calls.find(([path]) => path === '/segments/enrichment-suggest')!
    const { coordinates } = options!.body as { coordinates: [number, number][] }
    expect(coordinates.length).toBeGreaterThan(150)
    expect(coordinates.every(([, lat]) => Math.abs(lat - 47) < 1e-9)).toBe(true)
  })

  it('draws again when undo empties the finished line', () => {
    const { map } = openWithDeferredStyle('draw')
    drawPoints(map, [12, 47], [12.01, 47])
    fireEvent.click(button('Fertig'))
    fireEvent.click(button(/^Rückgängig/))
    fireEvent.click(button(/^Rückgängig/))
    expect(isDrawing()).toBe(true)
    drawPoints(map, [12.02, 47], [12.03, 47])
    expect(pointPositions(map)).toHaveLength(2)
  })

  it('undoes a reversal and an inserted point', () => {
    const { map } = openWithDeferredStyle('draw')
    drawPoints(map, [12, 47], [12.01, 47])
    fireEvent.click(button('Fertig'))
    act(() => void map.emit('click', 12.004, 47))
    fireEvent.click(button('Umkehren'))
    expect(pointPositions(map)[0]).toEqual([12.01, 47])
    fireEvent.click(button('Rückgängig: Richtung umgekehrt'))
    expect(pointPositions(map)).toEqual([
      [12, 47],
      [12.004, 47],
      [12.01, 47],
    ])
    fireEvent.click(button('Rückgängig: Punkt eingefügt'))
    expect(pointPositions(map)).toEqual([
      [12, 47],
      [12.01, 47],
    ])
  })

  it('takes only the drag back when undo is pressed during it', () => {
    const { map } = openWithDeferredStyle('draw')
    drawPoints(map, [12, 47], [12.01, 47])
    startDrag(map, [12.01, 47], [12.02, 46.98])
    fireEvent.keyDown(document.body, { key: 'z', ctrlKey: true })
    expect(draggedPosition(map)).toBeNull()
    fireEvent.mouseMove(window, { clientX: 300, clientY: 300, buttons: 1 })
    expect(draggedPosition(map)).toBeNull()
    fireEvent.mouseUp(window)
    expect(pointPositions(map)).toEqual([
      [12, 47],
      [12.01, 47],
    ])
  })

  it('changes only the point and the lines beside it while it is being dragged', () => {
    const { map } = openWithDeferredStyle('draw')
    drawPoints(map, [12, 47], [12.01, 47], [12.02, 47], [12.03, 47], [12.04, 47])
    startDrag(map, [12.02, 47], [12.02, 46.98])
    const beside = () => {
      const data = mapData(map, 'drawn-change')
      const line = data?.type === 'FeatureCollection' && data.features.find(f => f.geometry.type === 'LineString')
      return line ? (line.geometry as GeoJSON.LineString).coordinates.map(at => at.map(v => Number(v.toFixed(6)))) : []
    }
    expect(beside()).toEqual([
      [12.01, 47],
      [12.02, 46.98],
      [12.03, 47],
    ])
    const rest = mapData(map, 'drawn-line')
    const points = mapData(map, 'drawn-points')
    expect(rest).toMatchObject({
      features: [{ geometry: { type: 'LineString' } }, { geometry: { type: 'LineString' } }],
    })
    expect(pointPositions(map)).toHaveLength(4)

    const { x, y } = project([12.025, 46.97])
    fireEvent.mouseMove(window, { clientX: x, clientY: y, buttons: 1 })
    expect(beside()[1]).toEqual([12.025, 46.97])
    expect(mapData(map, 'drawn-line')).toBe(rest)
    expect(mapData(map, 'drawn-points')).toBe(points)

    fireEvent.mouseUp(window)
    expect(draggedPosition(map)).toBeNull()
    expect(pointPositions(map)[2]).toEqual([12.025, 46.97])
    expect(coordinates(mapData(map, 'drawn-line'))).toHaveLength(5)
  })

  it('leaves the controls beside the map alone while a point is being dragged', () => {
    const { map } = openWithDeferredStyle('draw')
    drawPoints(map, [12, 47], [12.01, 47])
    startDrag(map, [12.01, 47], [12.02, 46.98])
    fireEvent.click(button('Umkehren'))
    fireEvent.mouseUp(window)
    expect(pointPositions(map)).toEqual([
      [12, 47],
      [12.02, 46.98],
    ])
    fireEvent.click(button('Umkehren'))
    expect(pointPositions(map)[0]).toEqual([12.02, 46.98])
  })

  it('does one thing while Escape is held down', () => {
    const onClose = vi.fn()
    const { map } = openWithDeferredStyle('draw', { onClose })
    drawPoints(map, [12, 47], [12.01, 47])
    startDrag(map, [12.01, 47], [12.02, 46.98])
    pressEscape()
    for (let i = 0; i < 4; i++) fireEvent.keyDown(window, { key: 'Escape', repeat: true })
    expect(isDrawing()).toBe(true)
    expect(discardDialog()).toBeNull()
  })

  it('keeps the arrow keys away from a point that is being dragged', () => {
    const { map } = openWithDeferredStyle('draw')
    drawPoints(map, [12, 47], [12.01, 47])
    startDrag(map, [12.01, 47], [12.02, 46.98])
    // The map must not get the key either, or it would move below the point.
    expect(fireEvent.keyDown(document.body, { key: 'ArrowDown' })).toBe(false)
    expect(draggedPosition(map)).toEqual([12.02, 46.98])
    fireEvent.mouseUp(window)
    expect(pointPositions(map)[1]).toEqual([12.02, 46.98])
  })

  it('finds, drags and previews points after the map has passed the 180th meridian', () => {
    const { map } = openWithDeferredStyle('draw')
    drawPoints(map, [179.95, 47], [-179.9, 47])
    act(() => void map.emit('mousemove', -179.85, 47))
    expect(coordinates(mapData(map, 'drawn-next'))).toEqual([
      [expect.closeTo(-179.9, 6), 47],
      [expect.closeTo(-179.85, 6), 47],
    ])

    dragPoint(map, [-179.9, 47], [-179.9, 46.9])
    expect(pointPositions(map)).toEqual([
      [179.95, 47],
      [180.1, 46.9],
    ])
    dragPoint(map, [179.95, 47], [179.95, 46.9])
    fireEvent.click(button('Fertig'))
    act(() => void map.emit('click', -179.98, 46.9))
    expect(pointPositions(map).map(([lng]) => lng)).toEqual([179.95, 180.02, 180.1])
  })

  it('marks start and finish of the line, but not a single point as its finish', () => {
    const { map } = openWithDeferredStyle('draw')
    const ends = () => {
      const data = mapData(map, 'drawn-points')
      return data?.type === 'FeatureCollection' ? data.features.map(f => [f.properties?.end, f.properties?.finish]) : []
    }
    drawPoints(map, [12, 47])
    expect(ends()).toEqual([['S', false]])
    drawPoints(map, [12.01, 47], [12.02, 47])
    expect(ends()).toEqual([
      ['S', false],
      ['', false],
      ['Z', true],
    ])
  })

  it('continues to edit a finished line when its deletion is undone', () => {
    const { map } = openWithDeferredStyle('draw')
    drawPoints(map, [12, 47], [12.01, 47])
    fireEvent.click(button('Fertig'))
    fireEvent.click(button('Alle löschen'))
    expect(isDrawing()).toBe(true)
    fireEvent.click(button(/^Rückgängig/))
    expect(isDrawing()).toBe(false)
  })

  it('does not start drawing again with the second click on Done', () => {
    const { map } = openWithDeferredStyle('draw')
    drawPoints(map, [12, 47], [12.01, 47])
    fireEvent.click(button('Fertig'), { detail: 1 })
    fireEvent.click(button('Weiterzeichnen'), { detail: 2 })
    expect(isDrawing()).toBe(false)
  })

  it('leaves the arrow keys to the form beside the map', () => {
    const { map } = openWithDeferredStyle('draw')
    drawPoints(map, [12, 47], [12.01, 47])
    fireEvent.keyDown(screen.getByRole('radio', { name: 'Trail' }), { key: 'ArrowDown' })
    expect(pointPositions(map)[1]).toEqual([12.01, 47])
    fireEvent.keyDown(button('Fertig'), { key: 'ArrowDown' })
    expect(pointPositions(map)[1]).toEqual([12.01, 46.9999])
  })

  it('previews the next point only while there is room for one', () => {
    const { map } = openWithDeferredStyle('draw')
    drawPoints(map, [12, 47])
    act(() => void map.emit('mousemove', 12.01, 47))
    expect(coordinates(mapData(map, 'drawn-next'))).toHaveLength(2)
    act(() => {
      for (let i = 1; i < 2000; i++) map.emit('click', 12 + i / 1000, 47)
    })
    act(() => void map.emit('mousemove', 13, 47))
    expect(mapData(map, 'drawn-next')).toMatchObject({ features: [] })
  })

  it('keeps the focus inside while some buttons are disabled', () => {
    openWithDeferredStyle('draw')
    const first = screen.getByRole('button', { name: 'Schließen' }).parentElement?.querySelector('button')
    first?.focus()
    fireEvent.keyDown(first!, { key: 'Tab', shiftKey: true })
    expect(document.activeElement).not.toBe(first)
    expect(document.activeElement).toBeEnabled()
    fireEvent.keyDown(document.activeElement!, { key: 'Tab' })
    expect(document.activeElement).toBe(first)
  })

  testHeatmapLoads(() => {
    const { map, queryClient } = openWithDeferredStyle('draw')
    const addSource = vi.spyOn(map, 'addSource')
    fireEvent.click(button('Heatmap'))
    return { client: queryClient, userId: 'test-user', sourceCalls: addSource.mock.calls }
  })

  it('shows the heatmap below the line, whichever comes first', () => {
    const { map, changeStyle, queryClient } = openWithDeferredStyle('draw')
    queryClient.setQueryData(['heatmap-settings'], { teleport_filter_map: false })
    const order = () => map.getStyle().layers.map(layer => layer.id.replace(/-.*/, ''))
    const heatmapFirst = [...Array(5).fill('heatmap'), ...Array(13).fill('drawn')]
    fireEvent.click(button('Heatmap'))
    expect(order()).toEqual(heatmapFirst)
    drawPoints(map, [12, 47], [12.01, 47])
    changeStyle()
    expect(order()).toEqual(heatmapFirst)
  })

  it('offers the heatmap color while the heatmap is on, and keeps it for all maps', async () => {
    onTestFinished(() => localStorage.removeItem('skadia-sport-colors'))
    localStorage.setItem('skadia-sport-colors', JSON.stringify({ mode: 'per-type', heatmapColor: '#123456' }))
    const onClose = vi.fn()
    const { map, queryClient } = openWithDeferredStyle('draw', { onClose })
    queryClient.setQueryData(['heatmap-settings'], { teleport_filter_map: false })
    const swatch = () => screen.queryByRole('button', { name: /Heatmap-Farbe/ })
    const linePaint = () => map.getLayer('heatmap-base')?.paint
    expect(swatch()).toBeNull()

    fireEvent.click(button('Heatmap'))
    expect(swatch()).toHaveAccessibleName('Heatmap-Farbe: #123456')
    expect(linePaint()).toHaveProperty('line-color', '#123456')

    fireEvent.click(swatch()!)
    fireEvent.change(screen.getByPlaceholderText('#RRGGBB'), { target: { value: '#00AA88' } })
    expect(linePaint()).toHaveProperty('line-color', '#00AA88')
    expect(JSON.parse(localStorage.getItem('skadia-sport-colors')!)).toEqual({
      mode: 'per-type',
      heatmapColor: '#00AA88',
    })

    fireEvent.keyDown(screen.getByPlaceholderText('#RRGGBB'), { key: 'Escape' })
    expect(screen.queryByPlaceholderText('#RRGGBB')).toBeNull()
    expect(onClose).not.toHaveBeenCalled()

    fireEvent.click(button('Heatmap'))
    expect(swatch()).toBeNull()
  })

  it('neither zooms nor ends with a double tap while drawing', () => {
    const { map } = openWithDeferredStyle('draw')
    tap(map, [12, 47], 10_000)
    tap(map, [12.01, 47], 11_000)
    tap(map, [12.01, 47.0005], 11_200)
    act(() => void map.emit('dblclick', 12.01, 47, { timeStamp: 11_201 }))
    expect(map.zoomsOnDoubleClick).toBe(false)
    expect(isDrawing()).toBe(true)
    expect(pointPositions(map)).toHaveLength(2)

    fireEvent.click(screen.getByRole('button', { name: 'Fertig' }))
    expect(map.zoomsOnDoubleClick).toBe(true)
  })

  it('takes a finger near the finished line as meant for the line, a mouse only on it', () => {
    const { map } = openWithDeferredStyle('draw')
    drawPoints(map, [12, 47], [12.02, 47])
    fireEvent.click(screen.getByRole('button', { name: 'Fertig' }))
    // 18 pixels below the middle of the line.
    drawPoints(map, [12.01, 46.9982])
    expect(pointPositions(map)).toHaveLength(2)
    tap(map, [12.01, 46.9982], 10_000)
    expect(pointPositions(map)).toEqual([
      [12, 47],
      [12.01, 47],
      [12.02, 47],
    ])
  })
})

describe('Drawing freehand', () => {
  beforeEach(() => {
    maps.length = 0
    createSegment.mockClear()
    baseMap.style = null
  })
  type LngLat = [lng: number, lat: number]
  const button = (name: string | RegExp) => screen.getByRole('button', { name })
  const count = () => Number(/^(\d+) Punkt/.exec(screen.getByText(/^\d+ Punkte? ·/).textContent)![1])
  const undoStep = () => button(/^Rückgängig/).getAttribute('aria-label') ?? button(/^Rückgängig/).title
  const strokeShown = (map: TestMap) => coordinates(mapData(map, 'drawn-change'))
  const drawn = (map: TestMap) => coordinates(mapData(map, 'drawn-line'))

  function openFreehand(options?: Parameters<typeof openWithDeferredStyle>[1]) {
    const editor = openWithDeferredStyle('draw', options)
    fireEvent.click(button('Freihand'))
    return editor
  }
  const move = (to: LngLat, buttons = 1) => {
    const { x, y } = project(to)
    fireEvent.mouseMove(window, { clientX: x, clientY: y, buttons })
  }
  /** Draws with the mouse and keeps the button down. `detail` is what the browser counts. */
  function beginStroke(map: TestMap, [from, ...way]: LngLat[], detail = 1) {
    act(() => void map.emit('mousedown', ...from, { detail }))
    for (const to of way) move(to)
  }
  function stroke(map: TestMap, way: LngLat[], detail = 1) {
    beginStroke(map, way, detail)
    fireEvent.mouseUp(window)
    act(() => void map.emit('click', ...way.at(-1)!, { detail }))
  }
  /** A click as the browser sends it, also as part of a quick sequence. */
  function click(map: TestMap, at: LngLat, detail = 1) {
    act(() => void map.emit('mousedown', ...at, { detail }))
    fireEvent.mouseUp(window)
    act(() => void map.emit('click', ...at, { detail }))
    if (detail === 2) act(() => void map.emit('dblclick', ...at, { detail }))
  }
  const finger = (at: LngLat, identifier = 0) => {
    const { x, y } = project(at)
    return { identifier, clientX: x, clientY: y }
  }
  const touch = (map: TestMap, event: string, ...at: LngLat[]) => {
    const targetTouches = at.map((place, i) => finger(place, i))
    const original = { targetTouches, changedTouches: targetTouches, cancelable: true, preventDefault: vi.fn() }
    let sent: MapEvent | undefined
    act(() => {
      sent = map.emit(event, ...(at[0] ?? [12, 47]), original as unknown as Partial<MouseEvent>)
    })
    return sent!
  }
  const bend: LngLat[] = [
    [12.01, 46.99],
    [12.02, 46.98],
    [12.03, 46.99],
  ]

  it('mixes clicks and strokes in one line, each a step of its own', () => {
    const { map } = openFreehand()
    click(map, [12.001, 46.999])
    stroke(map, bend)
    click(map, [12.04, 46.999])
    stroke(map, [
      [12.05, 46.99],
      [12.06, 46.98],
    ])
    expect(count()).toBe(7)
    const whole = drawn(map)
    const after: number[] = []
    for (let i = 0; i < 4; i++) {
      fireEvent.click(button(/^Rückgängig/))
      after.push(count())
    }
    expect(after).toEqual([5, 4, 1, 0])
    for (let i = 0; i < 4; i++) fireEvent.click(button(/^Wiederholen/))
    expect(drawn(map)).toEqual(whole)
  })

  it('shows the stroke while it is drawn, connected with the line, which stays as it is until then', () => {
    const { map } = openFreehand()
    click(map, [12.001, 46.999])
    act(() => void map.emit('mousemove', 12.01, 46.99))
    expect(coordinates(mapData(map, 'drawn-next'))).toHaveLength(2)
    beginStroke(map, bend)
    expect(mapData(map, 'drawn-next')).toMatchObject({ features: [] })
    expect(strokeShown(map)).toHaveLength(4)
    expect(count()).toBe(1)
    fireEvent.mouseUp(window)
    expect(mapData(map, 'drawn-change')).toMatchObject({ features: [] })
    expect(drawn(map)).toHaveLength(4)
  })

  it('goes on from the last point without repeating it when the stroke begins there', () => {
    const { map } = openFreehand()
    click(map, [12.01, 46.99])
    // 5 pixels beside the point.
    stroke(map, [
      [12.0105, 46.99],
      [12.0205, 46.99],
    ])
    expect(count()).toBe(2)
    expect(drawn(map)[0]).toEqual([12.01, 46.99])
    // 15 pixels beside the point, which only a finger is meant to hit.
    stroke(map, [
      [12.022, 46.99],
      [12.03, 46.99],
    ])
    expect(count()).toBe(4)
  })

  it('draws from an existing point instead of moving it', () => {
    const { map } = openFreehand()
    click(map, [12.01, 46.99])
    click(map, [12.02, 46.99])
    stroke(map, [
      [12.01, 46.99],
      [12.01, 46.98],
    ])
    expect(count()).toBe(4)
    expect(pointPositions(map)[0]).toEqual([12.01, 46.99])
  })

  it('takes a click and a stroke at the same place for what they are, and only two clicks for a double click', () => {
    const { map } = openFreehand()
    const loop: LngLat[] = [
      [12.01, 46.99],
      [12.02, 46.98],
      [12.01, 46.99],
    ]
    click(map, loop[0])
    stroke(map, loop, 2)
    act(() => void map.emit('dblclick', ...loop[0], { detail: 2 }))
    expect(isDrawing()).toBe(true)
    expect(count()).toBe(3)
    click(map, loop[0], 3)
    expect(isDrawing()).toBe(true)
    expect(count()).toBe(4)
    click(map, loop[0], 4)
    expect(isDrawing()).toBe(false)
    expect(count()).toBe(4)
  })

  it('takes a stroke back with Escape, whatever has the focus, and leaves drawing on', () => {
    const { map } = openFreehand()
    click(map, [12.001, 46.999])
    screen.getByPlaceholderText('Segmentname').focus()
    beginStroke(map, bend)
    fireEvent.keyDown(document.activeElement!, { key: 'Escape' })
    expect(mapData(map, 'drawn-change')).toMatchObject({ features: [] })
    move([12.05, 46.95])
    fireEvent.mouseUp(window)
    act(() => void map.emit('click', 12.05, 46.95))
    expect(count()).toBe(1)
    expect(isDrawing()).toBe(true)
    expect(undoStep()).toBe('Rückgängig: Punkt gesetzt')
  })

  it.each<[string, number, (map: TestMap) => void]>([
    ['the window loses the focus', 3, () => fireEvent.blur(window)],
    ['another button is pressed', 3, map => void act(() => void map.emit('mousedown', 12.03, 46.99, { button: 2 }))],
    ['the button was released outside of the window', 3, () => move([12.03, 46.99], 0)],
  ])('keeps the stroke when %s', (_, points, interrupt) => {
    const { map } = openFreehand()
    beginStroke(map, bend)
    interrupt(map)
    expect(count()).toBe(points)
    expect(undoStep()).toBe('Rückgängig: Strich gezeichnet')
    move([12.05, 46.95])
    expect(count()).toBe(points)
    fireEvent.click(button(/^Rückgängig/))
    expect(count()).toBe(0)
  })

  it('drops the stroke when the editor goes away', () => {
    const { map } = openFreehand()
    beginStroke(map, bend)
    expect(() => cleanup()).not.toThrow()
    // Keys and clicks belong to the page again.
    expect(fireEvent.keyDown(document.body, { key: 'a' })).toBe(true)
    expect(fireEvent.click(document.body)).toBe(true)
  })

  it('takes a click with Ctrl after the map was moved with the space bar', () => {
    const { map } = openFreehand()
    vi.spyOn(map.getCanvas(), 'matches').mockReturnValue(true)
    fireEvent.keyDown(document.body, { key: ' ' })
    act(() => void map.emit('mousedown', 12.01, 46.99))
    fireEvent.keyUp(document.body, { key: ' ' })
    fireEvent.mouseUp(window)
    expect(count()).toBe(0)
    act(() => void map.emit('mousedown', 12.01, 46.99, { ctrlKey: true }))
    act(() => void map.emit('click', 12.01, 46.99, { ctrlKey: true }))
    expect(count()).toBe(1)
  })

  it('draws with one finger and drops a short stroke when a second one follows', () => {
    const { map } = openFreehand()
    expect(touch(map, 'touchstart', [12.01, 46.99]).preventDefault).toHaveBeenCalled()
    touch(map, 'touchmove', [12.0125, 46.99])
    expect(strokeShown(map)).toHaveLength(2)
    expect(touch(map, 'touchstart', [12.0125, 46.99], [12.05, 46.95]).preventDefault).not.toHaveBeenCalled()
    expect(mapData(map, 'drawn-change')).toMatchObject({ features: [] })
    expect(count()).toBe(0)
    // The finger that stays moves the map.
    touch(map, 'touchend', [12.0125, 46.99])
    touch(map, 'touchmove', [12.05, 46.95])
    expect(count()).toBe(0)
  })

  it('keeps a longer stroke when a second finger follows or the device interrupts it', () => {
    const { map } = openFreehand()
    for (const [i, end] of (['touchstart', 'touchcancel'] as const).entries()) {
      touch(map, 'touchstart', [12.01, 46.99 - i / 100])
      touch(map, 'touchmove', [12.06, 46.99 - i / 100])
      touch(map, end, [12.06, 46.99], [12.07, 46.95])
      expect(count()).toBe(2 * (i + 1))
    }
  })

  it('ignores what lies outside of the map', () => {
    const { map } = openFreehand()
    beginStroke(map, [
      [12.01, 46.99],
      [12.02, 46.99],
    ])
    move([12.02, 47.05])
    move([11.99, 46.99])
    expect(strokeShown(map)).toHaveLength(2)
    move([12.02, 46.97])
    move([12.2, 46.97])
    fireEvent.mouseUp(window)
    expect(count()).toBe(3)
    expect(drawn(map).at(-1)).toEqual([expect.closeTo(12.02, 6), expect.closeTo(46.97, 6)])
  })

  it('lets nothing else happen during a stroke', () => {
    const onClose = vi.fn()
    const { map } = openFreehand({ onClose })
    click(map, [12.001, 46.999])
    click(map, [12.002, 46.99])
    beginStroke(map, bend)
    for (const name of [/^Rückgängig/, 'Fertig', 'Umkehren', 'Alle löschen', 'Punkt löschen', 'Punkte', 'Heatmap']) {
      fireEvent.click(button(name))
    }
    fireEvent.click(button('Speichern'))
    fireEvent.click(button('Schließen'))
    for (const init of [{ key: 'Enter' }, { key: 'z', ctrlKey: true }, { key: 'ArrowUp' }, { key: ' ' }]) {
      fireEvent.keyDown(document.body, init)
    }
    expect(createSegment).not.toHaveBeenCalled()
    expect(onClose).not.toHaveBeenCalled()
    expect(discardDialog()).toBeNull()
    expect(button('Freihand')).toHaveAttribute('aria-pressed', 'true')
    fireEvent.mouseUp(window)
    expect(count()).toBe(5)
    // Afterwards everything works again.
    fireEvent.click(button('Fertig'))
    expect(isDrawing()).toBe(false)
  })

  it('leaves the map a press with the space bar or Shift, and the click after it means nothing', () => {
    const { map } = openFreehand()
    const isUnderPointer = vi.spyOn(map.getCanvas(), 'matches').mockReturnValue(true)
    const press = (init: Partial<MouseEvent> = {}) => {
      let event: MapEvent | undefined
      act(() => {
        event = map.emit('mousedown', 12.01, 46.99, init)
      })
      return vi.mocked(event!.preventDefault)
    }
    expect(press({ shiftKey: true })).not.toHaveBeenCalled()
    act(() => void map.emit('click', 12.01, 46.99, { shiftKey: true }))
    expect(count()).toBe(0)

    // The switch still has the focus after the click on it.
    fireEvent.pointerDown(button('Punkte'))
    button('Punkte').focus()
    expect(fireEvent.keyDown(button('Punkte'), { key: ' ' })).toBe(false)
    expect(map.getCanvas().style.cursor).toBe('grab')
    expect(press()).not.toHaveBeenCalled()
    act(() => void map.emit('click', 12.01, 46.99))
    expect(count()).toBe(0)
    fireEvent.keyUp(document.body, { key: ' ' })
    expect(press()).toHaveBeenCalled()

    fireEvent.mouseUp(window)
    fireEvent.click(button('Punkte'))
    expect(fireEvent.keyDown(document.body, { key: ' ' })).toBe(true)
    expect(isUnderPointer).toHaveBeenCalled()
  })

  it('leaves the map the space bar right after a place was chosen in the search', async () => {
    const onClose = vi.fn()
    const { map } = openFreehand({ onClose })
    click(map, [12.001, 46.999])
    const canvas = await choosePlace(map)

    expect(fireEvent.keyDown(document.activeElement!, { key: ' ' })).toBe(false)
    expect(canvas.style.cursor).toBe('grab')
    fireEvent.keyUp(document.activeElement!, { key: ' ' })
    expect(canvas).toHaveFocus()

    // From there, Escape ends the drawing and leaves the line alone.
    fireEvent.keyDown(canvas, { key: 'Escape' })
    expect(isDrawing()).toBe(false)
    expect(count()).toBe(1)
    expect(onClose).not.toHaveBeenCalled()
  })

  it('goes on drawing when the Enter that chose a place is held down', async () => {
    const { map } = openFreehand()
    click(map, [12.001, 46.999])
    const canvas = await choosePlace(map)
    const before = pointPositions(map)

    fireEvent.keyDown(canvas, { key: 'Enter', repeat: true })
    expect(isDrawing()).toBe(true)
    // A held arrow key still moves the selected point.
    fireEvent.keyDown(canvas, { key: 'ArrowUp', repeat: true })
    expect(pointPositions(map)).not.toEqual(before)
    fireEvent.keyDown(canvas, { key: 'Enter' })
    expect(isDrawing()).toBe(false)
  })

  it('selects and inserts points of the finished line with a click, and drags the map beside it', () => {
    const { map } = openFreehand()
    click(map, [12.01, 46.99])
    click(map, [12.03, 46.99])
    fireEvent.click(button('Fertig'))
    expect(screen.getAllByText(/Punkte ziehst du mit „Punkte“/)).toHaveLength(2)
    let event: MapEvent | undefined
    act(() => {
      event = map.emit('mousedown', 12.02, 46.97)
    })
    expect(event?.preventDefault).not.toHaveBeenCalled()
    click(map, [12.01, 46.99])
    expect(button('Punkt löschen')).toBeEnabled()
    click(map, [12.02, 46.99])
    expect(count()).toBe(3)
    fireEvent.click(button('Weiterzeichnen'))
    stroke(map, bend)
    expect(count()).toBe(6)
  })

  describe('on the finished line', () => {
    /** Goes 350 pixels to the right, then 300 down. */
    const angle: LngLat[] = [
      [12.005, 46.99],
      [12.04, 46.99],
      [12.04, 46.96],
    ]
    const dip: LngLat[] = [
      [12.015, 46.99],
      [12.02, 46.98],
      [12.025, 46.99],
    ]
    function openFinished(line = angle) {
      const editor = openFreehand()
      for (const at of line) click(editor.map, at)
      fireEvent.click(button('Fertig'))
      return editor
    }
    const near = (line: LngLat[]) => line.map(at => at.map(value => expect.closeTo(value, 6)))
    const dropped = (map: TestMap) => coordinates(mapData(map, 'drawn-dropped'))
    const isUntouched = (map: TestMap, line = angle) => {
      expect(drawn(map)).toEqual(near(line))
      expect(mapData(map, 'drawn-change')).toMatchObject({ features: [] })
      expect(mapData(map, 'drawn-dropped')).toMatchObject({ features: [] })
      expect(undoStep()).toBe('Rückgängig: Punkt gesetzt')
    }

    it('replaces a stretch in one step and leaves drawing ended', () => {
      const { map } = openFinished()
      const before = drawn(map)
      beginStroke(map, dip)
      // Until the button is released, the map only shows what will change.
      expect(drawn(map)).toEqual(before)
      expect(dropped(map)).toEqual(near([dip[0], dip[2]]))
      expect(strokeShown(map)).toEqual(near(dip))
      fireEvent.mouseUp(window)
      act(() => void map.emit('click', ...dip[2]))
      expect(mapData(map, 'drawn-change')).toMatchObject({ features: [] })
      expect(mapData(map, 'drawn-dropped')).toMatchObject({ features: [] })
      const after = drawn(map)
      expect(after).toEqual(near([angle[0], ...dip, angle[1], angle[2]]))
      expect(isDrawing()).toBe(false)
      expect(undoStep()).toBe('Rückgängig: Stelle neu gezeichnet')
      fireEvent.click(button(/^Rückgängig/))
      expect(drawn(map)).toEqual(before)
      expect(isDrawing()).toBe(false)
      fireEvent.click(button(/^Wiederholen/))
      expect(drawn(map)).toEqual(after)
    })

    it('keeps the direction of the line when the stroke goes against it, and drops a corner between its ends', () => {
      const { map } = openFinished()
      stroke(map, [
        [12.04, 46.975],
        [12.03, 46.98],
        [12.025, 46.99],
      ])
      expect(drawn(map)).toEqual(near([angle[0], [12.025, 46.99], [12.03, 46.98], [12.04, 46.975], angle[2]]))
    })

    it('shows that a stroke leads nowhere, and why once it has ended', () => {
      const { map } = openFinished()
      beginStroke(map, [dip[0], dip[1]])
      expect(dropped(map)).toEqual([])
      expect(strokeShown(map)).toHaveLength(2)
      expect(screen.queryByText(/^Nichts geändert/)).toBeNull()
      fireEvent.mouseUp(window)
      isUntouched(map)
      expect(screen.getByText(/^Nichts geändert: Der Strich muss auf.*„Weiterzeichnen“/)).toBeVisible()
      // The next click answers the message.
      click(map, [12.01, 46.97])
      expect(screen.queryByText(/^Nichts geändert/)).toBeNull()
      expect(count()).toBe(3)
    })

    it('takes a shaky click on the line for nothing', () => {
      const { map } = openFinished()
      stroke(map, [dip[0], [12.0155, 46.9895], dip[0]])
      isUntouched(map)
      expect(screen.queryByText(/^Nichts geändert/)).toBeNull()
    })

    it.each<[string, boolean, (map: TestMap) => void]>([
      ['Escape is pressed', false, pressEscape],
      ['the window loses the focus', true, () => fireEvent.blur(window)],
      ['the button was released outside of the window', true, () => move(dip[2], 0)],
    ])('leaves the line as it is when %s', (_, isExplained, interrupt) => {
      const { map } = openFinished()
      beginStroke(map, dip)
      interrupt(map)
      isUntouched(map)
      expect(screen.queryAllByText(/^Der Strich wurde unterbrochen/)).toHaveLength(isExplained ? 1 : 0)
      fireEvent.mouseUp(window)
      isUntouched(map)
    })

    it('leaves the line as it is when a second finger follows, and says so once both have left the map', () => {
      const { map } = openFinished()
      const messages = () => screen.queryAllByText(/^Der Strich wurde unterbrochen/).length
      const pinch = { touches: [{}, {}] } as unknown as Partial<MouseEvent>
      for (const [end, movesMap, expected] of [
        [[12.0175, 46.99], false, 0],
        [[12.03, 46.985], false, 1],
        [[12.03, 46.985], true, 1],
      ] as const) {
        expect(touch(map, 'touchstart', dip[0]).preventDefault).toHaveBeenCalled()
        touch(map, 'touchmove', [...end])
        touch(map, 'touchstart', [...end], [12.05, 46.95])
        if (movesMap) act(() => void map.emit('dragstart', ...end, pinch))
        isUntouched(map)
        // The bar would get another height, and the map would move below the fingers.
        if (expected === 1 && !movesMap) expect(messages()).toBe(0)
        touch(map, 'touchend')
        if (movesMap) act(() => void map.emit('dragend'))
        expect(messages()).toBe(expected)
      }
      // Two fingers do not answer a message, a click does.
      act(() => void map.emit('dragstart', 12.03, 46.95, pinch))
      act(() => void map.emit('dragend'))
      expect(messages()).toBe(1)
      click(map, [12.03, 46.95])
      expect(messages()).toBe(0)
    })

    it('follows the map that the wheel zooms below the pointer', () => {
      const { map } = openFinished()
      beginStroke(map, dip)
      expect(dropped(map)).toHaveLength(2)
      // The same place of the screen now shows a place 40 pixels above the line.
      vi.spyOn(map, 'unproject').mockImplementation(at => {
        const { x, y } = Point.convert(at)
        return unproject([x, y - 40])
      })
      act(() => void map.emit('move'))
      expect(dropped(map)).toEqual([])
      vi.mocked(map.unproject).mockRestore()
      fireEvent.mouseUp(window)
      isUntouched(map)
    })

    it('drops a stroke that ends outside of the map or with another button', () => {
      const { map } = openFinished()
      beginStroke(map, [...dip, [12.05, 47.01]])
      expect(dropped(map)).toEqual([])
      fireEvent.mouseUp(window)
      isUntouched(map)
      expect(screen.getByText(/^Nichts geändert/)).toBeVisible()
      beginStroke(map, dip)
      act(() => void map.emit('mousedown', ...dip[2], { button: 2 }))
      isUntouched(map)
      expect(screen.getByText(/^Der Strich wurde unterbrochen/)).toBeVisible()
    })

    it('goes away with the editor in the middle of a stroke', () => {
      const { map } = openFinished()
      beginStroke(map, dip)
      expect(() => cleanup()).not.toThrow()
      expect(() => map.emit('move')).not.toThrow()
    })

    it('shows the cursor of the stroke only until it ends', () => {
      const { map } = openFinished([
        [12.005, 46.99],
        [12.04, 46.99],
        [12.04, 46.9895],
        [12.02, 46.9895],
      ])
      beginStroke(map, [
        [12.01, 46.99],
        [12.02, 46.98],
        [12.03, 46.99],
      ])
      expect(map.getCanvas().style.cursor).toBe('not-allowed')
      pressEscape()
      expect(map.getCanvas().style.cursor).toBe('')
    })

    it('leaves the map a press on the line with the space bar or Shift, and a double click changes nothing', () => {
      const { map } = openFinished()
      vi.spyOn(map.getCanvas(), 'matches').mockReturnValue(true)
      const press = (init: Partial<MouseEvent> = {}) => {
        let event: MapEvent | undefined
        act(() => {
          event = map.emit('mousedown', ...dip[0], init)
        })
        fireEvent.mouseUp(window)
        return vi.mocked(event!.preventDefault)
      }
      expect(press({ shiftKey: true })).not.toHaveBeenCalled()
      fireEvent.keyDown(document.body, { key: ' ' })
      expect(press()).not.toHaveBeenCalled()
      fireEvent.keyUp(document.body, { key: ' ' })
      expect(press()).toHaveBeenCalled()
      isUntouched(map)
      act(() => void map.emit('dblclick', 12.01, 46.95, { detail: 2 }))
      isUntouched(map)
      expect(isDrawing()).toBe(false)
    })

    it('leaves the map a press where the line passes twice, and says why once the map has moved', () => {
      // Out and back, 5 pixels apart, and open at the end.
      const line: LngLat[] = [
        [12.005, 46.99],
        [12.04, 46.99],
        [12.04, 46.9895],
        [12.02, 46.9895],
      ]
      const { map } = openFinished(line)
      const press = (at: LngLat) => {
        let event: MapEvent | undefined
        act(() => {
          event = map.emit('mousedown', ...at)
        })
        return vi.mocked(event!.preventDefault)
      }
      expect(press([12.03, 46.99])).not.toHaveBeenCalled()
      act(() => void map.emit('dragstart'))
      expect(screen.queryByText(/^Hier liegen mehrere Teile/)).toBeNull()
      act(() => void map.emit('dragend'))
      expect(screen.getByText(/^Hier liegen mehrere Teile/)).toBeVisible()
      fireEvent.mouseUp(window)
      // Moving the map beside the line needs no explanation.
      expect(press([12.03, 46.95])).not.toHaveBeenCalled()
      act(() => void map.emit('dragstart'))
      expect(screen.getByText(/^Hier liegen mehrere Teile/)).toBeVisible()
      act(() => void map.emit('dragend'))
      expect(screen.queryByText(/^Hier liegen mehrere Teile/)).toBeNull()
      fireEvent.mouseUp(window)
      // A stroke that ends there has no clear end.
      stroke(map, [
        [12.01, 46.99],
        [12.02, 46.98],
        [12.03, 46.99],
      ])
      isUntouched(map, line)
      expect(screen.getByText(/^Hier liegen mehrere Teile/)).toBeVisible()
    })

    it('draws a stretch of a full line again as long as it does not get longer', () => {
      const { map } = openFreehand()
      const at = (i: number): LngLat => [12.01 + (i * 0.06) / 1999, i % 2 ? 46.9899 : 46.99]
      act(() => {
        for (let i = 0; i < 1999; i++) map.emit('click', ...at(i))
        map.emit('click', 12.09, 46.99)
      })
      fireEvent.click(button('Fertig'))
      expect(screen.getByText(/Du kannst aber eine Stelle neu zeichnen/)).toBeVisible()
      act(() => void map.emit('mousemove', 12.08, 46.99))
      expect(map.getCanvas().style.cursor).toBe('crosshair')
      stroke(map, [
        [12.02, 46.99],
        [12.03, 46.98],
        [12.04, 46.99],
      ])
      expect(count()).toBeLessThan(1500)
      fireEvent.click(button(/^Rückgängig/))
      expect(count()).toBe(2000)
    })
  })

  it('shows the points of a stroke for editing only where there is room for them', () => {
    const { map } = openFreehand()
    // Corners 20 pixels apart, then 100.
    const zigzag = Array.from({ length: 6 }, (_, i): LngLat => [12.01 + i * 0.001, i % 2 ? 46.9883 : 46.99])
    stroke(map, [...zigzag, [12.025, 46.99], [12.035, 46.98]])
    expect(count()).toBe(8)
    fireEvent.click(button('Fertig'))
    expect(pointPositions(map)).toHaveLength(2)
    fireEvent.click(button('Punkte'))
    expect(pointPositions(map)).toHaveLength(3)
    // Nothing is pulled out of the narrow part.
    dragPoint(map, zigzag[2], [12.012, 46.95])
    expect(count()).toBe(8)
    dragPoint(map, [12.025, 46.99], [12.025, 46.97])
    expect(pointPositions(map)[1]).toEqual([12.025, 46.97])
    fireEvent.click(button('Freihand'))
    expect(pointPositions(map)).toHaveLength(3)
  })

  it('switches the tool without a step, keeps it until the editor closes, and opens with points', () => {
    const onClose = vi.fn()
    openFreehand({ onClose })
    expect(button(/^Rückgängig/)).toHaveAttribute('aria-disabled', 'true')
    expect(button('Punkte')).toHaveAttribute('aria-pressed', 'false')
    pressEscape()
    expect(onClose).toHaveBeenCalled()
    cleanup()
    maps.length = 0
    baseMap.style = null
    openWithDeferredStyle('draw')
    expect(button('Punkte')).toHaveAttribute('aria-pressed', 'true')
  })

  it('shortens a stroke that does not fit, says so until the next click, and begins none on a full line', () => {
    const { map } = openFreehand()
    act(() => {
      for (let i = 0; i < 1998; i++) map.emit('click', 12 + i / 100_000, 47 - (i % 2) / 100)
    })
    stroke(map, bend)
    expect(count()).toBe(2000)
    expect(screen.getByText(/^Der Strich wurde gekürzt/)).toBeVisible()
    let event: MapEvent | undefined
    act(() => {
      event = map.emit('mousedown', 12.05, 46.95)
    })
    expect(event?.preventDefault).not.toHaveBeenCalled()
    // The map must not move below the pointer, as it does when the bar gets lower.
    expect(screen.getByText(/^Der Strich wurde gekürzt/)).toBeVisible()
    fireEvent.mouseUp(window)
    act(() => void map.emit('click', 12.05, 46.95))
    expect(screen.queryByText(/^Der Strich wurde gekürzt/)).toBeNull()
    expect(screen.getByText('Mehr als 2000 Punkte sind nicht möglich.')).toBeVisible()
    fireEvent.click(button(/^Rückgängig/))
    fireEvent.click(button(/^Wiederholen/))
    expect(screen.queryByText(/^Der Strich wurde gekürzt/)).toBeNull()

    // The press that cuts a stroke short is not a new one.
    fireEvent.click(button(/^Rückgängig/))
    beginStroke(map, bend)
    act(() => void map.emit('mousedown', ...bend[2], { button: 2 }))
    expect(screen.getByText(/^Der Strich wurde gekürzt/)).toBeVisible()
  })

  it('keeps line, points and history when the style changes', () => {
    const { map, changeStyle } = openFreehand()
    stroke(map, bend)
    const before = [drawn(map), pointPositions(map)]
    changeStyle()
    expect([drawn(map), pointPositions(map)]).toEqual(before)
    fireEvent.click(button(/^Rückgängig/))
    expect(count()).toBe(0)
  })
})

describe('Saving with something missing', () => {
  beforeEach(() => {
    maps.length = 0
    baseMap.style = null
    createSegment.mockClear()
  })
  const save = () => fireEvent.click(screen.getByRole('button', { name: 'Speichern' }))
  const nameField = () => screen.getByRole('textbox', { name: 'Name' })
  const detailsButton = () => screen.getByRole('button', { name: 'Name und Angaben' })
  const layer = (element: Element) => Number(/z-\[(\d+)\]/.exec(element.className)?.[1])

  it('focuses the missing name and marks it until there is one', () => {
    const { map } = openWithDeferredStyle('draw')
    drawPoints(map, [12, 47], [12.01, 47])
    expect(nameField()).toHaveAttribute('aria-invalid', 'false')

    save()
    expect(nameField()).toHaveFocus()
    expect(nameField()).toHaveAccessibleDescription('Bitte gib dem Segment einen Namen.')
    expect(screen.getByRole('alert')).toHaveTextContent('Bitte gib dem Segment einen Namen.')
    // Beside the map there is nothing to open.
    expect(detailsButton()).toHaveAttribute('aria-expanded', 'false')
    expect(createSegment).not.toHaveBeenCalled()

    fireEvent.change(nameField(), { target: { value: 'Test line' } })
    expect(screen.queryByRole('alert')).toBeNull()
  })

  it('focuses the missing sharing scope', () => {
    const { map } = openWithDeferredStyle('draw')
    drawPoints(map, [12, 47], [12.01, 47])
    fireEvent.change(nameField(), { target: { value: 'Test line' } })
    fireEvent.change(screen.getByDisplayValue('Privat'), { target: { value: 'shared' } })
    save()
    const scope = screen.getByRole('combobox', { name: 'Segment-Freigabe' })
    expect(scope).toHaveFocus()
    expect(scope).toHaveAccessibleDescription('Wähle eine Freigabe für geteilte Segmente.')
    expect(createSegment).not.toHaveBeenCalled()
  })

  it('shows messages in front of the editor and its questions', async () => {
    createSegment.mockRejectedValueOnce(new Error('no connection'))
    const { map } = openWithDeferredStyle('draw')
    drawPoints(map, [12, 47], [12.01, 47])
    fireEvent.change(nameField(), { target: { value: 'Test line' } })
    pressEscape()
    pressEscape()
    pressEscape()
    const question = discardDialog()!.closest('[class*="z-["]')!
    save()
    const message = (await screen.findByRole('alert')).parentElement!
    expect(layer(message)).toBeGreaterThan(layer(question))
    expect(layer(question)).toBeGreaterThan(200)
  })

  it('does not send a second request while saving', async () => {
    let finish = (_: { id: string; name: string }) => {}
    createSegment.mockReturnValueOnce(new Promise(resolve => (finish = resolve)))
    const { map } = openWithDeferredStyle('draw')
    drawPoints(map, [12, 47], [12.01, 47])
    fireEvent.change(nameField(), { target: { value: 'Test line' } })
    save()
    const button = screen.getByRole('button', { name: 'Speichern' })
    await waitFor(() => expect(button).toHaveAttribute('aria-disabled', 'true'))
    // A disabled button would lose the focus, and with it the keyboard would leave the editor.
    expect(button).toBeEnabled()
    save()
    expect(createSegment).toHaveBeenCalledTimes(1)
    await act(async () => finish({ id: 'segment-test', name: 'Test line' }))
  })

  it('takes the focus back into the editor with Tab', () => {
    openWithDeferredStyle('draw')
    expect(document.body).toHaveFocus()
    fireEvent.keyDown(document.body, { key: 'Tab' })
    expect(screen.getByRole('button', { name: 'Heatmap' })).toHaveFocus()
  })

  describe('on a phone', () => {
    beforeEach(() => setPhone(true))
    afterEach(() => setPhone(false))
    const mapArea = () => screen.getByPlaceholderText('Ort suchen...').closest('[inert]')

    it('opens the details above the map at the missing name', () => {
      const { map } = openWithDeferredStyle('draw')
      drawPoints(map, [12, 47], [12.01, 47])
      save()
      expect(detailsButton()).toHaveAttribute('aria-expanded', 'true')
      expect(nameField()).toHaveFocus()
      expect(mapArea()).not.toBeNull()
    })

    it('closes the details with Escape before anything else, also from a field', () => {
      const { map } = openWithDeferredStyle('draw')
      drawPoints(map, [12, 47], [12.01, 47])
      save()
      fireEvent.keyDown(nameField(), { key: 'Escape' })
      expect(detailsButton()).toHaveAttribute('aria-expanded', 'false')
      expect(detailsButton()).toHaveFocus()
      expect(mapArea()).toBeNull()
      expect(isDrawing()).toBe(true)

      pressEscape()
      expect(isDrawing()).toBe(false)
    })

    it('opens and closes the details with their button and keeps keys away from the covered map', () => {
      const { map } = openWithDeferredStyle('draw')
      drawPoints(map, [12, 47], [12.01, 47])
      fireEvent.click(detailsButton())
      const details = screen.getByRole('region', { name: 'Angaben zum Segment' })
      expect(details).toHaveFocus()
      fireEvent.keyDown(details, { key: 'Enter' })
      expect(isDrawing()).toBe(true)
      fireEvent.click(detailsButton())
      expect(detailsButton()).toHaveAttribute('aria-expanded', 'false')
      expect(mapArea()).toBeNull()
    })

    it('uses the same limits as the layout', () => {
      const css = readFileSync('src/index.css', 'utf8')
      expect(css).toContain(`@custom-variant compact (@media ${COMPACT_QUERY});`)
      const opposite = COMPACT_QUERY.replaceAll('<', '>=').replace('or', 'and')
      expect(css).toContain(`@custom-variant roomy (@media ${opposite});`)
    })
  })
})

describe('Changing an existing course', () => {
  const segment: Segment = {
    id: 'seg',
    name: 'Test',
    state: 'first',
    course_editable: true,
    sport_group: 'bike',
    segment_type: 'standard',
    segment_type_meta: { surface: 'Asphalt' },
    effort_count: 0,
    athlete_count: 0,
    ridden_count: 0,
    is_favorite: false,
    visibility: 'private',
    created_by: 'test-user',
    created_at: '2025-01-01',
    bidirectional: false,
  }
  const original = [
    [12, 47],
    [12.01, 47],
    [12.02, 47],
  ]
  const geo = (coordinates: number[][]) => JSON.stringify({ type: 'LineString', coordinates })
  const ask = (state = 'first') =>
    new ApiError(409, '', {
      code: 'segment_change_kind_required',
      state,
      versions: 1,
      comparable_default: false,
      changed: [{ field: 'course', concerns: 'way', old: 2410, new: 2630 }],
    })
  const button = (name: string | RegExp) => screen.getByRole('button', { name })
  const click = (name: string | RegExp) => fireEvent.click(button(name))
  const submit = () => fireEvent.click(screen.getAllByRole('button', { name: 'Speichern' }).at(-1)!)
  const trim = () => {
    fireEvent.keyDown(screen.getAllByRole('slider')[0], { key: 'ArrowRight' })
    click('Kürzen')
  }
  const correction = () => screen.findByRole('radio', { name: /Nein, der Verlauf war ungenau/ })
  function openCourse(coords = original, source_activity_id?: string, loaded = true) {
    maps.length = 0
    baseMap.style = style
    const save = vi.spyOn(client, 'apiClient')
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
    qc.setQueryData(['me'], { user_id: 'test-user' })
    const onClose = vi.fn(() => view.rerender(editor(false)))
    const editor = (open = true) => (
      <MemoryRouter>
        <QueryClientProvider client={qc}>
          <ToastProvider>
            <ModalProvider>
              {open && (
                <CourseEditor
                  segment={{ ...segment, source_activity_id, track_geojson: geo(coords) }}
                  onClose={onClose}
                />
              )}
              <ModalContainer />
              <ToastContainer />
            </ModalProvider>
          </ToastProvider>
        </QueryClientProvider>
      </MemoryRouter>
    )
    const view = render(editor())
    const map = maps[0]
    const fit = vi.spyOn(map, 'fitBounds')
    act(() => {
      map.emit('style.load')
      if (loaded) map.emit('load')
    })
    return {
      map,
      save,
      qc,
      onClose,
      fit,
      restyle(done = true) {
        baseMap.style = { ...style, name: 'new' }
        view.rerender(editor())
        if (done) act(() => map.emit('style.load'))
      },
    }
  }
  afterEach(() => {
    vi.restoreAllMocks()
    vi.unstubAllGlobals()
    setPhone(false)
  })
  const marks = () => screen.getAllByRole('slider').map(el => Number(el.getAttribute('aria-valuenow')))
  const escapeCourse = () => fireEvent.keyDown(screen.getByRole('dialog'), { key: 'Escape' })

  it('gives the map the focus and the space bar once a place is chosen in the search', async () => {
    const { map } = openCourse()
    click('Neu zeichnen')
    click('Freihand')
    const canvas = await choosePlace(map)

    expect(canvas).toHaveFocus()
    expect(fireEvent.keyDown(canvas, { key: ' ' })).toBe(false)
    expect(canvas.style.cursor).toBe('grab')
  })

  const take = 'Aus einer Fahrt übernehmen'
  const time = (i: number) => new Date(1000 * i).toISOString()
  const ride = {
    id: 'ride',
    title: 'Loop',
    device: 'Recorder',
    sport_type: 'cycling',
    started_at: time(0),
    timezone: 'UTC',
    passes: [{ started_at: time(1), ended_at: time(4), distance_m: 900, reversed: true }],
  }
  const recording = [12.05, 12.04, 12.03, 12.02, 12.01, 12].map((lng, i) => ({ lng, lat: 47, time: time(i) }))

  it('switches passes locally, moves a reverse mark and saves only the chosen samples', async () => {
    vi.spyOn(HTMLElement.prototype, 'clientWidth', 'get').mockReturnValue(1440)
    vi.spyOn(HTMLElement.prototype, 'clientHeight', 'get').mockReturnValue(480)
    const { map, save, fit, onClose } = openCourse()
    const resize = vi.spyOn(map, 'resize')
    const out = { ...ride.passes[0], started_at: time(0), ended_at: time(2), reversed: false }
    save
      .mockResolvedValueOnce({ activities: [{ ...ride, passes: [out, ...ride.passes] }], next: '' })
      .mockResolvedValueOnce(recording)
    click(take)
    const row = await screen.findByRole('button', { name: /Loop/ })
    expect(row).not.toHaveAttribute('aria-pressed')
    expect(row).toHaveTextContent('Gegenrichtung')
    fireEvent.click(row)
    const forward = await screen.findByRole('button', { name: /Streckenrichtung/, pressed: true })
    expect(forward).toHaveAttribute('aria-pressed', 'true')
    // The dialog appears before its effects have moved the focus and the map.
    await waitFor(() => expect(resize).toHaveBeenCalled())
    expect(document.activeElement).toHaveTextContent('0 / 6')
    expect(marks()).toEqual([0, 2])
    expect(resize.mock.invocationCallOrder.at(-1)).toBeLessThan(fit.mock.invocationCallOrder.at(-1)!)
    expect(fit).toHaveBeenLastCalledWith([12.03, 47, 12.05, 47], {
      padding: { top: 80, bottom: 60, left: 40, right: 40 },
      duration: 0,
    })
    click(/Gegenrichtung/)
    expect(fit).toHaveBeenLastCalledWith([12.01, 47, 12.04, 47], expect.anything())
    expect(marks()).toEqual([1, 4])
    expect(button('Umdrehen')).toHaveAttribute('aria-pressed', 'true')
    dragPoint(map, [12.04, 47], [12.03, 47])
    expect(marks()).toEqual([2, 4])
    expect(button(/Gegenrichtung/)).toHaveAttribute('aria-pressed', 'true')
    click('Start plus 1')
    expect(marks()).toEqual([3, 4])
    click('Start minus 1')
    click('Ende plus 1')
    expect(marks()).toEqual([2, 5])
    click('Ende minus 1')
    click('Umdrehen')
    click('Übernehmen')
    expect(save).toHaveBeenCalledTimes(2)
    save.mockResolvedValueOnce(segment)
    submit()
    await waitFor(() => expect(onClose).toHaveBeenCalledOnce())
    expect(JSON.parse((save.mock.lastCall![1]!.body as { geojson_track: string }).geojson_track).coordinates).toEqual([
      [12.03, 47],
      [12.02, 47],
      [12.01, 47],
    ])
  })
  it.each(['the first tiles', 'another style'])('keeps the chosen ride in view while %s load', async pending => {
    const first = pending === 'the first tiles'
    const { map, save, fit, restyle } = openCourse(original, undefined, !first)
    if (!first) restyle(false)
    fit.mockClear()
    save.mockResolvedValueOnce({ activities: [ride], next: '' }).mockResolvedValueOnce(recording)
    click(take)
    fireEvent.click(await screen.findByRole('button', { name: /Loop/ }))
    await waitFor(() => expect(fit).toHaveBeenCalledOnce())
    act(() => void map.emit(first ? 'load' : 'style.load'))
    expect(fit).toHaveBeenCalledOnce()
    expect(map.jumpTo).not.toHaveBeenCalled()
  })
  it('keeps pages on cancel, returns focus to the ride and shows empty follow-up pages', async () => {
    const { save } = openCourse()
    save
      .mockResolvedValueOnce({ activities: [ride], next: 'a' })
      .mockResolvedValueOnce({ activities: [], next: 'b' })
      .mockResolvedValueOnce({ activities: [{ ...ride, id: 'second', title: 'Second' }], next: '' })
    click(take)
    fireEvent.click(await screen.findByRole('button', { name: 'Mehr laden' }))
    expect(await screen.findByText(/Auf dieser Seite/)).toBeVisible()
    click('Mehr laden')
    await screen.findByRole('button', { name: /Second/ })
    for (const cancel of [() => click('Abbrechen'), escapeCourse]) {
      save.mockReturnValueOnce(new Promise(() => {}))
      click(/Second/)
      expect(screen.getByRole('status')).toBeVisible()
      const signal = save.mock.lastCall![1]?.signal
      cancel()
      expect(signal?.aborted).toBe(true)
      expect(button(/Loop/)).toBeEnabled()
      expect(button(/Second/)).toHaveFocus()
    }
    save.mockRejectedValueOnce(new ApiError(404, '')).mockResolvedValueOnce(recording)
    click(/Second/)
    const error = await screen.findByRole('alert')
    expect(button(/Second/).parentElement).toContainElement(error)
    click(/Second/)
    await screen.findByRole('button', { name: 'Umdrehen' })
    click('Zurück')
    expect(button(/Second/)).toHaveFocus()
  })
  it('keeps the chosen ride in view after going back past an empty page', async () => {
    const { save } = openCourse()
    const scrolled: string[] = []
    const scroll = vi.fn(function (this: HTMLElement) {
      scrolled.push(this.textContent ?? '')
    })
    Object.defineProperty(HTMLElement.prototype, 'scrollIntoView', { configurable: true, value: scroll })
    onTestFinished(() => void Reflect.deleteProperty(HTMLElement.prototype, 'scrollIntoView'))
    save
      .mockResolvedValueOnce({ activities: [ride], next: 'a' })
      .mockResolvedValueOnce({ activities: [], next: 'b' })
      .mockResolvedValueOnce(recording)
    click(take)
    fireEvent.click(await screen.findByRole('button', { name: 'Mehr laden' }))
    await screen.findByText(/Auf dieser Seite/)
    await waitFor(() => expect(scrolled.at(-1)).toMatch(/Auf dieser Seite/))
    click(/Loop/)
    await screen.findByRole('button', { name: 'Umdrehen' })
    scrolled.length = 0
    click('Zurück')
    expect(button(/Loop/)).toHaveFocus()
    expect(scrolled).toEqual([])
  })
  it.each([
    [404, /Segment nicht gefunden/, false],
    [422, /Bei einem Rundkurs/, false],
    [429, /Bitte warte/, true],
    [500, /Fahrtdaten/, true],
  ] as const)('explains list error %i and offers retry only when useful', async (status, label, retry) => {
    const { save } = openCourse()
    save.mockRejectedValueOnce(
      new ApiError(status, '', status === 422 ? { code: 'segment_course_not_editable', reason: 'lap' } : {}),
    )
    click(take)
    expect(await screen.findByRole('alert')).toHaveTextContent(label)
    expect(!!screen.queryByRole('button', { name: 'Erneut versuchen' })).toBe(retry)
  })

  it('takes a reverse pass, redraws and trims in three separate steps and saves only the final line', async () => {
    const { map, save, onClose } = openCourse()
    fireEvent.keyDown(screen.getAllByRole('slider')[0], { key: 'ArrowRight' })
    const initial = marks()
    save
      .mockResolvedValueOnce({ activities: [], next: 'more' })
      .mockResolvedValueOnce({ activities: [ride], next: '' })
      .mockResolvedValueOnce(recording)
    click(take)
    fireEvent.click(await screen.findByRole('button', { name: 'Mehr laden' }))
    fireEvent.click(await screen.findByRole('button', { name: /Loop/ }))
    const reverse = await screen.findByRole('button', { name: 'Umdrehen' })
    expect(reverse).toHaveAttribute('aria-pressed', 'true')
    const section = recording.slice(1, 5).map(p => [p.lng, p.lat])
    await waitFor(() => expect(coordinates(mapData(map, 'course-preview'))).toEqual([...section].reverse()))
    click('Umdrehen')
    expect(coordinates(mapData(map, 'course-preview'))).toEqual(section)
    click('Übernehmen')
    click('Neu zeichnen')
    drawPoints(map, [12.025, 47.005])
    click('Übernehmen')
    trim()
    const final = coordinates(mapData(map, 'course-preview'))
    for (let i = 0; i < 3; i++) click('Rückgängig')
    expect(marks()).toEqual(initial)
    expect(coordinates(mapData(map, 'course-preview'))).toEqual(original)
    for (let i = 0; i < 3; i++) click('Wiederholen')
    expect(coordinates(mapData(map, 'course-preview'))).toEqual(final)
    save.mockResolvedValueOnce(segment)
    submit()
    await waitFor(() => expect(onClose).toHaveBeenCalledOnce())
    expect(save.mock.calls.filter(([url]) => url.endsWith('/course'))).toHaveLength(1)
    expect(JSON.parse((save.mock.lastCall![1]!.body as { geojson_track: string }).geojson_track).coordinates).toEqual(
      final,
    )
  })

  it('backs out one layer at a time and ignores a late ride response', async () => {
    const { map, save, onClose } = openCourse()
    trim()
    const old = mapData(map, 'course-preview')
    let finish!: (rows: typeof recording) => void
    const pending = new Promise<typeof recording>(resolve => {
      finish = resolve
    })
    save
      .mockResolvedValueOnce({ activities: [ride], next: '' })
      .mockResolvedValueOnce(recording)
      .mockReturnValueOnce(pending)
    click(take)
    fireEvent.click(await screen.findByRole('button', { name: /Loop/ }))
    await screen.findByRole('button', { name: 'Umdrehen' })
    escapeCourse()
    click(/Loop/)
    const signal = save.mock.lastCall![1]?.signal
    escapeCourse()
    expect(signal?.aborted).toBe(true)
    await act(async () => finish(recording))
    expect(mapData(map, 'course-preview')).toEqual(old)
    expect(button(/Loop/)).toHaveFocus()
    escapeCourse()
    expect(button(take)).toBeEnabled()
    expect(onClose).not.toHaveBeenCalled()
  })

  function extendSource(side = 'Ziel') {
    click('Verlängern')
    click(side)
    click('Aus der Aktivität')
  }
  it('frames the attachment locally, leaves visible visits and drags alone, and refits the draft on cancel', async () => {
    vi.spyOn(HTMLElement.prototype, 'clientWidth', 'get').mockReturnValue(800)
    vi.spyOn(HTMLElement.prototype, 'clientHeight', 'get').mockReturnValue(400)
    const { map, fit, save } = openCourse(original, 'source')
    save
      .mockResolvedValueOnce(ride)
      .mockResolvedValueOnce([11, 12.02, 13, 12.02, 11].map((lng, i) => ({ lng, lat: 47.0001, time: time(i) })))
    fit.mockClear()
    extendSource()
    const visits = await screen.findByRole('combobox', { name: 'Stelle' })
    await waitFor(() => expect(visits).toHaveFocus())
    expect(fit).toHaveBeenCalledOnce()
    const [bounds] = fit.mock.calls[0] as unknown as [number[]]
    expect(bounds[0]).toBeCloseTo(12.0134, 4)
    expect(bounds[2]).toBeCloseTo(12.0266, 4)
    expect(bounds[1]).toBe(47)
    dragPoint(map, [12.02, 47.0001], [12.021, 47.0001])
    expect(fit).toHaveBeenCalledOnce()
    const position = vi.spyOn(map, 'project').mockReturnValue(new Point(350, 155))
    fireEvent.change(visits, { target: { value: '1' } })
    expect(fit).toHaveBeenCalledOnce()
    position.mockReturnValue(new Point(350, 15))
    fireEvent.change(visits, { target: { value: '0' } })
    expect(fit).toHaveBeenCalledTimes(2)
    click('Abbrechen')
    expect(fit).toHaveBeenLastCalledWith([12, 47, 12.02, 47], expect.anything())
  })
  it.each(['loading', 'deleted', 'empty', 'ready'])('asks to discard only a loaded extension (%s)', async state => {
    const { save, onClose } = openCourse(original, 'source')
    save.mockResolvedValueOnce(ride)
    if (state === 'loading') save.mockReturnValueOnce(new Promise(() => {}))
    else if (state === 'deleted') save.mockRejectedValueOnce(new ApiError(404, ''))
    else save.mockResolvedValueOnce(state === 'empty' ? [] : recording)
    extendSource()
    if (state === 'ready') await screen.findByRole('combobox', { name: 'Stelle' })
    else if (state !== 'loading') await screen.findByRole('alert')
    click('Schließen')
    if (state === 'ready') {
      expect(discardDialog()).toBeVisible()
      expect(onClose).not.toHaveBeenCalled()
    } else {
      expect(discardDialog()).toBeNull()
      expect(onClose).toHaveBeenCalledOnce()
    }
  })
  it('uses the trimmed draft, guards an open extension and undoes both ends independently', async () => {
    const { map, save } = openCourse(original, 'source')
    trim()
    const cut = coordinates(mapData(map, 'course-preview'))
    const selection = marks()
    expect(save).not.toHaveBeenCalled()
    save
      .mockResolvedValueOnce(ride)
      .mockResolvedValueOnce(recording)
      .mockResolvedValueOnce(ride)
      .mockResolvedValueOnce(recording)
    extendSource()
    const slider = await screen.findByRole('slider', { name: 'Ziel' })
    expect(save.mock.calls.map(([url]) => url)).toEqual(['/activities/source', '/activities/source/streams'])
    expect(button('Übernehmen')).toBeDisabled()
    fireEvent.keyDown(slider, { key: 'z', ctrlKey: true })
    fireEvent.keyDown(slider, { key: 'ArrowRight' })
    expect(screen.queryByText(/über den Entwurf zurück/)).toBeNull()
    fireEvent.keyDown(slider, { key: 'ArrowRight', shiftKey: true })
    expect(screen.getByText(/über den Entwurf zurück/)).toBeInTheDocument()
    fireEvent.keyDown(slider, { key: 'Home' })
    expect(screen.queryByText(/über den Entwurf zurück/)).toBeNull()
    click('Übernehmen')
    const one = coordinates(mapData(map, 'course-preview'))
    expect(one).toEqual([...cut, [12.03, 47], [12.04, 47], [12.05, 47]])
    extendSource('Start')
    const start = await screen.findByRole('slider', { name: 'Start' })
    fireEvent.keyDown(start, { key: 'End' })
    click('Übernehmen')
    expect(coordinates(mapData(map, 'course-preview'))).toEqual([[12, 47], ...one])
    click('Rückgängig')
    expect(coordinates(mapData(map, 'course-preview'))).toEqual(one)
    click('Rückgängig')
    expect(coordinates(mapData(map, 'course-preview'))).toEqual(cut)
    expect(marks()).toEqual(selection)
  })
  it('clears the endpoint and bridge approval when switching passes after dragging', async () => {
    const { map, save } = openCourse(original, 'source')
    const rows = [12, 12.02, 12.03, 12.02, 12].map((lng, i) => ({ lng, lat: 47.0001, time: time(i) }))
    save.mockResolvedValueOnce(ride).mockResolvedValueOnce(rows)
    extendSource()
    const visits = await screen.findByRole('combobox', { name: 'Stelle' })
    expect(visits).toHaveValue('0')
    const approval = screen.getByRole('checkbox')
    // The map listens for drags once the effects of the loaded recording have run.
    await waitFor(() => expect(visits).toHaveFocus())
    dragPoint(map, [12.02, 47.0001], [12.021, 47.0001])
    expect(coordinates(mapData(map, 'ride-bridge'))).toEqual([
      [12.02, 47],
      [12.02, 47.0001],
    ])
    expect(coordinates(mapData(map, 'ride-extension')).at(-1)?.[0]).toBeCloseTo(12.021)
    expect(button('Übernehmen')).toBeDisabled()
    fireEvent.click(approval)
    expect(button('Übernehmen')).toBeEnabled()
    fireEvent.change(visits, { target: { value: '1' } })
    expect(approval).not.toBeChecked()
    fireEvent.click(approval)
    expect(button('Übernehmen')).toBeDisabled()
    tap(map, [12.015, 47.0001], 1000)
    expect(button('Übernehmen')).toBeEnabled()
    expect(coordinates(mapData(map, 'ride-extension'))).toHaveLength(2)
    click('Abbrechen')
    expect(coordinates(mapData(map, 'course-preview'))).toEqual(original)
  })
  it('holds a phone slider window during a drag and steps by ten metres on a long activity', async () => {
    setPhone(true)
    const { save, onClose } = openCourse(original, 'source')
    save
      .mockResolvedValueOnce(ride)
      .mockResolvedValueOnce([10, 12.02, 13].map((lng, i) => ({ lng, lat: 47, time: time(i) })))
    extendSource()
    const slider = await screen.findByRole<HTMLInputElement>('slider', { name: 'Ziel' })
    const at = Number(slider.value)
    expect(at).toBeGreaterThan(100000)
    const left = Number(slider.min)
    slider.setPointerCapture = vi.fn()
    fireEvent.pointerDown(slider)
    fireEvent.change(slider, { target: { value: String(at + 104) } })
    expect(Number(slider.value)).toBeCloseTo(at + 100)
    expect(Number(slider.min)).toBe(left)
    fireEvent.pointerUp(slider)
    expect(Number(slider.min)).toBeCloseTo(left + 100)
    fireEvent.keyDown(slider, { key: 'ArrowRight' })
    expect(Number(slider.value)).toBeCloseTo(at + 110)
    fireEvent.keyDown(slider, { key: 'ArrowLeft', shiftKey: true })
    expect(Number(slider.value)).toBeCloseTo(at + 10)
    fireEvent.keyDown(slider, { key: 'Escape' })
    expect(button('Speichern')).toBeDisabled()
    expect(onClose).not.toHaveBeenCalled()
  })
  it('keeps drawing available without a source or after deletion, trimming and empty recordings', async () => {
    openCourse()
    click('Verlängern')
    click('Start')
    expect(button('Aus der Aktivität')).toBeDisabled()
    expect(button('Zeichnen')).toBeEnabled()
    expect(screen.getByText(/stammt nicht aus einer Aktivität/)).toBeInTheDocument()
    cleanup()
    const { save } = openCourse(original, 'source')
    save
      .mockResolvedValueOnce(ride)
      .mockRejectedValueOnce(new ApiError(404, ''))
      .mockResolvedValueOnce(ride)
      .mockResolvedValueOnce([])
      .mockResolvedValueOnce(ride)
      .mockResolvedValueOnce(recording.slice(0, 2))
    for (const reason of [/wurde gelöscht/, /keine Spur/, /30 m Nähe/]) {
      extendSource()
      expect(await screen.findByRole('alert')).toHaveTextContent(reason)
      expect(screen.queryByRole('button', { name: 'Erneut versuchen' })).toBeNull()
      click('Zeichnen')
      expect(button('Punkt in Kartenmitte')).toBeEnabled()
      click('Abbrechen')
    }
  })
  it('retries transient errors and aborts both source requests on cancellation', async () => {
    const { map, save } = openCourse(original, 'source')
    let finish!: (rows: typeof recording) => void
    const pending = new Promise<typeof recording>(resolve => {
      finish = resolve
    })
    save
      .mockRejectedValueOnce(new ApiError(503, ''))
      .mockResolvedValueOnce([])
      .mockResolvedValueOnce(ride)
      .mockReturnValueOnce(pending)
    extendSource()
    fireEvent.click(await screen.findByRole('button', { name: 'Erneut versuchen' }))
    expect(screen.getByRole('status')).toBeInTheDocument()
    click('Abbrechen')
    for (const [, options] of save.mock.calls.slice(-2)) expect(options?.signal?.aborted).toBe(true)
    await act(async () => finish(recording))
    expect(button('Verlängern')).toBeEnabled()
    expect(coordinates(mapData(map, 'course-preview'))).toEqual(original)
  })

  it('moves a mark to a distant tap across a hairpin', () => {
    const { map } = openCourse([
      [12, 47],
      [12.1, 47],
      [12.1, 47.005],
      [12.001, 47.005],
    ])
    tap(map, [12.01, 47.005], 12000)
    expect(marks()[0]).toBeGreaterThan(marks()[1] * 0.9)
  })
  it('restores the selected cuts on undo and the redrawn piece on redo', () => {
    const { map } = openCourse()
    const [start, end] = screen.getAllByRole('slider')
    fireEvent.keyDown(start, { key: 'ArrowRight' })
    fireEvent.keyDown(end, { key: 'ArrowLeft' })
    const before = marks()
    click('Neu zeichnen')
    drawPoints(map, [12.01, 47.004])
    click('Übernehmen')
    const after = marks()
    expect(after[0]).toBeCloseTo(10)
    expect(after[1]).toBeGreaterThan(before[1])
    expect(after[1]).toBeCloseTo(Number(screen.getAllByRole('slider')[1].getAttribute('aria-valuemax')) - 10)
    click('Rückgängig')
    expect(marks()).toEqual(before)
    click('Wiederholen')
    expect(marks()).toEqual(after)
    click('Kürzen')
    expect(marks()[0]).toBe(0)
    expect(marks()[1]).toBeCloseTo(after[1] - after[0])
    click('Rückgängig')
    expect(marks()).toEqual(after)
  })
  it.each(['Start', 'Ziel'])('selects only the extension at %s', side => {
    const { map } = openCourse()
    const length = marks()[1]
    click('Verlängern')
    click(side)
    click('Zeichnen')
    drawPoints(map, [side === 'Start' ? 11.999 : 12.021, 47])
    click('Übernehmen')
    const [a, b] = marks()
    expect(b - a).toBeCloseTo(length / 20)
    expect(a).toBe(side === 'Start' ? 0 : length)
    click('Rückgängig')
    expect(marks()).toEqual([0, length])
    click('Wiederholen')
    expect(marks()).toEqual([a, b])
  })
  it('leaves Escape in the place search', () => {
    const { onClose } = openCourse()
    fireEvent.keyDown(screen.getByRole('combobox'), { key: 'Escape' })
    expect(onClose).not.toHaveBeenCalled()
  })
  it('cancels only the mark drag on Escape', () => {
    const { map, onClose } = openCourse()
    startDrag(map, [12, 47], [12.004, 47])
    expect(marks()[0]).toBeGreaterThan(0)
    escapeCourse()
    fireEvent.mouseUp(window)
    expect(onClose).not.toHaveBeenCalled()
    expect(marks()[0]).toBe(0)
  })
  it('cancels a slider drag on Escape', () => {
    const { onClose } = openCourse()
    const [slider] = screen.getAllByRole('slider')
    slider.setPointerCapture = vi.fn()
    vi.spyOn(slider.parentElement!, 'getBoundingClientRect').mockReturnValue(new DOMRect(0, 0, 200, 30))
    fireEvent.pointerDown(slider, { pointerId: 1, clientX: 0 })
    fireEvent.pointerMove(slider, { pointerId: 1, clientX: 50 })
    expect(marks()[0]).toBeGreaterThan(0)
    escapeCourse()
    expect(onClose).not.toHaveBeenCalled()
    fireEvent.pointerMove(slider, { pointerId: 1, clientX: 80 })
    expect(marks()[0]).toBe(0)
  })
  it('leaves the restored selection alone when undo interrupts a mark drag', () => {
    const { map } = openCourse()
    const [start] = screen.getAllByRole('slider')
    fireEvent.keyDown(start, { key: 'ArrowRight', shiftKey: true })
    const before = marks()
    click('Kürzen')
    const trimmed = marks()
    startDrag(map, [12 + 100 / 75834, 47], [12.008, 47])
    expect(marks()[0]).toBeGreaterThan(100)
    fireEvent.keyDown(screen.getByRole('dialog'), { key: 'z', ctrlKey: true })
    fireEvent.mouseUp(window)
    expect(marks()).toEqual(before)
    click('Wiederholen')
    expect(marks()[1]).toBe(trimmed[1])
  })
  it('cancels a drag on Escape while the place search has the focus', () => {
    const { map, onClose } = openCourse()
    const search = screen.getByRole('combobox')
    search.focus()
    startDrag(map, [12, 47], [12.004, 47])
    expect(marks()[0]).toBeGreaterThan(0)
    fireEvent.keyDown(search, { key: 'Escape' })
    fireEvent.mouseUp(window)
    expect(marks()[0]).toBe(0)
    expect(onClose).not.toHaveBeenCalled()
  })
  it('closes only the choice of the end to extend on Escape', () => {
    const { onClose } = openCourse()
    click('Verlängern')
    escapeCourse()
    expect(onClose).not.toHaveBeenCalled()
    expect(button('Neu zeichnen')).toBeEnabled()
    escapeCourse()
    expect(onClose).toHaveBeenCalled()
  })
  const move = (name: 'Start' | 'Ziel', key: 'ArrowLeft' | 'ArrowRight') =>
    fireEvent.keyDown(screen.getByRole('slider', { name }), { key })
  const closeCourse = () => click('Schließen')
  const answer = (name: string) => fireEvent.click(within(discardDialog()!).getByRole('button', { name }))
  const leavingAsks = () => !fireEvent(window, new Event('beforeunload', { cancelable: true }))
  it.each([
    ['the close button', closeCourse],
    ['Escape', escapeCourse],
  ])('asks once before %s drops moved marks, and staying keeps them', (_, leave) => {
    const { onClose } = openCourse()
    move('Start', 'ArrowRight')
    move('Ziel', 'ArrowLeft')
    const moved = marks()
    leave()
    expect(screen.getAllByRole('dialog', { name: 'Änderungen verwerfen?' })).toHaveLength(1)
    fireEvent.keyDown(within(discardDialog()!).getByRole('button', { name: 'Abbrechen' }), { key: 'Escape' })
    expect(discardDialog()).toBeNull()
    expect(marks()).toEqual(moved)
    leave()
    answer('Abbrechen')
    expect(marks()).toEqual(moved)
    expect(onClose).not.toHaveBeenCalled()
    leave()
    answer('Änderungen verwerfen')
    expect(onClose).toHaveBeenCalledOnce()
  })
  it('asks before the page is left only while the marks are moved', () => {
    const { onClose } = openCourse()
    expect(leavingAsks()).toBe(false)
    move('Start', 'ArrowRight')
    move('Ziel', 'ArrowLeft')
    expect(leavingAsks()).toBe(true)
    move('Start', 'ArrowLeft')
    move('Ziel', 'ArrowRight')
    expect(leavingAsks()).toBe(false)
    closeCourse()
    expect(discardDialog()).toBeNull()
    expect(onClose).toHaveBeenCalledOnce()
  })
  it('closes without a question once a dragged mark is dragged back', () => {
    const { map, onClose } = openCourse()
    dragPoint(map, [12, 47], [12.004, 47])
    expect(marks()[0]).toBeGreaterThan(0)
    dragPoint(map, [12.004, 47], [12, 47])
    closeCourse()
    expect(discardDialog()).toBeNull()
    expect(onClose).toHaveBeenCalledOnce()
  })
  it.each(['Neu zeichnen', 'Verlängern', take])('keeps moved marks as unsaved after cancelling %s', async tool => {
    const { save } = openCourse()
    save.mockResolvedValueOnce({ activities: [], next: '' })
    move('Start', 'ArrowRight')
    const moved = marks()
    await act(async () => click(tool))
    click('Abbrechen')
    expect(marks()).toEqual(moved)
    closeCourse()
    expect(discardDialog()).toBeVisible()
  })
  it('asks about the marks that undo brings back after shortening', () => {
    openCourse()
    trim()
    click('Rückgängig')
    closeCourse()
    expect(discardDialog()).toBeVisible()
  })
  it.each(['Neu zeichnen', 'Start', 'Ziel'])('closes without a question once the change for %s is undone', tool => {
    const { map, onClose } = openCourse()
    if (tool === 'Neu zeichnen') {
      click(tool)
      drawPoints(map, [12.01, 47.004])
    } else {
      click('Verlängern')
      click(tool)
      click('Zeichnen')
      drawPoints(map, [tool === 'Start' ? 11.999 : 12.021, 47])
    }
    click('Übernehmen')
    click('Rückgängig')
    closeCourse()
    expect(discardDialog()).toBeNull()
    expect(onClose).toHaveBeenCalledOnce()
  })
  it('leaves Escape in the place search to it when the marks are moved', () => {
    const { onClose } = openCourse()
    move('Start', 'ArrowRight')
    fireEvent.keyDown(screen.getByRole('combobox'), { key: 'Escape' })
    expect(discardDialog()).toBeNull()
    expect(onClose).not.toHaveBeenCalled()
  })
  it('closes only the colour picker with Escape when the marks are moved', () => {
    const { onClose } = openCourse()
    move('Start', 'ArrowRight')
    click('Heatmap')
    const swatch = button(/Heatmap-Farbe/)
    fireEvent.click(swatch)
    fireEvent.keyDown(swatch, { key: 'Escape' })
    expect(screen.queryByPlaceholderText('#RRGGBB')).toBeNull()
    expect(discardDialog()).toBeNull()
    expect(onClose).not.toHaveBeenCalled()
  })
  it('changes the selection of the present step only', () => {
    openCourse()
    trim()
    const [, length] = marks()
    fireEvent.keyDown(screen.getAllByRole('slider')[0], { key: 'ArrowRight', shiftKey: true })
    const moved = marks()
    expect(moved[0]).toBeCloseTo(100)
    click('Rückgängig')
    expect(marks()[0]).toBeCloseTo(10)
    expect(marks()[1]).toBeCloseTo(length + 10)
    click('Wiederholen')
    expect(marks()).toEqual(moved)
  })
  it.each(['Start', 'Ziel'])('focuses the slider of the active mark %s after a step', side => {
    openCourse()
    fireEvent.keyDown(screen.getByRole('slider', { name: side }), {
      key: side === 'Start' ? 'ArrowRight' : 'ArrowLeft',
    })
    click('Neu zeichnen')
    click('Übernehmen')
    expect(screen.getByRole('slider', { name: side })).toHaveFocus()
  })
  it('keeps a placed point through repeated Escape until explicit cancellation', () => {
    const { map } = openCourse()
    click('Neu zeichnen')
    escapeCourse()
    expect(button('Neu zeichnen')).toBeEnabled()
    click('Neu zeichnen')
    drawPoints(map, [12.01, 47.001])
    escapeCourse()
    expect(isDrawing()).toBe(false)
    escapeCourse()
    escapeCourse()
    expect(pointPositions(map)).toHaveLength(1)
    click('Abbrechen')
    expect(marks()[0]).toBe(0)
  })
  it('retires Apply and focuses a slider before another activation can save', async () => {
    const { map, save } = openCourse()
    click('Neu zeichnen')
    drawPoints(map, [12.01, 47.001])
    const apply = button('Übernehmen')
    apply.focus()
    save.mockRejectedValueOnce(ask())
    fireEvent.click(apply, { detail: 1 })
    fireEvent.click(button('Speichern'), { detail: 2 })
    await act(async () => {})
    expect(save).not.toHaveBeenCalled()
    expect(apply).not.toBe(button('Speichern'))
    expect(screen.getAllByRole('slider')[0]).toHaveFocus()
  })
  it('resets comparison after a conflict but retains day and note', async () => {
    const { save } = openCourse()
    save
      .mockRejectedValueOnce(ask())
      .mockRejectedValueOnce(new ApiError(409, '', { code: 'segment_changed' }))
      .mockResolvedValueOnce({ ...segment, state: 'second', track_geojson: geo(original) })
      .mockRejectedValueOnce(ask('second'))
    trim()
    submit()
    await correction()
    fireEvent.change(screen.getByLabelText('Gültig ab'), { target: { value: '2025-02-01' } })
    fireEvent.change(screen.getByLabelText(/Notiz/), { target: { value: 'Umleitung' } })
    fireEvent.click(screen.getByRole('checkbox', { name: /Zeiten bleiben/ }))
    submit()
    await screen.findByText(/Dein Entwurf bleibt/)
    await waitFor(() => expect(button('Speichern')).toBeEnabled())
    submit()
    expect(await correction()).not.toBeChecked()
    fireEvent.click(screen.getByRole('radio', { name: 'Ja, seit' }))
    expect(screen.getByRole('checkbox', { name: /Zeiten bleiben/ })).not.toBeChecked()
    expect(screen.getByLabelText(/Notiz/)).toHaveValue('Umleitung')
    expect(screen.getByLabelText('Gültig ab')).toHaveValue('2025-02-01')
  })
  it.each([
    [1440, 650],
    [390, 300],
    [390, 72],
  ])('fits both marks clear of map controls within %i by %i', (width, height) => {
    vi.spyOn(HTMLElement.prototype, 'clientWidth', 'get').mockReturnValue(width)
    vi.spyOn(HTMLElement.prototype, 'clientHeight', 'get').mockReturnValue(height)
    const { fit } = openCourse()
    const [, options] = fit.mock.calls[0] as unknown as [unknown, { padding: number | Record<string, number> }]
    const padding = options.padding
    const { top, bottom, left, right } =
      typeof padding === 'number' ? { top: padding, bottom: padding, left: padding, right: padding } : padding
    expect(top + bottom).toBeLessThan(height)
    expect(left + right).toBeLessThan(width)
    if (height >= 200) {
      expect(top).toBeGreaterThanOrEqual(72)
      expect(bottom).toBeGreaterThanOrEqual(56)
    }
  })
  it.each([false, true])('names both sliders and shows arrow hints only with hover %s', hover => {
    vi.stubGlobal('matchMedia', (query: string) => ({
      matches: hover && query === '(any-hover: hover)',
      addEventListener: vi.fn(),
      removeEventListener: vi.fn(),
    }))
    openCourse()
    expect(screen.getByRole('slider', { name: 'Start' })).toBeVisible()
    expect(screen.getByRole('slider', { name: 'Ziel' })).toBeVisible()
    expect(screen.getByRole('status')).toHaveTextContent('Start')
    click('Marke wechseln')
    expect(screen.getByRole('status')).toHaveTextContent('Ziel')
    expect(!!screen.queryByText(/Pfeiltasten/)).toBe(hover)
  })
  it.each([
    ['fr', 'toujours'],
    ['it', 'ancora'],
    ['es', 'siguen'],
  ])('asks whether course details still match in %s', (lang, word) => {
    expect(i18n.getFixedT(lang)('segmentEditor.course.review')).toContain(word)
  })
  it('accepts an unchanged course response without another question or recalculation', async () => {
    const { save, onClose } = openCourse()
    save.mockResolvedValueOnce({ ...segment, track_geojson: geo(original) })
    trim()
    submit()
    await waitFor(() => expect(onClose).toHaveBeenCalledTimes(1))
    expect(save).toHaveBeenCalledTimes(1)
    expect(screen.queryByRole('radio')).toBeNull()
    expect(screen.queryByText(i18n.t('segmentEdit.toasts.recalculating'))).toBeNull()
  })
  it.each(['de', 'en', 'fr', 'it', 'es'])('edits and answers by keyboard in %s', async language => {
    await i18n.changeLanguage(language)
    setPhone(true)
    const { save, onClose } = openCourse()
    const t = i18n.getFixedT(language)
    const [, end] = screen.getAllByRole('slider')
    fireEvent.keyDown(end, { key: 'ArrowLeft', shiftKey: true })
    click(t('segmentEditor.course.trim'))
    save.mockRejectedValueOnce(ask()).mockResolvedValueOnce(segment)
    click(t('common.save'))
    const radio = await screen.findByRole('radio', { name: t('segmentEdit.change.yesSince') })
    fireEvent.click(radio)
    const question = within(radio.closest('[role=dialog]') as HTMLElement)
    expect(question.getByText(t('segmentEdit.change.courseWrong'))).toBeVisible()
    fireEvent.click(question.getByRole('button', { name: t('segmentEdit.actions.save') }))
    await waitFor(() => expect(onClose).toHaveBeenCalled())
  })
  it('keeps answers across a repeated question and sends nothing after undo back to the original', async () => {
    const { save } = openCourse()
    save.mockRejectedValueOnce(ask()).mockRejectedValueOnce(ask())
    trim()
    submit()
    fireEvent.click(await correction())
    submit()
    await waitFor(() => expect(save).toHaveBeenCalledTimes(2))
    expect(await correction()).toBeChecked()
    click('Zurück')
    expect(button('Speichern')).toHaveFocus()
    click('Rückgängig')
    expect(button('Speichern')).toBeDisabled()
    expect(save).toHaveBeenCalledTimes(2)
  })
  it('shows the heatmap below all lines of the course', () => {
    const { map, qc } = openCourse()
    qc.setQueryData(['heatmap-settings'], { teleport_filter_map: false })
    const below = map.getStyle().layers.findIndex(({ id }) => id === 'course-current-casing')
    click('Heatmap')
    const ids = map.getStyle().layers.map(({ id }) => id)
    expect(ids.slice(below, below + 5).every(id => id.startsWith('heatmap'))).toBe(true)
    expect(ids[below + 5]).toBe('course-current-casing')
  })
  it('drags a mark on 100000 points without sending the course back to the map', () => {
    const { map } = openCourse(Array.from({ length: 100000 }, (_, i) => [12 + i * 0.00001, 47]))
    const draft = mapData(map, 'course-preview')
    const old = mapData(map, 'course-current')
    act(() => void map.emit('mousedown', 12, 47))
    for (let i = 1; i <= 200; i++) {
      fireEvent.mouseMove(window, { clientX: i + 10, clientY: 0, buttons: 1 })
    }
    fireEvent.mouseUp(window)
    expect(Number(screen.getAllByRole('slider')[0].getAttribute('aria-valuenow'))).toBeGreaterThan(1500)
    expect(mapData(map, 'course-preview')).toBe(draft)
    expect(mapData(map, 'course-current')).toBe(old)
  })
  it('explains the exact reverse and a new course lock without losing the draft', async () => {
    const { save, map } = openCourse()
    trim()
    const draft = mapData(map, 'course-preview')
    save
      .mockRejectedValueOnce(new ApiError(422, '', { code: 'segment_course_invalid', reason: 'reversed' }))
      .mockRejectedValueOnce(new ApiError(409, '', { code: 'segment_changed' }))
      .mockResolvedValueOnce({
        ...segment,
        course_editable: false,
        course_locked_reason: 'from_route',
        track_geojson: geo(original),
      })
    submit()
    expect(await screen.findByText(/Nutze dafür „Umkehren“/)).toBeVisible()
    submit()
    expect(await screen.findByText(/an eine veröffentlichte Route/)).toBeVisible()
    expect(button('Speichern')).toBeDisabled()
    expect(mapData(map, 'course-preview')).toEqual(draft)
  })
  it('redraws and extends freehand, joined to the fixed ends', () => {
    const { map } = openCourse()
    const strokeAlong = (...way: [number, number][]) => {
      act(() => void map.emit('mousedown', ...way[0]))
      for (const [lng, lat] of way.slice(1)) {
        const { x, y } = project([lng, lat])
        fireEvent.mouseMove(window, { clientX: x, clientY: y, buttons: 1 })
      }
      fireEvent.mouseUp(window)
    }
    const fixedEnds = () => {
      const data = mapData(map, 'course-marks')
      if (data?.type !== 'FeatureCollection') return []
      return data.features.map(f => (f.geometry as GeoJSON.Point).coordinates as [number, number])
    }
    const line = () => coordinates(mapData(map, 'course-preview'))
    click('Neu zeichnen')
    click('Freihand')
    expect(screen.getByText(/Leertaste halten und ziehen/)).toBeInTheDocument()
    const [from, to] = fixedEnds()
    // A little beside both ends, and below the course.
    strokeAlong([from[0] + 0.0004, from[1]], [12.01, 46.99], [to[0] - 0.0004, to[1]])
    expect(screen.getByText('1 Punkt')).toBeInTheDocument()

    // A drag takes the point out of the course until it is released.
    click('Punkte')
    click('Fertig')
    const joined = line()
    startDrag(map, [12.01, 46.99], [12.01, 46.98])
    expect(draggedPosition(map)).toEqual([12.01, 46.98])
    expect(line()).toEqual([])
    fireEvent.keyDown(screen.getByRole('dialog'), { key: 'Escape' })
    expect(draggedPosition(map)).toBeNull()
    expect(line()).toEqual(joined)
    click('Freihand')
    expect(line()[0]).toEqual([expect.closeTo(from[0], 9), expect.closeTo(from[1], 9)])
    expect(line().at(-1)).toEqual([expect.closeTo(to[0], 9), expect.closeTo(to[1], 9)])
    click('Übernehmen')

    click('Verlängern')
    click('Ziel')
    click('Zeichnen')
    // The choice stays until the editor closes.
    expect(button('Freihand')).toHaveAttribute('aria-pressed', 'true')
    strokeAlong(to, [to[0] + 0.01, to[1] - 0.01])
    expect(screen.getByText('1 Punkt')).toBeInTheDocument()
    expect(line().at(-1)).toEqual([expect.closeTo(to[0] + 0.01, 6), expect.closeTo(to[1] - 0.01, 6)])
  })

  it('draws a stretch of a finished piece again, up to its fixed ends', () => {
    const { map } = openCourse()
    const strokeAlong = (...way: [number, number][]) => {
      act(() => void map.emit('mousedown', ...way[0]))
      for (const [lng, lat] of way.slice(1)) {
        const { x, y } = project([lng, lat])
        fireEvent.mouseMove(window, { clientX: x, clientY: y, buttons: 1 })
      }
      fireEvent.mouseUp(window)
      act(() => void map.emit('click', ...way.at(-1)!))
    }
    const line = () => coordinates(mapData(map, 'course-preview'))
    click('Neu zeichnen')
    act(() => void map.emit('click', 12.01, 46.99))
    click('Freihand')
    click('Fertig')
    const before = line()
    const [from, to] = [before[0], before.at(-1)!] as [number, number][]
    // From beside one fixed end to beside the other.
    strokeAlong([from[0] + 0.0004, from[1]], [12.01, 46.98], [to[0] - 0.0004, to[1]])
    expect(screen.getByText('1 Punkt')).toBeInTheDocument()
    expect([line()[0], line().at(-1)]).toEqual([from, to])
    expect(Math.min(...line().map(([, lat]) => lat))).toBeCloseTo(46.98, 6)
    expect(button('Weiterzeichnen')).toBeEnabled()
    click(/^Rückgängig/)
    expect(line()).toEqual(before)

    // The rest of the course is not part of the drawn line, and the piece cannot go on beyond its ends.
    strokeAlong([12.01, 46.99], [12.015, 46.98], [to[0] + 0.003, to[1]])
    expect(line()).toEqual(before)
    const message = screen.getByText('Nichts geändert: Der Strich muss auf der gezeichneten Linie enden.')
    expect(message).toHaveClass('font-medium')

    click('Leeren')
    expect(button('Fertig')).toBeInTheDocument()
    click(/^Rückgängig/)
    click('Übernehmen')
    expect(button('Speichern')).toBeEnabled()
  })

  it('draws a stretch of an extension at the start again', () => {
    const { map } = openCourse()
    click('Verlängern')
    click('Start')
    click('Zeichnen')
    act(() => void map.emit('click', 12.0, 46.96))
    click('Freihand')
    click('Fertig')
    const line = () => coordinates(mapData(map, 'course-preview'))
    const before = line()
    act(() => void map.emit('mousedown', 12, 46.97))
    for (const [lng, lat] of [
      [12.01, 46.98],
      [12, 46.99],
    ] as const) {
      const { x, y } = project([lng, lat])
      fireEvent.mouseMove(window, { clientX: x, clientY: y, buttons: 1 })
    }
    fireEvent.mouseUp(window)
    expect(line().some(([lng, lat]) => Math.abs(lng - 12.01) < 1e-6 && Math.abs(lat - 46.98) < 1e-6)).toBe(true)
    // It still leads to the course.
    expect(line()[0]).toEqual(before[0])
    expect(line().at(-1)).toEqual(before.at(-1))
  })

  it('hides the letter of an end while that end is being dragged', () => {
    const { map } = openCourse()
    const letters = () => {
      const data = mapData(map, 'course-ends')
      return data?.type === 'FeatureCollection' ? data.features.map(f => f.properties?.label) : []
    }
    for (const [side, other] of [
      ['Ziel', 'S'],
      ['Start', 'Z'],
    ]) {
      click('Verlängern')
      click(side)
      click('Zeichnen')
      act(() => void map.emit('click', 12.1, 46.99))
      act(() => void map.emit('click', 12.11, 46.99))
      startDrag(map, [12.11, 46.99], [12.11, 46.98])
      expect(letters()).toEqual([other])
      fireEvent.mouseUp(window)
      expect(letters()).toEqual(['S', 'Z'])
      startDrag(map, [12.1, 46.99], [12.1, 46.98])
      expect(letters()).toEqual(['S', 'Z'])
      fireEvent.mouseUp(window)
      click('Abbrechen')
    }
  })

  it('supports keyboard drawing, undo and dismissal with an open piece', () => {
    const { onClose } = openCourse()
    click('Verlängern')
    click('Start')
    click('Zeichnen')
    const add = button('Punkt in Kartenmitte')
    add.focus()
    fireEvent.click(add)
    fireEvent.keyDown(add, { key: 'ArrowUp', shiftKey: true })
    fireEvent.keyDown(add, { key: 'z', ctrlKey: true })
    fireEvent.keyDown(add, { key: 'z', ctrlKey: true, shiftKey: true })
    expect(button('Übernehmen')).toBeEnabled()
    click('Schließen')
    expect(discardDialog()).toBeVisible()
    fireEvent.click(within(discardDialog()!).getByRole('button', { name: 'Abbrechen' }))
    click('Übernehmen')
    expect(button('Speichern')).toBeEnabled()
    expect(onClose).not.toHaveBeenCalled()
  })
  it('keeps the active pass on drag and tap and switches coincident markers', () => {
    const { map, fit, restyle } = openCourse([
      [12, 47],
      [12.02, 47],
      [12, 47],
    ])
    const [start, end] = screen.getAllByRole('slider')
    const value = (el: HTMLElement) => Number(el.getAttribute('aria-valuenow'))
    const max = value(end)
    click('Marke wechseln')
    dragPoint(map, [12, 47], [12.004, 47])
    expect(value(start)).toBe(0)
    expect(value(end)).toBeCloseTo(max * 0.9, 2)
    tap(map, [12.008, 47], 12000)
    expect(value(end)).toBeCloseTo(max * 0.8, 2)
    fireEvent.keyDown(start, { key: 'ArrowRight', shiftKey: true })
    expect(value(start)).toBe(100)
    const draft = coordinates(mapData(map, 'course-preview'))
    restyle()
    expect(coordinates(mapData(map, 'course-preview'))).toEqual(draft)
    expect(coordinates(mapData(map, 'course-current'))).toEqual(draft)
    expect(map.getLayer('course-marks')).toBeDefined()
    expect(fit).toHaveBeenCalledTimes(1)
  })
  it('separates point undo from step undo and cancels just the open piece', () => {
    const { map, save } = openCourse()
    click('Neu zeichnen')
    expect(coordinates(mapData(map, 'course-preview'))).toEqual([original[0], original[2]])
    expect(screen.queryByRole('button', { name: 'Umkehren' })).toBeNull()
    drawPoints(map, [12.01, 47.001])
    click(/^Rückgängig/)
    expect(pointPositions(map)).toEqual([])
    click(/^Wiederholen/)
    expect(pointPositions(map)).toHaveLength(1)
    click('Leeren')
    click('Übernehmen')
    trim()
    const cut = coordinates(mapData(map, 'course-preview'))
    click('Verlängern')
    click('Start')
    click('Zeichnen')
    drawPoints(map, [11.999, 47])
    click('Abbrechen')
    expect(coordinates(mapData(map, 'course-preview'))).toEqual(cut)
    click('Verlängern')
    click('Ziel')
    click('Zeichnen')
    drawPoints(map, [12.021, 47])
    click('Übernehmen')
    for (let i = 0; i < 3; i++) click('Rückgängig')
    expect(coordinates(mapData(map, 'course-preview'))).toEqual(original)
    expect(button('Speichern')).toBeDisabled()
    for (let i = 0; i < 3; i++) click('Wiederholen')
    expect(coordinates(mapData(map, 'course-preview')).at(-1)).toEqual([12.021, 47])
    expect(save).not.toHaveBeenCalled()
  })
  it('keeps a legacy short course quiet and explains invalid changes before sending', () => {
    const { save } = openCourse([
      [12, 47],
      [12.0003, 47],
    ])
    expect(screen.queryByText(/länger als 40/)).toBeNull()
    trim()
    expect(button('Speichern')).toBeDisabled()
    expect(screen.getByText(/länger als 40/)).toBeVisible()
    click('Rückgängig')
    expect(screen.queryByText(/länger als 40/)).toBeNull()
    expect(save).not.toHaveBeenCalled()
  })
  it('submits wrapped coordinates and preserves correction through zone confirmation and retry', async () => {
    const { map, save, onClose, qc } = openCourse([
      [179.99, 47],
      [-179.999, 47],
      [-179.99, 47],
    ])
    expect(coordinates(mapData(map, 'course-current'))[2][0]).toBeCloseTo(180.01)
    trim()
    save
      .mockRejectedValueOnce(ask())
      .mockRejectedValueOnce(new ApiError(409, '', { title: 'Privacy Confirmation Required' }))
      .mockRejectedValueOnce(new ApiError(503, ''))
      .mockResolvedValueOnce(segment)
    const invalidate = vi.spyOn(qc, 'invalidateQueries')
    submit()
    fireEvent.click(await correction())
    expect(screen.getByText(/Datenexport/)).toBeVisible()
    expect(screen.getByText('2,41 km')).toBeVisible()
    submit()
    fireEvent.click(await screen.findByRole('button', { name: 'Trotzdem freigeben' }))
    await screen.findByText('Fehler beim Speichern.')
    expect(await correction()).toBeChecked()
    submit()
    await waitFor(() => expect(onClose).toHaveBeenCalledTimes(1))
    expect(save.mock.calls[0][0]).toBe('/segments/seg/course')
    const bodies = save.mock.calls.map(([, opts]) => opts?.body as { geojson_track: string })
    expect(JSON.parse(bodies[0].geojson_track).coordinates.slice(1)).toEqual([
      [-179.999, 47],
      [-179.99, 47],
    ])
    expect(bodies[1]).toEqual({ ...bodies[0], version_change: { kind: 'correction' } })
    expect(bodies[2]).toEqual({ ...bodies[1], privacy_zone_confirmed: true })
    expect(bodies[3]).toEqual(bodies[2])
    expect(invalidate).toHaveBeenCalledWith({ queryKey: ['segment-versions'] })
    expect(screen.getByText(/Prüfe, ob Belag/)).toBeVisible()
  })
  it('reloads the faint course on conflict and requires another save and answer', async () => {
    setPhone(true)
    const { map, save, onClose } = openCourse()
    const fresh = [
      [12, 47],
      [12.001, 47.001],
    ]
    save
      .mockRejectedValueOnce(ask())
      .mockRejectedValueOnce(new ApiError(409, '', { code: 'segment_changed' }))
      .mockResolvedValueOnce({ ...segment, state: 'second', track_geojson: geo(fresh) })
      .mockRejectedValueOnce(ask('second'))
      .mockResolvedValueOnce(segment)
    trim()
    const draft = coordinates(mapData(map, 'course-preview'))
    submit()
    fireEvent.click(await correction())
    submit()
    await screen.findByText(/Dein Entwurf bleibt/)
    expect(coordinates(mapData(map, 'course-current'))).toEqual(fresh)
    expect(coordinates(mapData(map, 'course-preview'))).toEqual(draft)
    expect(save).toHaveBeenCalledTimes(3)
    submit()
    expect(await correction()).not.toBeChecked()
    expect(screen.getAllByRole('button', { name: 'Speichern' }).at(-1)).toBeDisabled()
    fireEvent.click(screen.getByRole('radio', { name: 'Ja, seit' }))
    expect(screen.getByRole('checkbox', { name: /Zeiten bleiben/ })).not.toBeChecked()
    submit()
    await waitFor(() => expect(onClose).toHaveBeenCalled())
    expect(save.mock.lastCall![1]?.body).toMatchObject({
      state: 'second',
      version_change: { kind: 'changed_since', comparable: false },
    })
  })
  it('keeps the day, note and comparison through date and network errors', async () => {
    const { save } = openCourse()
    trim()
    save
      .mockRejectedValueOnce(ask())
      .mockRejectedValueOnce(new ApiError(422, '', { code: 'segment_version_start_invalid', reason: 'future' }))
      .mockRejectedValueOnce(new Error('offline'))
    submit()
    await correction()
    fireEvent.change(screen.getByLabelText(/Notiz/), { target: { value: 'Umleitung' } })
    fireEvent.click(screen.getByRole('checkbox', { name: /Zeiten bleiben/ }))
    submit()
    await screen.findByText(/darf nicht in der Zukunft/)
    fireEvent.change(screen.getByLabelText('Gültig ab'), { target: { value: '2025-02-01' } })
    submit()
    await screen.findByText('Fehler beim Speichern.')
    expect(screen.getByLabelText(/Notiz/)).toHaveValue('Umleitung')
    expect(save.mock.lastCall![1]?.body).toMatchObject({
      version_change: { kind: 'changed_since', valid_from_day: '2025-02-01', note: 'Umleitung', comparable: true },
    })
  })
})
