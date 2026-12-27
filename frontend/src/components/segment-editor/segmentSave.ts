import type { Segment, SegmentVisibility, UpdateSegmentPayload } from '@/api/segments'
import type { SegType } from './constants'
import { acceptsDetail, sameSportPredicates, WAY_DETAIL_KEYS, type SegmentMetaKey } from './segmentEdits'
import type { SportPredicate } from '@/lib/sportSelection'
import { segmentPredicatesForSelection, segmentSportGroupForSelection } from '@/lib/segmentProjection'

export interface SegmentSportSavePatch {
  allowed_predicates?: SportPredicate[] | null
}

export interface NewSegmentSportSavePatch extends SegmentSportSavePatch {
  sport_group: string
}

export function buildNewSegmentSportPatch(
  segType: SegType,
  selection: readonly string[] | null,
): NewSegmentSportSavePatch {
  if (segType === 'lift') {
    return { allowed_predicates: null, sport_group: 'generic' }
  }
  return {
    allowed_predicates: segmentPredicatesForSelection(segType, selection),
    sport_group: segmentSportGroupForSelection(segType, selection),
  }
}

export function buildExistingSegmentSportPatch(args: {
  segType: SegType
  initialSegType: SegType
  selection: readonly string[] | null
  initialAllowedPredicates: SportPredicate[] | null | undefined
  touched: boolean
}): SegmentSportSavePatch {
  const eligibilityTouched = args.touched || args.segType !== args.initialSegType
  if (!eligibilityTouched) {
    return {}
  }
  // Explicit null on a type change also clears the legacy sport group.
  if (args.segType === 'lift') return { allowed_predicates: null }
  const next = segmentPredicatesForSelection(args.segType, args.selection)
  return sameSportPredicates(args.initialAllowedPredicates, next) ? {} : { allowed_predicates: next }
}

/** The entries of next that differ from initial. */
export function changedFields<T extends object>(initial: T, next: T): Partial<T> {
  return Object.fromEntries(
    Object.entries(next).filter(([key, value]) => value !== initial[key as keyof T]),
  ) as Partial<T>
}

export function segmentAccessPatch(
  initial: Pick<Segment, 'visibility' | 'access_scope_id'>,
  visibility: SegmentVisibility,
  accessScopeId: string | null,
): Pick<UpdateSegmentPayload, 'visibility' | 'access_scope_id'> {
  const nextScopeId = visibility === 'shared' ? accessScopeId : null
  if (visibility === initial.visibility && nextScopeId === (initial.access_scope_id ?? null)) return {}
  return { visibility, access_scope_id: nextScopeId }
}

/**
 * Contains the details only when one was edited or the segment type changed.
 * A new type drops the details that do not apply to it. Unknown keys stay.
 */
export function segmentMetaPatch(
  segType: SegType,
  initialSegType: SegType,
  initialMeta: Segment['segment_type_meta'],
  edited: Record<SegmentMetaKey, string | null>,
): Pick<UpdateSegmentPayload, 'segment_type_meta'> {
  const meta: Record<string, unknown> = { ...initialMeta }
  let changed = false
  for (const key of WAY_DETAIL_KEYS) {
    const applies = acceptsDetail(segType, key)
    if (!applies && segType === initialSegType) continue
    const value = applies ? edited[key] : null
    if (value === (meta[key] ?? null)) continue
    changed = true
    if (value === null) delete meta[key]
    else meta[key] = value
  }
  return changed ? { segment_type_meta: meta } : {}
}
