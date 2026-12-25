import { atLocalMidnight } from '@/components/gear/workshop/dates'
import { fmtDate } from '@/lib/format'

/**
 * The time zone in which to read the day of a service. The form stores a day without a time as midnight in UTC. An entry
 * with a time belongs to the day it has in the zone of the account.
 */
export function serviceDayZone(performedAt: string, accountZone: string | undefined): string | undefined {
  return atLocalMidnight(performedAt, 'UTC') ? 'UTC' : accountZone
}

/** A point in time as a day in this time zone, by default the one of the browser. */
export function formatDateShort(dateStr: string, locale: string, timezone?: string): string {
  return fmtDate(dateStr, { day: '2-digit', month: '2-digit', year: '2-digit' }, timezone, locale)
}

/** A calendar day such as the purchase date, the same in every time zone. */
export function formatDateLong(dateStr: string, locale: string): string {
  return fmtDate(dateStr, { day: 'numeric', month: 'long', year: 'numeric' }, 'UTC', locale)
}
