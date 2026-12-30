import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { format, isToday } from 'date-fns'
import type { Activity } from '@/api/types'
import type { HealthDailySummary, HealthSleep, HealthHRVEntry } from '@/api/health'
import { useSportColor } from '@/lib/globalSportSettings'
import { sportLabel } from '@/lib/sportTaxonomy'
import { displayActivityTitle } from '@/lib/activityTitle'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { formatDuration } from '@/lib/utils'
import { type DateFnsLocale, dateFormat, fmtNumber } from '@/lib/format'
import { type CalendarMaintenanceEntry } from './maintenanceEntries'
import { MaintenanceDay, useMaintenanceText } from './CalendarMaintenance'
import { dateKey, formatCalendarDayHeading } from './calendarDates'
import type { CalendarWeekData } from './useCalendarData'
import CalendarHealthSummary from './CalendarHealthSummary'

const MAX_CARDS_PER_CELL = 3
const MAX_MAINTENANCE_PER_CELL = 3
const NO_MAINTENANCE: CalendarMaintenanceEntry[] = []

function formatWeeklyTime(seconds: number): string {
  const h = Math.floor(seconds / 3600)
  const m = Math.floor((seconds % 3600) / 60)
  return `${h}:${m.toString().padStart(2, '0')}`
}

function formatShortDateRange(start: Date, end: Date, locale: string): string {
  const formatter = dateFormat({ day: '2-digit', month: '2-digit' }, undefined, locale)
  return `${formatter.format(start)}–${formatter.format(end)}`
}

interface WeekGridProps extends CalendarWeekData {
  dayLabels: string[]
  navigate: (path: string) => void
  showHealthData: boolean
  t: ReturnType<typeof useTranslation>['t']
  locale: string
  dateLocale: DateFnsLocale
}

export default function WeekGridView({
  weeks,
  dayLabels,
  weekSummaries,
  activitiesByDate,
  maintenanceByDate,
  navigate,
  showHealthData,
  healthDailyByDate,
  healthSleepByDate,
  healthHRVByDate,
  t,
  locale,
  dateLocale,
}: WeekGridProps) {
  const { formatDistance } = useUnitFormatters()
  const maintenanceText = useMaintenanceText(locale)

  return (
    <div className="rounded-xl border border-neutral-200 dark:border-neutral-800 overflow-hidden">
      <table className="w-full text-sm table-fixed">
        <thead>
          <tr className="border-b border-neutral-200 dark:border-neutral-800 bg-neutral-50 dark:bg-neutral-900/50">
            {/* week-column header */}
            <th className="text-left px-2 py-2 text-neutral-500 dark:text-neutral-400 font-medium w-[140px] text-xs">
              {t('calendar.week')}
            </th>
            {dayLabels.map(d => (
              <th key={d} className="text-center px-1 py-2 text-neutral-500 dark:text-neutral-400 font-medium text-xs">
                {d}
              </th>
            ))}
          </tr>
        </thead>
        <tbody className="divide-y divide-neutral-100 dark:divide-neutral-800/50">
          {weeks.map((days, wi) => {
            const summary = weekSummaries[wi]
            return (
              <tr key={wi} className="align-top">
                {/* week summary cell with bold date and compact calendar week */}
                <td className="px-2 py-2 border-r border-neutral-100 dark:border-neutral-800/50 bg-neutral-50/50 dark:bg-neutral-900/30">
                  {/* Date range at the top */}
                  <div className="text-xs font-bold text-neutral-700 dark:text-neutral-300">
                    {formatShortDateRange(summary.monday, summary.sunday, locale)}
                  </div>
                  {/* Calendar week below */}
                  <div className="text-[10px] text-neutral-400 dark:text-neutral-500">
                    {t('calendar.calendarWeek', { week: summary.weekNum })}
                  </div>
                  {(summary.actCount > 0 || summary.totalTSS > 0) && (
                    <div className="mt-1.5 space-y-0.5 text-[10px] text-neutral-500 dark:text-neutral-400">
                      <div className="flex justify-between">
                        <span>TSS</span>
                        <span className="font-medium tabular-nums">{summary.totalTSS}</span>
                      </div>
                      {summary.actCount > 0 && (
                        <>
                          <div className="flex justify-between">
                            <span>{t('calendar.summary.distance')}</span>
                            <span className="font-medium tabular-nums">{formatDistance(summary.totalDistance)}</span>
                          </div>
                          <div className="flex justify-between">
                            <span>{t('calendar.summary.time')}</span>
                            <span className="font-medium tabular-nums">{formatWeeklyTime(summary.totalTime)}</span>
                          </div>
                        </>
                      )}
                    </div>
                  )}
                  {(summary.ctl != null || summary.atl != null || summary.tsb != null) && (
                    <div className="mt-1 pt-1 border-t border-neutral-200/50 dark:border-neutral-700/50 space-y-0.5 text-[10px]">
                      {summary.ctl != null && (
                        <div className="flex justify-between">
                          <span className="text-blue-500">CTL</span>
                          <span className="font-medium tabular-nums text-blue-500">{fmtNumber(summary.ctl, 0)}</span>
                        </div>
                      )}
                      {summary.atl != null && (
                        <div className="flex justify-between">
                          <span className="text-accent-DEFAULT">ATL</span>
                          <span className="font-medium tabular-nums text-accent-DEFAULT">
                            {fmtNumber(summary.atl, 0)}
                          </span>
                        </div>
                      )}
                      {summary.tsb != null && (
                        <div className="flex justify-between">
                          <span className={summary.tsb >= 0 ? 'text-emerald-500' : 'text-rose-500'}>TSB</span>
                          <span
                            className={`font-medium tabular-nums ${
                              summary.tsb >= 0 ? 'text-emerald-500' : 'text-rose-500'
                            }`}
                          >
                            {summary.tsb >= 0 ? '+' : ''}
                            {fmtNumber(summary.tsb, 0)}
                          </span>
                        </div>
                      )}
                    </div>
                  )}
                </td>

                {/* Day cells */}
                {days.map((day, di) => {
                  // detect the first day of a month or the row's first month transition.
                  const isFirstInMonth = day.getDate() === 1 || (di > 0 && days[di - 1].getMonth() !== day.getMonth())
                  return (
                    <DayCell
                      key={dateKey(day)}
                      day={day}
                      activities={activitiesByDate.get(dateKey(day)) ?? []}
                      maintenance={maintenanceByDate.get(dateKey(day)) ?? NO_MAINTENANCE}
                      maintenanceText={maintenanceText}
                      navigate={navigate}
                      isFirstInMonth={isFirstInMonth}
                      showHealthData={showHealthData}
                      healthDaily={healthDailyByDate.get(dateKey(day))}
                      healthSleep={healthSleepByDate.get(dateKey(day))}
                      healthHRV={healthHRVByDate.get(dateKey(day))}
                      t={t}
                      locale={locale}
                      dateLocale={dateLocale}
                    />
                  )
                })}
              </tr>
            )
          })}
        </tbody>
      </table>
    </div>
  )
}

// ── Day Cell ──────────────────────────────────────────────────────────────────

interface DayCellProps {
  day: Date
  activities: Activity[]
  maintenance: CalendarMaintenanceEntry[]
  maintenanceText: ReturnType<typeof useMaintenanceText>
  navigate: (path: string) => void
  isFirstInMonth?: boolean
  showHealthData: boolean
  healthDaily?: HealthDailySummary
  healthSleep?: HealthSleep
  healthHRV?: HealthHRVEntry
  t: ReturnType<typeof useTranslation>['t']
  locale: string
  dateLocale: DateFnsLocale
}

function DayCell({
  day,
  activities,
  maintenance,
  maintenanceText,
  navigate,
  isFirstInMonth,
  showHealthData,
  healthDaily,
  healthSleep,
  healthHRV,
  t,
  locale,
  dateLocale,
}: DayCellProps) {
  const today = isToday(day)
  const shown = activities.slice(0, MAX_CARDS_PER_CELL)
  const extra = activities.length - MAX_CARDS_PER_CELL
  const maintenanceList = maintenance.length > 0 && (
    <MaintenanceDay
      entries={maintenance}
      text={maintenanceText}
      limit={MAX_MAINTENANCE_PER_CELL}
      heading={formatCalendarDayHeading(day, locale)}
    />
  )

  const activityList = (
    <>
      {maintenanceList}
      {shown.map(a => (
        <ActivityCard key={a.id} activity={a} onClick={() => navigate(`/activities/${a.id}`)} />
      ))}
      {extra > 0 && (
        <div className="text-[10px] text-neutral-400 dark:text-neutral-500 px-1">
          {t('calendar.moreActivities', { count: extra })}
        </div>
      )}
    </>
  )

  return (
    <td
      className={`px-1 py-1.5 min-h-[80px] align-top border-r last:border-r-0 border-neutral-100 dark:border-neutral-800/50 ${
        today ? 'bg-[color:var(--color-accent-100)]/20 dark:bg-accent-DEFAULT/15' : ''
      }`}
    >
      {/* Date header — date bold, month indicator on transition */}
      <div
        className={`mb-1 px-0.5 flex items-baseline gap-0.5 ${today ? 'text-[color:var(--color-accent-DEFAULT)]' : ''}`}
      >
        <span className={`text-xs font-bold ${today ? '' : 'text-neutral-700 dark:text-neutral-300'}`}>
          {format(day, 'd')}
        </span>
        {isFirstInMonth && (
          <span className="text-[9px] font-medium text-[color:var(--color-accent-DEFAULT)] uppercase tracking-wide">
            {format(day, 'MMM', { locale: dateLocale })}
          </span>
        )}
      </div>

      {showHealthData ? (
        <div className="flex gap-1">
          <CalendarHealthSummary healthDaily={healthDaily} healthSleep={healthSleep} healthHRV={healthHRV} t={t} />
          <div className="flex-1 min-w-0 space-y-0.5">{activityList}</div>
        </div>
      ) : (
        <div className="space-y-0.5">{activityList}</div>
      )}
    </td>
  )
}

// ── Activity Card ─────────────────────────────────────────────────────────────

interface ActivityCardProps {
  activity: Activity
  onClick: () => void
}

function ActivityCard({ activity, onClick }: ActivityCardProps) {
  const sportColor = useSportColor()
  const { formatDistance } = useUnitFormatters()
  const color = sportColor(activity)
  const label = sportLabel(activity.sport_type, activity.sub_type)
  const title = displayActivityTitle(activity, label)
  const [showTooltip, setShowTooltip] = useState(false)

  return (
    <div className="relative">
      <button
        onClick={e => {
          e.stopPropagation()
          onClick()
        }}
        onMouseEnter={() => setShowTooltip(true)}
        onMouseLeave={() => setShowTooltip(false)}
        className="w-full text-left rounded px-1 py-0.5 hover:bg-neutral-100 dark:hover:bg-neutral-800 transition-colors
                   flex items-start gap-1 group cursor-pointer"
        style={{ borderLeft: `3px solid ${color}` }}
      >
        <div className="min-w-0 flex-1">
          <div className="text-[10px] font-medium text-neutral-700 dark:text-neutral-300 truncate group-hover:text-neutral-900 dark:group-hover:text-neutral-100 transition-colors">
            {title}
          </div>
          <div className="text-[9px] text-neutral-400 dark:text-neutral-500 flex gap-1.5 tabular-nums">
            {activity.elapsed_time_s > 0 && <span>{formatDuration(activity.elapsed_time_s)}</span>}
            {activity.distance_m != null && activity.distance_m > 0 && (
              <span>{formatDistance(activity.distance_m)}</span>
            )}
          </div>
        </div>
      </button>

      {/* Hover Tooltip Box */}
      {showTooltip && (
        <div
          className="absolute bottom-full left-0 mb-1 z-50 bg-neutral-900 dark:bg-neutral-100 text-white dark:text-neutral-900 rounded-lg px-3 py-2 text-xs whitespace-nowrap shadow-lg"
          style={{ borderLeft: `3px solid ${color}` }}
        >
          <div className="font-semibold">{title}</div>
          <div className="text-[11px] opacity-90">{label}</div>
          {(activity.elapsed_time_s > 0 || (activity.distance_m != null && activity.distance_m > 0)) && (
            <div className="text-[10px] opacity-75 mt-1">
              {activity.elapsed_time_s > 0 && formatDuration(activity.elapsed_time_s)}
              {activity.elapsed_time_s > 0 && activity.distance_m != null && activity.distance_m > 0 && ' · '}
              {activity.distance_m != null && activity.distance_m > 0 && formatDistance(activity.distance_m)}
            </div>
          )}
        </div>
      )}
    </div>
  )
}
