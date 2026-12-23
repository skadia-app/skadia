import { useState } from 'react'
import { describe, it, expect, vi } from 'vitest'
import { renderHook, act } from '@testing-library/react'
import { useRangeBrush } from './useRangeBrush'

/** Keeps the range like the editor does, which also changes it on its own. */
function setUp(totalPoints: number, initial: [number, number]) {
  const onChange = vi.fn()
  const { result } = renderHook(() => {
    const [range, setFromOutside] = useState(initial)
    const brush = useRangeBrush({
      totalPoints,
      range,
      onChange: next => {
        onChange(next)
        setFromOutside(next)
      },
    })
    return { ...brush, range, setFromOutside }
  })
  return { result, onChange }
}

describe('useRangeBrush', () => {
  it('clamps range to [0, N-1] and enforces end >= start + 1', () => {
    const { result } = setUp(100, [10, 30])

    act(() => void result.current.setRange([20, 15]))
    expect(result.current.range).toEqual([20, 21])

    act(() => void result.current.setRange([-5, 200]))
    expect(result.current.range).toEqual([0, 99])

    act(() => void result.current.setRange([50, 50]))
    expect(result.current.range).toEqual([50, 51])
  })

  it('stops each end at the other one and at the end of the track', () => {
    const { result } = setUp(100, [10, 30])
    act(() => void result.current.moveEnd('start', 50)) // would exceed end=30
    expect(result.current.range).toEqual([29, 30]) // clamped to end-1

    act(() => void result.current.moveEnd('end', 5)) // would be below start=29
    expect(result.current.range).toEqual([29, 30]) // clamped to start+1

    act(() => void result.current.moveEnd('start', -5))
    act(() => void result.current.moveEnd('end', 500))
    expect(result.current.range).toEqual([0, 99])
  })

  it('moves one end and keeps the other one where the caller put it', () => {
    const { result } = setUp(100, [30, 60])
    act(() => void result.current.setFromOutside([0, 99]))
    act(() => void result.current.moveEnd('end', 98))
    expect(result.current.range).toEqual([0, 98])
  })

  it('builds on the last change when several arrive before the next render', () => {
    const { result } = setUp(100, [10, 30])
    act(() => {
      result.current.moveEnd('start', 15)
      result.current.moveEnd('end', 25)
    })
    expect(result.current.range).toEqual([15, 25])
  })

  it('reports and returns the new range', () => {
    const { result, onChange } = setUp(100, [0, 99])
    act(() => expect(result.current.setRange([10, 20])).toEqual([10, 20]))
    expect(onChange).toHaveBeenCalledWith([10, 20])
  })

  it('does not crash without two points', () => {
    // The editor opens only with trackPoints.length >= 2.
    for (const total of [0, 1]) {
      const { result } = setUp(total, [0, 0])
      act(() => void result.current.setRange([0, 0]))
      act(() => void result.current.moveEnd('start', 1))
      expect(result.current.range).toEqual([0, 0])
    }
  })
})
