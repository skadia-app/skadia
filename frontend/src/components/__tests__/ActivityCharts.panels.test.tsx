import { cleanup, render } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import type { StreamPoint } from '@/api/types'
import ActivityCharts from '../ActivityCharts'

const { factories } = vi.hoisted(() => ({ factories: [] as Array<() => any> }))
vi.mock('@/providers/UserProvider', () => ({
  useUser: () => ({ locale: 'en', units: 'metric' }),
}))
vi.mock('@/hooks/useECharts', () => ({
  useECharts: (factory: () => any) => {
    factories.push(factory)
    return { current: null }
  },
}))

afterEach(() => {
  cleanup()
  factories.length = 0
})

const streams: StreamPoint[] = [0, 1, 2].map(i => ({
  time: `2026-01-01T10:0${i}:00Z`,
  distance_m: i * 250,
}))

describe('Activity chart series', () => {
  it('places equidistant sun and gear events on opposite sides of the midpoint', () => {
    const timestamp = '2026-01-01T10:00:30Z'
    render(
      <ActivityCharts
        streams={streams.map((s, i) => ({ ...s, altitude_m: 50 + i, grade_pct: i }))}
        onHover={vi.fn()}
        sportType="cycling"
        sunriseAt={timestamp}
        gearEvents={[{ timestamp, event: 0, event_type: 0, front_gear: 36, rear_gear: 12 }]}
      />,
    )
    const [altitude, gear] = factories.map(build => build())
    expect(altitude.series[0].sampling).toBe('lttb')
    expect(altitude.series[1].sampling).toBeUndefined()
    expect(altitude.series[1].markPoint.data[0].coord[0]).toBe(0)
    expect(gear.series[0].data).toEqual([
      [0.25, 3],
      [0.5, 3],
    ])
    expect(gear.tooltip.formatter([{ data: [0.5, 3] }])).toContain('36×12')
  })

  it('keeps gear ratio ticks inside the padded axis for a steady 52/11 ratio', () => {
    render(
      <ActivityCharts
        streams={streams}
        onHover={vi.fn()}
        sportType="cycling"
        gearEvents={[{ timestamp: streams[0].time, event: 0, event_type: 0, front_gear: 52, rear_gear: 11 }]}
      />,
    )
    expect(factories[0]().yAxis).toMatchObject({ min: 4.6, max: 4.9 })
  })

  it.each([
    ['running', 1000, '8:20', 7.8],
    ['rowing', 500, '4:10', 3.6],
    ['swimming', 100, '0:50', 0.3],
  ] as const)('uses the %s pace distance and elapsed split positions', (sportType, distance, expected, axisMin) => {
    render(
      <ActivityCharts
        streams={streams.map(s => ({
          ...s,
          speed_ms: 2,
          gap_speed_ms: 2,
          developer_fields: { ngp: 2, 'Effort Pace': 2 },
        }))}
        sportType={sportType}
        onHover={vi.fn()}
        speedMode="pace"
        defaultXMode="time"
        splitMarkers={[{ label: 'A', distanceKm: 0.25, elapsedMin: 1 }]}
      />,
    )
    const pace = factories[0]()
    expect(pace.yAxis.inverse).toBe(true)
    expect(pace.series[0].data[1][0]).toBe(1)
    expect(pace.series).toHaveLength(4)
    for (const series of pace.series) {
      expect(series.data[1][1]).toBeCloseTo(distance / 2 / 60)
    }
    const tooltip = pace.tooltip.formatter([{ dataIndex: 1 }])
    expect(tooltip.match(new RegExp(expected, 'g'))).toHaveLength(pace.series.length)
    expect(pace.yAxis.min).toBe(axisMin)
    expect(pace.yAxis.max).toBeLessThan(distance / 2 / 60 + 1)
    expect(pace.series[0].markLine.data[0].xAxis).toBe(1)
  })

  it('uses the hovered scatter point even when it has no stream index', () => {
    render(
      <ActivityCharts
        streams={streams.map(s => ({ ...s, cycle_length_m: 2 }))}
        sportType="swimming"
        onHover={vi.fn()}
      />,
    )
    const { tooltip } = factories[0]()
    expect(tooltip.trigger).toBe('item')
    expect(tooltip.formatter({ data: [0.25, 1.75] })).toContain('1.75')
  })
})
