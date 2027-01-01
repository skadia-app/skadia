import { ApiError, throwOnApiResponse } from '@/api/client'
import { apiFetch } from '@/lib/auth'
import type { SkippedScopes } from '@/api/activities'

/** `skipped_scopes`: what the recompute after a changed sport leaves out. */
export interface ResolveSportConflictResponse extends SkippedScopes {
  status: 'resolved' | 'already_resolved'
}

export interface ResolveSportConflictPayload {
  sport_type: string
  sub_type?: string
  is_electric?: boolean
  is_indoor?: boolean
  is_virtual?: boolean
}

/**
 * Resolves a pending sport conflict. Without a payload the conflict is cleared
 * and the imported sport is kept. Failures throw an `ApiError`; use
 * `isInvalidSportTupleError` to detect a rejected sport tuple.
 */
export async function resolveSportConflict(
  activityId: string,
  payload?: ResolveSportConflictPayload,
): Promise<ResolveSportConflictResponse> {
  return throwOnApiResponse<ResolveSportConflictResponse>(
    apiFetch(`/api/v1/activities/${activityId}/resolve-sport-conflict`, {
      method: 'PATCH',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload ?? {}),
    }),
  )
}

/** Problem code the resolve endpoint sends for an unknown or non-selectable sport tuple. */
export const INVALID_SPORT_TUPLE_CODE = 'invalid_sport_tuple'

/**
 * Whether the resolve endpoint rejected the submitted sport tuple. Other 400
 * responses (e.g. a missing activity ID) carry no such code and are not
 * treated as a tuple problem.
 */
export function isInvalidSportTupleError(err: unknown): boolean {
  return err instanceof ApiError && err.status === 400 && err.json?.code === INVALID_SPORT_TUPLE_CODE
}
