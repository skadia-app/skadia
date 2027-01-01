import type { ActivitySummary } from '@/api/activitySummary'
import { yearOf } from '@/lib/accountDay'
import { displayActivityTitle } from '@/lib/activityTitle'
import { fmtDate } from '@/lib/format'
import { sportLabel } from '@/lib/sportTaxonomy'

export function activityTitle(activity: ActivitySummary): string {
  return displayActivityTitle(
    { ...activity, title_is_manual: activity.title_is_manual ?? false },
    sportLabel(activity.sport_type, activity.sub_type),
  )
}

/** The day of an activity where it took place, with the year if that is not the present one. */
export function activityDay({ started_at, timezone }: ActivitySummary, today: string): string {
  const year = fmtDate(started_at, { year: 'numeric' }, timezone, 'en-US')
  return fmtDate(
    started_at,
    { day: 'numeric', month: 'long', year: Number(year) === yearOf(today) ? undefined : 'numeric' },
    timezone,
  )
}
