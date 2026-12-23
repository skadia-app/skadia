import { isWholeMetric } from '@/lib/gearUsageMetrics'
import type { MaintenanceCondition } from '@/api/workshop'

/** The share of a limit at which a reminder starts when a task names none; the server uses the same value. */
export const defaultWarningPercent = 90

export function warningPercent(percent?: number | null) {
  return percent ?? defaultWarningPercent
}

/** The common rule for limits and leads of recorded tasks and of catalog defaults. */
export function validCareCondition({ metric, limit, lead }: Omit<MaintenanceCondition, 'metric'> & { metric: string }) {
  return (
    Number.isFinite(limit) &&
    limit > 0 &&
    (!isWholeMetric(metric) || Number.isSafeInteger(limit)) &&
    (!lead || (Number.isSafeInteger(lead) && lead > 0 && lead < limit))
  )
}

/**
 * How long before its limit a condition reminds, in the unit of the limit: its own lead, else what the percentage of
 * the task leaves. Zero means that nothing is said before the limit.
 */
export function reminderLead(
  { metric, limit, lead }: Omit<MaintenanceCondition, 'metric'> & { metric: string },
  percent: number,
) {
  if (lead) return lead
  if (!percent) return 0
  if (isWholeMetric(metric)) return limit - Math.ceil((limit * percent) / 100)
  return Math.round((limit * (100 - percent)) / 100)
}
