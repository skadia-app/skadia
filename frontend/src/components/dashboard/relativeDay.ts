import type { ActivitySummary } from '@/api/activitySummary'
import { dayIn, yearOf } from '@/lib/accountDay'
import { activeLocale, fmtDate } from '@/lib/format'

/** Whole days from one day `YYYY-MM-DD` to another. */
export function daysBetween(from: string, to: string): number {
  return Math.round((Date.parse(to) - Date.parse(from)) / 86_400_000)
}

const format = (day: string, options: Intl.DateTimeFormatOptions) => fmtDate(`${day}T00:00:00Z`, options, 'UTC')

export const weekday = (day: string) => format(day, { weekday: 'short' })

/** The weekday with the date. */
export const dayAndDate = (day: string) => format(day, { weekday: 'short', day: 'numeric', month: 'short' })

export const shortDate = (day: string) => format(day, { day: 'numeric', month: 'short' })
export const fullDate = (day: string) => format(day, { day: 'numeric', month: 'short', year: 'numeric' })

/** The date in a year that is known, in full. */
export const longDate = (day: string) => format(day, { day: 'numeric', month: 'long' })

/** "Today" and "yesterday" as the language writes them within a sentence. */
function near(days: number): string {
  return new Intl.RelativeTimeFormat(activeLocale(), { numeric: 'auto' }).format(-days, 'day')
}

/** The last day of a week: "today", or its weekday in a language in which the word is too long for a column. */
export function todayLabel(day: string): string {
  const word = near(0)
  return word.length > 7 ? weekday(day) : word.charAt(0).toLocaleUpperCase(activeLocale()) + word.slice(1)
}

/** A day in few words: today, yesterday, the weekday of the last days or the date. */
export function relativeDay(day: string, today: string): string {
  const days = daysBetween(day, today)
  if (days === 0 || days === 1) return near(days)
  if (days > 1 && days < 7) return weekday(day)
  // Without the year the date would be read as that of the last twelve months.
  const old = days > 330 || (days < 0 && yearOf(day) !== yearOf(today))
  return format(day, { day: 'numeric', month: 'short', year: old ? 'numeric' : undefined })
}

/** The day of an activity where it took place. */
export function activityDay({ started_at, timezone }: ActivitySummary, today: string): string {
  return relativeDay(dayIn(new Date(started_at), timezone ?? 'UTC'), today)
}
