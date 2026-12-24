import { useState } from 'react'
import { Link } from 'react-router-dom'
import { useTranslation } from 'react-i18next'
import { CalendarClock, CircleAlert, TrendingUp, Wrench, type LucideIcon } from 'lucide-react'
import { useCareSummary } from '@/components/gear/workshop/careSummary'
import { WorkshopDialog } from '@/components/gear/workshop/WorkshopDialog'
import {
  groupByEquipment,
  type CalendarMaintenanceEntry,
  type MaintenanceTiming,
  type MaintenanceWindow,
} from './maintenanceEntries'
import { dateFormat } from '@/lib/format'

const edge: Record<MaintenanceTiming, string> = {
  due: 'border-rose-500',
  deadline: 'border-neutral-800 dark:border-neutral-200',
  forecast: 'border-dashed border-neutral-400 dark:border-neutral-500',
}

/** A sign of its own per kind, so a fixed date and an estimate differ by more than their line. */
const icons: Record<MaintenanceTiming, LucideIcon> = {
  due: CircleAlert,
  deadline: CalendarClock,
  forecast: TrendingUp,
}

const tone: Record<MaintenanceTiming, string> = {
  due: 'text-rose-600 dark:text-rose-400',
  deadline: 'text-neutral-800 dark:text-neutral-200',
  forecast: 'text-neutral-500 dark:text-neutral-400',
}

function TimingIcon({ timing, className }: { timing: MaintenanceTiming; className: string }) {
  const Icon = icons[timing]
  return <Icon className={`shrink-0 ${className}`} aria-hidden="true" />
}

function day(value: string) {
  const [year, month, date] = value.split('-').map(Number)
  return new Date(Date.UTC(year, month - 1, date))
}

function formatMaintenanceWindow(window: MaintenanceWindow, locale: string) {
  const format = dateFormat({ day: 'numeric', month: 'short', timeZone: 'UTC' }, undefined, locale)
  return window.from === window.through
    ? format.format(day(window.from))
    : format.formatRange(day(window.from), day(window.through))
}

/**
 * The texts of one entry. The equipment leads, so that work on several
 * bikes with similar parts stays apart; then the part and the work, then how
 * certain the date is.
 */
export function useMaintenanceText(locale: string) {
  const { t } = useTranslation()
  const care = useCareSummary()
  function equipment(name: string | undefined) {
    return name ?? t('workshop.home.inStock')
  }
  function describe(entry: CalendarMaintenanceEntry) {
    const { notice } = entry
    const what = care.subject(notice)
    const when =
      entry.timing === 'due'
        ? t(`workshop.care.states.${notice.state}`)
        : entry.timing === 'deadline'
          ? t('calendar.maintenance.legend.deadline')
          : t('calendar.maintenance.forecast', { when: formatMaintenanceWindow(entry.window, locale) })
    // Shown under the work in a cell, where the estimate has to be short.
    const note =
      entry.timing === 'forecast'
        ? t('calendar.maintenance.forecastShort', { when: formatMaintenanceWindow(entry.window, locale) })
        : when
    return { what, when, note, full: [equipment(entry.equipment), what, when].join(' · ') }
  }
  return { equipment, describe }
}

type MaintenanceText = ReturnType<typeof useMaintenanceText>

interface DayProps {
  entries: readonly CalendarMaintenanceEntry[]
  text: MaintenanceText
}

/**
 * One day's maintenance in a week cell, grouped by equipment; each entry opens its task in the workshop.
 * What does not fit the cell is listed in a dialog named after the day.
 */
export function MaintenanceDay({ entries, text, limit, heading }: DayProps & { limit: number; heading: string }) {
  const { t } = useTranslation()
  const [open, setOpen] = useState(false)
  const shown = entries.slice(0, limit)
  const extra = entries.length - shown.length
  return (
    <div className="space-y-0.5">
      {groupByEquipment(shown).map(group => {
        const name = text.equipment(group.equipment)
        return (
          <div key={group.key} className="space-y-0.5">
            <div
              className="flex items-center gap-1 px-1 text-[10px] font-semibold text-neutral-700 dark:text-neutral-200"
              title={name}
            >
              <Wrench className="size-2.5 shrink-0 text-neutral-500 dark:text-neutral-400" aria-hidden="true" />
              <span className="truncate">{name}</span>
            </div>
            {group.entries.map(entry => {
              const { what, note, full } = text.describe(entry)
              return (
                <Link
                  key={entry.key}
                  to={entry.href}
                  title={full}
                  aria-label={full}
                  data-maintenance-timing={entry.timing}
                  className={`block rounded border-l-[3px] px-1 py-0.5 hover:bg-neutral-100 dark:hover:bg-neutral-800 transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT ${edge[entry.timing]}`}
                >
                  <span className="block text-[10px] leading-tight text-neutral-700 wrap-anywhere dark:text-neutral-300">
                    {what}
                  </span>
                  <span className={`flex items-center gap-1 text-[9px] ${tone[entry.timing]}`}>
                    <TimingIcon timing={entry.timing} className="size-2.5" />
                    {note}
                  </span>
                </Link>
              )
            })}
          </div>
        )
      })}
      {extra > 0 && (
        <button
          type="button"
          aria-haspopup="dialog"
          onClick={() => setOpen(true)}
          className="cursor-pointer rounded px-1 text-start text-[10px] text-neutral-600 hover:underline focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT dark:text-neutral-400"
        >
          {t('calendar.maintenance.more', { count: extra })}
        </button>
      )}
      {open && (
        <WorkshopDialog title={`${t('calendar.maintenance.toggle')} · ${heading}`} onClose={() => setOpen(false)}>
          <MaintenanceOverlay entries={entries} text={text} />
        </WorkshopDialog>
      )}
    </div>
  )
}

/** All maintenance of one day, grouped by equipment, in the text size of its surroundings. */
export function MaintenanceOverlay({ entries, text }: DayProps) {
  return groupByEquipment(entries).map(group => (
    <div key={group.key} className="space-y-0.5">
      <div className="flex items-center gap-1 font-semibold text-neutral-800 dark:text-neutral-100">
        <Wrench className="size-3 shrink-0 text-neutral-500 dark:text-neutral-400" aria-hidden="true" />
        <span className="truncate">{text.equipment(group.equipment)}</span>
      </div>
      {group.entries.map(entry => {
        const { what, when, full } = text.describe(entry)
        return (
          <Link
            key={entry.key}
            to={entry.href}
            aria-label={full}
            onClick={event => event.stopPropagation()}
            className={`block rounded border-l-[3px] px-1 py-0.5 hover:bg-neutral-50 dark:hover:bg-neutral-700/60 transition-colors ${edge[entry.timing]}`}
          >
            <span className="block text-neutral-800 dark:text-neutral-100">{what}</span>
            <span className={`flex items-center gap-1 text-[0.75em] ${tone[entry.timing]}`}>
              <TimingIcon timing={entry.timing} className="size-[1.1em]" />
              {when}
            </span>
          </Link>
        )
      })}
    </div>
  ))
}

/** The equipment with maintenance on a day, for the marker of the year view. */
export function maintenanceMarkerLabel(entries: readonly CalendarMaintenanceEntry[], text: MaintenanceText) {
  return groupByEquipment(entries)
    .map(group => text.equipment(group.equipment))
    .join(', ')
}

/** Explains the three kinds of entry while maintenance is shown. */
export function MaintenanceLegend() {
  const { t } = useTranslation()
  const items: MaintenanceTiming[] = ['deadline', 'forecast', 'due']
  return (
    <ul className="mb-3 flex flex-wrap gap-x-4 gap-y-1 text-[11px] text-neutral-500 dark:text-neutral-400">
      {items.map(timing => (
        <li key={timing} className="flex items-center gap-1.5">
          <span className={`h-3 border-l-[3px] ${edge[timing]}`} aria-hidden="true" />
          <TimingIcon timing={timing} className={`size-3 ${tone[timing]}`} />
          {t(`calendar.maintenance.legend.${timing}`)}
        </li>
      ))}
    </ul>
  )
}
