import { describe, expect, it } from 'vitest'
import type { RidgeWeek, RidgeYear, YearRidge } from '@/api/analytics'
import { earlierTours, newestYears, passed, weekMiddle, weekOf, weekStart } from './yearRidge'

const sums = {
  activities: 1,
  moving_time_s: 1,
  distance_m: 1,
  elevation_gain_m: 1,
  elevation_loss_m: 1,
  lifts_deducted: { distance: false, ascent: false, descent: false },
}
const year = (number: number, ...weeks: number[]): RidgeYear => ({
  year: number,
  total: sums,
  same_day: sums,
  weeks: weeks.map(
    (week): RidgeWeek => ({ week, ...sums, most_ascent: `${number}-${week}`, most_descent: `${number}-${week}` }),
  ),
})
const ridge = (today: string, ...years: RidgeYear[]): YearRidge => ({
  today,
  years,
  tours: years.flatMap(({ weeks }) =>
    weeks.map(({ most_ascent: id }) => ({
      ...sums,
      id,
      title: id,
      title_is_manual: true,
      date: '',
      sport_type: 'cycling',
      is_electric: false,
    })),
  ),
})

describe('weeks', () => {
  it('have seven days from 1 January, and the last one takes the rest', () => {
    expect(['2026-01-07', '2026-01-08', '2026-12-23', '2026-12-24', '2026-12-31'].map(weekOf)).toEqual([
      1, 2, 51, 52, 52,
    ])
    expect(weekOf('2028-12-31')).toBe(52)
    expect([weekStart(2026, 1), weekStart(2026, 52), weekStart(2028, 10)]).toEqual([
      '2026-01-01',
      '2026-12-24',
      '2028-03-04',
    ])
  })

  it('lie within the year', () => {
    expect(weekMiddle(1)).toBeCloseTo(3.5 / 365)
    expect(weekMiddle(52)).toBeCloseTo(361 / 365)
    expect(passed('2026-12-31')).toBe(1)
    expect(passed('2028-12-31')).toBe(1)
  })
})

it('shows years without activities in between, but none before the first', () => {
  const some = ridge('2026-06-01', year(2026, 1), year(2023, 1))
  expect(newestYears(some, 10).map(({ year, data }) => [year, !!data])).toEqual([
    [2026, true],
    [2025, false],
    [2024, false],
    [2023, true],
  ])
  expect(newestYears(some, 2)).toHaveLength(2)
  expect(newestYears(ridge('2026-06-01'), 10)).toEqual([])
})

describe('tours around this time', () => {
  const found = (today: string, ...years: RidgeYear[]) =>
    earlierTours(ridge(today, ...years), 'time', 4).map(({ id }) => id)

  it('prefer the same week, then the one before', () => {
    expect(
      found('2026-06-15', year(2026, 24), year(2025, 23, 24, 25), year(2024, 23, 25), year(2023, 25), year(2022, 26)),
    ).toEqual(['2025-24', '2024-23', '2023-25'])
  })

  it('look into the neighbouring year at the turn of the year', () => {
    expect(found('2026-01-01', year(2025, 2, 52), year(2024, 52), year(2023, 1))).toEqual(['2024-52', '2023-1'])
    // Never into the present year; the first known year can be the neighbour of the one before.
    expect(found('2026-12-31', year(2026, 1), year(2025, 1))).toEqual(['2025-1'])
  })

  it('are at most four', () => {
    expect(found('2026-06-15', ...[2025, 2024, 2023, 2022, 2021].map(number => year(number, 24)))).toHaveLength(4)
  })
})
