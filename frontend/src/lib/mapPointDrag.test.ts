import { fireEvent } from '@testing-library/react'
import { Point, type Map as MapLibreMap } from 'maplibre-gl'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { attachPointDrag, type PointDrag } from './mapPointDrag'

vi.mock('@/lib/maplibre', () => ({ Point }))

type Listener = (event: object) => void

/** One degree is one pixel, and there is a single point at 100, 100. */
function setUp() {
  const listeners = new Set<[event: string, listener: Listener]>()
  const container = document.createElement('div')
  container.getBoundingClientRect = () => new DOMRect(20, 10, 400, 400)
  const map = {
    on: (event: string, listener: Listener) => listeners.add([event, listener]),
    off: (event: string, listener: Listener) => {
      for (const entry of listeners) if (entry[0] === event && entry[1] === listener) listeners.delete(entry)
    },
    project: ([x, y]: [number, number]) => new Point(x, y),
    unproject: ({ x, y }: Point) => ({ lng: x, lat: y }),
    getCanvasContainer: () => container,
  }
  const calls = { onDragStart: vi.fn(), onDrag: vi.fn(), onDragEnd: vi.fn(), onDragCancel: vi.fn(), onClick: vi.fn() }
  const pointAt = vi.fn((at: Point, _touch: boolean) =>
    at.dist(new Point(100, 100)) < 10 ? { id: 'a', lngLat: [100, 100] as [number, number] } : null,
  )
  const drag = attachPointDrag<string>(map as unknown as MapLibreMap, { pointAt, ...calls })
  /** A finger on the map, which begins 20 pixels from the left and 10 from the top of the window. */
  const finger = (x: number, y: number, identifier = 0) => ({ identifier, clientX: x + 20, clientY: y + 10 })
  const emit = (event: string, x: number, y: number, originalEvent: object = {}) => {
    const mapEvent = {
      point: new Point(x, y),
      originalEvent: {
        button: 0,
        targetTouches: [finger(x, y)],
        timeStamp: 0,
        cancelable: true,
        preventDefault: vi.fn(),
        ...originalEvent,
      },
      preventDefault: vi.fn(),
    }
    for (const [name, listener] of [...listeners]) if (name === event) listener(mapEvent)
    return mapEvent
  }
  return { ...calls, pointAt, drag, emit, finger, listeners }
}

let test: ReturnType<typeof setUp>
let drag: PointDrag

beforeEach(() => {
  test = setUp()
  drag = test.drag
})

describe('with a mouse', () => {
  // The map begins 20 pixels from the left and 10 from the top of the window.
  const moveMouse = (x: number, y: number, buttons = 1) =>
    fireEvent.mouseMove(window, { clientX: x + 20, clientY: y + 10, buttons })

  it('keeps the distance between pointer and point, also outside the map', () => {
    expect(test.emit('mousedown', 103, 100).preventDefault).toHaveBeenCalled()
    moveMouse(503, 140)
    expect(test.onDragStart).toHaveBeenCalledWith('a')
    expect(test.onDrag).toHaveBeenLastCalledWith('a', { lng: 500, lat: 140 })
    fireEvent.mouseUp(window)
    expect(test.onDragEnd).toHaveBeenCalledTimes(1)
    moveMouse(200, 200)
    expect(test.onDrag).toHaveBeenCalledTimes(1)
  })

  it('counts as a click up to a few pixels', () => {
    test.emit('mousedown', 100, 100)
    moveMouse(104, 100)
    fireEvent.mouseUp(window)
    test.emit('click', 104, 100)
    expect(test.onDragStart).not.toHaveBeenCalled()
    expect(test.onClick).toHaveBeenCalledWith(expect.anything(), 'a', false)
  })

  it('swallows only the click that follows a drag', () => {
    test.emit('mousedown', 100, 100)
    moveMouse(130, 100)
    moveMouse(100, 100)
    fireEvent.mouseUp(window)
    test.emit('click', 100, 100)
    expect(test.onClick).not.toHaveBeenCalled()

    test.emit('mousedown', 300, 300)
    test.emit('click', 300, 300)
    expect(test.onClick).toHaveBeenCalledWith(expect.anything(), null, false)
  })

  it.each([
    ['the window loses the focus', 'interrupted', () => fireEvent.blur(window)],
    ['the button was released elsewhere', 'interrupted', () => moveMouse(150, 100, 0)],
    ['another button is pressed', 'interrupted', () => test.emit('mousedown', 130, 100, { button: 2 })],
    ['the editor asks for it', 'cancelled', () => drag.cancel()],
    ['it is detached', 'detached', () => drag.detach()],
  ])('ends early when %s, and says why', (_, reason, interrupt) => {
    test.emit('mousedown', 100, 100)
    moveMouse(130, 100)
    expect(drag.isDragging()).toBe(true)
    interrupt()
    expect(test.onDragCancel).toHaveBeenCalledWith('a', reason)
    expect(drag.isDragging()).toBe(false)
    fireEvent.mouseUp(window)
    expect(test.onDragEnd).not.toHaveBeenCalled()
  })

  it('puts the point back when another button is pressed, without a click after it', () => {
    test.emit('mousedown', 100, 100)
    moveMouse(130, 100)
    test.emit('mousedown', 130, 100, { button: 2 })
    test.emit('mousedown', 130, 100, { button: 2 })
    expect(test.onDragCancel).toHaveBeenCalledTimes(1)
    fireEvent.mouseUp(window)
    test.emit('click', 130, 100)
    expect(test.onClick).not.toHaveBeenCalled()
  })

  it('drops a press that has not moved yet', () => {
    test.emit('mousedown', 100, 100)
    expect(drag.cancel()).toBe(true)
    expect(test.onDragCancel).not.toHaveBeenCalled()
    fireEvent.mouseUp(window)
    test.emit('click', 100, 100)
    expect(test.onClick).not.toHaveBeenCalled()
    expect(drag.cancel()).toBe(false)
  })

  it.each([{ button: 2 }, { ctrlKey: true }])('leaves a press with %o to the map', originalEvent => {
    expect(test.emit('mousedown', 100, 100, originalEvent).preventDefault).not.toHaveBeenCalled()
    moveMouse(130, 100)
    expect(test.onDragStart).not.toHaveBeenCalled()
  })
})

describe('with a finger', () => {
  it('drags the point and suppresses the click after it', () => {
    expect(test.emit('touchstart', 100, 100).preventDefault).toHaveBeenCalled()
    expect(test.pointAt).toHaveBeenLastCalledWith(expect.anything(), true)
    test.emit('touchmove', 130, 100)
    expect(test.onDrag).toHaveBeenLastCalledWith('a', { lng: 130, lat: 100 })
    expect(test.emit('touchend', 130, 100).originalEvent.preventDefault).toHaveBeenCalled()
    expect(test.onDragEnd).toHaveBeenCalledTimes(1)
  })

  it('puts the point back when a second finger arrives or the system interrupts', () => {
    for (const [event, reason, targetTouches] of [
      ['touchstart', 'second-finger', [test.finger(130, 100), test.finger(200, 200, 1)]],
      ['touchcancel', 'interrupted', []],
    ] as const) {
      test.emit('touchstart', 100, 100)
      test.emit('touchmove', 130, 100)
      expect(test.emit(event, 130, 100, { targetTouches }).preventDefault).not.toHaveBeenCalled()
      expect(test.onDragCancel.mock.calls).toEqual([['a', reason]])
      test.emit('touchmove', 160, 100)
      expect(test.onDrag).toHaveBeenCalledTimes(1)
      test.onDragCancel.mockClear()
      test.onDrag.mockClear()
    }
  })

  it('suppresses the click after an interrupted press', () => {
    test.emit('touchstart', 100, 100)
    expect(drag.cancel()).toBe(true)
    expect(test.emit('touchend', 100, 100).originalEvent.preventDefault).toHaveBeenCalled()
  })

  it('follows the finger that pressed, whatever other fingers do', () => {
    // The map reports the middle of all fingers on the screen, also of those beside it.
    test.emit('touchstart', 300, 300, { targetTouches: [test.finger(100, 100, 5)] })
    test.emit('touchmove', 300, 300, { targetTouches: [test.finger(130, 100, 5)] })
    expect(test.onDrag).toHaveBeenLastCalledWith('a', { lng: 130, lat: 100 })
  })

  it('leaves the map alone next to a point and passes a tap on as a click by touch', () => {
    expect(test.emit('touchstart', 200, 200).preventDefault).not.toHaveBeenCalled()
    expect(test.emit('touchend', 200, 200, { timeStamp: 5000 }).originalEvent.preventDefault).not.toHaveBeenCalled()
    test.emit('click', 200, 200, { timeStamp: 5010 })
    expect(test.pointAt).toHaveBeenLastCalledWith(expect.anything(), true)
    expect(test.onClick).toHaveBeenCalledWith(expect.anything(), null, true)
  })
})

it('removes its listeners', () => {
  drag.detach()
  expect(test.listeners.size).toBe(0)
})
