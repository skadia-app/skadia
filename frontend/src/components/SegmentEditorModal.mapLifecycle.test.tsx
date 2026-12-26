import { testHeatmapLoads } from '@/test/heatmapTiles'
import { readFileSync } from 'node:fs'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { Point, type LayerSpecification, type SourceSpecification, type StyleSpecification } from 'maplibre-gl'
import { MemoryRouter } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '@/api/client'
import type { LapPreview } from '@/api/segments'
import { ToastProvider } from '@/lib/toast'
import { ToastContainer } from './Toast'
import { COMPACT_QUERY } from './segment-editor/useDetailsSheet'
import SegmentEditorModal, { type SegmentEditorModalProps } from './SegmentEditorModal'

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
  getCanvas = () => this.canvas
  getCanvasContainer = () => this.canvas
  hasImage = () => false
  addImage = () => {}
  resize = () => {}
  fitBounds = () => {}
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
vi.mock('@/providers/UserProvider', () => ({ useUser: () => ({ locale: 'de', units: 'metric' }) }))
// The track chart requires a canvas renderer; this test asserts the actual map preview instead.
vi.mock('./segment-editor/TrackModeBottomBar', () => ({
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
    expect(coordinates(line).length).toBeGreaterThan(3)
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

  it('makes the selected point a corner, deletes it, and takes both back', () => {
    const { map } = openWithDeferredStyle('draw')
    drawPoints(map, [12, 47], [12.01, 47], [12.01, 46.99])
    const smooth = coordinates(mapData(map, 'drawn-line'))
    fireEvent.click(button('Fertig'))
    act(() => void map.emit('click', 12.01, 47))

    fireEvent.click(button('Ecke'))
    expect(button('Ecke')).toHaveAttribute('aria-pressed', 'true')
    const sharp = coordinates(mapData(map, 'drawn-line'))
    expect(sharp).not.toEqual(smooth)
    expect(sharp.every(([lng, lat]) => Math.abs(lng - 12.01) < 1e-9 || Math.abs(lat - 47) < 1e-9)).toBe(true)

    fireEvent.click(button('Punkt löschen'))
    expect(pointPositions(map)).toHaveLength(2)
    fireEvent.click(button('Rückgängig: Punkt gelöscht'))
    fireEvent.click(button('Rückgängig: Ecke gesetzt'))
    expect(coordinates(mapData(map, 'drawn-line'))).toEqual(smooth)
    fireEvent.click(button('Wiederholen: Ecke gesetzt'))
    expect(coordinates(mapData(map, 'drawn-line'))).toEqual(sharp)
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
    expect(pointPositions(map)[1]).toEqual([12.02, 46.98])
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

  it('refuses the 501st point and says so', () => {
    const { map } = openWithDeferredStyle('draw')
    act(() => {
      for (let i = 0; i < 500; i++) map.emit('click', 12 + i / 1000, 47)
    })
    expect(screen.getByText('Mehr als 500 Punkte sind nicht möglich.')).toBeVisible()
    act(() => void map.emit('click', 13, 48))
    expect(screen.getByText(/^500 Punkte/)).toBeVisible()
  })

  it('saves the smooth line', async () => {
    const onSuccess = vi.fn()
    const { map } = openWithDeferredStyle('draw', { onSuccess })
    drawPoints(map, [12, 47])
    expect(save()).toBeDisabled()
    drawPoints(map, [12.01, 47], [12.01, 46.99])
    fireEvent.change(screen.getByPlaceholderText('Segmentname'), { target: { value: 'Test line' } })
    fireEvent.click(save())

    await waitFor(() => expect(onSuccess).toHaveBeenCalled())
    expect(savedLine()).toEqual(coordinates(mapData(map, 'drawn-line')))
    expect(savedLine().length).toBeGreaterThan(100)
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
    fireEvent.mouseMove(window, { clientX: 300, clientY: 300, buttons: 1 })
    fireEvent.mouseUp(window)
    expect(pointPositions(map)).toEqual([
      [12, 47],
      [12.01, 47],
    ])
  })

  it('keeps the arrow keys away from a point that is being dragged', () => {
    const { map } = openWithDeferredStyle('draw')
    drawPoints(map, [12, 47], [12.01, 47])
    startDrag(map, [12.01, 47], [12.02, 46.98])
    // The map must not get the key either, or it would move below the point.
    expect(fireEvent.keyDown(document.body, { key: 'ArrowDown' })).toBe(false)
    expect(pointPositions(map)[1]).toEqual([12.02, 46.98])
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
      for (let i = 1; i < 500; i++) map.emit('click', 12 + i / 1000, 47)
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
    const heatmapFirst = [...Array(5).fill('heatmap'), ...Array(7).fill('drawn')]
    fireEvent.click(button('Heatmap'))
    expect(order()).toEqual(heatmapFirst)
    drawPoints(map, [12, 47], [12.01, 47])
    changeStyle()
    expect(order()).toEqual(heatmapFirst)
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
