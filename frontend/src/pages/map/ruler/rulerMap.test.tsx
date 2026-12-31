import { validateStyleMin } from '@maplibre/maplibre-gl-style-spec'
import { act, cleanup, fireEvent, render, renderHook } from '@testing-library/react'
import { Point as Pixel, type Map as MapLibreMap, type LayerSpecification, type SourceSpecification } from 'maplibre-gl'
import type { ComponentProps } from 'react'
import { afterEach, expect, it, vi } from 'vitest'
import { ANONYMOUS_USER_ID } from '@/providers/UserProvider'
import { useRulerEditor } from './useRulerEditor'
import { RulerMap } from './RulerMap'
import { confirmedFeatures, line } from './rulerMapData'

vi.mock('@/lib/maplibre', () => ({ Point: Pixel }))
vi.mock('@/lib/accentColor', () => ({ useAccentColor: () => ({ accent: { shade500: '#125689' } }) }))

afterEach(cleanup)

const points = [
  { lng: 10, lat: 20 },
  { lng: 80, lat: 30 },
]
const leg = { path: points, length: 10, approaches: [] }

function setup() {
  const handlers = new Map<string, Set<(event: object) => void>>()
  const canvas = document.createElement('canvas')
  const container = document.createElement('div')
  container.append(canvas)
  container.getBoundingClientRect = canvas.getBoundingClientRect = () => new DOMRect(0, 0, 200, 100)
  const layers = new Map<string, LayerSpecification>()
  const sources = new Map<string, SourceSpecification>()
  const writes = new Map<string, ReturnType<typeof vi.fn>>()
  const map = {
    on(event: string, fn: (data: object) => void) {
      if (!handlers.has(event)) handlers.set(event, new Set())
      handlers.get(event)!.add(fn)
    },
    off(event: string, fn: (data: object) => void) {
      handlers.get(event)?.delete(fn)
    },
    getCanvas: () => canvas,
    getCanvasContainer: () => container,
    unproject: (p: Pixel | [number, number]) => (Array.isArray(p) ? { lng: p[0], lat: p[1] } : { lng: p.x, lat: p.y }),
    project: ([x, y]: [number, number]) => new Pixel(x, y),
    doubleClickZoom: { enable: vi.fn(), disable: vi.fn() },
    addSource(id: string, source: SourceSpecification) {
      sources.set(id, source)
      writes.set(id, vi.fn())
    },
    getSource: (id: string) => (sources.has(id) ? { setData: writes.get(id) } : undefined),
    removeSource: (id: string) => sources.delete(id),
    addLayer: (l: LayerSpecification) => layers.set(l.id, l),
    removeLayer: (id: string) => layers.delete(id),
    getLayer: (id: string) => layers.get(id),
    getLayersOrder: () => [...layers.keys()],
    setFilter: vi.fn(),
    queryRenderedFeatures: vi.fn(() => [] as { properties: { index: number } }[]),
  }
  const callbacks = {
    onDragStart: vi.fn(),
    onDragEnd: vi.fn(),
    onTarget: vi.fn(),
    onPlace: vi.fn(),
    onSelect: vi.fn(),
    onCrosshair: vi.fn(),
    onPointer: vi.fn(),
  }
  const props: ComponentProps<typeof RulerMap> = {
    map: map as unknown as MapLibreMap,
    styleVersion: 1,
    active: true,
    points,
    legs: [leg],
    selection: null,
    placement: { kind: 'append' },
    hover: null,
    highlight: [],
    ring: null,
    preview: [],
    crosshair: false,
    readout: null,
    pointer: null,
    ...callbacks,
  }
  const view = render(<RulerMap {...props} />)
  const update = (patch: Partial<typeof props>) => view.rerender(<RulerMap {...Object.assign(props, patch)} />)
  const emit = (type: string, x = 0, y = 0, originalEvent: object = {}, sourceId?: string) => {
    const event = {
      sourceId,
      point: new Pixel(x, y),
      lngLat: { lng: x, lat: y },
      originalEvent: { target: canvas, button: 0, timeStamp: 100, ...originalEvent },
      preventDefault: vi.fn(),
    }
    act(() => {
      for (const handler of [...(handlers.get(type) ?? [])]) handler(event)
    })
    return event
  }
  const click = (x: number, y: number) => {
    emit('mousedown', x, y)
    fireEvent.mouseUp(window)
    emit('click', x, y)
  }
  return { ...callbacks, update, emit, click, map, canvas, sources, layers, writes, view }
}

it('picks a point before a leg and a leg before appending, except during an explicit correction', () => {
  const { map, click, onSelect, onPlace, update } = setup()
  map.queryRenderedFeatures.mockReturnValue([{ properties: { index: 0 } }])
  click(10, 20)
  expect(onSelect).toHaveBeenLastCalledWith({ kind: 'point', index: 0 })
  click(50, 25)
  expect(onSelect).toHaveBeenLastCalledWith({ kind: 'leg', index: 0 })
  expect(onPlace).not.toHaveBeenCalled()
  update({ placement: { kind: 'insert', index: 0 } })
  click(50, 25)
  update({ placement: { kind: 'move', index: 1 } })
  click(10, 20)
  expect(onPlace.mock.calls).toEqual([[{ lng: 50, lat: 25 }], [points[0]]])
})

it('uses the same point and leg hits for preview, cursor, Enter and click', () => {
  const { canvas, map, emit, click, onTarget, onSelect, onPlace } = setup()
  emit('mousemove', 21, 20)
  expect(onTarget).toHaveBeenLastCalledWith({ lng: 21, lat: 20 })
  expect(canvas.style.cursor).toBe('crosshair')
  emit('mousemove', 19, 20)
  expect(onTarget).toHaveBeenLastCalledWith(null)
  expect(canvas.style.cursor).toBe('grab')
  fireEvent.keyDown(canvas, { key: 'Enter' })
  click(19, 20)
  map.queryRenderedFeatures.mockReturnValue([{ properties: { index: 0 } }])
  emit('mousemove', 50, 25)
  expect(onTarget).toHaveBeenLastCalledWith(null)
  expect(canvas.style.cursor).toBe('pointer')
  fireEvent.keyDown(canvas, { key: 'Enter' })
  click(50, 25)
  const point = { kind: 'point', index: 0 }
  const segment = { kind: 'leg', index: 0 }
  expect(onSelect.mock.calls).toEqual([[point], [point], [segment], [segment]])
  expect(onPlace).not.toHaveBeenCalled()
})

it('refreshes the hit under a stationary mouse after confirming and undoing a point', () => {
  const { canvas, emit, update, onTarget, onSelect, onPlace } = setup()
  const next = { lng: 55, lat: 60 }
  emit('mousemove', 55, 60)
  fireEvent.keyDown(canvas, { key: 'Enter' })
  update({ points: [...points, next] })
  expect(canvas.style.cursor).toBe('grab')
  expect(onTarget).toHaveBeenLastCalledWith(null)
  fireEvent.keyDown(canvas, { key: 'Enter' })
  expect(onSelect).toHaveBeenCalledWith({ kind: 'point', index: 2 })
  expect(onPlace.mock.calls).toEqual([[next]])
  update({ points })
  expect(onTarget).toHaveBeenLastCalledWith(next)
})

it.each([
  ['empty map', 55, 60],
  ['held point', 10, 20],
] as const)('disarms the %s on Escape before resuming placement for a single point', (_, x, y) => {
  const { result } = renderHook(() => useRulerEditor(ANONYMOUS_USER_ID, false))
  act(() => result.current.fromMenu(points[0], true))
  act(() => result.current.select({ kind: 'point', index: 0 }))
  const { emit, update, click, onPlace, onSelect, onDragStart } = setup()
  update({
    points: result.current.value.points,
    legs: [],
    placement: null,
    cancelGesture: result.current.cancelGesture,
  })
  emit('mousedown', x, y)
  fireEvent.keyDown(document, { key: 'Escape' })
  expect(result.current.selection).toBeNull()
  expect(result.current.placement?.kind).toBe('append')
  update({ placement: result.current.placement })
  if (x === 10) fireEvent.mouseMove(window, { clientX: 35, clientY: 40, buttons: 1 })
  fireEvent.mouseUp(window)
  emit('click', x, y)
  expect(onPlace).not.toHaveBeenCalled()
  expect(onSelect).not.toHaveBeenCalled()
  expect(onDragStart).not.toHaveBeenCalled()
  click(65, 60)
  expect(onPlace).toHaveBeenCalledExactlyOnceWith({ lng: 65, lat: 60 })
})

it.each(['undo', 'redo'])('cancels a held point before the drag threshold without consuming %s', operation => {
  const { result } = renderHook(() => useRulerEditor(ANONYMOUS_USER_ID, false))
  act(() => result.current.fromMenu(points[0], true))
  act(() => result.current.place(points[1]))
  const third = { lng: 120, lat: 35 }
  const redo = operation === 'redo'
  if (redo) {
    act(() => result.current.place(third))
    act(() => result.current.undo())
  }
  const { emit, update, onDragStart, onDragEnd, onSelect, onPlace } = setup()
  onDragStart.mockImplementation(result.current.dragStart)
  onDragEnd.mockImplementation(result.current.dragEnd)
  update({ points: result.current.value.points, cancelGesture: result.current.cancelGesture })
  emit('mousedown', 80, 30)
  fireEvent.mouseMove(window, { clientX: 82, clientY: 30, buttons: 1 })
  const shortcut = () => fireEvent.keyDown(document, { key: 'z', ctrlKey: true, shiftKey: redo })
  shortcut()
  update({ points: result.current.value.points })
  fireEvent.mouseMove(window, { clientX: 90, clientY: 40, buttons: 1 })
  fireEvent.mouseUp(window)
  emit('click', 90, 40)
  expect(onDragStart).not.toHaveBeenCalled()
  expect(onDragEnd).not.toHaveBeenCalled()
  expect(onSelect).not.toHaveBeenCalled()
  expect(onPlace).not.toHaveBeenCalled()
  expect(result.current.value.points).toEqual(points)
  shortcut()
  expect(result.current.value.points).toEqual(redo ? [...points, third] : [points[0]])
})

it('discards a held point when the confirmed line changes before dragging', () => {
  const { emit, update, onDragStart, onSelect, onPlace } = setup()
  emit('mousedown', 80, 30)
  update({ points: [points[0]], legs: [] })
  fireEvent.mouseMove(window, { clientX: 90, clientY: 40, buttons: 1 })
  fireEvent.mouseUp(window)
  emit('click', 90, 40)
  expect(onDragStart).not.toHaveBeenCalled()
  expect(onSelect).not.toHaveBeenCalled()
  expect(onPlace).not.toHaveBeenCalled()
})

it('rejects stray clicks, rotation and a pan returning to its origin, and wraps a real click', () => {
  const { emit, click, onPlace } = setup()
  emit('click', 50, 50)
  emit('mousedown', 50, 50, { ctrlKey: true })
  emit('click', 50, 50)
  emit('mousedown', 50, 50)
  emit('movestart')
  emit('click', 50, 50)
  click(182, 50)
  emit('click', 182, 50, { detail: 2 })
  expect(onPlace.mock.calls).toEqual([[{ lng: -178, lat: 50 }]])
})

it.each(['release', 'blur', 'cancel', 'undo'])('finishes a direct drag once on %s and absorbs its click', how => {
  const { emit, update, canvas, onDragStart, onTarget, onDragEnd, onPlace, onSelect } = setup()
  expect(emit('mousedown', 12, 20).preventDefault).toHaveBeenCalled()
  fireEvent.mouseMove(window, { clientX: 32, clientY: 40, buttons: 1 })
  expect(onDragStart).toHaveBeenCalledWith(0)
  update({ placement: { kind: 'move', index: 0 } })
  emit('movestart')
  emit('resize')
  expect(onTarget).toHaveBeenLastCalledWith({ lng: 30, lat: 40 })
  if (how === 'blur') fireEvent.blur(window)
  if (how === 'cancel') fireEvent.pointerCancel(canvas)
  if (how === 'undo') update({ placement: null })
  fireEvent.mouseUp(window)
  emit('click', 32, 40)
  expect(onDragEnd.mock.calls).toEqual([[how === 'release' ? { lng: 30, lat: 40 } : null]])
  expect(onPlace).not.toHaveBeenCalled()
  expect(onSelect).not.toHaveBeenCalled()
})

it('uses the visible mouse or centre target once, keeping touch navigation free of placements', () => {
  const { canvas, emit, click, update, onCrosshair, onTarget, onPlace, onSelect } = setup()
  emit('mousemove', 60, 40)
  fireEvent.keyDown(canvas, { key: 'Enter' })
  fireEvent.keyDown(canvas, { key: 'Enter', repeat: true })
  fireEvent.mouseLeave(canvas)
  expect(onTarget).toHaveBeenLastCalledWith(null)
  emit('touchstart', 50, 50, { targetTouches: [{ clientX: 50, clientY: 50, identifier: 1 }] })
  expect(onCrosshair).toHaveBeenLastCalledWith(true)
  update({ crosshair: true })
  emit('move')
  expect(onTarget).toHaveBeenLastCalledWith({ lng: 100, lat: 50 })
  emit('touchend')
  click(50, 50)
  click(10, 20)
  expect(onSelect).toHaveBeenCalledWith({ kind: 'point', index: 0 })
  fireEvent.keyDown(canvas, { key: 'ArrowUp' })
  fireEvent.keyDown(canvas, { key: 'Enter' })
  expect(onPlace.mock.calls).toEqual([[{ lng: 60, lat: 40 }], [{ lng: 100, lat: 50 }]])
})

it('keeps confirmed geometry independent of hover, restores it after a style change, and detaches input while passive', () => {
  const { canvas, click, update, view, writes, layers, sources, onPlace } = setup()
  expect(validateStyleMin({ version: 8, sources: Object.fromEntries(sources), layers: [...layers.values()] })).toEqual(
    [],
  )
  const first = writes.get('ruler-confirmed')!
  update({ preview: [points], hover: points[0] })
  expect(first).toHaveBeenCalledTimes(1)
  layers.clear()
  sources.clear()
  update({ styleVersion: 2, active: false })
  expect(writes.get('ruler-confirmed')).not.toBe(first)
  expect(writes.get('ruler-confirmed')).toHaveBeenCalledWith(first.mock.calls[0][0])
  expect(writes.get('ruler-preview')).toHaveBeenLastCalledWith(expect.objectContaining({ features: [] }))
  click(50, 50)
  fireEvent.keyDown(canvas, { key: 'Enter' })
  expect(onPlace).not.toHaveBeenCalled()
  view.unmount()
  expect(layers.size + sources.size).toBe(0)
})

it('takes the short arc across the dateline for lines and fills, retaining the curve', () => {
  const ring = [
    { lng: 179, lat: 60 },
    { lng: -179, lat: 60 },
    { lng: 180, lat: 61 },
  ]
  const path = line(ring.slice(0, 2), 'line').geometry.coordinates
  expect(path.at(-1)).toEqual([181, 60])
  expect(path[Math.floor(path.length / 2)][1]).toBeGreaterThan(60)
  const polygon = confirmedFeatures([], [], ring)[0].geometry as GeoJSON.Polygon
  expect(polygon.coordinates[0].every(([x]) => x >= 179 && x <= 181)).toBe(true)
  expect(polygon.coordinates[0].at(-1)).toEqual([179, 60])
})

it('preserves every bend while keeping approaches and gaps out of solid strokes', () => {
  const path = Array.from({ length: 10003 }, (_, i) => ({ lng: i / 100000, lat: (i % 2) / 100000 }))
  const approaches = [path.slice(0, 2), path.slice(-2)]
  const features = confirmedFeatures(
    [],
    [
      { ...leg, path, approaches },
      { ...leg, pending: true },
      { ...leg, error: 'fallback' },
    ],
    null,
  )
  expect(features.map(f => f.properties?.kind)).toEqual(['approach', 'approach', 'line', 'pending', 'gap'])
  const route = features[2].geometry as GeoJSON.LineString
  expect(route.coordinates).toHaveLength(path.length - 2)
  expect(route.coordinates[0]).toEqual([path[1].lng, path[1].lat])
  expect(route.coordinates.at(-1)).toEqual([path.at(-2)!.lng, path.at(-2)!.lat])
})

it('ignores a late tap from the opening menu and leaves a dialog in charge of the keyboard', () => {
  const { emit, canvas, onPlace, onSelect } = setup()
  emit('mousedown', 55, 60)
  emit('click', 55, 60, { pointerType: 'touch' })
  const modal = document.createElement('div')
  modal.setAttribute('aria-modal', 'true')
  document.body.append(modal)
  try {
    fireEvent.keyDown(canvas, { key: 'Enter' })
    emit('mousedown', 55, 60)
    emit('click', 55, 60)
    expect(onSelect).not.toHaveBeenCalled()
    expect(onPlace).not.toHaveBeenCalled()
  } finally {
    modal.remove()
  }
})

it('moves a repeated-world point in that copy, even when crossing the dateline', () => {
  const { emit, update, onDragEnd, onTarget } = setup()
  update({ points: [{ lng: 178, lat: 10 }], legs: [] })
  emit('mousedown', -182, 10)
  fireEvent.mouseMove(window, { clientX: -175, clientY: 20, buttons: 1 })
  expect(onTarget).toHaveBeenLastCalledWith({ lng: -175, lat: 20 })
  fireEvent.mouseUp(window)
  expect(onDragEnd).toHaveBeenCalledWith({ lng: -175, lat: 20 })
})

it('refreshes at the release pixel after panning even without intermediate map mousemove events', () => {
  const { emit, onTarget, onPlace } = setup()
  emit('mousemove', 42, 30)
  emit('mousedown', 42, 30)
  emit('movestart')
  emit('mouseup', 128, 22)
  emit('move')
  emit('click', 128, 22)
  expect(onTarget).toHaveBeenLastCalledWith({ lng: 128, lat: 22 })
  expect(onPlace).not.toHaveBeenCalled()
})

it('refreshes the stationary pointer once a new path is rendered below it', () => {
  const { emit, map, update, onTarget } = setup()
  emit('mousemove', 50, 25)
  update({ legs: [{ ...leg }] })
  expect(onTarget).toHaveBeenLastCalledWith({ lng: 50, lat: 25 })
  map.queryRenderedFeatures.mockReturnValue([{ properties: { index: 0 } }])
  emit('sourcedata', 0, 0, {}, 'ruler-confirmed')
  emit('render')
  expect(onTarget).toHaveBeenLastCalledWith(null)
  onTarget.mockClear()
  emit('sourcedata', 0, 0, {}, 'ruler-preview')
  emit('render')
  expect(onTarget).not.toHaveBeenCalled()
})

it('places the readout beside the pointer, inside the map and only for mouse placement', () => {
  const { map, update } = setup()
  const readout = () => map.getCanvasContainer().querySelector<HTMLElement>('[data-testid="ruler-cursor-readout"]')
  const size = (name: 'offsetWidth' | 'offsetHeight', value: number) =>
    vi.spyOn(HTMLElement.prototype, name, 'get').mockReturnValue(value)
  const width = size('offsetWidth', 50)
  const height = size('offsetHeight', 20)
  try {
    update({ readout: '3.45 km' })
    expect(readout()).toBeNull()
    update({ pointer: { x: 20, y: 30 } })
    expect(readout()?.textContent).toBe('3.45 km')
    expect(readout()?.style.transform).toBe('translate(34px, 44px)')
    // Both edges would clip the label: 150 + 14 + 50 > 200 and 80 + 14 + 20 > 100.
    update({ pointer: { x: 150, y: 80 } })
    expect(readout()?.style.transform).toBe('translate(86px, 46px)')
    for (const patch of [{ crosshair: true }, { placement: null }, { active: false }]) {
      update({ crosshair: false, placement: { kind: 'append' }, active: true })
      expect(readout()).not.toBeNull()
      update(patch)
      expect(readout()).toBeNull()
    }
  } finally {
    width.mockRestore()
    height.mockRestore()
  }
})

it('withholds hidden pointer updates and restores the stationary pointer when placement resumes', () => {
  const { emit, update, onPointer, onTarget } = setup()
  update({ placement: null })
  emit('mousemove', 60, 40)
  expect(onPointer).toHaveBeenLastCalledWith(null)
  expect(onTarget).toHaveBeenLastCalledWith(null)

  update({ placement: { kind: 'append' } })
  expect(onPointer).toHaveBeenLastCalledWith(expect.objectContaining({ x: 60, y: 40 }))
  expect(onTarget).toHaveBeenLastCalledWith({ lng: 60, lat: 40 })

  update({ crosshair: true })
  expect(onPointer).toHaveBeenLastCalledWith(null)
})

it('reports the pointer over points too, follows a dragged point and withholds it during a pan', () => {
  const { canvas, emit, update, onPointer } = setup()
  emit('mousemove', 60, 40)
  expect(onPointer).toHaveBeenLastCalledWith(expect.objectContaining({ x: 60, y: 40 }))
  emit('mousemove', 10, 20)
  expect(onPointer).toHaveBeenLastCalledWith(expect.objectContaining({ x: 10, y: 20 }))
  emit('move', 0, 0, { buttons: 1 })
  expect(onPointer).toHaveBeenLastCalledWith(null)
  // A path rendered during the pan must not bring the value back.
  emit('sourcedata', 0, 0, {}, 'ruler-confirmed')
  emit('render')
  expect(onPointer).toHaveBeenLastCalledWith(null)
  emit('mouseup', 90, 50)
  expect(onPointer).toHaveBeenLastCalledWith(expect.objectContaining({ x: 90, y: 50 }))
  emit('move')
  expect(onPointer).toHaveBeenLastCalledWith(expect.objectContaining({ x: 90, y: 50 }))
  fireEvent.mouseLeave(canvas)
  expect(onPointer).toHaveBeenLastCalledWith(null)
  emit('mousedown', 12, 20)
  fireEvent.mouseMove(window, { clientX: 32, clientY: 140, buttons: 1 })
  update({ placement: { kind: 'move', index: 0 } })
  fireEvent.mouseLeave(canvas)
  emit('move', 0, 0, { buttons: 1 })
  expect(onPointer).toHaveBeenLastCalledWith({ x: 30, y: 140 })
})
