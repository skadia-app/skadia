import type { TFunction } from 'i18next'
import {
  VALUE_METRICS,
  type ValueCheck,
  type ValueMetricName,
  type ValueMetricState,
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
      return 'warning'
    case 'correction':
      return 'correction'
  }
}

/** Element id of the source selection section ("Datenkorrekturen"). */
export const VALUE_REVIEW_SECTION_ID = 'value-check-corrections'

/** Element id of one metric group in the source selection. */
export const valueReviewGroupId = (metric: ValueMetricName) => `value-check-group-${metric}`

/** Space kept above a scrolled-to element for the sticky page header (`scroll-mt-20`). */
const SCROLL_MARGIN_PX = 80

/**
 * Scrolls to the source selection and moves the focus to the group of
 * `metric` (or to the section without a metric). The section's heading stays
 * in view when the group fits below it; otherwise the group itself is
 * scrolled to the top. Returns false when the section is not on the page.
 */
export function revealValueReview(metric: ValueMetricName | null): boolean {
  const section = document.getElementById(VALUE_REVIEW_SECTION_ID)
  if (!section) return false
  const target = (metric && document.getElementById(valueReviewGroupId(metric))) || section
  const fits =
    target.getBoundingClientRect().bottom - section.getBoundingClientRect().top + SCROLL_MARGIN_PX <= window.innerHeight
  const reduce =
    typeof window.matchMedia === 'function' && window.matchMedia('(prefers-reduced-motion: reduce)').matches
  const scrollTarget = fits ? section : target
  // jsdom has no scrollIntoView.
  scrollTarget.scrollIntoView?.({ behavior: reduce ? 'auto' : 'smooth', block: 'start' })
  target.focus({ preventScroll: true })
  return true
}
