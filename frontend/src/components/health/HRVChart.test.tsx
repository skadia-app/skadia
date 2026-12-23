import { render } from '@testing-library/react'
import { expect, it, vi } from 'vitest'
import type { HealthHRVEntry } from '@/api/health'
import { i18n } from '@/i18n/i18n'
import HRVChart from './HRVChart'

const capture = vi.hoisted(() => vi.fn())
vi.mock('@/hooks/useECharts', () => ({
  useECharts: (build: (theme: object) => unknown) => {
    capture(build({}))
    return null
  },
}))

const entry = (calendar_date: string, over: Partial<HealthHRVEntry>): HealthHRVEntry => ({
  user_id: 'example',
  measured_at_utc: `${calendar_date}T05:00:00Z`,
  calendar_date,
  series_kind: 'snapshot',
  is_day_value: false,
  rmssd_ms: null,
  sdrr_ms: null,
  time_of_day: null,
  source_type: 'garmin',
  ...over,
})
const weekly = (day: string, weekly_avg_ms: number) => entry(day, { series_kind: 'weekly_avg', weekly_avg_ms })

it('keeps readings and the weekly mean apart', async () => {
  await i18n.changeLanguage('en')
  render(
    <HRVChart
      data={[
        weekly('2026-06-15', 55),
        weekly('2026-06-16', 56),
        entry('2026-06-16', { rmssd_ms: 48, is_day_value: true }),
        entry('2026-06-16', { rmssd_ms: 70 }),
        entry('2026-06-16', { sdrr_ms: 90 }),
      ]}
    />,
  )
  const option = capture.mock.lastCall?.[0]
  expect(option.xAxis.data).toEqual(['2026-06-15', '2026-06-16'])
  expect(option.series.map((s: { name: string; data: unknown }) => [s.name, s.data])).toEqual([
    [i18n.t('healthCharts.hrvDayValue'), [null, 48]],
    [i18n.t('healthCharts.sevenDayAverage'), [null, 48]],
    [i18n.t('healthCharts.hrvKinds.weeklyAverage'), [55, 56]],
    [i18n.t('healthCharts.hrvOtherReadings'), [['2026-06-16', 70]]],
  ])
})

it('shows only the weekly mean when nothing else exists', () => {
  render(<HRVChart data={[weekly('2026-06-15', 55)]} />)
  expect(capture.mock.lastCall?.[0].legend.data).toEqual([i18n.t('healthCharts.hrvKinds.weeklyAverage')])
})
