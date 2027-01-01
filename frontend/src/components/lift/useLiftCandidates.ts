import { useQuery } from '@tanstack/react-query'
import { throwOnApiResponse } from '@/api/client'
import type { LiftCandidate } from '@/api/types'
import { apiFetch } from '@/lib/auth'

const CANDIDATES_QUERY_KEY = ['lift-candidates']
const INSPECTOR_QUERY_KEY = ['lift-candidates-inspector']

async function fetchLiftCandidates(activityId: string, includeRejected: boolean): Promise<LiftCandidate[]> {
  const res = await apiFetch(
    `/api/v1/activities/${activityId}/lifts/candidates${includeRejected ? '?include_rejected=true' : ''}`,
  )
  if (!res.ok) await throwOnApiResponse(res)
  const data: unknown = await res.json()
  return Array.isArray(data) ? data : []
}

/**
 * The lift candidates of an activity. Readers share the cache, so they read it
 * through here: an error answer must never be kept as if it were a list.
 */
export function useLiftCandidates(
  activityId: string | undefined,
  {
    includeRejected = false,
    enabled = true,
    retryOnMount = true,
  }: { includeRejected?: boolean; enabled?: boolean; retryOnMount?: boolean } = {},
) {
  return useQuery({
    queryKey: [...(includeRejected ? INSPECTOR_QUERY_KEY : CANDIDATES_QUERY_KEY), activityId],
    queryFn: () => fetchLiftCandidates(activityId!, includeRejected),
    enabled: enabled && !!activityId,
    retryOnMount,
  })
}
