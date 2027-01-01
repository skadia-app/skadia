import { useQuery } from '@tanstack/react-query'
import { fetchActivities } from '@/api/activities'

/**
 * Number of activities with an open value review entry (the list's
 * `value_review=open` filter), from a one-row page of that list, and how many
 * of them hold an open automatic correction (`autoCount`). Under the
 * `activities` root, which every value change refreshes.
 */
export function useOpenValueReviewCount() {
  const query = useQuery({
    queryKey: ['activities', 'value-review-open-count'],
    queryFn: async () => {
      const list = await fetchActivities(undefined, 1, undefined, undefined, { valueReview: 'open' })
      return { count: list.total, autoCount: list.value_review_open_auto ?? null }
    },
    staleTime: 60_000,
  })
  return { count: query.data?.count ?? null, autoCount: query.data?.autoCount ?? null, query }
}
