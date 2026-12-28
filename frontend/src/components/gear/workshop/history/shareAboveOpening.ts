import type { WorkshopEffects, WorkshopOperation } from '@/api/workshop'
import { counterMetrics } from '@/lib/gearUsageMetrics'
import { compareChangeInstants } from '../changeTimeValue'
import { isActiveShareMetric } from '../operationEdit'
import { validShare } from '../openingShare'
import { targetKey } from '../rows'

/**
 * The first recorded share that a correction raises above the opening balance it is a part of. `effects` gives what
 * an entry states after the correction, nothing for a cancelled one. Metrics the correction keeps are not its fault.
 */
export function shareAboveOpening(
  operations: readonly WorkshopOperation[],
  effects: (operation: WorkshopOperation) => WorkshopEffects | undefined | null,
  changed: ReadonlySet<string>,
) {
  const openings = operations.filter(item => item.kind === 'opening')
  for (const share of operations) {
    if (share.kind !== 'share') continue
    for (const opening of openings) {
      if (!changed.has(share.id) && !changed.has(opening.id)) continue
      if (targetKey(share.target) !== targetKey(opening.target) || compareChangeInstants(share.at, opening.at) !== 0)
        continue
      const whole = effects(opening)?.balances ?? {}
      const parts = effects(share)?.balances ?? {}
      const metric = counterMetrics.find(metric => {
        if (!isActiveShareMetric(share, metric)) return false
        const [balance, part] = [whole[metric], parts[metric]]
        if (balance === undefined || part === undefined) return false
        const kept = balance === opening.data?.balances?.[metric] && part === share.data?.balances?.[metric]
        return !kept && !validShare(metric, part, balance)
      })
      if (metric) return { share, metric, value: parts[metric] ?? 0, since: effects(share)?.since }
    }
  }
  return undefined
}
