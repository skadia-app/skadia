import { useTranslation } from 'react-i18next'
import type { HealthOverview } from '@/api/health'
import { parseLocalISO, toLocalISO } from '@/lib/dateUtils'
import { readHrvEntry } from '@/lib/healthHrv'
import { formatWeight } from '@/lib/units'
import { useUnitFormatters } from '@/lib/useUnitFormatters'

interface Props {
  data: HealthOverview
}

function formatSleepDuration(seconds: number): string {
  const h = Math.floor(seconds / 3600)
  const m = Math.floor((seconds % 3600) / 60)
  return `${h}:${m.toString().padStart(2, '0')}`
}

function totalSleepSeconds(sleep: {
  deep_seconds: number | null
  light_seconds: number | null
  rem_seconds: number | null
  awake_seconds: number | null
}): number {
  return (sleep.deep_seconds ?? 0) + (sleep.light_seconds ?? 0) + (sleep.rem_seconds ?? 0)
}

function readinessColor(score: number): string {
  if (score < 40) return 'text-rose-500'
  if (score < 70) return 'text-accent-DEFAULT'
  return 'text-emerald-500'
}

function readinessBg(score: number): string {
  if (score < 40) return 'bg-rose-50 dark:bg-rose-950/20 border-rose-200 dark:border-rose-800/40'
  if (score < 70) return 'bg-orange-50 dark:bg-orange-950/20 border-orange-200 dark:border-orange-800/40'
  return 'bg-emerald-50 dark:bg-emerald-950/20 border-emerald-200 dark:border-emerald-800/40'
}

function readinessLabel(level: string | null, t: ReturnType<typeof useTranslation>['t']): string {
  if (!level) return ''
  if (level === 'LOW' || level === 'MODERATE' || level === 'HIGH') {
    return t(`healthReadiness.levels.${level}`)
  }
  return t('healthReadiness.levels.unknown')
}

/** Name of the card and the day of its value, which can be some time ago. */
function CardHeader({ label, day }: { label: string; day?: string | null }) {
  const { i18n } = useTranslation()
  const date = day ? parseLocalISO(day.slice(0, 10)) : null
  return (
    <div className="mb-1 flex flex-wrap items-baseline justify-between gap-x-2 text-xs text-neutral-500 dark:text-neutral-400">
      <span>{label}</span>
      {date && (
        <time dateTime={toLocalISO(date)} className="text-neutral-400 dark:text-neutral-500">
          {date.toLocaleDateString(i18n.language, {
            day: 'numeric',
            month: 'short',
            year: date.getFullYear() === new Date().getFullYear() ? undefined : 'numeric',
          })}
        </time>
      )}
    </div>
  )
}

export default function HealthOverviewCards({ data }: Props) {
  const { t, i18n } = useTranslation()
  const { options: unitOptions } = useUnitFormatters()
  const { latest_daily_summary, latest_sleep, latest_weight, latest_readiness } = data
  const hrv = data.latest_hrv ? readHrvEntry(data.latest_hrv) : null

  // Steps
  const steps = latest_daily_summary?.total_steps
  const stepGoal = latest_daily_summary?.step_goal
  const stepProgress =
    steps != null && stepGoal != null && stepGoal > 0 ? Math.min(100, (steps / stepGoal) * 100) : null

  // Sleep
  const sleepTotal = latest_sleep ? totalSleepSeconds(latest_sleep) : null
  const sleepScore = latest_sleep?.score_overall

  // HRV
  const hrvValue = hrv?.value

  // Weight
  const weightKg = latest_weight ? latest_weight.weight_g / 1000 : null
  const bmi = latest_weight?.bmi

  // Readiness
  const readinessScore = latest_readiness?.score
  const readinessLevel = latest_readiness?.level

  return (
    <div className="grid grid-cols-2 sm:grid-cols-3 lg:grid-cols-5 gap-3">
      {/* Steps */}
      <div className="rounded-lg border border-neutral-200 dark:border-neutral-800 p-3">
        <CardHeader label={t('healthOverview.steps')} day={latest_daily_summary?.calendar_date} />
        <div className="text-xl font-semibold text-neutral-900 dark:text-neutral-100 tabular-nums">
          {steps != null ? steps.toLocaleString(i18n.language) : '—'}
        </div>
        {stepGoal != null && (
          <div className="text-xs text-neutral-400 mt-0.5">
            {t('healthOverview.goal', { value: stepGoal.toLocaleString(i18n.language) })}
          </div>
        )}
        {stepProgress != null && (
          <div className="mt-2 h-1.5 w-full rounded-full bg-neutral-200 dark:bg-neutral-700 overflow-hidden">
            <div
              className={`h-full rounded-full transition-all ${stepProgress >= 100 ? 'bg-emerald-500' : 'bg-accent-400'}`}
              style={{ width: `${stepProgress}%` }}
            />
          </div>
        )}
      </div>

      {/* Sleep */}
      <div className="rounded-lg border border-neutral-200 dark:border-neutral-800 p-3">
        <CardHeader label={t('healthOverview.sleep')} day={latest_sleep?.calendar_date} />
        <div className="text-xl font-semibold text-neutral-900 dark:text-neutral-100 tabular-nums">
          {sleepTotal != null ? formatSleepDuration(sleepTotal) : '—'}
        </div>
        {sleepScore != null && (
          <div className="text-xs text-neutral-400 mt-0.5">{t('healthOverview.score', { value: sleepScore })}</div>
        )}
      </div>

      {/* HRV */}
      <div className="rounded-lg border border-neutral-200 dark:border-neutral-800 p-3">
        <CardHeader label="HRV" day={hrv?.day} />
        <div className="text-xl font-semibold text-neutral-900 dark:text-neutral-100 tabular-nums">
          {hrvValue != null ? `${Math.round(hrvValue)} ms` : '—'}
        </div>
        <div className="text-xs text-neutral-400 mt-0.5">
          {hrv && hrvValue != null ? t(hrv.labelKey) : t('healthOverview.noMeasurement')}
        </div>
      </div>

      {/* Weight */}
      <div className="rounded-lg border border-neutral-200 dark:border-neutral-800 p-3">
        <CardHeader
          label={t('healthOverview.weight')}
          day={latest_weight && toLocalISO(new Date(latest_weight.measured_at_utc))}
        />
        <div className="text-xl font-semibold text-neutral-900 dark:text-neutral-100 tabular-nums">
          {weightKg != null ? formatWeight(weightKg, unitOptions) : '—'}
        </div>
        {bmi != null && <div className="text-xs text-neutral-400 mt-0.5">BMI: {bmi.toFixed(1)}</div>}
      </div>

      {/* Readiness */}
      <div
        className={`rounded-lg border p-3 ${readinessScore != null ? readinessBg(readinessScore) : 'border-neutral-200 dark:border-neutral-800'}`}
      >
        <CardHeader label={t('healthOverview.readiness')} day={latest_readiness?.calendar_date} />
        <div
          className={`text-xl font-semibold tabular-nums ${readinessScore != null ? readinessColor(readinessScore) : 'text-neutral-900 dark:text-neutral-100'}`}
        >
          {readinessScore != null ? readinessScore : '—'}
        </div>
        {readinessLevel != null && (
          <div className="text-xs text-neutral-500 dark:text-neutral-400 mt-0.5">
            {readinessLabel(readinessLevel, t)}
          </div>
        )}
      </div>
    </div>
  )
}
