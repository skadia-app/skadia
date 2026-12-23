import { apiClient } from './client'
import type { MergeSummary } from './workshopTypes'

/** A rule named by a gear merge, either blocking it or with revoked delivery. */
export interface GearMergeRuleRef {
  id: string
  name: string
}

export interface GearMergePreview extends MergeSummary {
  /** Reasons that block the merge; see MERGE_CONFLICT_REASONS. */
  conflicts: string[]
  conflictingRules?: GearMergeRuleRef[]
  /** Equipment usage rules whose confirmed delivery the merge revokes. */
  revokedDeliveryRules: GearMergeRuleRef[]
  /** Confirms exactly these consequences; missing while conflicts block the merge. */
  digest?: string
}

export interface GearMergeResponse {
  status: 'merged'
  primary_id: string
  revoked_delivery_rules: GearMergeRuleRef[]
}

/** Two pieces of equipment the user keeps apart; their order has no meaning. */
export interface DistinctGear {
  gear_ids: [string, string]
  created_at: string
}

const gearPath = (id: string) => `/gear/${encodeURIComponent(id)}`

export function getGearDuplicateCandidates(): Promise<[string, string][]> {
  return apiClient('/gear/duplicate-candidates')
}

export function getDistinctGear(): Promise<DistinctGear[]> {
  return apiClient('/gear/distinct-pairs')
}

/** Records that two pieces of equipment are different, or withdraws that decision. */
export function setGearDistinct(a: string, b: string, distinct: boolean): Promise<void> {
  return apiClient(`${gearPath(a)}/distinct-from/${encodeURIComponent(b)}`, { method: distinct ? 'PUT' : 'DELETE' })
}

export function previewGearMerge(primaryId: string, sourceId: string): Promise<GearMergePreview> {
  return apiClient(`${gearPath(primaryId)}/merge/preview`, { method: 'POST', body: { merge_from_id: sourceId } })
}

export function mergeGear(primaryId: string, sourceId: string, digest: string): Promise<GearMergeResponse> {
  return apiClient(`${gearPath(primaryId)}/merge`, { method: 'POST', body: { merge_from_id: sourceId, digest } })
}
