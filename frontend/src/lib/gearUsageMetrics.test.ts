import { describe, expect, it } from 'vitest'
import {
  balanceMetrics,
  counterMetrics,
  formatUsageMetric,
  intervalMetrics,
  limitMetric,
  formatMetricInput,
  metricInput,
  readingMetrics,
  rotationMetrics,
} from './gearUsageMetrics'

const metric = { options: { locale: 'en-US', units: 'metric' } } as const
const imperial = { options: { locale: 'en-US', units: 'imperial' } } as const

describe('usage metrics', () => {
  it('offers calendar days as a limit only and uses not for rotations', () => {
    expect(counterMetrics).not.toContain('elapsed_days')
    expect(intervalMetrics).toContain('elapsed_days')
    expect(rotationMetrics).not.toContain('activity_count')
  })

  it('reports days of use without taking a balance or a limit for them', () => {
    expect(readingMetrics).toEqual([...counterMetrics, 'use_days'])
    for (const entered of [balanceMetrics, intervalMetrics, rotationMetrics]) expect(entered).not.toContain('use_days')
    expect(formatUsageMetric('use_days', 12, metric)).toBe('12 days')
  })

  it('counts hours as moving time and keeps recorded operating time readable', () => {
    for (const offered of [intervalMetrics, rotationMetrics, balanceMetrics]) {
      expect(offered).toContain('moving_time_s')
      expect(offered).not.toContain('elapsed_time_s')
    }
    expect(counterMetrics).toContain('elapsed_time_s')
    expect(limitMetric('elapsed_time_s')).toBe('moving_time_s')
    expect(limitMetric('distance_m')).toBe('distance_m')
  })

  it.each([
    ['distance_m', 1609.344, metric, '1.6 km'],
    ['distance_m', 1609.344, imperial, '1.0 mi'],
    ['elevation_gain_m', 100, imperial, '328 ft'],
    ['moving_time_s', 0, metric, '0 min'],
    ['moving_time_s', 2, metric, '2 sec'],
    ['moving_time_s', 59.96, metric, '1 min'],
    ['moving_time_s', 1500, metric, '25 min'],
    ['moving_time_s', 3599, metric, '1 hr'],
    ['moving_time_s', 5400, metric, '1.5 hr'],
    ['elapsed_days', 1, metric, '1 day'],
    ['elapsed_days', 0, metric, '0 days'],
    ['elapsed_days', 0.25, metric, '6 hr'],
    ['elapsed_days', -0.25, metric, '−6 hr'],
    ['elapsed_days', 0.01, metric, '14.4 min'],
    ['elapsed_days', 0.00001, metric, '1 min'],
    ['use_days', 0.5, metric, '1 day'],
    // 23.98 hours would read as 24 hours.
    ['elapsed_days', 0.999, metric, '1 day'],
    ['elapsed_days', 120.25, metric, '120 days'],
    ['activity_count', 1234, metric, '1,234'],
    ['distance_m', undefined, metric, '—'],
  ] as const)('formats %s %s', (key, value, units, text) => {
    expect(formatUsageMetric(key, value, units)).toBe(text)
  })

  it('shows converted limits without conversion digits and keeps the stored value while unchanged', () => {
    const input = metricInput('distance_m', 'imperial')
    expect(input.text(500_000)).toBe('310.686')
    expect(input.value('310.686', 500_000)).toBe(500_000)
    expect(input.value('311', 500_000)).toBeCloseTo(311 * 1609.344)
    // A share equal to the opening balance it belongs to, entered by the text shown for that.
    expect(input.value(input.text(750_000), undefined, 750_000)).toBe(750_000)
    expect(formatMetricInput('distance_m', 750_000, { units: 'imperial', locale: 'en' })).toBe('466.028\u00a0mi')
    // Without grouping, which the field would read as a decimal separator.
    expect(formatMetricInput('distance_m', 2_000_000, { units: 'metric', locale: 'de' })).toBe('2000\u00a0km')
    expect(formatMetricInput('distance_m', 1_234_567, { units: 'metric', locale: 'en' })).toBe('1234.567\u00a0km')
  })

  it('keeps a short duration readable in hours', () => {
    const input = metricInput('moving_time_s', 'metric')
    expect(input.text(5)).toBe('0.00139')
    expect(input.value(input.text(5), 5)).toBe(5)
  })
})
