import type { TFunction } from 'i18next'
import type { DueWindow, TaskForecast } from '@/api/workshop'
import { dateFormat } from '@/lib/format'

/**
 * The estimated range of an item: its window, or the single estimated day of
 * a server that names no window yet. Undefined for exact deadlines.
 */
export function estimatedWindow(item: {
  dueAt?: string
  dueWindow?: DueWindow
  estimated?: boolean
}): DueWindow | undefined {
  if (!item.estimated) return undefined
  if (item.dueWindow) return item.dueWindow
  return item.dueAt ? { from: item.dueAt, through: item.dueAt } : undefined
}

/**
 * Formats a window of local days. Both ends are the first instants of their
 * days in the workshop zone, so they are formatted in that zone; a one-day
 * window shows as a single date.
 */
export function formatDueWindow(window: DueWindow, zone: string, locale: string) {
  const format = dateFormat({ dateStyle: 'medium', timeZone: zone || 'UTC' }, undefined, locale)
  const from = new Date(window.from)
  const through = new Date(window.through)
  if (Number.isNaN(from.getTime()) || Number.isNaN(through.getTime())) return undefined
  return format.format(from) === format.format(through) ? format.format(from) : format.formatRange(from, through)
}

/** "around 3–10 May 2027, if usage stays the same", or undefined without an estimate. */
export function forecastRangeText(
  item: { dueAt?: string; dueWindow?: DueWindow; estimated?: boolean },
  zone: string,
  locale: string,
  t: TFunction,
) {
  const window = estimatedWindow(item)
  const range = window && formatDueWindow(window, zone, locale)
  return range ? t('workshop.care.status.forecastRange', { range }) : undefined
}

/** Whether a usage forecast lacks the minimum of recorded days or uses for an estimate. */
export function forecastInsufficient(forecast: TaskForecast) {
  return !forecast.estimated && (forecast.missingDays > 0 || forecast.missingUses > 0)
}
