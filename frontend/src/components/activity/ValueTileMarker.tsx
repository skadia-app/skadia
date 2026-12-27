import { Calculator, Sparkles } from 'lucide-react'
import type { ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import type { ValueMetricName, ValueMetricState } from '@/api/valueCheck'
import { reviewDot } from '@/components/activity/valueCheckStyles'
import { Spinner } from '@/components/ui/Spinner'
import { cn } from '@/lib/utils'
import {
  type ValueReviewKind,
  correctionKind,
  valueReviewItem,
  valueReviewLabel,
  valueReviewTone,
} from '@/lib/valueReview'

interface ValueTileMarkerProps {
  metric: ValueMetricName
  state: ValueMetricState
  /** Grouped and merged totals already name the source when it can be verified. */
  reviewOnly?: boolean
  /** Opens the value corrections dialog at the metric; without it the marker is a plain image. */
  onOpen?: (metric: ValueMetricName) => void
}

const buttonClass =
  'inline-flex shrink-0 cursor-pointer items-center justify-center rounded p-1 -m-1 text-neutral-500 transition-colors hover:bg-neutral-100 hover:text-neutral-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT dark:text-neutral-400 dark:hover:bg-neutral-800 dark:hover:text-neutral-200'

function isCorrection(state: ValueMetricState) {
  return state.decision?.origin === 'auto' || state.decision?.origin === 'device_rule'
}

function ReviewGlyph({ kind }: { kind: ValueReviewKind }) {
  const tone = valueReviewTone(kind)
  return tone === 'running' ? (
    <Spinner className="h-3 w-3 text-accent-DEFAULT" />
  ) : (
    <span className={cn('h-2 w-2 rounded-full', reviewDot[tone])} />
  )
}

/** Whether the metric has something to mark: an open item or a value from another source. */
export function hasValueTileMarker(metric: ValueMetricName, state: ValueMetricState): boolean {
  const item = valueReviewItem(metric, state)
  return (item != null && item.kind !== 'correction') || state.effective_source !== 'file'
}

/**
 * Small marker next to a metric tile's label. An open item (hint, preliminary
 * finding, unavailable source, failed or running change) is a dot in its
 * state colour or a spinner; otherwise a value that does not come from the
 * imported file gets a quiet icon naming its source. Clicking opens the
 * value corrections dialog at this metric.
 */
export function ValueTileMarker({ metric, state, onOpen, reviewOnly }: ValueTileMarkerProps) {
  const { t } = useTranslation()
  const item = valueReviewItem(metric, state)

  let label: string
  let glyph: ReactNode
  let kind: string
  if (item && item.kind !== 'correction') {
    label = valueReviewLabel(t, item)
    kind = item.kind
    glyph = <ReviewGlyph kind={item.kind} />
  } else if (item && reviewOnly) {
    label = valueReviewLabel(t, item)
    kind = item.kind
    glyph = <Sparkles className="h-3.5 w-3.5" aria-hidden="true" />
  } else if (!reviewOnly && state.effective_source !== 'file') {
    const source = t(`valueCheck.tile.source.${state.effective_source}`)
    const corrected = isCorrection(state)
    label = corrected
      ? t('valueCheck.tile.corrected', { state: t(`valueCheck.marker.${correctionKind(state)}`), source })
      : source
    kind = corrected ? 'correction' : 'source'
    glyph = corrected ? (
      <Sparkles className="h-3.5 w-3.5" aria-hidden="true" />
    ) : (
      <Calculator className="h-3.5 w-3.5" aria-hidden="true" />
    )
  } else {
    return null
  }

  if (!onOpen) {
    return (
      <span
        role="img"
        aria-label={label}
        title={label}
        className="inline-flex shrink-0 items-center"
        data-review={kind}
      >
        {glyph}
      </span>
    )
  }
  return (
    <button
      type="button"
      aria-label={label}
      aria-haspopup="dialog"
      title={label}
      className={buttonClass}
      data-review={kind}
      onClick={() => onOpen(metric)}
    >
      {glyph}
    </button>
  )
}
