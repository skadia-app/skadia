import type { ValueCheck, ValueCheckStatus, ValueMetricName, ValuePreliminary, ValueTransition } from '@/api/valueCheck'
import { VALUE_METRICS } from '@/api/valueCheck'

function transitionPart(t: ValueTransition | null): unknown[] | null {
  if (!t) return null
  return [t.state, t.failed_code, t.requested_at, t.target_source, t.clear, t.split ? t.split.done : null]
}

function preliminaryPart(p: ValuePreliminary | null | undefined): unknown[] | null {
  if (!p) return null
  const s = p.suggested
  return [p.verdict, p.reason_code, p.reason_params ?? null, s ? [s.source, s.source_activity_id ?? null] : null]
}

/**
 * Change detector shared by the full value check and the light status read:
 * both reduce to the same string while nothing relevant changed, so the full
 * read is refetched only on a difference.
 *
 * The preliminary assessment of a metric is part of it. A status that does not
 * report it (the status read carries versions and transitions only) takes it
 * from `reference`, the full read it is compared with, so that a status never
 * differs from its full read for lack of a field it cannot know.
 */
export function valueCheckFingerprint(x: ValueCheck | ValueCheckStatus, reference?: ValueCheck | null): string {
  const metric = (m: ValueMetricName) => {
    const state = 'metrics' in x ? x.metrics?.[m] : x[m]
    if (!state) return null
    const preliminary = state.preliminary !== undefined ? state.preliminary : reference?.[m]?.preliminary
    return [state.version, transitionPart(state.transition), preliminaryPart(preliminary)]
  }
  return JSON.stringify([x.recompute_pending, ...VALUE_METRICS.map(metric)])
}
