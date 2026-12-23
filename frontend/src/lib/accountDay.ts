import { endOfMonth, startOfMonth, subMonths, subYears } from 'date-fns'
import { parseLocalISO, toLocalISO } from '@/lib/dateUtils'
import { browserTimeZone, isValidTimeZone, zonedDate } from '@/lib/taskSchedule'

/** A time zone the browser knows, else undefined (the browser's own zone). */
export function knownZone(timeZone: string | null | undefined): string | undefined {
  return timeZone && isValidTimeZone(timeZone) ? timeZone : undefined
}

/** Calendar day `YYYY-MM-DD` of `at` in `timeZone` (the browser's zone when absent or unknown). */
export function dayIn(at: Date, timeZone?: string | null): string {
  return zonedDate(at, knownZone(timeZone) ?? browserTimeZone())
}

/** The day `days` after `day` (`YYYY-MM-DD`). */
export function addDays(day: string, days: number): string {
  const [y, m, d] = day.split('-').map(Number)
  return new Date(Date.UTC(y, m - 1, d + days)).toISOString().slice(0, 10)
}

export interface DateRange {
  from: string
  to: string
}

/** Days, months and years back from today, a whole calendar month or year, or everything. */
export type RangePreset =
  | '7d'
  | '30d'
  | '90d'
  | '180d'
  | '365d'
  | '1m'
  | '3m'
  | '6m'
  | '1y'
  | 'thisMonth'
  | 'lastMonth'
  | 'thisYear'
  | 'ly'
  | 'all'

/** The year of a day `YYYY-MM-DD`. */
export function yearOf(day: string): number {
  return Number(day.slice(0, 4))
}

/** The days a preset covers. today is the current day of the account (useAccountToday). */
export function presetToRange(preset: RangePreset, today: string): DateRange {
  const back = (from: Date) => ({ from: toLocalISO(from), to: today })
  const month = (day: Date) => ({
    from: toLocalISO(startOfMonth(day)),
    to: toLocalISO(endOfMonth(day)),
  })
  const year = (y: number) => ({ from: `${y}-01-01`, to: `${y}-12-31` })
  switch (preset) {
    case 'all':
      return { from: '0001-01-01', to: today }
    case 'thisMonth':
      return month(parseLocalISO(today))
    case 'lastMonth':
      return month(subMonths(parseLocalISO(today), 1))
    case 'thisYear':
      return year(yearOf(today))
    case 'ly':
      return year(yearOf(today) - 1)
    case '1m':
    case '3m':
    case '6m':
      return back(subMonths(parseLocalISO(today), parseInt(preset)))
    case '1y':
      return back(subYears(parseLocalISO(today), 1))
    default:
      return { from: addDays(today, -parseInt(preset)), to: today }
  }
}
