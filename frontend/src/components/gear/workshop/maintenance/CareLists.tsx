import { Check, Clock, TriangleAlert } from 'lucide-react'
import type { TFunction } from 'i18next'
import { useTranslation } from 'react-i18next'
import { formatUsageMetric } from '@/lib/gearUsageMetrics'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { parseLegacyId } from '../legacyReference'
import { partDate } from '../dates'
import { CertaintyNotes } from '../CertaintyNotes'
import { remainingText } from './conditionText'
import { forecastInsufficient, forecastRangeText } from './forecastWindow'
import { mutedClass } from '../controls'
import { careTone } from './careTone'
import { attention, type CareState } from './noticeState'
import type { ConditionStatus, TaskForecast, TaskStatus } from '@/api/workshop'

const statusIcon = {
  overdue: TriangleAlert,
  due: TriangleAlert,
  wearLimit: TriangleAlert,
  dueSoon: Clock,
  current: Check,
}

const level = (state: CareState) => attention({ state })

export function CareStatus({ state }: { state: CareState }) {
  const { t } = useTranslation()
  const Icon = statusIcon[state as keyof typeof statusIcon]
  return (
    <span
      className={`inline-flex w-fit items-center gap-1 rounded-full px-2 py-0.5 text-xs font-medium ${careTone[level(state)].chip}`}
    >
      {Icon && <Icon className="size-3 shrink-0" aria-hidden="true" />}
      {t(`workshop.care.states.${state}`)}
    </span>
  )
}

const progressKey = { exact: 'progress', estimate: 'estimateProgress', minimum: 'minimumProgress' } as const

/** `resting` shows what was used without a warning, for what is no longer in service. */
export function Condition({ value, resting }: { value: ConditionStatus; resting?: boolean }) {
  const { t } = useTranslation()
  const units = useUnitFormatters()
  const amount = (amount: number) => formatUsageMetric(value.metric, amount, units)
  const used = Math.max(0, Math.min(value.limit, value.minimum))
  const label = t(`workshop.care.metrics.${value.metric}`)
  const tone = careTone[resting ? 'clarify' : level(value.reported ? 'dueSoon' : value.state)]
  return (
    <li className="space-y-1">
      <div className="flex flex-wrap justify-between gap-x-3 gap-y-0.5 text-sm">
        <span>
          {label}
          <span className="text-neutral-600 dark:text-neutral-400">
            {' · '}
            {t(`workshop.care.status.${progressKey[value.certainty]}`, {
              value: amount(value.certainty === 'minimum' ? value.minimum : value.value),
              limit: amount(value.limit),
            })}
          </span>
        </span>
        <span className={`font-semibold ${tone.text}`}>
          {value.reported
            ? t(`workshop.care.reported.${value.reported.state}`)
            : value.state === 'unclear' || value.state === 'due'
              ? t(`workshop.care.states.${value.state}`)
              : remainingText(value, units, t)}
        </span>
      </div>
      <div
        role="meter"
        aria-label={label}
        aria-valuemin={0}
        aria-valuemax={value.limit}
        aria-valuenow={used}
        className="h-1.5 w-full overflow-hidden rounded-full bg-neutral-200 dark:bg-neutral-700"
      >
        <div
          className={`h-full rounded-full ${tone.bar}`}
          style={{ width: `${value.limit > 0 ? (used / value.limit) * 100 : 0}%` }}
        />
      </div>
      {value.reported && (
        <p className={mutedClass}>{t('workshop.care.reported.help', { value: amount(value.reported.value) })}</p>
      )}
      {/* The task itself asks for an unknown start, so a gap in the history is not repeated here. */}
      <CertaintyNotes
        reading={{ ...value, historyGap: false }}
        minimum={amount(value.minimum)}
        className={mutedClass}
      />
    </li>
  )
}

export function TaskConditions({ status, resting }: { status: TaskStatus; resting?: boolean }) {
  const { t } = useTranslation()
  const conditions = status.conditions ?? []
  const primary = conditions[status.primary]
  const others = conditions.filter((_, index) => index !== status.primary)
  if (!conditions.length) return null
  return (
    <>
      {primary && (
        <ul>
          <Condition value={primary} resting={resting} />
        </ul>
      )}
      {others.length > 0 && (
        <details className="text-sm">
          <summary className="cursor-pointer rounded focus-visible:outline-2 focus-visible:outline-accent-DEFAULT">
            {t('workshop.care.status.otherConditions', { count: others.length })}
          </summary>
          <ul className="mt-1 space-y-3">
            {others.map(value => (
              <Condition key={value.metric} value={value} resting={resting} />
            ))}
          </ul>
        </details>
      )}
    </>
  )
}

/**
 * Why a usage forecast has no date: the target rests, too few days or uses
 * were recorded yet, it was not used lately, or the basis is unreliable.
 */
function missingForecast(forecast: TaskForecast) {
  if (!forecast.active) return 'workshop.care.status.inactiveForecast'
  if (forecastInsufficient(forecast)) return 'workshop.care.status.insufficientForecast'
  if (!forecast.conditions?.some(condition => condition.dailyRate > 0)) return 'workshop.care.status.unusedForecast'
  return 'workshop.care.status.noForecast'
}

export function Forecast({ forecast, zone }: { forecast: TaskForecast; zone: string }) {
  const { t, i18n } = useTranslation()
  const units = useUnitFormatters()
  const date = (at: string) => partDate(at, zone, i18n.language)
  return (
    <details className="text-sm">
      <summary className="cursor-pointer rounded focus-visible:outline-2 focus-visible:outline-accent-DEFAULT">
        {forecast.dueAt
          ? (forecastRangeText(forecast, zone, i18n.language, t) ??
            t('workshop.care.status.deadline', { date: date(forecast.dueAt) }))
          : t(missingForecast(forecast))}
      </summary>
      <div className={`mt-1 ${mutedClass}`}>
        <p>
          {t('workshop.care.status.forecastBasis', {
            days: forecast.eligibleDays,
            uses: forecast.uses,
            asOf: date(forecast.asOf),
          })}
        </p>
        {!forecast.active && forecast.dueAt && <p>{t('workshop.care.status.inactiveForecast')}</p>}
        {(forecast.missingDays > 0 || forecast.missingUses > 0) && (
          <p>{t('workshop.care.status.forecastMissing', { days: forecast.missingDays, uses: forecast.missingUses })}</p>
        )}
        {forecast.conditions
          ?.filter(condition => condition.dailyRate > 0)
          .map(condition => (
            <p key={condition.metric}>
              {t('workshop.care.status.rate', {
                value: formatUsageMetric(condition.metric, condition.dailyRate, units),
              })}
            </p>
          ))}
      </div>
    </details>
  )
}

/** Where a task came from when nobody entered it by hand. */
export function taskOrigin({ id, key }: { id: string; key?: string }, t: TFunction) {
  if (parseLegacyId(id)) return t('workshop.care.origin.earlier')
  return key ? t('workshop.care.origin.default') : undefined
}
