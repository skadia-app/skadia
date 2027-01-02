import type { ActivitySummary } from '@/api/activitySummary'
import { displayActivityTitle } from '@/lib/activityTitle'
import { sportLabel } from '@/lib/sportTaxonomy'

export function activityTitle(activity: ActivitySummary): string {
  return displayActivityTitle(
    { ...activity, title_is_manual: activity.title_is_manual ?? false },
    sportLabel(activity.sport_type, activity.sub_type),
  )
}
