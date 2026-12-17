import { describe, expect, it } from 'vitest'
import type { StreamPoint } from '@/api/types'
import { buildChartData } from './chartData'

describe('fullscreen chart distance extent', () => {
  it('retains a long stationary time series without expanding it into function arguments', () => {
    const start = Date.UTC(2026, 0, 1)
    const streams: StreamPoint[] = Array.from({ length: 150_000 }, (_, index) => ({
      time: new Date(start + index * 1000).toISOString(),
      distance_m: 0,
      heart_rate: 100 + (index % 10),
    }))
    const distance = buildChartData(streams)
    expect(distance.distanceKm).toHaveLength(1)
    expect(distance.maxDist).toBe(0)

    const time = buildChartData(streams, 'time')
    expect(time.distanceKm).toHaveLength(streams.length)
    expect(time.sourceIndices[0]).toBe(0)
    expect(time.sourceIndices.at(-1)).toBe(streams.length - 1)
    expect(time.heartRate.at(-1)).toBe(109)
    expect(time.maxDist).toBe(0)
    expect(time.maxElapsed).toBe(2500)
  })

  it.each([
    { distances: [], expected: 1 },
    { distances: [NaN, Infinity, -Infinity], expected: 1 },
    { distances: [-300, -100, -200], expected: -0.1 },
    { distances: [NaN, -Infinity, 100, Infinity, 120, -100], expected: 0.2 },
    { distances: [-0], expected: -0 },
    { distances: [-0, 0], expected: 0 },
    { distances: [undefined, undefined], expected: 0 },
  ])('preserves finite-distance extent semantics for $distances', ({ distances, expected }) => {
    const streams: StreamPoint[] = distances.map(distance_m => ({ time: '2026-01-01T00:00:00Z', distance_m }))
    expect(buildChartData(streams, 'time').maxDist).toBe(expected)
  })
})
