import type { TFunction } from 'i18next'
import { addDays } from '@/lib/accountDay'
import { fmtDateCompact, fmtDateTime } from '@/lib/format'
import { browserTimeZone, zonedDate, zonedLocalToInstant } from '@/lib/taskSchedule'

export interface VersionPeriodFormatOptions {
  timeZone?: string
  locale?: string
  alwaysShowTime?: boolean
}

function toTimestamp(value: string | number | null | undefined): number | null {
  if (value == null) return null
  const ms = typeof value === 'number' ? value : Date.parse(value)
  return Number.isNaN(ms) ? null : ms
}

/**
 * Whether an instant is the very first moment of its local calendar day in
 * `timeZone`. This handles DST spring-forward transitions at midnight (where
 * 01:00 is the day's first instant) and fall-back transitions with two
 * midnights (only the first counts as the day start).
 */
export function isVersionDayStart(instantMs: number, timeZone: string): boolean {
  const day = zonedDate(new Date(instantMs), timeZone)
  return zonedLocalToInstant(day, '00:00', timeZone).getTime() === instantMs
}

/** Local calendar days (YYYY-MM-DD) in `timeZone` on which two or more versions start. */
export function sameDayVersionStartDays(
  starts: readonly (string | number | null | undefined)[],
  timeZone: string,
): Set<string> {
  const counts = new Map<string, number>()
  for (const start of starts) {
    const ms = toTimestamp(start)
    if (ms === null) continue
    const day = zonedDate(new Date(ms), timeZone)
    counts.set(day, (counts.get(day) ?? 0) + 1)
  }
  const repeated = new Set<string>()
  for (const [day, count] of counts) {
    if (count > 1) repeated.add(day)
  }
  return repeated
}

/**
 * Formats a version start timestamp in the viewer's time zone. Shows only the
 * calendar day when it falls on the first instant of that day and no other
 * version starts on the same day; otherwise includes the clock time.
 */
export function formatVersionInstant(
  value: string | number,
  allStarts: readonly (string | number | null | undefined)[],
  opts: VersionPeriodFormatOptions = {},
): string {
  const ms = toTimestamp(value)
  if (ms === null) return '—'
  const zone = opts.timeZone ?? browserTimeZone()
  const day = zonedDate(new Date(ms), zone)
  const repeated = sameDayVersionStartDays(allStarts, zone)
  if (opts.alwaysShowTime || !isVersionDayStart(ms, zone) || repeated.has(day)) {
    return fmtDateTime(ms, zone, opts.locale)
  }
  return fmtDateCompact(ms, zone, opts.locale)
}

/**
 * Formats an exclusive version end timestamp in the viewer's time zone. At a
 * day start, the preceding calendar day is the last included day; otherwise
 * shows the exact cutover date and time.
 */
export function formatVersionEnd(value: string | number, opts: VersionPeriodFormatOptions = {}): string {
  const ms = toTimestamp(value)
  if (ms === null) return '—'
  const zone = opts.timeZone ?? browserTimeZone()
  if (isVersionDayStart(ms, zone)) {
    return fmtDateCompact(ms - 1, zone, opts.locale)
  }
  return fmtDateTime(ms, zone, opts.locale)
}

/** Formats a non-current validity range for leaderboards, history and version lists. */
export function formatVersionRange(
  range: { from: string | null; until: string | null },
  allStarts: readonly (string | number | null | undefined)[],
  t: TFunction,
  opts: VersionPeriodFormatOptions = {},
): string {
  const start = range.from ? formatVersionInstant(range.from, allStarts, opts) : null
  const end = range.until ? formatVersionEnd(range.until, opts) : null
  if (!start) return t('segmentsList.leaderboard.until', { date: end })
  if (!end) return t('segmentsList.leaderboard.from', { date: start })
  return t('segmentsList.leaderboard.range', { start, end })
}

/** Formats a version or gap period in the Versions section ("von Anfang an", "bis …", "seit …", "… – …"). */
export function formatVersionListPeriod(
  range: { from: string | null; until: string | null },
  allStarts: readonly (string | number | null | undefined)[],
  t: TFunction,
  opts: VersionPeriodFormatOptions = {},
): string {
  if (!range.from && !range.until) return t('segmentDetail.versions.fromBeginning')
  if (range.from && !range.until) {
    const ms = toTimestamp(range.from)
    const start = formatVersionInstant(range.from, allStarts, opts)
    if (ms !== null && ms > Date.now()) return t('segmentsList.leaderboard.from', { date: start })
    return t('segmentDetail.versions.since', { date: start })
  }
  return formatVersionRange(range, allStarts, t, opts)
}

/**
 * Earliest calendar day (YYYY-MM-DD) in `timeZone` strictly after the given
 * version start, or undefined when the version has no start.
 */
export function minNewVersionDay(
  currentVersionValidFromAt: string | null | undefined,
  timeZone: string,
): string | undefined {
  const ms = toTimestamp(currentVersionValidFromAt)
  if (ms === null) return undefined
  return addDays(zonedDate(new Date(ms), timeZone), 1)
}

/**
 * Latest calendar day (YYYY-MM-DD) in `timeZone` whose first instant is
 * strictly before `validUntilAt`, or undefined when open-ended.
 */
export function maxVersionStartDay(validUntilAt: string | null | undefined, timeZone: string): string | undefined {
  const ms = toTimestamp(validUntilAt)
  if (ms === null) return undefined
  const day = zonedDate(new Date(ms), timeZone)
  return isVersionDayStart(ms, timeZone) ? addDays(day, -1) : day
}

export const EARLIEST_VERSION_DAY = '1900-01-01'

export function versionDayLimits(currentStart: string | null | undefined) {
  const zone = browserTimeZone()
  const today = zonedDate(new Date(), zone)
  const nextDay = minNewVersionDay(currentStart, zone)
  const minDay = nextDay && nextDay > EARLIEST_VERSION_DAY ? nextDay : EARLIEST_VERSION_DAY
  return { zone, today, minDay, startedToday: minDay > today }
}

/** Calendar-day bounds for moving an existing version's start date. */
export function versionEditDayLimits(
  prevValidFromAt: string | null | undefined,
  validUntilAt: string | null | undefined,
  timeZone?: string,
) {
  const zone = timeZone ?? browserTimeZone()
  const today = zonedDate(new Date(), zone)
  const nextDay = minNewVersionDay(prevValidFromAt, zone)
  const minDay = nextDay && nextDay > EARLIEST_VERSION_DAY ? nextDay : EARLIEST_VERSION_DAY
  const maxBeforeEnd = maxVersionStartDay(validUntilAt, zone)
  const maxDay = maxBeforeEnd && maxBeforeEnd < today ? maxBeforeEnd : today
  return { zone, today, minDay, maxBeforeEnd, maxDay }
}
