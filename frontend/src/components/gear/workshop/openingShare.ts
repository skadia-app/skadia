import type { WorkshopEffects } from '@/api/workshop'
import { type CounterMetric, counterMetrics, isWholeMetric, metricInput } from '@/lib/gearUsageMetrics'

type Balances = NonNullable<WorkshopEffects['balances']>

/** Whether an amount can be recorded as usage of a metric. */
export function validBalance(metric: string, value: number) {
  return Number.isFinite(value) && value >= 0 && (!isWholeMetric(metric) || Number.isSafeInteger(value))
}

// The journal carries no input unit. Match the precise boundary or the
// number its field actually displays, as in the counter's checkedShare.
function fitsOpening(metric: CounterMetric, share: number, balance: number) {
  if (share <= balance) return true
  if (isWholeMetric(metric)) return false
  const matches = (amount: number) => Math.abs(share - amount) <= 1e-6
  return (
    matches(balance) ||
    (['metric', 'imperial'] as const).some(units => {
      const input = metricInput(metric, units)
      return matches(input.value(input.text(balance)))
    })
  )
}

/** Whether a share can be a part of the opening balance it splits; the server refuses it otherwise. */
export function validShare(metric: CounterMetric, share: number, balance: number | undefined) {
  return balance !== undefined && validBalance(metric, share) && fitsOpening(metric, share, balance)
}

/** The first metric whose share is no part of its opening balance. */
export function misfittingShare(shares: Balances, opening: Balances): CounterMetric | undefined {
  return counterMetrics.find(metric => {
    const share = shares[metric]
    return share !== undefined && !validShare(metric, share, opening[metric])
  })
}
