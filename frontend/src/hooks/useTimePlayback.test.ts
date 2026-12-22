import { act, renderHook } from '@testing-library/react'
import { useState } from 'react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { TimeStep } from '@/lib/wmsTime'
import { FRAME_MS, type Played, useTimePlayback } from './useTimePlayback'

const times = ['a', 'b', 'c'].map((value, at): TimeStep => ({ value, at, precision: 'time' }))

describe('useTimePlayback', () => {
  beforeEach(() => void vi.useFakeTimers())
  afterEach(() => {
    vi.useRealTimers()
    vi.restoreAllMocks()
  })

  function setup(chosen: TimeStep | null = null, without?: string) {
    const { result, unmount } = renderHook(() => {
      const [time, setTime] = useState(chosen)
      const [inView, setInView] = useState(chosen?.value)
      const [played, setPlayed] = useState<Played | null>(null)
      return {
        time: time?.value,
        playing: played !== null,
        load: () => setInView(time?.value),
        ...useTimePlayback({ played, setPlayed, time, inView, failed: time?.value === without, onChange: setTime }),
      }
    })
    return {
      unmount,
      now: () => [result.current.time, result.current.playing],
      play: () => act(() => result.current.play(times)),
      stop: () => act(() => result.current.stop()),
      load: () => act(() => result.current.load()),
      pass: (ms = FRAME_MS) => act(() => void vi.advanceTimersByTime(ms)),
    }
  }

  it('shows each time once and stops at the end', () => {
    const { now, play, load, pass } = setup()
    play()
    for (const value of ['a', 'b', 'c']) {
      expect(now()).toEqual([value, true])
      load()
      pass(FRAME_MS - 1)
      expect(now()).toEqual([value, true])
      pass(1)
    }
    expect(now()).toEqual(['c', false])
    pass(10 * FRAME_MS)
    expect(now()).toEqual(['c', false])
  })

  it('waits for the images of a time, however long they take', () => {
    const { now, play, load, pass } = setup()
    play()
    load()
    pass()
    expect(now()).toEqual(['b', true])
    pass(60_000)
    expect(now()).toEqual(['b', true])
    load()
    pass()
    expect(now()).toEqual(['c', true])
  })

  it.each([
    ['the chosen time', times[1], 'b'],
    ['the first after the last', times[2], 'a'],
    ['the first after one that is not among them', { ...times[0], value: 'z' }, 'a'],
  ])('starts with %s', (_, chosen, first) => {
    const { now, play } = setup(chosen)
    play()
    expect(now()).toEqual([first, true])
  })

  it('stays where it is stopped', () => {
    const { now, play, stop, load, pass } = setup()
    play()
    load()
    stop()
    pass(10 * FRAME_MS)
    expect(now()).toEqual(['a', false])
  })

  it('stops at a time without images, from which the user can play on', () => {
    const { now, play, load, pass } = setup(null, 'b')
    play()
    load()
    pass()
    expect(now()).toEqual(['b', true])
    load()
    pass(1)
    expect(now()).toEqual(['b', false])
    play()
    pass()
    expect(now()).toEqual(['c', true])
  })

  it('stops when the page goes to the background', () => {
    const { now, play, load, pass } = setup()
    play()
    load()
    const state = vi.spyOn(document, 'visibilityState', 'get').mockReturnValue('hidden')
    act(() => void document.dispatchEvent(new Event('visibilitychange')))
    state.mockReturnValue('visible')
    pass(10 * FRAME_MS)
    expect(now()).toEqual(['a', false])
  })
})
