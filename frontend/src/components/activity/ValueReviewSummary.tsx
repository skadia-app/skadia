import { ArrowDown } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import type { ValueCheck, ValueMetricName } from '@/api/valueCheck'
import { reviewDot } from '@/components/activity/valueCheckStyles'
import { Spinner } from '@/components/ui/Spinner'
import { metricKey } from '@/lib/valueCheckLabels'
import {
  revealValueReview,
  VALUE_REVIEW_SECTION_ID,
  type ValueReviewItem,
  valueReviewItems,
  valueReviewTone,
} from '@/lib/valueReview'
import { cn } from '@/lib/utils'

type Translate = ReturnType<typeof useTranslation>['t']

/** State text of one review item: marker label and the running and failure parts of the summary. */
export function valueReviewLabel(t: Translate, item: ValueReviewItem): string {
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
      return t(
        item.state.decision?.origin === 'device_rule' ? 'valueCheck.marker.deviceRule' : 'valueCheck.marker.auto',
      )
    case 'hint':
      return t('valueCheck.marker.hint')
  }
}

/**
 * Small state marker next to a summary metric's label: a dot in the state
 * colour, a spinner while the value changes. The state text is its label.
 */
export function ValueReviewMarker({ item }: { item: ValueReviewItem }) {
  const { t } = useTranslation()
  const label = valueReviewLabel(t, item)
  const tone = valueReviewTone(item.kind)
  return (
    <span
      role="img"
      aria-label={label}
      title={label}
      className="inline-flex shrink-0 items-center"
      data-review={item.kind}
    >
      {tone === 'running' ? (
        <Spinner className="h-3 w-3 text-accent-DEFAULT" />
      ) : (
        <span className={cn('h-2 w-2 rounded-full', reviewDot[tone])} />
      )}
    </span>
  )
}

/** Counted part of the summary an item belongs to, if it is counted. */
function summaryCountKey(item: ValueReviewItem): 'hints' | 'fallback' | 'auto' | 'deviceRule' | null {
  switch (item.kind) {
    case 'hint':
      return 'hints'
    case 'fallback':
      return 'fallback'
    case 'correction':
      return item.state.decision?.origin === 'device_rule' ? 'deviceRule' : 'auto'
    default:
      return null
  }
}

/**
 * One line under the summary metrics: what the value check found or is
 * changing, with a link to the source selection, where the reasons and the
 * actions are. Renders nothing while nothing is open or running.
 */
export function ValueReviewSummary({ valueCheck }: { valueCheck: ValueCheck }) {
  const { t } = useTranslation()
  const items = valueReviewItems(valueCheck)
  if (items.length === 0 && !valueCheck.recompute_pending) return null

  const counts = { hints: 0, fallback: 0, auto: 0, deviceRule: 0 }
  for (const i of items) {
    const key = summaryCountKey(i)
    if (key) counts[key]++
  }

  // Failures first, then what to review, then what is running. The link
  // goes to the metric of the first part listed.
  const parts: { text: string; metric: ValueMetricName | null }[] = []
  for (const i of items) {
    if (i.kind === 'failed' || i.kind === 'splitFailed') parts.push({ text: valueReviewLabel(t, i), metric: i.metric })
  }
  for (const key of ['hints', 'fallback', 'auto', 'deviceRule'] as const) {
    if (counts[key] > 0) {
      const metric = items.find(i => summaryCountKey(i) === key)?.metric ?? null
      parts.push({ text: t(`valueCheck.summary.${key}`, { count: counts[key] }), metric })
    }
  }
  for (const i of items) {
    if (i.kind === 'pending' || i.kind === 'split') parts.push({ text: valueReviewLabel(t, i), metric: i.metric })
  }
  if (valueCheck.recompute_pending) parts.push({ text: t('valueCheck.summary.recompute'), metric: null })
  const first = parts[0]?.metric ?? null

  return (
    <p className="mt-3 text-sm text-neutral-600 dark:text-neutral-400" aria-live="polite">
      {parts.map(p => p.text).join(' · ')}{' '}
      <a
        href={`#${VALUE_REVIEW_SECTION_ID}`}
        className="inline-flex items-center gap-0.5 whitespace-nowrap font-medium text-accent-DEFAULT hover:underline"
        onClick={e => {
          if (revealValueReview(first)) e.preventDefault()
        }}
      >
        {t('valueCheck.summary.review')}
        <ArrowDown className="h-3.5 w-3.5" aria-hidden="true" />
      </a>
    </p>
  )
}
