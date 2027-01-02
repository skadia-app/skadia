import type { ActivitySummary } from '@/api/activitySummary'
import { displayActivityTitle } from '@/lib/activityTitle'
import { sportLabel } from '@/lib/sportTaxonomy'

type Titled = Pick<
  ActivitySummary,
  'title' | 'display_title' | 'title_auto' | 'title_is_manual' | 'sport_type' | 'sub_type'
>

export function activityTitle(activity: Titled): string {
  return displayActivityTitle(
    { ...activity, title_is_manual: activity.title_is_manual ?? false },
    sportLabel(activity.sport_type, activity.sub_type),
  )
}
