import { useQuery } from '@tanstack/react-query'
import { fetchActivities } from '@/api/activities'

/**
 * Number of activities with an open value review entry (the list's
 * `value_review=open` filter), from a one-row page of that list. Under the
 * `activities` root, which every value change refreshes.
 */
export function useOpenValueReviewCount(): { count: number | null } {
  const { data } = useQuery({
    queryKey: ['activities', 'value-review-open-count'],
    queryFn: async () => (await fetchActivities(undefined, 1, undefined, undefined, { valueReview: 'open' })).total,
    staleTime: 60_000,
  })
  return { count: data ?? null }
}
