import { useQuery } from '@tanstack/react-query'
import { throwOnApiResponse } from '@/api/client'
import type { LiftCandidate } from '@/api/types'
import { apiFetch } from '@/lib/auth'

async function fetchLiftCandidates(activityId: string): Promise<LiftCandidate[]> {
  const res = await apiFetch(`/api/v1/activities/${activityId}/lifts/candidates?include_rejected=true`)
  if (!res.ok) await throwOnApiResponse(res)
  const data: unknown = await res.json()
  return Array.isArray(data) ? data : []
}

/**
 * The lift candidates of an activity, also the rejected ones. Readers share the cache, so they read it
 * through here: an error answer must never be kept as if it were a list.
 */
export function useLiftCandidates(
  activityId: string | undefined,
  { enabled = true, retryOnMount = true }: { enabled?: boolean; retryOnMount?: boolean } = {},
) {
  return useQuery({
    queryKey: ['lift-candidates', activityId],
    queryFn: () => fetchLiftCandidates(activityId!),
    enabled: enabled && !!activityId,
    retryOnMount,
  })
}
