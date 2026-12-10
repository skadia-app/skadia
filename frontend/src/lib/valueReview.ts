import type { TFunction } from 'i18next'
import {
  VALUE_METRICS,
  type ValueCheck,
  type ValueMetricName,
  type ValueMetricState,
  type ValuePreliminary,
  type ValueTransition,
} from '@/api/valueCheck'
import { metricKey } from '@/lib/valueCheckLabels'

/** What a metric of the value check currently asks of the user, if anything. */
export type ValueReviewItem =
  | { kind: 'split'; metric: ValueMetricName }
  | { kind: 'splitFailed'; metric: ValueMetricName; transition: ValueTransition }
  | { kind: 'pending'; metric: ValueMetricName }
  | { kind: 'failed'; metric: ValueMetricName; transition: ValueTransition }
  | { kind: 'fallback'; metric: ValueMetricName; state: ValueMetricState }
  | { kind: 'correction'; metric: ValueMetricName; state: ValueMetricState }
  | { kind: 'hint'; metric: ValueMetricName; state: ValueMetricState }
  | { kind: 'preliminary'; metric: ValueMetricName; state: ValueMetricState; preliminary: ValuePreliminary }

export type ValueReviewKind = ValueReviewItem['kind']

/**
 * The review item of one metric. A transition (pending, failed, or a split in
 * one step) takes precedence over the metric's open item: while a split is
 * pending the backend refuses every other elevation request, so neither the
 * fallback nor its actions apply.
 */
export function valueReviewItem(metric: ValueMetricName, state: ValueMetricState): ValueReviewItem | null {
  const tr = state.transition
  if (state.split_pending) return { kind: 'split', metric }
  if (tr?.split && tr.state === 'failed') return { kind: 'splitFailed', metric, transition: tr }
  if (tr?.state === 'pending') return { kind: 'pending', metric }
  if (tr?.state === 'failed') return { kind: 'failed', metric, transition: tr }
  // Not checked so far: the finding is computed on read and stored nowhere.
  if (state.review_state == null && state.preliminary) {
    return { kind: 'preliminary', metric, state, preliminary: state.preliminary }
  }
  if (state.review_state !== 'open') return null
  if (state.fallback) return { kind: 'fallback', metric, state }
  if (state.decision && (state.decision.origin === 'auto' || state.decision.origin === 'device_rule')) {
    return { kind: 'correction', metric, state }
  }
  // Any verdict: an impossible one is a hint too when automatic correction
  // is off or the device is trusted.
  if (!state.decision) return { kind: 'hint', metric, state }
  return null
}

/** Review items in the order distance, elevation, moving time. */
export function valueReviewItems(vc: ValueCheck): ValueReviewItem[] {
  const out: ValueReviewItem[] = []
  for (const metric of VALUE_METRICS) {
    const item = valueReviewItem(metric, vc[metric])
    if (item) out.push(item)
  }
  return out
}

/** Whether a done correction came from a device rule or from the automatic correction. */
export function correctionKind(state: ValueMetricState): 'deviceRule' | 'auto' {
  return state.decision?.origin === 'device_rule' ? 'deviceRule' : 'auto'
}

/** State text of one review item: marker label, notice heading of the running and failed states, summary part. */
export function valueReviewLabel(t: TFunction, item: ValueReviewItem): string {
  const metric = t(metricKey(item.metric))
  switch (item.kind) {
    case 'split':
      return t('valueCheck.notice.title.split')
    case 'splitFailed':
      return t(
        item.transition.split?.done
          ? 'valueCheck.notice.title.splitFailedAfter'
          : 'valueCheck.notice.title.splitFailedBefore',
      )
    case 'pending':
      return t('valueCheck.notice.title.pending', { metric })
    case 'failed':
      return t('valueCheck.notice.title.failed', { metric })
    case 'fallback':
      return t('valueCheck.marker.fallback')
    case 'correction':
      return t(`valueCheck.marker.${correctionKind(item.state)}`)
    case 'hint':
      return t('valueCheck.marker.hint')
    case 'preliminary':
      return t('valueCheck.marker.preliminary')
  }
}

/** Colour family of a review item: marker dot, state icon. */
export type ValueReviewTone = 'running' | 'correction' | 'warning' | 'error'

export function valueReviewTone(kind: ValueReviewKind): ValueReviewTone {
  switch (kind) {
    case 'split':
    case 'pending':
      return 'running'
    case 'splitFailed':
    case 'failed':
      return 'error'
    case 'fallback':
    case 'hint':
    case 'preliminary':
      return 'warning'
    case 'correction':
      return 'correction'
  }
}

/** Element id of one metric group in the source selection. */
export const valueReviewGroupId = (metric: ValueMetricName) => `value-check-group-${metric}`

const HASH_PREFIX = '#value-check'
// Anchor of the former "Datenkorrekturen" section: links to it open the dialog.
const LEGACY_HASH = '#value-check-corrections'

/** URL hash that opens the value corrections dialog, at `metric` when given. */
export const valueReviewHash = (metric: ValueMetricName | null) => (metric ? `${HASH_PREFIX}-${metric}` : HASH_PREFIX)

/**
 * The dialog a URL hash asks for: `null` when it asks for none, else the
 * metric to start at (`null` for the dialog as a whole).
 */
export function parseValueReviewHash(hash: string): { metric: ValueMetricName | null } | null {
  if (hash === HASH_PREFIX || hash === LEGACY_HASH) return { metric: null }
  const metric = VALUE_METRICS.find(m => hash === valueReviewHash(m))
  return metric ? { metric } : null
}
