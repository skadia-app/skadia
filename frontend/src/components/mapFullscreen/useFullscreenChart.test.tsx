import { act, renderHook } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { i18n } from '@/i18n/i18n'
import type { StreamPoint } from '@/api/types'
import { useFullscreenChart } from './useFullscreenChart'

const mocks = vi.hoisted(() => {
  type Handler = (event: unknown) => void
  class Chart {
    options: unknown
    handlers = new Map<string, Handler>()
    zrHandlers = new Map<string, Handler>()
    dispatchAction = vi.fn()
    containPixel = vi.fn(() => true)
    convertFromPixel = vi.fn((_: unknown, x: number) => x)
    on = (name: string, handler: Handler) => this.handlers.set(name, handler)
    zr = {
      on: (name: string, handler: Handler) => this.zrHandlers.set(name, handler),
      off: vi.fn((name: string) => this.zrHandlers.delete(name)),
    }
    getZr = () => this.zr
  }
  return { Chart, charts: [] as Chart[], units: { locale: 'en', units: 'metric' } }
})

vi.mock('@/providers/UserProvider', () => ({ useUser: () => mocks.units }))
vi.mock('@/hooks/useECharts', async () => {
  const { useEffect, useRef } = await import('react')
  return {
    useECharts: (getOption: () => unknown, deps: unknown[], onChart: (chart: unknown) => () => void) => {
      const ref = useRef(null)
      useEffect(() => {
        const chart = new mocks.Chart()
        chart.options = getOption()
        mocks.charts.push(chart)
        return onChart(chart)
      }, deps)
      return ref
    },
  }
})

const streams: StreamPoint[] = [
  { time: '2026-01-01T00:00:00Z', distance_m: 0, altitude_m: 10 },
  { time: '2026-01-01T00:02:00Z', distance_m: 1000, altitude_m: 20 },
  { time: '2026-01-01T00:04:00Z', distance_m: 2000, altitude_m: 30 },
]
function setup(points = streams) {
  const callbacks = {
    setZoomRange: vi.fn(),
    moveMarker: vi.fn(),
    highlightMapSegment: vi.fn(),
    clearMapHighlight: vi.fn(),
  }
  const hook = renderHook(() => useFullscreenChart({ streams: points, sportType: 'running', ...callbacks }))
  return { ...hook, ...callbacks }
}
const chart = () => mocks.charts.at(-1)!

beforeEach(async () => {
  await i18n.changeLanguage('en')
  mocks.charts.length = 0
})

describe('fullscreen chart interaction lifecycle', () => {
  it('updates hover markers only on changed indices and removes ZRender listeners on cleanup', () => {
    const hook = setup()
    const instance = chart()
    act(() => {
      instance.zrHandlers.get('mousemove')?.({ offsetX: 1, offsetY: 10 })
      instance.zrHandlers.get('mousemove')?.({ offsetX: 1, offsetY: 10 })
    })
    expect(hook.moveMarker).toHaveBeenCalledExactlyOnceWith(1)
    act(() => instance.zrHandlers.get('mouseout')?.({}))
    expect(hook.moveMarker).toHaveBeenLastCalledWith(null)
    hook.unmount()
    expect(instance.zrHandlers.size).toBe(0)
    expect(instance.zr.off).toHaveBeenCalledTimes(2)
  })

  it('maps brush selection to metric zoom and resets before switching axes', () => {
    const hook = setup()
    const instance = chart()
    act(() => instance.handlers.get('brushEnd')?.({ areas: [{ coordRange: [0.5, 1.5] }] }))
    expect(hook.result.current.isZoomed).toBe(true)
    expect(hook.highlightMapSegment).toHaveBeenCalledWith(1, 2)
    expect(hook.setZoomRange).toHaveBeenLastCalledWith({
      startKm: 0.5,
      endKm: 1.5,
      startPct: 25,
      endPct: 75,
      startIdx: 1,
      endIdx: 2,
    })
    expect(instance.dispatchAction).toHaveBeenCalledWith({ type: 'brush', command: 'clear', areas: [] })
    act(() => hook.result.current.switchXMode('time'))
    expect(hook.result.current.xMode).toBe('time')
    expect(hook.result.current.isZoomed).toBe(false)
    expect(hook.clearMapHighlight).toHaveBeenCalledTimes(1)
    expect(hook.setZoomRange).toHaveBeenLastCalledWith(null)
    expect(instance.zrHandlers.size).toBe(0)
  })

  it('uses distance positions for wheel zoom on a time axis and clears the full range', () => {
    const hook = setup()
    act(() => hook.result.current.switchXMode('time'))
    act(() => chart().handlers.get('dataZoom')?.({ batch: [{ start: 25, end: 75 }] }))
    expect(hook.setZoomRange).toHaveBeenLastCalledWith({
      startKm: 1,
      endKm: 2,
      startPct: 25,
      endPct: 75,
      startIdx: 1,
      endIdx: 2,
    })
    act(() => chart().handlers.get('dataZoom')?.({ start: 0, end: 100 }))
    expect(hook.setZoomRange).toHaveBeenLastCalledWith(null)
    expect(hook.clearMapHighlight).toHaveBeenCalled()
  })

  it('ignores empty, reversed and tiny brush ranges without leaving the brush locked', () => {
    const hook = setup()
    const brush = chart().handlers.get('brushEnd')!
    act(() => {
      brush({ areas: [] })
      brush({ areas: [{ coordRange: [2, 1] }] })
      brush({ areas: [{ coordRange: [1, 1.001] }] })
    })
    expect(hook.setZoomRange).not.toHaveBeenCalled()
    act(() => brush({ areas: [{ range: [0, 1] }] }))
    expect(hook.setZoomRange).toHaveBeenCalledTimes(1)
  })

  it('selects time for stationary recordings and keeps legend selection across redraws', () => {
    const hook = setup(streams.map(point => ({ ...point, distance_m: 0 })))
    expect(hook.result.current.xMode).toBe('time')
    const label = i18n.t('components.mapFullscreen.metrics.altitude')
    act(() => chart().handlers.get('legendselectchanged')?.({ selected: { [label]: false } }))
    expect(chart().options).toMatchObject({ legend: { selected: { [label]: false } } })
  })
})
