import { act, cleanup, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { StreamPoint } from '@/api/types'
import { useFullscreenChart } from './useFullscreenChart'

const mocks = vi.hoisted(() => {
  type Handler = (event: unknown) => void
  class Chart {
    handlers = new Map<string, Handler>()
    zrHandlers = new Map<string, Handler>()
    setOption = vi.fn()
    dispatchAction = vi.fn()
    resize = vi.fn()
    dispose = vi.fn()
    containPixel = vi.fn(() => true)
    convertFromPixel = vi.fn((_axis: unknown, x: number) => x)
    on = vi.fn((name: string, handler: Handler) => this.handlers.set(name, handler))
    getZr = () => ({
      on: (name: string, handler: Handler) => this.zrHandlers.set(name, handler),
      off: (name: string) => this.zrHandlers.delete(name),
    })
  }
  const charts: Chart[] = []
  return { charts, Chart, user: { locale: 'en', units: 'metric' } }
})

vi.mock('echarts/core', () => ({
  use: vi.fn(),
  init: () => {
    const chart = new mocks.Chart()
    mocks.charts.push(chart)
    return chart
  },
}))
vi.mock('@/providers/UserProvider', () => ({ useUser: () => mocks.user }))

const streams: StreamPoint[] = [0, 0, 100, 200, 200, 300].map((distance_m, index) => ({
  time: `2026-01-01T00:0${index}:00Z`,
  distance_m,
  heart_rate: 100 + index * 10,
  lat: 10 + index,
  lng: 20 + index,
}))
const callbacks = {
  setZoomRange: vi.fn(),
  moveMarker: vi.fn(),
  highlightMapSegment: vi.fn(),
  clearMapHighlight: vi.fn(),
}
function Harness({ points = streams }: { points?: StreamPoint[] }) {
  const chart = useFullscreenChart({ streams: points, sportType: 'cycling', ...callbacks })
  return (
    <>
      <div ref={chart.chartContainerRef} />
      <output>
        {chart.xMode}:{String(chart.isZoomed)}
      </output>
      <button onClick={() => chart.switchXMode('time')}>Time</button>
    </>
  )
}
const currentChart = () => mocks.charts[mocks.charts.length - 1]

beforeEach(() => {
  mocks.charts.length = 0
  vi.clearAllMocks()
  vi.stubGlobal(
    'ResizeObserver',
    class {
      observe() {}
      disconnect() {}
    },
  )
})
afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

describe('fullscreen chart source sample mapping', () => {
  it('moves the marker to the original sample represented by a deduplicated chart point', () => {
    render(<Harness />)
    act(() => currentChart().zrHandlers.get('mousemove')?.({ offsetX: 0.2, offsetY: 1 }))
    expect(callbacks.moveMarker).toHaveBeenLastCalledWith(4)
    act(() => currentChart().zrHandlers.get('mouseout')?.({}))
    expect(callbacks.moveMarker).toHaveBeenLastCalledWith(null)
  })

  it.each(['brushEnd', 'dataZoom'])('keeps %s selection in original stream indices', event => {
    render(<Harness />)
    const payload = event === 'brushEnd' ? { areas: [{ coordRange: [0.1, 0.3] }] } : { start: 100 / 3, end: 100 }
    act(() => currentChart().handlers.get(event)?.(payload))
    expect(callbacks.highlightMapSegment).toHaveBeenLastCalledWith(2, 5)
    expect(callbacks.setZoomRange).toHaveBeenLastCalledWith(expect.objectContaining({ startIdx: 2, endIdx: 5 }))
    expect(screen.getByText('distance:true')).toBeInTheDocument()
  })
})

describe('fullscreen chart time samples', () => {
  it('retains every stationary sample after automatic time-axis selection', () => {
    render(<Harness points={streams.map(point => ({ ...point, distance_m: 0 }))} />)
    expect(screen.getByText('time:false')).toBeInTheDocument()
    expect(currentChart().setOption).toHaveBeenLastCalledWith(
      expect.objectContaining({
        series: [
          expect.objectContaining({
            data: [
              [0, 100],
              [1, 110],
              [2, 120],
              [3, 130],
              [4, 140],
              [5, 150],
            ],
          }),
        ],
      }),
    )
    act(() => currentChart().zrHandlers.get('mousemove')?.({ offsetX: 3, offsetY: 1 }))
    expect(callbacks.moveMarker).toHaveBeenLastCalledWith(3)
  })

  it('preserves pauses in time mode without changing distance deduplication', () => {
    render(<Harness />)
    expect(currentChart().setOption).toHaveBeenLastCalledWith(
      expect.objectContaining({
        series: [
          expect.objectContaining({
            data: [
              [0, 110],
              [0.1, 120],
              [0.2, 140],
              [0.3, 150],
            ],
          }),
        ],
      }),
    )
    act(() => screen.getByText('Time').click())
    expect(currentChart().setOption).toHaveBeenLastCalledWith(
      expect.objectContaining({
        series: [
          expect.objectContaining({
            data: [
              [0, 100],
              [1, 110],
              [2, 120],
              [3, 130],
              [4, 140],
              [5, 150],
            ],
          }),
        ],
      }),
    )
    act(() => currentChart().handlers.get('dataZoom')?.({ start: 20, end: 80 }))
    expect(callbacks.highlightMapSegment).toHaveBeenLastCalledWith(1, 4)
    expect(callbacks.setZoomRange).toHaveBeenLastCalledWith(
      expect.objectContaining({ startKm: 0, endKm: 0.2, startIdx: 1, endIdx: 4 }),
    )
  })
})

describe('fullscreen chart redraw alignment', () => {
  it.each(['legend', 'streams'])('clears stale map zoom and marker when %s recreates the chart', change => {
    const view = render(<Harness />)
    const old = currentChart()
    act(() => old.zrHandlers.get('mousemove')?.({ offsetX: 0.1, offsetY: 1 }))
    act(() => old.handlers.get('dataZoom')?.({ start: 20, end: 80 }))
    expect(screen.getByText('distance:true')).toBeInTheDocument()
    if (change === 'legend') {
      act(() => old.handlers.get('legendselectchanged')?.({ selected: {} }))
    } else {
      view.rerender(<Harness points={streams.map(point => ({ ...point, heart_rate: 90 }))} />)
    }
    expect(old.dispose).toHaveBeenCalledOnce()
    expect(currentChart()).not.toBe(old)
    expect(screen.getByText('distance:false')).toBeInTheDocument()
    expect(callbacks.setZoomRange).toHaveBeenLastCalledWith(null)
    expect(callbacks.clearMapHighlight).toHaveBeenCalledOnce()
    expect(callbacks.moveMarker).toHaveBeenLastCalledWith(null)
  })

  it('does not refit a manually positioned map for a redraw without chart zoom', () => {
    render(<Harness />)
    act(() => currentChart().handlers.get('legendselectchanged')?.({ selected: {} }))
    expect(callbacks.clearMapHighlight).not.toHaveBeenCalled()
  })
})
