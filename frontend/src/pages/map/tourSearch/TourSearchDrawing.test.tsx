import { act, cleanup, fireEvent, render, screen } from '@testing-library/react'
import { createRef, StrictMode } from 'react'
import { afterEach, expect, it, vi } from 'vitest'
import type { Map as MapLibreMap } from '@/lib/maplibre'
import { formatDistanceCompact } from '@/lib/units'
import { TourSearchDrawing, type DrawingLabels } from './TourSearchDrawing'
import type { DrawingControls } from './drawing'
import { captureViewport, type Selection } from './selection'
import { drawingView, ground, project } from './projection'

vi.mock('@/lib/maplibre', () => ({}))
vi.mock('@/lib/useUnitFormatters', () => ({
  useUnitFormatters: () => ({
    formatDistanceCompact: (meters: number, digits: number) =>
      formatDistanceCompact(meters, { units: 'imperial', locale: 'en' }, digits),
  }),
}))

afterEach(() => {
  cleanup()
  document.body.replaceChildren()
})

function setup(initial?: Selection) {
  const listeners = new Map<string, Set<(e: object) => void>>()
  const container = document.createElement('div')
  const canvas = document.createElement('canvas')
  canvas.tabIndex = 0
  canvas.style.cursor = 'help'
  canvas.getBoundingClientRect = () => new DOMRect(30, 40, 800, 600)
  container.append(canvas)
  document.body.append(container)
  const camera = { lng: 179.9, lat: 10, zoom: 8, pitch: 0, bearing: 0, width: 800 }
  const fitBounds = vi.fn()
  const map = {
    getCenter: () => camera,
    getZoom: () => camera.zoom,
    getPitch: () => camera.pitch,
    getRoll: () => 0,
    getBearing: () => camera.bearing,
    getVerticalFieldOfView: () => 36.87,
    getCanvas: () => canvas,
    getCanvasContainer: () => container,
    getContainer: () => ({ clientWidth: camera.width, clientHeight: 600 }),
    project: () => ({ x: camera.width / 2, y: 300 }),
    fitBounds,
    on(name: string, handler: (e: object) => void) {
      if (!listeners.has(name)) listeners.set(name, new Set())
      listeners.get(name)!.add(handler)
    },
    off(name: string, handler: (e: object) => void) {
      listeners.get(name)?.delete(handler)
    },
  } as unknown as MapLibreMap
  const emit = (name: string, x = 0, y = 0, originalEvent: object = {}) => {
    const e = {
      point: { x, y },
      originalEvent: { target: canvas, button: 0, ...originalEvent },
      preventDefault: vi.fn(),
    }
    act(() => listeners.get(name)?.forEach(fn => fn(e)))
    return e.preventDefault
  }
  const committed = vi.fn<(s: Selection) => void>(),
    invalid = vi.fn(),
    status = vi.fn()
  const labels: DrawingLabels = {
    handles: { center: 'Move', radius: 'Resize', 0: 'A', 1: 'B', 2: 'C', 3: 'D' },
    radius: d => 'r ' + d,
    sides: (...s) => s.join(' / '),
  }
  const ref = createRef<DrawingControls>()
  const initialSelection = initial ?? captureViewport(map)
  const element = (onCommit = committed) => (
    <StrictMode>
      <TourSearchDrawing
        ref={ref}
        map={map}
        initialSelection={initialSelection}
        labels={labels}
        onCommit={onCommit}
        onInvalid={invalid}
        onStatus={status}
      />
    </StrictMode>
  )
  const root = render(element())
  const down = (x: number, y: number) => emit('mousedown', x, y)
  const move = (x: number, y: number) => fireEvent.mouseMove(window, { buttons: 1, clientX: x + 30, clientY: y + 40 })
  const up = (x: number, y: number) => fireEvent.mouseUp(window, { clientX: x + 30, clientY: y + 40 })
  const tap = (x: number, y: number) => {
    down(x, y)
    up(x, y)
  }
  const finger = (x: number, y: number, identifier = 1) => ({ identifier, clientX: x + 30, clientY: y + 40 })
  const touch = (...touches: object[]) => emit('touchstart', 0, 0, { touches })
  const lift = (f: object) => fireEvent.touchEnd(canvas, { touches: [], changedTouches: [f] })
  const key = (key: string, repeat = false) => fireEvent.keyDown(canvas, { key, repeat })
  const start = (mode: 'circle' | 'rectangle') => act(() => ref.current!.start(mode))
  return {
    container,
    canvas,
    root,
    ref,
    initialSelection,
    element,
    emit,
    map,
    camera,
    fitBounds,
    listeners,
    committed,
    invalid,
    status,
    down,
    move,
    up,
    tap,
    finger,
    touch,
    lift,
    key,
    start,
  }
}

it('commits only at release, using its actual position, then gives the rest of the map back', () => {
  const t = setup()
  expect(t.down(300, 220)).not.toHaveBeenCalled()
  t.start('circle')
  expect(t.down(300, 220)).toHaveBeenCalled()
  t.move(420, 220)
  expect(screen.getByRole('status')).toHaveTextContent(/r .* mi/)
  expect(t.committed).not.toHaveBeenCalled()
  t.up(440, 220)
  expect(t.committed).toHaveBeenCalledTimes(1)
  const circle = t.committed.mock.calls[0][0]
  expect(circle.kind).toBe('circle')
  expect(screen.getByRole('button', { name: 'Resize' })).toHaveStyle({ left: '440px' })
  expect(t.down(360, 220)).not.toHaveBeenCalled()
  expect(t.down(304, 222)).toHaveBeenCalled()
  t.move(380, 312)
  t.up(404, 322)
  const next = t.committed.mock.calls[1][0]
  if (circle.kind !== 'circle' || next.kind !== 'circle') throw Error()
  expect(next.area.radiusM).toBe(circle.area.radiusM)
  const pixel = project(drawingView(t.map), ground(next.area.center))!
  expect(pixel.x).toBeCloseTo(400)
  expect(pixel.y).toBeCloseTo(320)
})

it('preserves the original geographic selection on a failed replacement, resize and fit', () => {
  const t = setup()
  t.start('rectangle')
  t.tap(100, 100)
  t.emit('mousemove', 600, 450)
  expect(screen.getByRole('status').textContent?.split(' / ')).toHaveLength(4)
  t.tap(600, 450)
  expect(t.committed).toHaveBeenCalledTimes(1)
  expect(t.emit('dblclick')).toHaveBeenCalled()
  t.start('rectangle')
  t.down(300, 300)
  t.up(300, 500)
  expect(t.invalid).toHaveBeenCalledWith('rectangle')
  t.key('Escape')
  expect(screen.getAllByRole('button')).toHaveLength(5)
  Object.assign(t.camera, { pitch: 40, bearing: 50, width: 620 })
  t.emit('resize')
  act(() => t.ref.current!.fit(45))
  expect(t.fitBounds).toHaveBeenCalledTimes(1)
  expect(t.committed).toHaveBeenCalledTimes(1)
  Object.assign(t.camera, { pitch: 80, bearing: 90 })
  t.emit('move')
  act(() => t.ref.current!.capture())
  expect(t.invalid).toHaveBeenCalledWith('viewport')
  expect(t.committed).toHaveBeenCalledTimes(1)
  t.camera.pitch = 0
  t.emit('move')
  act(() => t.ref.current!.capture())
  expect(t.committed.mock.calls[1][0]).toEqual(captureViewport(t.map))
})

it('cancels the press on a second finger, passes the pinch through and accepts two later taps', () => {
  const t = setup()
  const a = t.finger(300, 300),
    b = t.finger(500, 400),
    other = t.finger(310, 320, 2)
  t.start('rectangle')
  expect(t.touch(a)).toHaveBeenCalled()
  fireEvent.touchMove(t.canvas, { touches: [b] })
  expect(t.touch(b, other)).not.toHaveBeenCalled()
  t.lift(other)
  t.lift(b)
  expect(t.committed).not.toHaveBeenCalled()
  t.touch(a)
  expect(t.lift(a)).toBe(false)
  t.touch(b)
  t.lift(b)
  expect(t.committed).toHaveBeenCalledTimes(1)
  expect(t.touch(t.finger(315, 300))).toHaveBeenCalled()
  fireEvent.touchMove(t.canvas, { touches: [t.finger(370, 300)] })
  fireEvent.touchCancel(t.canvas)
  t.lift(b)
  expect(t.committed).toHaveBeenCalledTimes(1)
  expect(t.touch(t.finger(350, 320))).not.toHaveBeenCalled()
})

it('supports a keyboard-only area across the date line and labelled handle replacement', () => {
  const t = setup()
  t.start('rectangle')
  expect(t.canvas).toHaveFocus()
  expect(t.key('Enter')).toBe(false)
  expect(t.key('ArrowRight')).toBe(true)
  Object.assign(t.camera, { lng: -179.9, lat: 10.15 })
  t.emit('move')
  t.key('Enter', true)
  expect(t.committed).not.toHaveBeenCalled()
  t.key('Enter')
  const rect = t.committed.mock.calls[0][0]
  if (rect.kind !== 'rectangle') throw Error()
  expect(rect.area.points[2][0] - rect.area.points[0][0]).toBeCloseTo(0.2)
  fireEvent.click(screen.getByRole('button', { name: 'C' }))
  expect(t.canvas).toHaveFocus()
  t.camera.lng = -179.7
  t.emit('move')
  t.key('Enter')
  const next = t.committed.mock.calls[1][0]
  if (next.kind !== 'rectangle') throw Error()
  expect(next.area.points[0]).toEqual(rect.area.points[0])
  expect(next.area.points[2][0]).toBeCloseTo(180.3)
})

it('leaves Escape to the host only after the current change and draft have gone', () => {
  const t = setup()
  t.start('circle')
  t.tap(215, 230)
  t.down(450, 350)
  t.move(460, 360)
  expect(t.key('Escape')).toBe(false)
  t.up(460, 360)
  expect(t.status).toHaveBeenLastCalledWith({ kind: 'draw', mode: 'circle', anchored: true })
  expect(t.key('Escape')).toBe(false)
  expect(t.key('Escape')).toBe(true)
  expect(t.committed).not.toHaveBeenCalled()
  expect(t.down(220, 200)).not.toHaveBeenCalled()
})

it('survives rerenders and drops listeners, cursor and pending release when closed', () => {
  const t = setup()
  t.start('circle')
  t.down(100, 120)
  const second = vi.fn()
  t.root.rerender(t.element(second))
  t.up(220, 230)
  expect(second).toHaveBeenCalledTimes(1)
  expect(t.committed).not.toHaveBeenCalled()
  t.down(100, 120)
  t.move(155, 160)
  fireEvent.blur(window)
  t.up(170, 170)
  expect(second).toHaveBeenCalledTimes(1)
  t.down(100, 120)
  t.move(155, 160)
  t.root.unmount()
  t.up(160, 170)
  expect(second).toHaveBeenCalledTimes(1)
  expect(t.container.children).toHaveLength(1)
  expect(t.canvas.style.cursor).toBe('help')
  expect(t.canvas.classList.contains('tour-search-active')).toBe(false)
  for (const set of t.listeners.values()) expect(set.size).toBe(0)
  expect(t.key('Escape')).toBe(true)
})

it('prevents an interrupted tap from starting over, while leaving modal input and modified presses alone', () => {
  const t = setup()
  t.start('circle')
  const finger = t.finger(300, 300)
  t.touch(finger)
  t.key('Escape')
  expect(t.lift(finger)).toBe(false)
  expect(t.status).toHaveBeenLastCalledWith({ kind: 'draw', mode: 'circle', anchored: false })
  expect(t.emit('mousedown', 200, 200, { ctrlKey: true })).not.toHaveBeenCalled()
  const modal = document.createElement('div')
  modal.setAttribute('aria-modal', 'true')
  document.body.append(modal)
  expect(t.down(300, 300)).not.toHaveBeenCalled()
  expect(t.key('Escape')).toBe(true)
  modal.remove()
  t.touch(finger)
  fireEvent.touchMove(t.canvas, { touches: [t.finger(400, 300)] })
  expect(t.committed).not.toHaveBeenCalled()
  t.lift(t.finger(470, 300))
  expect(t.committed).toHaveBeenCalledTimes(1)
  expect(screen.getByRole('button', { name: 'Resize' })).toHaveStyle({ left: '470px' })
})

it('keeps a continuous keyboard path beyond half a world when drawing and moving a corner', () => {
  const t = setup()
  Object.assign(t.camera, { lng: 0, zoom: 2 })
  t.emit('move')
  t.start('rectangle')
  t.key('Enter')
  function pan(longitudes: number[]) {
    for (const lng of longitudes) {
      t.key('ArrowRight')
      Object.assign(t.camera, { lng, lat: 12 })
      t.emit('move')
    }
    t.key('Enter')
  }
  pan([60, 120, 179, -179])
  const first = t.committed.mock.calls[0][0]
  if (first.kind !== 'rectangle') throw Error()
  expect(first.area.points[2][0]).toBeCloseTo(181)
  fireEvent.click(screen.getByRole('button', { name: 'C' }))
  pan([-100, -30, 2])
  const edited = t.committed.mock.calls[1][0]
  if (edited.kind !== 'rectangle') throw Error()
  expect(edited.area.points[0]).toEqual(first.area.points[0])
  expect(edited.area.points[2][0]).toBeCloseTo(362)
})
