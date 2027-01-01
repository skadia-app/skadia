import type { TFunction } from 'i18next'
import { ApiError } from '@/api/client'
import type { GarminSince } from '@/api/garminConnection'
import { dayIn } from '@/lib/accountDay'
import { isEncryptionMissing } from '@/lib/encryptionMissing'
import { fmtDate, fmtDateMedium, fmtDateTimeMedium, fmtTime } from '@/lib/format'

/** Where Garmin issues the key. */
export const GARMIN_KEY_PAGE = 'https://connect.garmin.com/app/settings/personalApiToken'

export const GARMIN_INTERVALS = [15, 60, 360, 1440, 0] as const

// Codes of the server. Each has a text of its own, everything else a general one.
const ERRORS = new Set([
  'garmin_not_connected',
  'garmin_already_connected',
  'garmin_selection_outdated',
  'garmin_key_rejected',
  'garmin_key_unreadable',
  'garmin_other_account',
  'garmin_unknown_account',
  'garmin_unavailable',
])
const PROBLEMS = new Set([
  'unavailable',
  'throttled',
  'key_rejected',
  'key_unreadable',
  'no_encryption_key',
  'storage',
  'other_import',
])
const REASONS = new Set([
  'interrupted',
  'no_file',
  'too_large',
  'unreadable',
  'slow',
  'denied',
  'unavailable',
  'throttled',
  'storage',
])

const HEALTH_PROBLEMS = new Set(['refused', 'unreadable', 'unavailable', 'throttled'])

export function garminErrorCode(error: unknown): string | undefined {
  if (!(error instanceof ApiError)) return undefined
  const code = error.json?.error ?? error.json?.code
  return typeof code === 'string' ? code : undefined
}

export function garminErrorLabel(error: unknown, t: TFunction, timezone: string): string {
  const code = garminErrorCode(error)
  if (code === 'garmin_throttled' && error instanceof ApiError) {
    const details = error.json?.details as { retry_at?: unknown } | undefined
    if (typeof details?.retry_at === 'string')
      return t('garminConnection.errors.garmin_throttled_until', { time: garminTime(details.retry_at, t, timezone) })
  }
  if (isEncryptionMissing(error)) return t('common.encryptionNotConfigured')
  if (error instanceof ApiError && error.status === 429) return t('garminConnection.errors.too_many_requests')
  return t(`garminConnection.errors.${code && ERRORS.has(code) ? code : 'other'}`)
}

/** Why the last fetch ended early. */
export function garminProblemLabel(problem: string, t: TFunction): string {
  return t(`garminConnection.problems.${PROBLEMS.has(problem) ? problem : 'other'}`)
}

/** Why an activity could not be imported. */
export function garminReasonLabel(reason: string, t: TFunction): string {
  return t(`garminConnection.reasons.${REASONS.has(reason) ? reason : 'other'}`)
}

/** Why the values of one kind could not be fetched. */
export function garminHealthProblemLabel(problem: string, t: TFunction): string {
  return t(`garminConnection.health.problems.${HEALTH_PROBLEMS.has(problem) ? problem : 'other'}`)
}

/** A time of today as "today, 14:05", any other with its date. */
export function garminTime(at: string, t: TFunction, timezone: string): string {
  if (dayIn(new Date(at), timezone) !== dayIn(new Date(), timezone)) return fmtDateTimeMedium(at, timezone)
  return t('garminConnection.today', { time: fmtTime(at, timezone) })
}

export const garminDay = (day: string) => fmtDateMedium(day, 'UTC')
export const garminMonth = (day: string) => fmtDate(day, { month: 'long', year: 'numeric' }, 'UTC')

export function garminSinceLabel(since: GarminSince, t: TFunction): string {
  return since === 'all'
    ? t('garminConnection.since.all')
    : t('garminConnection.since.from', { date: garminDay(since) })
}

/** The first day of an earlier range comes before that of `than`. */
export function isEarlierSince(since: GarminSince, than: GarminSince): boolean {
  return than !== 'all' && (since === 'all' || since < than)
}
