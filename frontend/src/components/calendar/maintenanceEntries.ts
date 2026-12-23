import type { Notice } from '@/api/workshop'
import { workshopDay } from '@/components/gear/workshop/dates'
import { workshopNoticeHref } from '@/components/gear/workshop/workshopLinks'

/** Inclusive local dates (YYYY-MM-DD). An exact deadline has from === through. */
export interface MaintenanceWindow {
  from: string
  through: string
}

/**
 * How an entry got its date: an exact calendar deadline, an estimate from the
 * usage so far, or work that is already due and is therefore listed on today.
 */
export type MaintenanceTiming = 'deadline' | 'forecast' | 'due'

export interface CalendarMaintenanceEntry {
  key: string
  notice: Notice
  /** Display name of the equipment, told apart from others of the same name; absent for stored parts. */
  equipment?: string
  timing: MaintenanceTiming
  window: MaintenanceWindow
  href: string
}

/**
 * The days on which a notice is expected, in the workshop zone. An estimate
 * is the server's window of likely days; a server that names no window gives
 * a single estimated day, which becomes a one-day window like an exact
 * deadline.
 */
export function noticeWindow(n: Notice, zone: string): MaintenanceWindow | undefined {
  // Accounts that never chose a workshop zone are evaluated in UTC.
  const day = (value: string) => {
    const time = new Date(value)
    return Number.isNaN(time.getTime()) ? undefined : workshopDay(zone || 'UTC', time)
  }
  if (n.estimated && n.dueWindow) {
    const from = day(n.dueWindow.from)
    const through = day(n.dueWindow.through)
    if (from && through && from <= through) return { from, through }
  }
  const due = n.dueAt && day(n.dueAt)
  return due ? { from: due, through: due } : undefined
}

/**
 * Selects the notices the calendar shows. Work that is due, overdue or at its
 * wear limit sits on today. Upcoming work needs a date: an exact deadline or a
 * usage estimate (the server only estimates with enough recorded use). Unclear
 * notices and warnings without a date stay in the workshop.
 */
export function maintenanceEntries(notices: readonly Notice[], zone: string, today: string) {
  const entries: CalendarMaintenanceEntry[] = []
  const seen = new Set<string>()
  for (const notice of notices) {
    const key = `${notice.kind}:${notice.id}`
    if (seen.has(key)) continue
    seen.add(key)
    const href = workshopNoticeHref(notice)
    const now = { from: today, through: today }
    if (notice.state === 'due' || notice.state === 'overdue' || notice.state === 'wearLimit') {
      entries.push({ key, notice, timing: 'due', window: now, href })
      continue
    }
    if (notice.state !== 'current' && notice.state !== 'dueSoon') continue
    const window = noticeWindow(notice, zone)
    if (!window) continue
    if (window.through < today) {
      entries.push({ key, notice, timing: 'due', window: now, href })
      continue
    }
    const from = window.from < today ? today : window.from
    entries.push({
      key,
      notice,
      timing: notice.estimated ? 'forecast' : 'deadline',
      window: { from, through: window.through },
      href,
    })
  }
  return entries
}

/**
 * Groups entries by the day they are drawn on within [first, last]: the start
 * of their window, or the first visible day when the window began earlier.
 */
export function entriesByDay(entries: readonly CalendarMaintenanceEntry[], first: string, last: string) {
  const days = new Map<string, CalendarMaintenanceEntry[]>()
  for (const entry of entries) {
    const day = entry.window.from < first ? first : entry.window.from
    if (day > last || entry.window.through < first) continue
    const list = days.get(day)
    if (list) list.push(entry)
    else days.set(day, [entry])
  }
  const rank: Record<MaintenanceTiming, number> = { due: 0, deadline: 1, forecast: 2 }
  for (const list of days.values()) list.sort((a, b) => rank[a.timing] - rank[b.timing])
  return days
}

export interface MaintenanceGroup {
  /** The equipment id, or "" for parts in storage. */
  key: string
  equipment?: string
  entries: CalendarMaintenanceEntry[]
}

/** Groups one day's entries by equipment, keeping the order of each group's most urgent entry. */
export function groupByEquipment(entries: readonly CalendarMaintenanceEntry[]): MaintenanceGroup[] {
  const groups = new Map<string, MaintenanceGroup>()
  for (const entry of entries) {
    const key = entry.notice.gearId ?? ''
    const group = groups.get(key)
    if (group) group.entries.push(entry)
    else groups.set(key, { key, equipment: entry.equipment, entries: [entry] })
  }
  return [...groups.values()]
}
