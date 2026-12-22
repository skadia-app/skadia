import { describe, expect, it } from 'vitest'
import { dailyMeans, dayTooltip, seriesLine } from '../healthChart'

describe('dailyMeans', () => {
  it('averages per day, sorts the days and skips missing values', () => {
    const entries = [
      { day: '2026-03-02', value: 97 },
      { day: '2026-03-01', value: 90 },
      { day: '2026-03-01', value: 95 },
      { day: '2026-03-01', value: null },
      { day: '2026-03-03', value: null },
    ]
    expect([
      ...dailyMeans(
        entries,
        e => e.day,
        e => e.value,
      ),
    ]).toEqual([
      ['2026-03-01', 92.5],
      ['2026-03-02', 97],
    ])
  })
})

describe('dayTooltip', () => {
  const item = { axisValueLabel: 'Mar 1', color: '#000', seriesName: '<b>Weight</b>', value: 71 }

  it('lists the series with a value and escapes their names', () => {
    const { formatter } = dayTooltip(i => seriesLine(i, `${i.value} kg`))
    const html = formatter([item, { ...item, seriesName: 'Body fat', value: null }])
    expect(html).toContain('Mar 1')
    expect(html).toContain('71 kg')
    expect(html).toContain('&lt;b&gt;Weight')
    expect(html).not.toContain('Body fat')
    expect(formatter([])).toBe('')
  })
})
