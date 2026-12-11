import { useTranslation } from 'react-i18next'
import type { ValueCheck, ValueMetricName } from '@/api/valueCheck'
import { findingHeading, useValueFormatters } from '@/lib/valueCheckFormat'
import { correctionKind, type ValueReviewItem, valueReviewItems, valueReviewLabel } from '@/lib/valueReview'

/** Counted part of the summary an item belongs to, if it is counted. */
type CountKey = 'hints' | 'preliminary' | 'fallback' | 'auto' | 'deviceRule'

function summaryCountKey(item: ValueReviewItem): CountKey | null {
  switch (item.kind) {
    case 'hint':
      return 'hints'
    case 'preliminary':
      return 'preliminary'
    case 'fallback':
      return 'fallback'
    case 'correction':
      return correctionKind(item.state)
    default:
      return null
  }
}

/**
 * One short line under the metrics heading: what the value check found or is
 * changing, with a link that opens the value corrections dialog, where the
 * reasons and the actions are. A single finding names its values; several are
 * counted. When status polling has stopped, the line says so and offers a
 * refresh. Renders nothing while nothing is open, running or stale.
 */
export function ValueReviewSummary({
  valueCheck,
  onOpen,
  polling,
}: {
  valueCheck: ValueCheck
  /** Opens the value corrections dialog, at `metric` when given. */
  onOpen: (metric: ValueMetricName | null) => void
  /** Status polling of the activity (useValueCheckPolling). */
  polling?: { stopped: boolean; refreshStatus: () => void }
}) {
  const { t } = useTranslation()
  const fmt = useValueFormatters()
  const items = valueReviewItems(valueCheck)
  const stopped = polling?.stopped ?? false
  if (items.length === 0 && !valueCheck.recompute_pending && !stopped) return null

  const counts: Record<CountKey, number> = { hints: 0, preliminary: 0, fallback: 0, auto: 0, deviceRule: 0 }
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
  for (const key of ['hints', 'preliminary', 'fallback', 'auto', 'deviceRule'] as const) {
    if (counts[key] === 0) continue
    const item = items.find(i => summaryCountKey(i) === key)
    const metric = item?.metric ?? null
    if (item && counts[key] === 1 && (item.kind === 'hint' || item.kind === 'preliminary')) {
      // One finding: say which value and what it should be.
      parts.push({ text: findingHeading(t, fmt, item), metric })
    } else {
      parts.push({ text: t(`valueCheck.summary.${key}`, { count: counts[key] }), metric })
    }
  }
  for (const i of items) {
    if (i.kind === 'pending' || i.kind === 'split') parts.push({ text: valueReviewLabel(t, i), metric: i.metric })
  }
  if (valueCheck.recompute_pending) parts.push({ text: t('valueCheck.summary.recompute'), metric: null })
  const first = parts[0]?.metric ?? null
  const linkClass =
    'cursor-pointer whitespace-nowrap font-medium text-accent-DEFAULT hover:underline focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT'

  return (
    <p className="mt-1 text-sm text-neutral-600 dark:text-neutral-400" aria-live="polite">
      {parts.length > 0 && (
        <>
          {parts.map(p => p.text).join(' · ')}{' '}
          <button type="button" aria-haspopup="dialog" className={linkClass} onClick={() => onOpen(first)}>
            {t('valueCheck.summary.review')}
          </button>
        </>
      )}
      {stopped && polling && (
        <>
          {parts.length > 0 && ' · '}
          {t('valueCheck.pollingStopped')}{' '}
          <button type="button" className={linkClass} onClick={polling.refreshStatus}>
            {t('valueCheck.notice.actions.refreshStatus')}
          </button>
        </>
      )}
    </p>
  )
}
