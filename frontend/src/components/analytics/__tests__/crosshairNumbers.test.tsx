import { act, cleanup, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import type { ComponentType } from 'react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { i18n } from '@/i18n/i18n'

interface Axis {
  type: string
  interval?: number
  max?: number
  minInterval?: number
  axisLabel: { formatter: (value: number) => string }
  axisPointer: { label: { formatter: (p: { value: number }) => string } }
}
type Option = Record<'xAxis' | 'yAxis', Axis | Axis[]> & { tooltip: { formatter: (params: unknown) => string } }

const state = vi.hoisted(() => ({
  options: [] as unknown[],
  handlers: {} as Record<string, (event: unknown) => void>,
  data: undefined as unknown,
}))

vi.mock('echarts/core', () => ({
  use: vi.fn(),
  connect: vi.fn(),
  init: () => ({
    setOption: (option: unknown) => state.options.push(option),
    on: (name: string, handler: (event: unknown) => void) => (state.handlers[name] = handler),
    off: vi.fn(),
    resize: vi.fn(),
    dispose: vi.fn(),
    dispatchAction: vi.fn(),
    getZr: () => ({ on: vi.fn(), off: vi.fn() }),
  }),
  graphic: { LinearGradient: class {} },
}))
vi.mock('@tanstack/react-query', async importOriginal => {
  const answer = () => ({ data: state.data, isLoading: false, isError: false })
  return {
    ...(await importOriginal<typeof import('@tanstack/react-query')>()),
    useQuery: answer,
    useQueries: ({ queries }: { queries: unknown[] }) => queries.map(answer),
  }
})
vi.mock('@/lib/analyticsFilters', () => ({
  useAnalyticsFilters: () => ({ toQueryString: () => '', setFilters: vi.fn(), filters: {} }),
  activeFilterCount: () => 0,
}))
vi.mock('@/components/analytics/filters/HealthRangeContext', () => ({
  useHealthRange: () => ({ from: '2026-05-01', to: '2026-05-31' }),
}))
vi.mock('@/providers/UserProvider', () => ({
  useUser: () => ({ locale: 'de', units: 'metric' }),
  useAccountToday: () => '2026-05-31',
}))
vi.mock('@/components/analytics/ChangepointMarkers', () => ({
  useChangepoints: () => [],
  changepointsToMarkLines: () => [],
}))

import HRVAnalysisChart from '../health/HRVAnalysis'
import SleepAnalysisChart from '../health/SleepAnalysis'
import SpO2Chart from '../health/SpO2Chart'
import FitnessProjection from '../insights/FitnessProjection'
import RunningFormTrend from '../RunningFormTrend'
import DistributionCharts from '../stats/DistributionCharts'
import PMCChartExtended from '../training/PMCChartExtended'
import PowerDurationCurve from '../training/PowerDurationCurve'
import TrainingVolumeChart from '../training/TrainingVolumeChart'
import YearProgressionChart from '../training/YearProgressionChart'
import ZoneDistributionChart from '../training/ZoneDistributionChart'

const language = i18n.language
beforeEach(async () => {
  state.options = []
  vi.stubGlobal(
    'ResizeObserver',
    class {
      observe = vi.fn()
      disconnect = vi.fn()
    },
  )
  await act(() => i18n.changeLanguage('de'))
})
afterEach(async () => {
  cleanup()
  vi.unstubAllGlobals()
  vi.unstubAllEnvs()
  await i18n.changeLanguage(language)
})

const shown = () => state.options.at(-1) as Option
const axis = (name: 'xAxis' | 'yAxis') => [shown()[name]].flat()[0]
const atCrosshair = (name: 'xAxis' | 'yAxis', value: number) => axis(name).axisPointer.label.formatter({ value })
const show = (Chart: ComponentType, data: unknown) => {
  state.data = data
  render(<Chart />)
}

const sleep = { date: '2026-05-01', duration_min: 450, score_overall: 80, deep_sleep_pct: 20, rem_sleep_pct: 20 }
const hrv = { date: '2026-05-01', rmssd: 48, day_rmssd: 50 }
const months = Array.from({ length: 12 }, () => 1000)
const year = { year: 2026, monthly: months, cumulative: months, total: 1000 }

it.each<[string, ComponentType, unknown, 'xAxis' | 'yAxis', number, string]>([
  ['sleep', SleepAnalysisChart, { points: [sleep] }, 'yAxis', 437.6, '7:17 h'],
  [
    'heart rate variability',
    HRVAnalysisChart,
    { points: [hrv], baseline_mean: 50, baseline_std: 10, seven_day_avg: 48, anomalies: [] },
    'yAxis',
    48.7312,
    '48,7 ms',
  ],
  ['oxygen saturation', SpO2Chart, [{ calendar_date: '2026-05-01', spo2_pct: 96 }], 'yAxis', 95.4321, '95,4 %'],
  ['power', PowerDurationCurve, { points: [{ duration_s: 60, power_w: 300 }] }, 'yAxis', 287.6543, '288 W'],
  ['the time of a power', PowerDurationCurve, { points: [{ duration_s: 60, power_w: 300 }] }, 'xAxis', 97.31, '1m 37s'],
  [
    'time in zones',
    ZoneDistributionChart,
    [{ period: '2026-05', zone_index: 1, total_seconds: 9000 }],
    'yAxis',
    8130.4,
    '2h 15m',
  ],
  ['progress of the year', YearProgressionChart, { years: [year] }, 'yAxis', 1234567.8, '1.234,6 km'],
])('names %s at the crosshair', async (_, Chart, data, name, value, text) => {
  show(Chart, data)
  expect(atCrosshair(name, value)).toBe(text)
})

const load = { date: '2020-06-27', ctl: 40, atl: 50, tsb: -10, tss: 60 }
it.each<[string, ComponentType, unknown]>([
  ['training load', PMCChartExtended, { days: [load], projection: [] }],
  ['volume', TrainingVolumeChart, [{ period: '2020-06-27', sport_type: 'cycling', value: 1000, period_total: 1000 }]],
  ['time in zones', ZoneDistributionChart, [{ period: '2020-06-27', zone_index: 1, total_seconds: 9000 }]],
  ['running form', RunningFormTrend, { points: [{ activity_id: 'a', date: '2020-06-27', duty_factor: 0.3, tier: 0 }] }],
])('writes the days of the %s in the app language', (_, Chart, data) => {
  show(Chart, data)
  const { axisLabel, axisPointer } = axis('xAxis') as unknown as {
    axisLabel: { formatter: (day: string) => string }
    axisPointer: { label: { formatter: (p: { value: string }) => string } }
  }
  expect(axisLabel.formatter('2020-06-27')).toBe('27. Juni 2020')
  expect(axisPointer.label.formatter({ value: '2020-06-27' })).toBe('27. Juni 2020')
})

it.each(['America/Los_Angeles', 'Asia/Kathmandu'])('keeps the volume and zone group dates in %s', async zone => {
  vi.stubEnv('TZ', zone)
  expect(Intl.DateTimeFormat().resolvedOptions().timeZone).toBe(
    Intl.DateTimeFormat('en', { timeZone: zone }).resolvedOptions().timeZone,
  )
  await i18n.changeLanguage('en')
  const periods = ['0001-01-01', '2019-12-30', '2020-03-01']
  const labels = ['Jan 1, 1', 'Dec 30, 2019', 'Mar 1, 2020']

  for (const [Chart, points] of [
    [TrainingVolumeChart, periods.map(period => ({ period, sport_type: 'cycling', value: 1000, period_total: 1000 }))],
    [ZoneDistributionChart, periods.map(period => ({ period, zone_index: 1, total_seconds: 9000 }))],
  ] as const) {
    show(Chart, points)
    const { data, axisLabel, axisPointer } = axis('xAxis') as unknown as {
      data: string[]
      axisLabel: { formatter: (day: string) => string }
      axisPointer: { label: { formatter: (p: { value: string }) => string } }
    }
    expect(data).toEqual(periods)
    expect(data.map(day => axisLabel.formatter(day))).toEqual(labels)
    expect(data.map(value => axisPointer.label.formatter({ value }))).toEqual(labels)
    cleanup()
  }
})

it('writes the numbers of the projection in the app language in its tooltip', () => {
  show(FitnessProjection, [
    {
      metric: 'ctl',
      target: 1250.5,
      current: 42.123456,
      predicted_date: '2020-03-14',
      on_track: true,
      weekly_needed: 0,
    },
  ])
  const point = { axisValueLabel: 'CTL', color: '#000' }
  const html = shown().tooltip.formatter([
    { ...point, seriesName: 'Ist', value: 42.123456 },
    { ...point, seriesName: 'Ziel', value: 1250.5 },
  ])
  expect(html).toContain('>42,1<')
  expect(html).toContain('>1.250,5<')
  expect(document.body.textContent).toContain('14. März 2020')
})

it('names a time of the power curve alike in the tooltip and at the crosshair', () => {
  show(PowerDurationCurve, { points: [{ duration_s: 90, power_w: 300 }] })
  expect(shown().tooltip.formatter([{ seriesName: 'x', value: [90, 300], color: '#000' }])).toContain('1m 30s')
  expect(atCrosshair('xAxis', 90)).toBe('1m 30s')
})

it('puts the ticks for times in zones at whole hours of the highest bar', () => {
  show(ZoneDistributionChart, [
    { period: '2026-05', zone_index: 1, total_seconds: 9000 },
    { period: '2026-05', zone_index: 2, total_seconds: 9000 },
    { period: '2026-06', zone_index: 1, total_seconds: 9000 },
  ])
  expect(axis('yAxis')).toMatchObject({ interval: 3600, max: 5 * 3600 })
})

it('fits the axis to the zones that the legend shows', () => {
  show(ZoneDistributionChart, [
    { period: '2026-05', zone_index: 1, total_seconds: 190 * 3600 },
    { period: '2026-05', zone_index: 2, total_seconds: 5400 },
  ])
  expect(axis('yAxis').max).toBe(200 * 3600)
  state.handlers.legendselectchanged({ selected: { 'Zone 1': false, 'Zone 2': true } })
  expect(axis('yAxis')).toEqual({ interval: 3600, max: 2 * 3600 })
})

it('names ticks between whole hours exactly', async () => {
  show(YearProgressionChart, { years: [year] })
  await userEvent.selectOptions(screen.getByRole('combobox'), 'moving_time_s')
  const { formatter } = axis('yAxis').axisLabel
  expect([0, 20_000, 36_000, 7_200_000].map(formatter)).toEqual(['0', '5,6', '10', '2k'])
  // 1,500 h and 1,800 h are not the same.
  expect([5_400_000, 6_480_000].map(formatter)).toEqual(['1,5k', '1,8k'])
})

it('names the values of a distribution on the axis and at the crosshair', async () => {
  const user = userEvent.setup()
  show(DistributionCharts, [{ label: 'cycling', value: 2_000_000 }])
  const bars = () => (state.options as Option[]).filter(o => o.xAxis).at(-1)!.xAxis as Axis
  await user.click(screen.getAllByRole('button', { name: 'Balken' })[0])
  // Never a part of an activity.
  expect(bars().minInterval).toBe(1)

  await user.click(screen.getByRole('button', { name: 'Zeit' }))
  const { interval, max, axisLabel, axisPointer } = bars()
  expect([interval, max].map(v => axisLabel.formatter(v!))).toEqual(['200 h', '600 h'])
  expect(axisPointer.label.formatter({ value: 1_999_000 })).toBe('555h 16m')

  await user.click(screen.getByRole('button', { name: 'Distanz' }))
  expect(bars().axisPointer.label.formatter({ value: 1_234_567 })).toBe('1.234,6 km')
})
