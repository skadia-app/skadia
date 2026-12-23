import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import type { WorkshopStatus, WorkshopTarget, WorkshopRow } from '@/api/workshop'
import {
  balanceMetrics,
  type CounterMetric,
  isWholeMetric,
  metricInput,
  usageMetricLabels,
} from '@/lib/gearUsageMetrics'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { NumberField } from '../NumberField'
import { compareChangeInstants, isPastInstant } from '../changeTimeValue'
import { partStatusLabels } from '../partPresentation'
import { inputClass, CareForm } from '../controls'
import { nameOf } from '../rows'
import { reviewChange } from './reviewModel'
import { ReviewTimeInput } from './ReviewInputs'
import type { ReviewChange, ReviewStart } from './reviewTypes'
import { WorkshopDialog } from '../WorkshopDialog'

export interface ReviewFact {
  target: WorkshopTarget
  mode: 'status' | 'opening'
  metric?: CounterMetric
  initialAt?: string
  /** A proposed activity whose assignment can be confirmed along with the status. */
  activityId?: string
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
  const gear = fact.target.kind === 'gear'
  const states: readonly WorkshopStatus[] = gear ? ['active', 'stored', 'retired'] : ['stored', 'retired', 'consumed']
  const [state, setState] = useState<WorkshopStatus>(states[0])
  const [at, setAt] = useState(fact.initialAt ?? '')
  const [hasEnd, setHasEnd] = useState(false)
  const [end, setEnd] = useState('')
  const [endState, setEndState] = useState<WorkshopStatus>(() =>
    row && states.includes(row.today.state) ? row.today.state : states[1],
  )
  const [metric, setMetric] = useState<CounterMetric>(fact.metric ?? 'distance_m')
  const [reading, setReading] = useState('')
  const [estimated, setEstimated] = useState(false)
  // A disputed reading of elapsed time can still be settled.
  const metricChoices =
    fact.metric && !balanceMetrics.includes(fact.metric) ? [...balanceMetrics, fact.metric] : balanceMetrics
  const input = metricInput(metric, units)
  const value = input.value(reading)
  const [approve, setApprove] = useState(false)
  const validValue =
    reading !== '' && Number.isFinite(value) && value >= 0 && (!isWholeMetric(metric) || Number.isSafeInteger(value))
  const problem = !isPastInstant(at)
    ? 'workshop.review.problems.start'
    : fact.mode === 'opening'
      ? validValue
        ? undefined
        : 'workshop.review.problems.value'
      : !hasEnd
        ? undefined
        : !isPastInstant(end)
          ? 'workshop.review.problems.end'
          : compareChangeInstants(end, at) <= 0
            ? 'workshop.review.mounting.reversed'
            : undefined

  function submit() {
    if (problem) return
    const changes: ReviewChange[] = []
    if (fact.mode === 'opening')
      changes.push(reviewChange('opening', fact.target, { balances: { [metric]: value }, estimated }, at))
    if (fact.mode === 'status') {
      changes.push(reviewChange('status', fact.target, { state }, at))
      if (hasEnd) changes.push(reviewChange('status', fact.target, { state: endState }, end))
      if (fact.activityId && approve)
        changes.push(
          reviewChange('assignmentReview', fact.target, {
            review: { activityId: fact.activityId, decision: 'approve' },
          }),
        )
    }
    onReview(changes, onClose)
  }

  return (
    <WorkshopDialog
      title={
        <>
          {t(`workshop.review.fact.${fact.mode}`)}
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
        <ReviewTimeInput
          label={t('workshop.review.time.start')}
          initial={fact.initialAt}
          value={at}
          zone={zone}
          onChange={setAt}
        />
        {fact.mode === 'status' && (
          <>
            <label className="block space-y-1 text-sm font-medium">
              <span>{t('workshop.review.currentStatus')}</span>
              <select
                className={inputClass}
                value={state}
                onChange={event => setState(event.target.value as WorkshopStatus)}
              >
                {states.map(value => (
                  <option value={value} key={value}>
                    {t(partStatusLabels[value])}
                  </option>
                ))}
              </select>
            </label>
            {gear && (
              <label className="flex items-center gap-2 text-sm">
                <input
                  className="accent-accent-DEFAULT"
                  type="checkbox"
                  checked={hasEnd}
                  onChange={event => setHasEnd(event.target.checked)}
                />
                {t('workshop.review.time.addEnd')}
              </label>
            )}
            {hasEnd && (
              <>
                <ReviewTimeInput label={t('workshop.review.time.end')} value={end} zone={zone} onChange={setEnd} />
                <label className="block space-y-1 text-sm font-medium">
                  <span>{t('workshop.review.fact.endState')}</span>
                  <select
                    className={inputClass}
                    value={endState}
                    onChange={event => setEndState(event.target.value as WorkshopStatus)}
                  >
                    {states.map(value => (
                      <option value={value} key={value}>
                        {t(partStatusLabels[value])}
                      </option>
                    ))}
                  </select>
                </label>
              </>
            )}
            {fact.activityId && (
              <label className="flex items-baseline gap-2 text-sm">
                <input
                  className="accent-accent-DEFAULT"
                  type="checkbox"
                  checked={approve}
                  onChange={event => setApprove(event.target.checked)}
                />
                {t('workshop.review.fact.alsoApprove')}
              </label>
            )}
          </>
        )}
        {fact.mode === 'opening' && (
          <>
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
                {input.unit
                  ? t('workshop.review.fact.amountUnit', { unit: input.unit })
                  : t('workshop.review.fact.amount')}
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
          </>
        )}
      </CareForm>
    </WorkshopDialog>
  )
}
