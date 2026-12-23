import { useCallback, useRef } from 'react'

export interface UseRangeBrushOptions {
  totalPoints: number
  range: [number, number]
  onChange: (range: [number, number]) => void
  /**
   * Optional function that converts an ECharts X-axis coordinate value
   * (e.g. cumulative km) to a track-point index.
   * When provided, brushEnd coordRange values are converted via this function
   * instead of being rounded directly (which would be wrong when X = km).
   * dataZoom startValue/endValue are also converted via this function.
   */
  coordToIndex?: (coord: number) => number
}

export interface UseRangeBrushResult {
  setRange: (r: [number, number]) => void
  setStart: (i: number) => void
  setEnd: (i: number) => void
  bindEcharts: (ec: EchartsLike | null) => void // attaches brush + dataZoom handlers
}

// Declare the ECharts type loosely — we only use event-binding + dispatchAction.
type EchartsLike = {
  on: (ev: string, cb: (p: unknown) => void) => void
  off: (ev: string) => void
  dispatchAction: (a: unknown) => void
}

// For total <= 1, clampRange can only return [0,0], which is not a useful
// editable range. The modal layer must avoid opening the editor when
// trackPoints.length < 2; this defensive fallback keeps the hook crash-free.
function clampRange(r: [number, number], total: number): [number, number] {
  if (total <= 1) return [0, 0]
  let [s, e] = r
  s = Math.max(0, Math.min(s, total - 2))
  e = Math.max(s + 1, Math.min(e, total - 1))
  return [s, e]
}

/** Turns brush, slider and keys into changes of a range that the caller keeps. */
export function useRangeBrush({
  totalPoints,
  range,
  onChange,
  coordToIndex,
}: UseRangeBrushOptions): UseRangeBrushResult {
  const echartsRef = useRef<EchartsLike | null>(null)
  // Several changes can arrive before the next render, so each one builds on the last.
  const latestRange = useRef(range)
  latestRange.current = range
  const onChangeRef = useRef(onChange)
  onChangeRef.current = onChange
  const coordToIndexRef = useRef(coordToIndex)
  coordToIndexRef.current = coordToIndex

  const setRange = useCallback(
    (next: [number, number]) => {
      latestRange.current = clampRange(next, totalPoints)
      onChangeRef.current(latestRange.current)
    },
    [totalPoints],
  )
  // The other end does not move.
  const setStart = useCallback(
    (i: number) => setRange([Math.min(i, latestRange.current[1] - 1), latestRange.current[1]]),
    [setRange],
  )
  const setEnd = useCallback(
    (i: number) => setRange([latestRange.current[0], Math.max(i, latestRange.current[0] + 1)]),
    [setRange],
  )

  const bindEcharts = useCallback(
    (ec: EchartsLike | null) => {
      // Cleanup previous binding.
      if (echartsRef.current && echartsRef.current !== ec) {
        echartsRef.current.off('brushEnd')
        echartsRef.current.off('dataZoom')
      }
      echartsRef.current = ec
      if (!ec) return

      ec.on('brushEnd', (p: unknown) => {
        const params = p as { areas?: Array<{ coordRange?: [number, number] }> }
        const area = params?.areas?.[0]
        if (area?.coordRange) {
          const toIdx = coordToIndexRef.current
          if (toIdx) {
            // X-axis uses a custom coordinate (e.g. km) — convert to index.
            setRange([toIdx(area.coordRange[0]), toIdx(area.coordRange[1])])
          } else {
            // X-axis uses indices directly.
            setRange([Math.round(area.coordRange[0]), Math.round(area.coordRange[1])])
          }
        }
      })

      ec.on('dataZoom', (p: unknown) => {
        const params = p as { batch?: Array<{ startValue?: number; endValue?: number }> }
        const first = params?.batch?.[0]
        if (first && first.startValue != null && first.endValue != null) {
          const toIdx = coordToIndexRef.current
          if (toIdx) {
            setRange([toIdx(first.startValue), toIdx(first.endValue)])
          } else {
            setRange([Math.round(first.startValue), Math.round(first.endValue)])
          }
        }
      })
    },
    [setRange],
  )

  return { setRange, setStart, setEnd, bindEcharts }
}
