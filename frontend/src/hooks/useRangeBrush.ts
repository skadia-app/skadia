import { useCallback, useRef } from 'react'

/** The first and the last index of a section, both included. */
export type IndexRange = [start: number, end: number]

/** Keeps a range of at least two points inside of a track. */
function clampRange([start, end]: IndexRange, total: number): IndexRange {
  // Callers do not open an editor for fewer than two points.
  if (total <= 1) return [0, 0]
  const s = Math.max(0, Math.min(start, total - 2))
  return [s, Math.max(s + 1, Math.min(end, total - 1))]
}

/** Moves one end as far as the track and the other end, which stays, let it. */
export function moveRangeEnd([start, end]: IndexRange, which: 'start' | 'end', to: number, total: number): IndexRange {
  return clampRange(which === 'start' ? [Math.min(to, end - 1), end] : [start, Math.max(to, start + 1)], total)
}

interface RangeBrushOptions {
  totalPoints: number
  range: IndexRange
  onChange: (range: IndexRange) => void
}

/**
 * Turns brush, slider and keys into changes of a range that the caller keeps.
 * The functions return the range as it is after the change.
 */
export function useRangeBrush({ totalPoints, range, onChange }: RangeBrushOptions) {
  // Several changes can arrive before the next render, so each one builds on the last.
  const latestRange = useRef(range)
  latestRange.current = range
  const onChangeRef = useRef(onChange)
  onChangeRef.current = onChange

  const setRange = useCallback(
    (next: IndexRange) => {
      latestRange.current = clampRange(next, totalPoints)
      onChangeRef.current(latestRange.current)
      return latestRange.current
    },
    [totalPoints],
  )
  const moveEnd = useCallback(
    (which: 'start' | 'end', to: number) => setRange(moveRangeEnd(latestRange.current, which, to, totalPoints)),
    [setRange, totalPoints],
  )

  return { setRange, moveEnd }
}
