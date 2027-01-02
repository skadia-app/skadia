import type { RidgeTour, RidgeWeek, RidgeYear, YearRidge } from '@/api/analytics'
import { addDays, yearOf } from '@/lib/accountDay'
import type { Measure } from './measures'
import { daysBetween } from './relativeDay'

// The weeks here are not those of the calendar: the first has the days 1 to 7 of
// the year and the last also takes the one or two days left over. So the weeks of
// all years lie above each other.

const LAST_WEEK = 52
const YEAR_DAYS = 365

export const WEEKS: readonly number[] = Array.from({ length: LAST_WEEK }, (_, index) => index + 1)

const dayOfYear = (day: string) => daysBetween(`${day.slice(0, 4)}-01-01`, day) + 1

export const weekOf = (day: string) => Math.min(Math.ceil(dayOfYear(day) / 7), LAST_WEEK)

/** The day on which a week begins. */
export const weekStart = (year: number, week: number) => addDays(`${year}-01-01`, (week - 1) * 7)

/** How much of the year has passed in the middle of a week, from 0 to 1. */
export const weekMiddle = (week: number) =>
  (week === LAST_WEEK ? (LAST_WEEK * 7 - 7 + YEAR_DAYS) / 2 : week * 7 - 3.5) / YEAR_DAYS

/** How much of the year has passed at the end of a day, from 0 to 1. */
export const passed = (day: string) => Math.min(dayOfYear(day) / YEAR_DAYS, 1)

/** The newest years, the newest first. A year without activities in between has no weeks. */
export function newestYears(ridge: YearRidge, count: number): { year: number; data?: RidgeYear }[] {
  if (ridge.years.length === 0) return []
  const newest = ridge.years[0].year
  const known = new Map(ridge.years.map(data => [data.year, data]))
  const length = Math.min(count, newest - ridge.years[ridge.years.length - 1].year + 1)
  return Array.from({ length }, (_, index) => ({ year: newest - index, data: known.get(newest - index) }))
}

/** The biggest tour of a week, by descent if that is shown and by ascent otherwise. */
export function biggestTour(ridge: YearRidge, week: RidgeWeek, measure: Measure): RidgeTour | undefined {
  const id = measure === 'descent' ? week.most_descent : week.most_ascent
  return ridge.tours.find(tour => tour.id === id)
}

/**
 * For each earlier year the biggest tour of the present week, or else of the week
 * before or after it, the newest years first.
 */
export function earlierTours(ridge: YearRidge, measure: Measure, count: number): RidgeTour[] {
  const thisYear = yearOf(ridge.today)
  const week = weekOf(ridge.today)
  const weeks = new Map(
    ridge.years
      .filter(({ year }) => year < thisYear)
      .flatMap(({ year, weeks }) => weeks.map(data => [year * LAST_WEEK + data.week, data] as const)),
  )
  const oldest = ridge.years.at(-1)?.year ?? thisYear
  const tours: RidgeTour[] = []
  // Over the turn of the year the neighbour belongs to another year.
  for (let year = thisYear - 1; year >= oldest - 1 && tours.length < count; year--) {
    const at = year * LAST_WEEK + week
    const found = weeks.get(at) ?? weeks.get(at - 1) ?? weeks.get(at + 1)
    const tour = found && biggestTour(ridge, found, measure)
    if (tour) tours.push(tour)
  }
  return tours
}
