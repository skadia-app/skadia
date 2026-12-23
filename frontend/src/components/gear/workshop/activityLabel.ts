import type { TFunction } from 'i18next'
import type { WorkshopMetric, WorkshopTotals } from '@/api/workshop'
import type { GearCategoryScope } from '@/lib/gearSchemaTypes'
import type { UnitFormatters } from '@/lib/useUnitFormatters'
import { formatWorkshopTotal, markReading } from './format'

const kinds = ['bike', 'shoes', 'winter'] as const
export type ActivityKind = (typeof kinds)[number] | 'other'

/** The noun that fits the activities of an equipment scope: rides, runs, tours or plain activities. */
export function activityKind(scope?: GearCategoryScope | string): ActivityKind {
  return kinds.find(kind => kind === scope) ?? 'other'
}

export function activityLabel(t: TFunction, scope?: GearCategoryScope | string) {
  return t(`workshop.header.activities.${activityKind(scope)}`)
}

/** "34 rides" for a card, or undefined when the totals carry no activity count. */
export function activityCountLabel(t: TFunction, totals: WorkshopTotals | undefined, scope?: string) {
  const reading = totals?.activity_count
  if (!reading || !Number.isFinite(reading.value)) return undefined
  return markReading(reading, count => t(`workshop.header.activityCount.${activityKind(scope)}`, { count }))
}

/** "12 days of use" for a card, or undefined when the totals carry none. */
function dayCountLabel(t: TFunction, totals: WorkshopTotals | undefined) {
  const reading = totals?.use_days
  return reading && markReading(reading, count => t('workshop.header.useDayCount', { count }))
}

// Ascent and descent share a unit; the arrows tell them apart.
const arrows: Partial<Record<WorkshopMetric, string>> = { elevation_gain_m: '↑ ', elevation_loss_m: '↓ ' }

/** A usage figure that stands without a heading: counts name what they count. */
export function usageText(
  t: TFunction,
  metric: WorkshopMetric,
  totals: WorkshopTotals,
  units: UnitFormatters,
  scope?: string,
) {
  const count =
    metric === 'use_days'
      ? dayCountLabel(t, totals)
      : metric === 'activity_count'
        ? activityCountLabel(t, totals, scope)
        : undefined
  return count ?? `${arrows[metric] ?? ''}${formatWorkshopTotal(metric, totals, units)}`
}
