import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import type { WorkshopTarget, WorkshopRow } from '@/api/workshop'
import {
  balanceMetrics,
  type CounterMetric,
  isWholeMetric,
  metricInput,
  usageMetricLabels,
} from '@/lib/gearUsageMetrics'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { NumberField } from '../NumberField'
import { isPastInstant } from '../changeTimeValue'
import { inputClass, CareForm } from '../controls'
import { nameOf } from '../rows'
import { reviewChange } from './reviewModel'
import { ReviewTimeInput } from './ReviewInputs'
import type { ReviewStart } from './reviewTypes'
import { WorkshopDialog } from '../WorkshopDialog'

export interface ReviewFact {
  target: WorkshopTarget
  metric?: CounterMetric
}

export function ReviewFactEditor({
  fact,
  row,
  zone,
  onClose,
  onReview,
}: {
  fact: ReviewFact
  row?: WorkshopRow
  zone: string
  onClose: () => void
  onReview: ReviewStart
}) {
  const { t } = useTranslation()
  const units = useUnitFormatters().options.units
  const [at, setAt] = useState('')
  const [metric, setMetric] = useState<CounterMetric>(fact.metric ?? 'distance_m')
  const [reading, setReading] = useState('')
  const [estimated, setEstimated] = useState(false)
  // A disputed reading of elapsed time can still be settled.
  const metricChoices =
    fact.metric && !balanceMetrics.includes(fact.metric) ? [...balanceMetrics, fact.metric] : balanceMetrics
  const input = metricInput(metric, units)
  const value = input.value(reading)
  const validValue =
    reading !== '' && Number.isFinite(value) && value >= 0 && (!isWholeMetric(metric) || Number.isSafeInteger(value))
  const problem = !isPastInstant(at)
    ? 'workshop.review.problems.start'
    : validValue
      ? undefined
      : 'workshop.review.problems.value'

  function submit() {
    if (problem) return
    onReview([reviewChange('opening', fact.target, { balances: { [metric]: value }, estimated }, at)], onClose)
  }

  return (
    <WorkshopDialog
      title={
        <>
          {t('workshop.review.fact.opening')}
          {row && `: ${nameOf(row)}`}
        </>
      }
      onClose={onClose}
    >
      <CareForm
        problem={problem && t(problem)}
        onClose={onClose}
        onSubmit={event => {
          event.preventDefault()
          submit()
        }}
      >
        <p className="text-sm text-neutral-600 dark:text-neutral-400">{t('workshop.review.fact.explain', { zone })}</p>
        <ReviewTimeInput label={t('workshop.review.time.start')} value={at} zone={zone} onChange={setAt} />
        <label className="block space-y-1 text-sm font-medium">
          <span>{t('workshop.review.metric')}</span>
          <select
            className={inputClass}
            value={metric}
            onChange={event => {
              setMetric(event.target.value as CounterMetric)
              setReading('')
            }}
          >
            {metricChoices.map(metric => (
              <option key={metric} value={metric}>
                {t(usageMetricLabels[metric])}
              </option>
            ))}
          </select>
        </label>
        <label className="block space-y-1 text-sm font-medium">
          <span>
            {input.unit ? t('workshop.review.fact.amountUnit', { unit: input.unit }) : t('workshop.review.fact.amount')}
          </span>
          <NumberField whole={isWholeMetric(metric)} className={inputClass} value={reading} onChange={setReading} />
        </label>
        <label className="flex items-center gap-2 text-sm">
          <input
            type="checkbox"
            className="accent-accent-DEFAULT"
            checked={estimated}
            onChange={event => setEstimated(event.target.checked)}
          />
          {t('workshop.review.fact.estimated')}
        </label>
      </CareForm>
    </WorkshopDialog>
  )
}
