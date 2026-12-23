import type { Segment, SegmentVisibility, UpdateSegmentPayload } from '@/api/segments'
import { SURFACE_SEGMENT_TYPES, type SegType } from './constants'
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
  if (args.segType === 'lift') {
    return { allowed_predicates: null }
  }
  return {
    allowed_predicates: segmentPredicatesForSelection(args.segType, args.selection),
  }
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

type SegmentMetaKey = 'sac_scale' | 'mtb_scale' | 'surface' | 'difficulty_color'

const META_SEGMENT_TYPES: Record<SegmentMetaKey, readonly SegType[]> = {
  sac_scale: ['trail'],
  mtb_scale: ['trail'],
  surface: SURFACE_SEGMENT_TYPES,
  difficulty_color: ['trail', 'wintersport'],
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
  for (const key of Object.keys(META_SEGMENT_TYPES) as SegmentMetaKey[]) {
    const applies = META_SEGMENT_TYPES[key].includes(segType)
    if (!applies && segType === initialSegType) continue
    const value = applies ? edited[key] : null
    if (value === (meta[key] ?? null)) continue
    changed = true
    if (value === null) delete meta[key]
    else meta[key] = value
  }
  return changed ? { segment_type_meta: meta } : {}
}
