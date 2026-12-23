import type { WorkshopEffects } from '@/api/workshop'
import { type CounterMetric, counterMetrics, isWholeMetric } from '@/lib/gearUsageMetrics'

type Balances = NonNullable<WorkshopEffects['balances']>

/** Whether an amount can be recorded as usage of a metric. */
export function validBalance(metric: string, value: number) {
  return Number.isFinite(value) && value >= 0 && (!isWholeMetric(metric) || Number.isSafeInteger(value))
}

/** The first metric whose share is no part of the opening balance it splits; the server refuses it as well. */
export function misfittingShare(shares: Balances, opening: Balances): CounterMetric | undefined {
  return counterMetrics.find(metric => {
    const share = shares[metric]
    return share !== undefined && !(validBalance(metric, share) && share <= (opening[metric] ?? -1))
  })
}
