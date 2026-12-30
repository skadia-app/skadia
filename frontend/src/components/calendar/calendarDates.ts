import { format } from 'date-fns'
import type { Activity } from '@/api/types'
import { dateFormat, fmtDate, normTz } from '@/lib/format'

export function dateKey(d: Date): string {
  return format(d, 'yyyy-MM-dd')
}

function toDateKey(iso: string, timezone?: string | null): string {
  const tz = normTz(timezone)
  if (!tz) return iso.slice(0, 10)
  try {
    return dateFormat({ year: 'numeric', month: '2-digit', day: '2-digit', timeZone: tz }, null, 'en-CA').format(
      new Date(iso),
    )
  } catch {
    return iso.slice(0, 10)
  }
}

export function activitiesByDay(activities: Activity[]): Map<string, Activity[]> {
  const map = new Map<string, Activity[]>()
  for (const activity of activities) {
    const key = toDateKey(activity.started_at, activity.timezone)
    const list = map.get(key)
    if (list) list.push(activity)
    else map.set(key, [activity])
  }
  return map
}

export function formatCalendarDayHeading(day: Date, locale: string): string {
  return fmtDate(
    day,
    {
      weekday: 'long',
      month: 'long',
      day: 'numeric',
    },
    undefined,
    locale,
  )
}
