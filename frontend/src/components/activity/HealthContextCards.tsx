import { useQuery } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { fetchHealthContext } from '@/api/activities'
import type { HealthContext } from '@/api/types'
import { fmtNumber, fmtTime } from '@/lib/format'

interface HealthContextCardsProps {
  activityId: string
  /** The time zone of the activity. */
  timezone?: string | null
}

function formatDurationMin(totalMin: number, t: ReturnType<typeof useTranslation>['t']): string {
  const h = Math.floor(totalMin / 60)
  const m = totalMin % 60
  if (h > 0) {
    return t('healthContextCards.duration.hoursMinutes', {
      hours: fmtNumber(h, 0),
      minutes: fmtNumber(m, 0),
    })
  }
  return t('healthContextCards.duration.minutes', { minutes: fmtNumber(m, 0) })
}

function formatHrvTime(ts: string, timezone: string | null | undefined): string {
  return Number.isNaN(Date.parse(ts)) ? ts : fmtTime(ts, timezone)
}

function scoreColor(score: number): string {
  if (score >= 80) return 'text-green-600 dark:text-green-400'
  if (score >= 60) return 'text-amber-500 dark:text-amber-400'
  return 'text-red-500 dark:text-red-400'
}

function scoreBg(score: number): string {
  if (score >= 80) return 'bg-green-500'
  if (score >= 60) return 'bg-amber-400'
  return 'bg-red-500'
}

interface SleepCardProps {
  hc: HealthContext
}

function SleepCard({ hc }: SleepCardProps) {
  const { t } = useTranslation()
  const totalMin = hc.sleep_duration_min ?? 0
  const deepMin = hc.deep_sleep_min ?? 0
  const remMin = hc.rem_sleep_min ?? 0
  const lightMin = totalMin > 0 ? Math.max(0, totalMin - deepMin - remMin) : 0

  const deepPct = totalMin > 0 ? (deepMin / totalMin) * 100 : 0
  const remPct = totalMin > 0 ? (remMin / totalMin) * 100 : 0
  const lightPct = totalMin > 0 ? (lightMin / totalMin) * 100 : 0
  const deepSleepLabel = t('healthCharts.sleepStages.deep')
  const lightSleepLabel = t('healthCharts.sleepStages.light')
  const remSleepLabel = t('healthCharts.sleepStages.rem')
  const deepDuration = formatDurationMin(deepMin, t)
  const remDuration = formatDurationMin(remMin, t)
  const lightDuration = formatDurationMin(lightMin, t)

  return (
    <div className="flex-1 min-w-0 rounded-lg border border-neutral-200 dark:border-neutral-800 bg-white dark:bg-neutral-900 p-3 space-y-1.5">
      <div className="flex items-center justify-between gap-2">
        <span className="text-xs font-medium text-neutral-500 dark:text-neutral-400 uppercase tracking-wide">
          {t('healthDashboard.charts.sleep')}
        </span>
        {hc.sleep_score != null && (
          <span className={`text-xs font-semibold tabular-nums ${scoreColor(hc.sleep_score)}`}>
            {hc.sleep_score}/100
          </span>
        )}
      </div>

      {hc.sleep_duration_min != null && (
        <div className="text-base font-semibold text-neutral-900 dark:text-neutral-100">
          {formatDurationMin(hc.sleep_duration_min, t)}
        </div>
      )}

      {/* Sleep stage breakdown bar */}
      {totalMin > 0 && (deepMin > 0 || remMin > 0) && (
        <div className="space-y-1">
          <div className="flex h-1.5 rounded-full overflow-hidden gap-px">
            {deepPct > 0 && (
              <div
                className="bg-indigo-600 dark:bg-indigo-500"
                style={{ width: `${deepPct}%` }}
                title={t('healthContextCards.stageTooltip', { stage: deepSleepLabel, duration: deepDuration })}
              />
            )}
            {remPct > 0 && (
              <div
                className="bg-violet-500 dark:bg-violet-400"
                style={{ width: `${remPct}%` }}
                title={t('healthContextCards.stageTooltip', { stage: remSleepLabel, duration: remDuration })}
              />
            )}
            {lightPct > 0 && (
              <div
                className="bg-sky-300 dark:bg-sky-600"
                style={{ width: `${lightPct}%` }}
                title={t('healthContextCards.stageTooltip', { stage: lightSleepLabel, duration: lightDuration })}
              />
            )}
          </div>
          <div className="flex gap-3 text-[10px] text-neutral-500 dark:text-neutral-400">
            {deepMin > 0 && (
              <span className="flex items-center gap-1">
                <span className="inline-block w-2 h-2 rounded-sm bg-indigo-600 dark:bg-indigo-500" />
                {deepSleepLabel} {deepDuration}
              </span>
            )}
            {remMin > 0 && (
              <span className="flex items-center gap-1">
                <span className="inline-block w-2 h-2 rounded-sm bg-violet-500 dark:bg-violet-400" />
                {remSleepLabel} {remDuration}
              </span>
            )}
          </div>
        </div>
      )}

      {/* Score bar */}
      {hc.sleep_score != null && (
        <div className="h-1 rounded-full bg-neutral-200 dark:bg-neutral-700 overflow-hidden">
          <div
            className={`h-full rounded-full transition-all ${scoreBg(hc.sleep_score)}`}
            style={{ width: `${hc.sleep_score}%` }}
          />
        </div>
      )}
    </div>
  )
}

interface HrvCardProps {
  hc: HealthContext
  timezone?: string | null
}

function HrvCard({ hc, timezone }: HrvCardProps) {
  // Shows numbers in the app language, so it has to follow a change of the language.
  useTranslation()
  return (
    <div className="flex-1 min-w-0 rounded-lg border border-neutral-200 dark:border-neutral-800 bg-white dark:bg-neutral-900 p-3 space-y-1">
      <div className="text-xs font-medium text-neutral-500 dark:text-neutral-400 uppercase tracking-wide">HRV</div>
      <div className="text-base font-semibold text-neutral-900 dark:text-neutral-100">
        {fmtNumber(hc.hrv_rmssd ?? 0, 0)}{' '}
        <span className="text-xs font-normal text-neutral-500 dark:text-neutral-400">ms</span>
      </div>
      {hc.hrv_measured_at && (
        <div className="text-[11px] text-neutral-400 dark:text-neutral-500">
          {formatHrvTime(hc.hrv_measured_at, timezone)}
        </div>
      )}
    </div>
  )
}

interface RestingHrCardProps {
  hc: HealthContext
}

function RestingHrCard({ hc }: RestingHrCardProps) {
  const { t } = useTranslation()
  return (
    <div className="flex-1 min-w-0 rounded-lg border border-neutral-200 dark:border-neutral-800 bg-white dark:bg-neutral-900 p-3 space-y-1">
      <div className="text-xs font-medium text-neutral-500 dark:text-neutral-400 uppercase tracking-wide">
        {t('analyticsHealthInsights.factorNames.restingHr')}
      </div>
      <div className="text-base font-semibold text-neutral-900 dark:text-neutral-100">
        {fmtNumber(hc.resting_hr ?? 0, 0)}{' '}
        <span className="text-xs font-normal text-neutral-500 dark:text-neutral-400">bpm</span>
      </div>
    </div>
  )
}

export function HealthContextCards({ activityId, timezone }: HealthContextCardsProps) {
  const { data: hc } = useQuery({
    queryKey: ['health', 'activity-context', activityId],
    queryFn: () => fetchHealthContext(activityId),
    staleTime: 5 * 60 * 1000,
  })

  if (!hc) return null

  const hasSleep = hc.sleep_duration_min != null || hc.sleep_score != null
  const hasHrv = hc.hrv_rmssd != null
  const hasRhr = hc.resting_hr != null

  if (!hasSleep && !hasHrv && !hasRhr) return null

  return (
    <div className="flex flex-wrap gap-3">
      {hasSleep && <SleepCard hc={hc} />}
      {hasHrv && <HrvCard hc={hc} timezone={timezone} />}
      {hasRhr && <RestingHrCard hc={hc} />}
    </div>
  )
}
