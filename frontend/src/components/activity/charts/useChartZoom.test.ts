import { act, renderHook } from '@testing-library/react'
import { expect, it, vi } from 'vitest'
import type { ECharts } from 'echarts/core'
import { buildChartData } from './chartData'
import { useChartZoom } from './useChartZoom'

const data = buildChartData(
  [0, 100, 800].map((distance_m, i) => ({
    time: `2026-01-01T10:0${i}:00Z`,
    distance_m,
  })),
)

it('projects time zooms onto actual stream distances and clears them when switching axes', () => {
  const onZoom = vi.fn()
  const { result } = renderHook(() => useChartZoom(data, 'time', onZoom))
  act(() => result.current.stableBrushZoom(1, 2))
  expect(onZoom).toHaveBeenLastCalledWith({
    startPct: 50,
    endPct: 100,
    startIdx: 1,
    endIdx: 2,
    startKm: 0.1,
    endKm: 0.8,
  })
  act(() => result.current.syncZoom(50, 100, 'hr'))
  expect(onZoom).toHaveBeenCalledTimes(1)
  act(() => result.current.switchXMode('distance'))
  expect(onZoom).toHaveBeenLastCalledWith(null)
  expect(result.current.isZoomed).toBe(false)
  act(() => result.current.syncZoom(50, 100, 'hr'))
  expect(onZoom).toHaveBeenLastCalledWith({
    startPct: 50,
    endPct: 100,
    startIdx: 1,
    endIdx: 2,
    startKm: 0.4,
    endKm: 0.8,
  })
})

it('projects a pinned climb onto the time axis and restores the marking on axis changes', () => {
  const range = { startKm: 0.1, endKm: 0.8 }
  const { result, rerender } = renderHook(
    (highlight: typeof range | null) => useChartZoom(data, 'distance', undefined, highlight),
    { initialProps: null as typeof range | null },
  )
  const setOption = vi.fn()
  const chart = { getOption: () => ({ series: [{}, {}] }), setOption }
  act(() => result.current.registerChart('altitude', chart as unknown as ECharts))
  rerender(range)
  const marking = () => setOption.mock.lastCall?.[0].series[1].markArea.data
  expect(marking()).toEqual([[{ xAxis: 0.1 }, { xAxis: 0.8 }]])
  act(() => result.current.switchXMode('time'))
  expect(marking()).toEqual([[{ xAxis: 1 }, { xAxis: 2 }]])
  act(() => result.current.switchXMode('distance'))
  expect(marking()).toEqual([[{ xAxis: 0.1 }, { xAxis: 0.8 }]])
  const replacement = { ...chart, setOption: vi.fn() }
  act(() => {
    result.current.unregisterChart('altitude')
    result.current.registerChart('altitude', replacement as unknown as ECharts)
  })
  expect(replacement.setOption.mock.lastCall?.[0].series[1].markArea.data).toEqual(marking())
  rerender(null)
  expect(replacement.setOption.mock.lastCall?.[0].series[1].markArea.data).toEqual([])
})
