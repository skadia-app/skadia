import type { useTranslation } from 'react-i18next'
import type { HealthDailySummary, HealthSleep, HealthHRVEntry } from '@/api/health'
import { readHrvEntry } from '@/lib/healthHrv'
import { fmtNumber } from '@/lib/format'

interface CalendarHealthSummaryProps {
  healthDaily?: HealthDailySummary
  healthSleep?: HealthSleep
  healthHRV?: HealthHRVEntry
  t: ReturnType<typeof useTranslation>['t']
}

export default function CalendarHealthSummary({ healthDaily, healthSleep, healthHRV, t }: CalendarHealthSummaryProps) {
  const hrv = healthHRV ? readHrvEntry(healthHRV) : null
  const sleepH = healthSleep?.sleep_seconds != null ? healthSleep.sleep_seconds / 3600 : null
  return (
    <div className="flex flex-col gap-0.5 text-[9px] text-neutral-500 dark:text-neutral-400 min-w-[44px] shrink-0">
      {healthDaily?.resting_heart_rate != null && (
        <div className="flex items-center gap-0.5">
          <svg className="w-2.5 h-2.5 text-rose-500 shrink-0" fill="currentColor" viewBox="0 0 24 24">
            <path d="M12 21.35l-1.45-1.32C5.4 15.36 2 12.28 2 8.5 2 5.42 4.42 3 7.5 3c1.74 0 3.41.81 4.5 2.09C13.09 3.81 14.76 3 16.5 3 19.58 3 22 5.42 22 8.5c0 3.78-3.4 6.86-8.55 11.54L12 21.35z" />
          </svg>
          <span className="tabular-nums">{healthDaily.resting_heart_rate}</span>
        </div>
      )}
      {healthDaily?.total_steps != null && healthDaily.total_steps > 0 && (
        <div className="flex items-center gap-0.5">
          {/* Sneaker/shoe icon — clearly "steps", not sport activity */}
          <svg className="w-2.5 h-2.5 text-emerald-500 shrink-0" fill="currentColor" viewBox="0 0 24 24">
            <path d="M21 16c0-1.1-.9-2-2-2h-1l-1.2-4.2C16.4 8.7 15.3 8 14 8H4C2.9 8 2 8.9 2 10v7h1c0 1.1.9 2 2 2s2-.9 2-2h8c0 1.1.9 2 2 2s2-.9 2-2h2v-1zm-16 2c-.55 0-1-.45-1-1s.45-1 1-1 1 .45 1 1-.45 1-1 1zm12 0c-.55 0-1-.45-1-1s.45-1 1-1 1 .45 1 1-.45 1-1 1zm1-4H9.5L8 10h6l.8 2.7.6 1.3H18z" />
          </svg>
          <span className="tabular-nums">
            {healthDaily.total_steps >= 1000
              ? `${fmtNumber(healthDaily.total_steps / 1000, 1)}k`
              : healthDaily.total_steps}
          </span>
        </div>
      )}
      {sleepH != null && sleepH > 0 && (
        <div className="flex items-center gap-0.5">
          {/* Bed icon — clearly "sleep" */}
          <svg className="w-2.5 h-2.5 text-indigo-500 shrink-0" fill="currentColor" viewBox="0 0 24 24">
            <path d="M7 13c1.66 0 3-1.34 3-3S8.66 7 7 7s-3 1.34-3 3 1.34 3 3 3zm12-6h-8v7H3V5H1v15h2v-3h18v3h2v-9c0-2.21-1.79-4-4-4z" />
          </svg>
          <span className="tabular-nums">{fmtNumber(sleepH, 1)}h</span>
        </div>
      )}
      {hrv?.value != null && (
        <div className="flex items-center gap-0.5" title={t(hrv.labelKey)}>
          <svg
            className="w-2.5 h-2.5 text-violet-500 shrink-0"
            fill="none"
            stroke="currentColor"
            strokeWidth="2.5"
            viewBox="0 0 24 24"
          >
            <polyline points="2,12 5,12 7,6 9,18 11,10 13,14 15,12 22,12" />
          </svg>
          <span className="tabular-nums">
            {Math.round(hrv.value)} {healthHRV?.series_kind === 'weekly_avg' ? t('calendar.hrvWeeklyShort') : 'HRV'}
          </span>
        </div>
      )}
    </div>
  )
}
