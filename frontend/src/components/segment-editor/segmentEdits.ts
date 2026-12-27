import type { TFunction } from 'i18next'
import type { Segment, SegmentFieldChange, UpdateSegmentPayload } from '@/api/segments'
import type { SportPredicate } from '@/lib/sportSelection'
import { sportSelectionForType } from './segmentSportSelection'
import {
  CLIMB_TYPE_LABELS,
  SEGMENT_TYPES,
  SURFACE_DROPDOWN_OPTIONS,
  SURFACE_SEGMENT_TYPES,
  type ClimbType,
  type SegType,
} from './constants'

const META_SEGMENT_TYPES = {
  surface: SURFACE_SEGMENT_TYPES,
  sac_scale: ['trail'],
  mtb_scale: ['trail'],
  difficulty_color: ['trail', 'wintersport'],
} satisfies Record<string, readonly SegType[]>
export type SegmentMetaKey = keyof typeof META_SEGMENT_TYPES
export const WAY_DETAIL_KEYS = Object.keys(META_SEGMENT_TYPES) as SegmentMetaKey[]

export function acceptsDetail(type: SegType, key: SegmentMetaKey): boolean {
  const types: readonly SegType[] = META_SEGMENT_TYPES[key]
  return types.includes(type)
}

export function acceptsClimb(type: SegType) {
  return type === 'standard' || type === 'trail'
}

export function isSegType(value: unknown): value is SegType {
  return typeof value === 'string' && SEGMENT_TYPES.includes(value as SegType)
}

export function isClimbType(value: unknown): value is ClimbType {
  return typeof value === 'string' && Object.hasOwn(CLIMB_TYPE_LABELS, value)
}

type Snapshot = Settings &
  Pick<Segment, 'current_version_valid_from_at' | 'description' | 'access_scope_id' | 'climb_type'>

export function keepOrAdopt<T>(value: T, previous: T, next: T) {
  return value === previous ? next : value
}

export function editDefaults(segment: Snapshot) {
  return {
    description: segment.description ?? '',
    bidirectional: segment.bidirectional ?? true,
    accessScopeId: segment.access_scope_id ?? null,
    climbType: isClimbType(segment.climb_type) ? segment.climb_type : ('standard' as const),
    segType: isSegType(segment.segment_type) ? segment.segment_type : ('standard' as const),
  }
}

type Predicates = readonly SportPredicate[] | null | undefined
export function predicatesToKeys(predicates: Predicates): string[] | null {
  return predicates?.map(p => (p.sub_type ? `${p.sport}:${p.sub_type}` : p.sport)) ?? null
}

// Legacy unrestricted matching is distinct from an explicit list, including an empty one.
export function sameSportPredicates(before: Predicates, after: Predicates) {
  if (before == null || after == null) return before == null && after == null
  const a = new Set(predicatesToKeys(before))
  const b = new Set(predicatesToKeys(after))
  return a.size === b.size && [...a].every(key => b.has(key))
}

// Mirror the stored spellings accepted by the segment API for old records.
const aliases: Partial<Record<SegmentMetaKey, Record<string, string>>> = {
  surface: { Schotter: 'Schotter (grob)', Erde: 'Naturweg' },
  difficulty_color: { blau: 'blue', rot: 'red', schwarz: 'black' },
}
function detail(meta: Segment['segment_type_meta'], key: SegmentMetaKey) {
  const value = String(meta?.[key] ?? '').trim()
  if (!value) return null
  const names = aliases[key]
  return names && Object.hasOwn(names, value) ? names[value] : value
}

type Settings = Pick<Segment, 'segment_type' | 'allowed_predicates' | 'bidirectional' | 'segment_type_meta'>

export function describeManualChanges(baseline: Settings, payload: UpdateSegmentPayload): SegmentFieldChange[] {
  const out: SegmentFieldChange[] = []
  const typeChanged = payload.segment_type !== undefined && payload.segment_type !== baseline.segment_type
  if (typeChanged)
    out.push({ field: 'segment_type', concerns: 'rules', old: baseline.segment_type, new: payload.segment_type })
  if (
    payload.allowed_predicates !== undefined &&
    !sameSportPredicates(baseline.allowed_predicates, payload.allowed_predicates)
  ) {
    out.push({
      field: 'allowed_predicates',
      concerns: 'rules',
      old: baseline.allowed_predicates ?? null,
      new: payload.allowed_predicates,
    })
  }
  const both = baseline.bidirectional ?? true
  if (payload.bidirectional !== undefined && payload.bidirectional !== both) {
    out.push({ field: 'bidirectional', concerns: 'rules', old: both, new: payload.bidirectional })
  }
  for (const change of changedDetails(baseline, payload)) {
    const concerns = typeChanged && change.new === null ? 'rules' : 'way'
    out.push({ ...change, concerns })
  }
  return out
}

function changedDetails(baseline: Settings, payload: UpdateSegmentPayload) {
  const meta = payload.segment_type_meta
  if (!meta) return []
  return WAY_DETAIL_KEYS.flatMap(field => {
    const old = detail(baseline.segment_type_meta, field)
    const next = detail(meta, field)
    return old === next ? [] : [{ field, old, new: next }]
  })
}

export function editDetailValues(meta: Segment['segment_type_meta']) {
  const color = meta?.difficulty_color
  return {
    surface: (meta?.surface as string | null) ?? null,
    sacScale: (meta?.sac_scale as string | null) ?? null,
    mtbScale: (meta?.mtb_scale as string | null) ?? null,
    diffColor: (color as 'blue' | 'red' | 'black' | null) ?? null,
  }
}

export interface ConflictDetails {
  start?: string | null
  resetVersion?: boolean
  dropped?: string[]
}

// The API replaces all way details at once. Only carry individual edits into the fresh snapshot.
function mergeDetails(
  previous: Snapshot,
  next: Snapshot,
  local: UpdateSegmentPayload,
  type: SegType,
  dropped: string[],
) {
  const meta = { ...next.segment_type_meta }
  for (const { field, new: value } of changedDetails(previous, local)) {
    if (acceptsDetail(type, field)) meta[field] = value
    else if (!local.segment_type) dropped.push(field)
  }
  return meta
}

export function mergeSegmentEdits(previous: Snapshot, next: Snapshot, local: UpdateSegmentPayload, manual: boolean) {
  const fresh = editDefaults(next)
  const type = isSegType(local.segment_type) ? local.segment_type : fresh.segType
  const dropped: string[] = []
  const meta = mergeDetails(previous, next, local, type, dropped)
  const sports = predicatesToKeys(local.allowed_predicates)
  const retained = sportSelectionForType(sports, type)
  if (sports && !local.segment_type && type !== previous.segment_type && sports.length !== retained?.length)
    dropped.push('allowed_predicates')
  if (local.climb_type !== undefined && !local.segment_type && !acceptsClimb(type)) dropped.push('climb_type')
  return { fresh, meta, retained, conflict: { ...versionConflict(previous, next, manual), dropped } }
}

export function formatSurfaceLabel(surface: string | null | undefined, t: TFunction): string | null {
  if (!surface) return null
  return SURFACE_DROPDOWN_OPTIONS.includes(surface) ? t(`segmentsList.surfaces.${surface}`) : surface
}

export function versionConflict(
  previous: Pick<Segment, 'current_version_valid_from_at'>,
  next: Pick<Segment, 'current_version_valid_from_at'>,
  manual: boolean,
) {
  const before = previous.current_version_valid_from_at ?? null
  const after = next.current_version_valid_from_at ?? null
  const changed = before !== after && (!before || !after || Date.parse(before) !== Date.parse(after))
  return { start: changed ? after : undefined, resetVersion: changed && manual }
}
