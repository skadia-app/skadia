import { describe, expect, it } from 'vitest'
import { i18n } from '@/i18n/i18n'
import { fmtNumber } from '@/lib/format'
import { buildChartData, type StreamDef } from './chartData'
import { buildFullscreenChartOptions } from './chartOptions'

const streams: StreamDef[] = [
  { key: 'altitude', label: 'Altitude', unit: 'ft', color: '#22c55e', yAxisIndex: 0 },
  { key: 'speed', label: 'Speed', unit: 'mph', color: '#3b82f6', yAxisIndex: 4 },
  { key: 'temperature', label: 'Temperature', unit: '°F', color: '#06b6d4', yAxisIndex: 5 },
]
const data = buildChartData([
  { time: '2026-01-01T00:00:00Z', distance_m: 0, altitude_m: 100, speed_ms: 10, temperature_c: 20 },
  { time: '2026-01-01T00:02:00Z', distance_m: 1000 },
])

function options(xMode: 'time' | 'distance' = 'distance') {
  return buildFullscreenChartOptions({
    data,
    xMode,
    availableStreams: streams,
    enabledStreams: new Set(['altitude', 'temperature']),
    units: 'imperial',
    formatDistance: meters => `${meters} m`,
    t: i18n.t,
  })
}

describe('fullscreen chart options', () => {
  it('converts displayed metrics without changing distance selection coordinates or gaps', () => {
    const result = options() as {
      series: { data: [number, number][]; connectNulls: boolean; yAxisIndex: number }[]
    }
    expect(result.series[0].data[0][1]).toBeCloseTo(328.084)
    expect(result.series[1].data[0][1]).toBeCloseTo(22.3694)
    expect(result.series[2].data[0][1]).toBe(68)
    expect(result.series.map(series => series.data[1][0])).toEqual([1, 1, 1])
    expect(result.series.every(series => Number.isNaN(series.data[1][1]) && !series.connectNulls)).toBe(true)
    expect(result.series.map(series => series.yAxisIndex)).toEqual([0, 1, 2])
  })

  it('keeps disabled series selectable but hides their axes', () => {
    const result = options() as { legend: { selected: Record<string, boolean> }; yAxis: { show: boolean }[] }
    expect(result.legend.selected).toEqual({ Altitude: true, Speed: false, Temperature: true })
    expect(result.yAxis.map(axis => axis.show)).toEqual([true, false, true])
  })

  it('switches chart and tooltip to elapsed time while preserving distance context', () => {
    const result = options('time') as {
      xAxis: { max: number }
      series: { data: [number, number][] }[]
      tooltip: { formatter: (params: unknown) => string }
    }
    expect(result.xAxis.max).toBe(2)
    expect(result.series[0].data.map(point => point[0])).toEqual([0, 2])
    expect(result.tooltip.formatter([{ dataIndex: 1 }])).toContain('2\u202fmin\u2009·\u20091000 m')
  })

  it('groups the thousands on its axes', () => {
    const result = options() as { yAxis: { axisLabel: { formatter: (value: number) => string } }[] }
    expect(result.yAxis[0].axisLabel.formatter(2250.4)).toBe(fmtNumber(2250))
  })
})
