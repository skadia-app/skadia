import { Point, type Map as MapLibreMap } from 'maplibre-gl'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { attachClicks } from './mapClicks'

const listeners = new Map<string, (event: object) => void>()
const map = {
  on: (event: string, listener: (event: object) => void) => listeners.set(event, listener),
  off: (event: string) => listeners.delete(event),
} as unknown as MapLibreMap
const onClick = vi.fn()

const click = (x: number, timeStamp: number, detail = 1) =>
  listeners.get('click')?.({ point: new Point(x, 0), originalEvent: { timeStamp, detail } })
const tap = (x: number, timeStamp: number) => {
  listeners.get('touchend')?.({ originalEvent: { timeStamp } })
  click(x, timeStamp + 1)
}
/** Where the reported clicks were, and whether they came from a finger. */
const reported = () => onClick.mock.calls.map(([event, touch]) => [event.point.x, touch])

describe('attachClicks', () => {
  beforeEach(() => {
    onClick.mockClear()
    attachClicks(map, onClick)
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

  it('stops with detach', () => {
    attachClicks(map, onClick).detach()
    expect(listeners.size).toBe(0)
  })
})
