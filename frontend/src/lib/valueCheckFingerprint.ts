import type { ValueCheck, ValueCheckStatus, ValueMetricName, ValueTransition } from '@/api/valueCheck'
import { VALUE_METRICS } from '@/api/valueCheck'

function transitionPart(t: ValueTransition | null): unknown[] | null {
  if (!t) return null
  return [t.state, t.failed_code, t.requested_at, t.target_source, t.clear, t.split ? t.split.done : null]
}

/**
 * Change detector shared by the full value check and the light status read:
 * both reduce to the same string while nothing relevant changed, so the full
 * read is refetched only on a difference.
 */
export function valueCheckFingerprint(x: ValueCheck | ValueCheckStatus): string {
  const metric = (m: ValueMetricName) => {
    const state = 'metrics' in x ? x.metrics?.[m] : x[m]
    return state ? [state.version, transitionPart(state.transition)] : null
  }
  return JSON.stringify([x.recompute_pending, ...VALUE_METRICS.map(metric)])
}
