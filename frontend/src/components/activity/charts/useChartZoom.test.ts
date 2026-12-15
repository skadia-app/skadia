import { act, renderHook } from '@testing-library/react'
import { expect, it, vi } from 'vitest'
import { buildChartData } from './chartData'
import { useChartZoom } from './useChartZoom'

it('projects time zooms onto actual stream distances and clears them when switching axes', () => {
  const data = buildChartData(
    [0, 100, 800].map((distance_m, i) => ({
      time: `2026-01-01T10:0${i}:00Z`,
      distance_m,
    })),
  )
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
