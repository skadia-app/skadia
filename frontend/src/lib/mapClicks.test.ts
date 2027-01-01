import { Point, type Map as MapLibreMap } from 'maplibre-gl'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { attachClicks, type MapClicks } from './mapClicks'

const listeners = new Map<string, (event: object) => void>()
const map = {
  on: (event: string, listener: (event: object) => void) => listeners.set(event, listener),
  off: (event: string) => listeners.delete(event),
} as unknown as MapLibreMap
const onClick = vi.fn()
const onDoubleClick = vi.fn()

const click = (x: number, timeStamp: number, detail = 1) =>
  listeners.get('click')?.({ point: new Point(x, 0), originalEvent: { timeStamp, detail } })
/** One press of a quick sequence at one place, which the browser counts. */
const press = (x: number, timeStamp: number, detail: number) => {
  listeners.get('mousedown')?.({ point: new Point(x, 0), originalEvent: { timeStamp, detail } })
  click(x, timeStamp, detail)
}
const tap = (x: number, timeStamp: number) => {
  listeners.get('touchend')?.({ originalEvent: { timeStamp } })
  click(x, timeStamp + 1)
}
/** Where the reported clicks were, and whether they came from a finger. */
const reported = () => onClick.mock.calls.map(([event, touch]) => [event.point.x, touch])

describe('attachClicks', () => {
  let clicks: MapClicks

  beforeEach(() => {
    onClick.mockClear()
    onDoubleClick.mockClear()
    clicks = attachClicks(map, onClick, onDoubleClick)
  })

  it('recognizes a double tap by time and place where the browser does not count taps', () => {
    tap(100, 1000)
    tap(110, 1200)
    tap(110, 1400)
    expect(reported()).toEqual([
      [100, true],
      [110, true],
    ])
  })

  it('takes quick taps at two places and slow taps at one place as separate', () => {
    tap(100, 1000)
    tap(140, 1100)
    tap(140, 1500)
    expect(onClick).toHaveBeenCalledTimes(3)
  })

  it('leaves it to the browser to count the clicks of a mouse', () => {
    click(100, 1000)
    click(110, 1200)
    click(110, 1400, 2)
    expect(reported()).toEqual([
      [100, false],
      [110, false],
    ])
  })

  it('reports a double click once', () => {
    press(100, 1000, 1)
    press(100, 1100, 2)
    press(100, 1200, 3)
    expect(onClick).toHaveBeenCalledTimes(1)
    expect(onDoubleClick).toHaveBeenCalledTimes(1)
    tap(100, 5000)
    tap(100, 5100)
    expect(onDoubleClick).toHaveBeenLastCalledWith(expect.anything(), true)
  })

  it('starts over whatever the browser counts, until its next sequence begins', () => {
    press(100, 1000, 1)
    // This press became a drag.
    listeners.get('mousedown')?.({ point: new Point(100, 0), originalEvent: { timeStamp: 1100, detail: 2 } })
    clicks.startOver()
    press(100, 1200, 3)
    expect(onClick).toHaveBeenCalledTimes(2)
    expect(onDoubleClick).not.toHaveBeenCalled()
    press(100, 1300, 4)
    expect(onDoubleClick).toHaveBeenCalledTimes(1)
    press(300, 2000, 1)
    press(300, 2100, 2)
    expect(onClick).toHaveBeenCalledTimes(3)
    expect(onDoubleClick).toHaveBeenCalledTimes(2)
  })

  it('goes on counting where the browser only counts to three', () => {
    press(100, 1000, 1)
    listeners.get('mousedown')?.({ point: new Point(100, 0), originalEvent: { timeStamp: 1100, detail: 2 } })
    clicks.startOver()
    press(100, 1200, 3)
    press(100, 1300, 1)
    expect(onClick).toHaveBeenCalledTimes(2)
    expect(onDoubleClick).toHaveBeenCalledTimes(1)
    // Later or elsewhere, a count of one is a first click.
    press(100, 3000, 1)
    clicks.startOver()
    press(100, 3100, 2)
    press(200, 3200, 1)
    expect(onClick).toHaveBeenCalledTimes(5)
    expect(onDoubleClick).toHaveBeenCalledTimes(1)
  })

  it('stops with detach', () => {
    attachClicks(map, onClick).detach()
    expect(listeners.size).toBe(0)
  })
})
