import { useState, useMemo, useEffect } from 'react'
import { format, isToday, getDay, endOfMonth, eachDayOfInterval } from 'date-fns'
import { Wrench } from 'lucide-react'
import type { Activity } from '@/api/types'
import { useSportColor } from '@/lib/globalSportSettings'
import { sportLabel } from '@/lib/sportTaxonomy'
import { displayActivityTitle } from '@/lib/activityTitle'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { formatDuration } from '@/lib/utils'
import type { DateFnsLocale } from '@/lib/format'
import type { CalendarMaintenanceEntry } from './maintenanceEntries'
import { MaintenanceOverlay, maintenanceMarkerLabel, useMaintenanceText } from './CalendarMaintenance'
import { dateKey, formatCalendarDayHeading } from './calendarDates'

const NO_MAINTENANCE: CalendarMaintenanceEntry[] = []

interface YearCalendarViewProps {
  year: number
  activitiesByDate: Map<string, Activity[]>
  maintenanceByDate: Map<string, CalendarMaintenanceEntry[]>
  navigate: (path: string) => void
  monthDayLabels: string[]
  locale: string
  dateLocale: DateFnsLocale
}

// Returns 0=Mon…6=Sun index for a given Date (JS getDay is 0=Sun)
function mondayFirstDayIndex(d: Date): number {
  return (getDay(d) + 6) % 7
}

export default function YearCalendarView({
  year,
  activitiesByDate,
  maintenanceByDate,
  navigate,
  monthDayLabels,
  locale,
  dateLocale,
}: YearCalendarViewProps) {
  // Freeze state for click-to-freeze overlay
  const [frozenDate, setFrozenDate] = useState<string | null>(null)

  function handleFreezeToggle(key: string) {
    setFrozenDate(prev => (prev === key ? null : key))
  }

  useEffect(() => {
    function handleClickOutside(e: MouseEvent) {
      if (frozenDate && !(e.target as Element).closest('[data-calendar-day]')) {
        setFrozenDate(null)
      }
    }
    document.addEventListener('mousedown', handleClickOutside)
    return () => document.removeEventListener('mousedown', handleClickOutside)
  }, [frozenDate])

  const months = useMemo(() => {
    return Array.from({ length: 12 }, (_, i) => {
      const firstDay = new Date(year, i, 1)
      const lastDay = endOfMonth(firstDay)
      const days = eachDayOfInterval({ start: firstDay, end: lastDay })
      const leadingBlanks = mondayFirstDayIndex(firstDay)
      return { month: i, firstDay, days, leadingBlanks }
    })
  }, [year])

  return (
    <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-3 gap-3">
      {months.map(({ month, days, leadingBlanks }) => (
        <MonthCard
          key={month}
          monthName={format(new Date(year, month, 1), 'MMMM', { locale: dateLocale })}
          days={days}
          leadingBlanks={leadingBlanks}
          activitiesByDate={activitiesByDate}
          maintenanceByDate={maintenanceByDate}
          navigate={navigate}
          frozenDate={frozenDate}
          onFreezeToggle={handleFreezeToggle}
          monthDayLabels={monthDayLabels}
          locale={locale}
        />
      ))}
    </div>
  )
}

// ── Month Card ────────────────────────────────────────────────────────────────

interface MonthCardProps {
  monthName: string
  days: Date[]
  leadingBlanks: number
  activitiesByDate: Map<string, Activity[]>
  maintenanceByDate: Map<string, CalendarMaintenanceEntry[]>
  navigate: (path: string) => void
  frozenDate: string | null
  onFreezeToggle: (key: string) => void
  monthDayLabels: string[]
  locale: string
}

function MonthCard({
  monthName,
  days,
  leadingBlanks,
  activitiesByDate,
  maintenanceByDate,
  navigate,
  frozenDate,
  onFreezeToggle,
  monthDayLabels,
  locale,
}: MonthCardProps) {
  const maintenanceText = useMaintenanceText(locale)
  return (
    <div className="rounded-xl border border-neutral-200 dark:border-neutral-800 bg-white dark:bg-neutral-900">
      {/* Month header */}
      <div className="px-3 py-2 border-b border-neutral-100 dark:border-neutral-800 bg-neutral-50 dark:bg-neutral-900/80 rounded-t-xl">
        <span className="text-xs font-semibold text-neutral-700 dark:text-neutral-300">{monthName}</span>
      </div>

      {/* Day-of-week header */}
      <div className="grid grid-cols-7 px-2 pt-2 pb-1">
        {monthDayLabels.map(d => (
          <div key={d} className="text-center text-[9px] font-medium text-neutral-400 dark:text-neutral-500 pb-1">
            {d}
          </div>
        ))}

        {/* Leading blank cells */}
        {Array.from({ length: leadingBlanks }, (_, i) => (
          <div key={`blank-${i}`} />
        ))}

        {/* Day cells */}
        {days.map(day => {
          const key = dateKey(day)
          const dayActivities = activitiesByDate.get(key) ?? []
          return (
            <MonthDayCell
              key={key}
              day={day}
              activities={dayActivities}
              maintenance={maintenanceByDate.get(key) ?? NO_MAINTENANCE}
              maintenanceText={maintenanceText}
              navigate={navigate}
              frozenDate={frozenDate}
              onFreezeToggle={onFreezeToggle}
              locale={locale}
            />
          )
        })}
      </div>
    </div>
  )
}

// ── Month Day Cell ────────────────────────────────────────────────────────────

interface MonthDayCellProps {
  day: Date
  activities: Activity[]
  maintenance: CalendarMaintenanceEntry[]
  maintenanceText: ReturnType<typeof useMaintenanceText>
  navigate: (path: string) => void
  frozenDate: string | null
  onFreezeToggle: (key: string) => void
  locale: string
}

function MonthDayCell({
  day,
  activities,
  maintenance,
  maintenanceText,
  navigate,
  frozenDate,
  onFreezeToggle,
  locale,
}: MonthDayCellProps) {
  const sportColor = useSportColor()
  const today = isToday(day)
  const hasActivities = activities.length > 0
  const hasMaintenance = maintenance.length > 0
  const hasContent = hasActivities || hasMaintenance
  const maintenanceDue = maintenance.some(entry => entry.timing === 'due')
  const key = dateKey(day)
  const isFrozen = frozenDate === key

  // For single activity: use that sport's color for faint bg tint
  const singleColor = hasActivities && activities.length === 1 ? sportColor(activities[0]) : null

  // Dots — max 3 visible, then "+N"
  const MAX_DOTS = 3
  const shownDots = activities.slice(0, MAX_DOTS)
  const extraDots = activities.length - MAX_DOTS

  return (
    <div className="relative flex flex-col items-center pb-1.5 group" data-calendar-day={key}>
      {/* Day number */}
      <div
        onClick={hasContent ? () => onFreezeToggle(key) : undefined}
        className={[
          'w-6 h-6 flex items-center justify-center rounded-full text-[11px] font-medium transition-all',
          hasContent ? 'cursor-pointer' : 'cursor-default',
          isFrozen ? 'ring-2 ring-offset-1 ring-[color:var(--color-accent-DEFAULT)] scale-110' : '',
          today
            ? 'text-white font-bold'
            : hasContent
              ? 'text-neutral-700 dark:text-neutral-200'
              : 'text-neutral-400 dark:text-neutral-600',
        ].join(' ')}
        style={
          today
            ? { backgroundColor: 'var(--color-accent-DEFAULT)' }
            : singleColor
              ? { backgroundColor: `${singleColor}1a` }
              : undefined
        }
      >
        {day.getDate()}
      </div>

      {/* Activity dots, then a wrench mark for maintenance */}
      {hasContent && (
        <div className="flex items-center justify-center gap-0.5 mt-0.5 h-2">
          {hasMaintenance && (
            <span title={maintenanceMarkerLabel(maintenance, maintenanceText)} className="flex">
              <Wrench
                className={`size-2 shrink-0 ${maintenanceDue ? 'text-rose-500' : 'text-neutral-500 dark:text-neutral-400'}`}
                aria-hidden="true"
              />
            </span>
          )}
          {shownDots.map(a => (
            <div
              key={a.id}
              className="w-1.5 h-1.5 rounded-full flex-shrink-0"
              style={{ backgroundColor: sportColor(a) }}
            />
          ))}
          {extraDots > 0 && (
            <span className="text-[8px] leading-none text-neutral-400 dark:text-neutral-500 ml-0.5">+{extraDots}</span>
          )}
        </div>
      )}

      {/* Overlay — hover (pointer-events-none) OR frozen (clickable) */}
      {hasContent && (
        <MonthDayOverlay
          day={day}
          activities={activities}
          maintenance={maintenance}
          maintenanceText={maintenanceText}
          navigate={navigate}
          frozenDate={frozenDate}
          onFreezeToggle={onFreezeToggle}
          locale={locale}
        />
      )}
    </div>
  )
}

function MonthDayOverlay({
  day,
  activities,
  maintenance,
  maintenanceText,
  navigate,
  frozenDate,
  onFreezeToggle,
  locale,
}: MonthDayCellProps) {
  const key = dateKey(day)
  const isFrozen = frozenDate === key
  return (
    <div
      className={[
        'absolute bottom-full left-1/2 -translate-x-1/2 mb-1 z-50',
        isFrozen ? 'block' : 'hidden group-hover:block',
        isFrozen ? '' : 'pointer-events-none',
        'w-52 rounded-lg shadow-lg border border-neutral-200 dark:border-neutral-700',
        'bg-white dark:bg-neutral-800 text-xs',
      ].join(' ')}
    >
      {/* Arrow */}
      <div
        className="absolute bottom-[-5px] left-1/2 -translate-x-1/2 w-2.5 h-2.5
                          border-b border-r border-neutral-200 dark:border-neutral-700
                          bg-white dark:bg-neutral-800 rotate-45"
      />

      <div className="p-2 space-y-1.5">
        <div className="text-[10px] font-semibold text-neutral-500 dark:text-neutral-400 mb-1 flex justify-between items-center">
          <span>{formatCalendarDayHeading(day, locale)}</span>
          {isFrozen && (
            <button
              onClick={() => onFreezeToggle(key)}
              className="text-neutral-400 hover:text-neutral-600 dark:hover:text-neutral-200 cursor-pointer ml-2 leading-none text-sm"
            >
              ×
            </button>
          )}
        </div>
        <MaintenanceOverlay entries={maintenance} text={maintenanceText} />
        {activities.map(activity => (
          <YearActivityLink key={activity.id} activity={activity} navigate={navigate} />
        ))}
      </div>
    </div>
  )
}

function YearActivityLink({ activity: a, navigate }: { activity: Activity; navigate: (path: string) => void }) {
  const sportColor = useSportColor()
  const { formatDistance } = useUnitFormatters()
  const color = sportColor(a)
  const label = sportLabel(a.sport_type, a.sub_type)
  const title = displayActivityTitle(a, label)
  return (
    <a
      href={`/activities/${a.id}`}
      onClick={e => {
        e.preventDefault()
        e.stopPropagation()
        navigate(`/activities/${a.id}`)
      }}
      className="flex items-start gap-1.5 rounded px-1 py-0.5
                             hover:bg-neutral-50 dark:hover:bg-neutral-700/60 transition-colors
                             cursor-pointer"
      style={{ borderLeft: `3px solid ${color}` }}
    >
      <div className="min-w-0 flex-1">
        <div className="font-medium text-neutral-800 dark:text-neutral-100 truncate">{title}</div>
        <div className="text-neutral-500 dark:text-neutral-400 flex gap-2 tabular-nums text-[9px]">
          <span>{label}</span>
          {(a.moving_time_s ?? a.elapsed_time_s) > 0 && (
            <span>{formatDuration(a.moving_time_s ?? a.elapsed_time_s)}</span>
          )}
          {a.distance_m != null && a.distance_m > 0 && <span>{formatDistance(a.distance_m)}</span>}
        </div>
      </div>
    </a>
  )
}
