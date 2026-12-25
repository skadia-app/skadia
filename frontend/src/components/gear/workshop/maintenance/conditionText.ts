import type { TFunction } from 'i18next'
import { unitLabel } from '@/lib/technicalUnits'
import type { UnitFormatters } from '@/lib/useUnitFormatters'
import { formatUsageMetric, isWholeMetric } from '@/lib/gearUsageMetrics'
import { reminderLead, warningPercent } from './condition'
import type { CareMetric, MeasurementSeries } from '@/api/workshop'
import { fmtNumber } from '@/lib/format'

type Rule = readonly { metric: string; limit: number; lead?: number }[]

const list = (items: string[], units: UnitFormatters) =>
  new Intl.ListFormat(units.options.locale, { type: 'disjunction' }).format(items)

/** An amount for a rule. The texts of whole units name the unit themselves, which German inflects. */
function ruleAmount(metric: string, value: number, units: UnitFormatters) {
  const text = isWholeMetric(metric)
    ? fmtNumber(value, {}, units.options.locale)
    : formatUsageMetric(metric, value, units)
  return { count: value, value: text }
}

/** When a task falls due, e.g. "After 50 hr of moving time or 365 days, whichever comes first". */
export function dueRule(conditions: Rule, units: UnitFormatters, t: TFunction) {
  const limits = conditions.map(({ metric, limit }) =>
    t(`workshop.care.after.${metric}`, ruleAmount(metric, limit, units)),
  )
  return t(limits.length > 1 ? 'workshop.care.rule.first' : 'workshop.care.rule.single', {
    limits: list(limits, units),
  })
}

/** How long before that a reminder appears, in the units of the limits. */
export function reminderRule(conditions: Rule, percent: number, units: UnitFormatters, t: TFunction) {
  const leads = conditions.flatMap(condition => {
    const lead = reminderLead(condition, percent)
    return lead > 0 ? t(`workshop.care.before.${condition.metric}`, ruleAmount(condition.metric, lead, units)) : []
  })
  return leads.length ? t('workshop.care.rule.reminder', { leads: list(leads, units) }) : t('workshop.care.rule.silent')
}

/** A maintenance rule in words: when it falls due and how long before that it reminds. */
export function careRule(
  { conditions, warningPercent: percent }: { conditions?: Rule | null; warningPercent?: number | null },
  units: UnitFormatters,
  t: TFunction,
) {
  if (!conditions?.length) return ''
  return [dueRule(conditions, units, t), reminderRule(conditions, warningPercent(percent), units, t)].join(' · ')
}

/** How readings are written: rounded to two digits. */
export function measurementNumber(locale: string) {
  return (value: number) => fmtNumber(value, { maximumFractionDigits: 2 }, locale)
}

/** A measured value with its unit as people write it. */
export function measurementText(value: number, unit: string, numbers: (value: number) => string, t: TFunction) {
  return t('workshop.care.status.measurementValue', { value: numbers(value), unit: unitLabel(unit, t) })
}

/** The reading at which a measurement series asks for work. */
export function measurementLimit(
  { limit, unit, direction }: Pick<MeasurementSeries, 'limit' | 'unit' | 'direction'>,
  numbers: (value: number) => string,
  t: TFunction,
) {
  return t(direction === 'increasing' ? 'workshop.care.status.maximum' : 'workshop.care.status.minimum', {
    value: numbers(limit ?? 0),
    unit: unitLabel(unit, t),
  })
}

/** What is left of a limit, or by how much it is exceeded. Unproven usage only bounds the rest. */
export function remainingText(
  condition: { metric: CareMetric; limit: number; minimum: number; complete: boolean },
  units: UnitFormatters,
  t: TFunction,
) {
  const remaining = condition.limit - condition.minimum
  let key: 'remaining' | 'maximumRemaining' | 'overBy' | 'minimumOverBy' = condition.complete
    ? 'remaining'
    : 'maximumRemaining'
  if (remaining < 0) key = condition.complete ? 'overBy' : 'minimumOverBy'
  return t(`workshop.care.status.${key}`, { value: formatUsageMetric(condition.metric, Math.abs(remaining), units) })
}
