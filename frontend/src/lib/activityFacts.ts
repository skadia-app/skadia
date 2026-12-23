import type { ActivitySummary } from '@/api/activitySummary'

type ActivityPlace = Partial<Pick<ActivitySummary, 'start_city' | 'end_city' | 'start_state' | 'start_country'>>

/** Start and, if different, end place with the region, or null without a place. */
export function activityPlaceText(activity: ActivityPlace): string | null {
  const { start_city, end_city, start_state, start_country } = activity
  if (!start_city) return null
  const region = [start_state, start_country].filter(Boolean).join(', ')
  const place = end_city && end_city !== start_city ? `${start_city} → ${end_city}` : start_city
  return region ? `${place} · ${region}` : place
}
